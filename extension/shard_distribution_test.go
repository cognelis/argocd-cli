package commands

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/argoproj/argo-cd/v3/controller/sharding"
	argo "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func TestProductStatsMatchesController(t *testing.T) {
	var native []*kubeCluster
	var reference []*argo.Cluster
	var apps []*argo.Application
	counts := map[string]int{}
	for i := range 26 {
		id := fmt.Sprintf("cluster-%02d", i)
		s := &unstructured.Unstructured{}
		s.SetUID(types.UID(id))
		a := &argo.Cluster{ID: id, Server: "https://" + id}
		b := &kubeCluster{secret: s, server: a.Server, data: map[string]string{}}
		if i%5 == 1 {
			n := int64(i % 4)
			a.Shard = &n
			b.data["shard"] = strconv.Itoa(int(n))
		}
		native = append(native, b)
		reference = append(reference, a)
		for j := 0; j < i%7; j++ {
			app := argo.Application{}
			app.Spec.Destination.Server = a.Server
			apps = append(apps, &app)
			counts[a.Server]++
		}
	}
	for _, replicas := range []int{1, 3, 13} {
		clusters := func() []*argo.Cluster { return reference }
		for method, want := range map[string]sharding.DistributionFunction{
			"legacy":             sharding.LegacyDistributionFunction(replicas),
			"round-robin":        sharding.RoundRobinDistributionFunction(clusters, replicas),
			"consistent-hashing": sharding.ConsistentHashingWithBoundedLoadsDistributionFunction(clusters, func() []*argo.Application { return apps }, replicas),
		} {
			got, err := statsDistribution(native, counts, replicas, method)
			require.NoError(t, err)
			for _, cl := range reference {
				require.Equal(t, want(cl), got[cl.Server], "%s %d %s", method, replicas, cl.Server)
			}
		}
	}
}
