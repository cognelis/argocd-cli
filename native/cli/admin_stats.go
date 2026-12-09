package commands

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/blake2b"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func clusterUID(c *kubeCluster) string {
	if c.secret == nil {
		return ""
	}
	return string(c.secret.GetUID())
}

// Match the controller's UID ordering, virtual nodes and bounded-load rule.
func statsDistribution(clusters []*kubeCluster, appCount map[string]int, replicas int, method string) (map[string]int, error) {
	result := make(map[string]int, len(clusters))
	slices.SortFunc(clusters, func(a, b *kubeCluster) int {
		return cmp.Or(strings.Compare(clusterUID(a), clusterUID(b)), strings.Compare(a.server, b.server))
	})
	hash := func(s string) uint64 {
		b := blake2b.Sum512([]byte(s))
		return binary.LittleEndian.Uint64(b[:])
	}
	var points []uint64
	var owners map[uint64]int
	switch method {
	case "consistent-hashing":
		owners = map[uint64]int{}
		for shard := range replicas {
			for i := range 1000 {
				owners[hash(strconv.Itoa(shard)+strconv.Itoa(i))] = shard
			}
		}
		points = slices.Sorted(maps.Keys(owners))
	case "legacy", "round-robin":
	default:
		return nil, fmt.Errorf("unknown sharding method %q", method)
	}
	loads := map[int]int{}
	total := 0
	for i, cl := range clusters {
		shard := 0
		uid := clusterUID(cl)
		if replicas > 0 {
			switch method {
			case "legacy":
				if uid != "" {
					h := fnv.New32a()
					h.Write([]byte(uid))
					shard = int(uint64(h.Sum32()) % uint64(replicas))
				}
			case "round-robin":
				shard = i % replicas
			case "consistent-hashing":
				h := hash(uid)
				pos := sort.Search(len(points), func(i int) bool { return points[i] > h })
				limit := int(math.Ceil(1.25 * float64(max(1, (total+1)/replicas))))
				for {
					shard = owners[points[pos%len(points)]]
					if loads[shard] < limit {
						break
					}
					pos++
				}
				loads[shard] += appCount[cl.server]
				total += appCount[cl.server]
			}
			if n, err := strconv.Atoi(cl.data["shard"]); err == nil && n >= 0 && n < replicas {
				shard = n
			}
		}
		result[cl.server] = shard
	}
	return result, nil
}

func addAdminClusterStats(parent *cobra.Command) {
	for _, name := range []string{"stats", "shards"} {
		c := &cobra.Command{Use: name, Short: "Report cluster resource counts and controller shard allocation", Args: cobra.NoArgs}
		if name == "stats" {
			c.Use += " [CLUSTER]"
			c.Args = cobra.MaximumNArgs(1)
		}
		f := c.Flags()
		f.Int("replicas", 0, "Controller replicas (default counts controller pods)")
		f.Int("shard", -1, "Filter by controller shard")
		f.String("sharding-method", "legacy", "Controller algorithm (legacy, round-robin or consistent-hashing)")
		cache := addClusterCacheFlags(c)
		addAdminKubeOperation(parent, c, func(c *cobra.Command, args []string, k adminKube) error {
			replicas, _ := c.Flags().GetInt("replicas")
			filter, _ := c.Flags().GetInt("shard")
			method, _ := c.Flags().GetString("sharding-method")
			if replicas < 0 || filter < -1 {
				return errors.New("invalid replica count or shard filter")
			}
			if replicas == 0 {
				pods, err := listKubeResources(c.Context(), k.namespaced(kubePods), "app.kubernetes.io/name="+componentName(c, "controller-name", "argocd-application-controller"))
				if err != nil {
					return err
				}
				replicas = len(pods)
				if replicas == 0 && name == "shards" {
					return nil
				}
			}
			clusters, err := readKubeClusters(c, k)
			if err != nil {
				return err
			}
			apps, err := listKubeResources(c.Context(), k.namespaced(kubeApplications), "")
			if err != nil {
				return err
			}
			names := map[string][]string{}
			for server, cl := range clusters {
				names[cl.name] = append(names[cl.name], server)
			}
			ns := map[string]map[string]bool{}
			counts := map[string]int{}
			for _, app := range apps {
				dest, _, err := unstructured.NestedStringMap(app.Object, "spec", "destination")
				if err != nil {
					return err
				}
				server := strings.TrimRight(dest["server"], "/")
				counts[server]++
				if dest["name"] != "" {
					if server != "" || len(names[dest["name"]]) != 1 {
						return fmt.Errorf("ambiguous or unknown destination for application %q", app.GetName())
					}
					server = names[dest["name"]][0]
				}
				if ns[server] == nil {
					ns[server] = map[string]bool{}
				}
				ns[server][dest["namespace"]] = true
			}
			distribution, err := statsDistribution(slices.Collect(maps.Values(clusters)), counts, replicas, method)
			if err != nil {
				return err
			}
			info, closeCache, err := cache.open(c, k)
			if err != nil {
				return err
			}
			defer closeCache()
			w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
			totals := map[int]int64{}
			var sum int64
			if name == "stats" {
				fmt.Fprintln(w, "SERVER\tSHARD\tCONNECTION\tNAMESPACES COUNT\tAPPS COUNT\tRESOURCES COUNT")
			}
			for _, server := range slices.Sorted(maps.Keys(clusters)) {
				shard := distribution[server]
				if filter != -1 && shard != filter || len(args) > 0 && args[0] != server && args[0] != clusters[server].name {
					continue
				}
				state, err := info(server)
				if err != nil {
					return err
				}
				if name == "stats" {
					fmt.Fprintf(w, "%s\t%d\t%s\t%d\t%d\t%d\n", server, shard, state.ConnectionState.Status, len(ns[server]), state.ApplicationsCount, state.CacheInfo.ResourcesCount)
				}
				totals[shard] += state.CacheInfo.ResourcesCount
				sum += state.CacheInfo.ResourcesCount
			}
			if name == "shards" && len(totals) > 0 {
				fmt.Fprintln(w, "SHARD\tRESOURCES COUNT")
				for _, s := range slices.Sorted(maps.Keys(totals)) {
					pct := float64(0)
					if sum > 0 {
						pct = 100 * float64(totals[s]) * float64(len(totals)) / float64(sum)
					}
					fmt.Fprintf(w, "%d\t%d (%.0f%%)\n", s, totals[s], pct)
				}
			}
			return w.Flush()
		})
	}
}

func componentName(c *cobra.Command, flag, fallback string) string {
	if v, err := c.Flags().GetString(flag); err == nil && v != "" {
		return v
	}
	return fallback
}
