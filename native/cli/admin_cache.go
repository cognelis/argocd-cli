package commands

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/spf13/cobra"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type clusterCacheOptions struct {
	addr, compression, ca, cert, key, master string
	forward, tls, insecure                   bool
	db                                       int
	sentinels                                []string
}

func addClusterCacheFlags(c *cobra.Command) *clusterCacheOptions {
	o := new(clusterCacheOptions)
	f := c.Flags()
	db, _ := strconv.Atoi(os.Getenv("REDISDB"))
	compress := os.Getenv("REDIS_COMPRESSION")
	if compress == "" {
		compress = "gzip"
	}
	f.StringVar(&o.addr, "redis", os.Getenv("REDIS_SERVER"), "Redis host and port")
	f.IntVar(&o.db, "redisdb", db, "Redis database")
	f.BoolVar(&o.forward, "port-forward-redis", true, "Port-forward Redis through the selected Kubernetes namespace")
	f.StringVar(&o.compression, "redis-compress", compress, "Redis cache compression (gzip or none)")
	f.BoolVar(&o.tls, "redis-use-tls", false, "Use Redis TLS")
	f.BoolVar(&o.insecure, "redis-insecure-skip-tls-verify", false, "Skip Redis TLS certificate verification")
	f.StringVar(&o.ca, "redis-ca-certificate", "", "Redis CA certificate")
	f.StringVar(&o.cert, "redis-client-certificate", "", "Redis TLS client certificate")
	f.StringVar(&o.key, "redis-client-key", "", "Redis TLS client key")
	f.StringArrayVar(&o.sentinels, "sentinel", nil, "Redis Sentinel host and port")
	f.StringVar(&o.master, "sentinelmaster", "master", "Redis Sentinel master name")
	f.Duration("default-cache-expiration", 24*time.Hour, "Default cache expiration for writes")
	f.Duration("app-state-cache-expiration", time.Hour, "Application state expiration for writes")
	return o
}

type cachedClusterInfo struct {
	ConnectionState   struct{ Status string }
	ApplicationsCount int64
	CacheInfo         struct{ ResourcesCount int64 }
}

func (o *clusterCacheOptions) open(c *cobra.Command, k adminKube) (func(string) (cachedClusterInfo, error), func(), error) {
	if o.compression != "gzip" && o.compression != "none" {
		return nil, nil, errors.New("unknown Redis compression")
	}
	if o.db < 0 {
		return nil, nil, errors.New("Redis database must be non-negative")
	}
	var opts redis.UniversalOptions
	opts.DB = o.db
	addr := o.addr
	if addr == "" {
		addr = "argocd-redis:6379"
	}
	if o.tls {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: o.insecure}
		if o.ca != "" {
			data, err := os.ReadFile(o.ca)
			if err != nil {
				return nil, nil, err
			}
			cfg.RootCAs = x509.NewCertPool()
			if !cfg.RootCAs.AppendCertsFromPEM(data) {
				return nil, nil, errors.New("invalid Redis CA certificate")
			}
		}
		if o.cert != "" || o.key != "" {
			cert, err := tls.LoadX509KeyPair(o.cert, o.key)
			if err != nil {
				return nil, nil, err
			}
			cfg.Certificates = []tls.Certificate{cert}
		}
		opts.TLSConfig = cfg
	}
	stop := func() {}
	if o.forward {
		cfg, err := k.config.ClientConfig()
		if err != nil {
			return nil, nil, err
		}
		secret, err := k.namespaced(kubeSecrets).Get(c.Context(), "argocd-redis", meta.GetOptions{})
		if err != nil {
			return nil, nil, err
		}
		value, _, err := unstructured.NestedString(secret.Object, "data", "auth")
		if err != nil {
			return nil, nil, err
		}
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, nil, errors.New("invalid Redis Secret data")
		}
		opts.Password = string(decoded)
		port, _, closeTunnel, err := openKubeForward(c.Context(), cfg, k.namespace, "127.0.0.1", 0, 6379,
			"app.kubernetes.io/name="+componentName(c, "redis-haproxy-name", "argocd-redis-ha-haproxy"),
			"app.kubernetes.io/name="+componentName(c, "redis-name", "argocd-redis"))
		if err != nil {
			return nil, nil, err
		}
		stop = closeTunnel
		if opts.TLSConfig != nil {
			opts.TLSConfig.ServerName = componentName(c, "redis-name", "argocd-redis") + "." + k.namespace + ".svc"
		}
		addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	} else {
		for _, credential := range []struct {
			v         *string
			env, file string
		}{
			{&opts.Username, "REDIS_USERNAME", "auth_username"}, {&opts.Password, "REDIS_PASSWORD", "auth"},
			{&opts.SentinelUsername, "REDIS_SENTINEL_USERNAME", "sentinel_username"}, {&opts.SentinelPassword, "REDIS_SENTINEL_PASSWORD", "sentinel_auth"},
		} {
			if dir := os.Getenv("REDIS_CREDS_DIR_PATH"); dir != "" {
				data, err := os.ReadFile(filepath.Join(dir, credential.file))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, nil, err
				}
				*credential.v = strings.TrimSpace(string(data))
			} else {
				*credential.v = os.Getenv(credential.env)
			}
		}
	}
	var client *redis.Client
	opts.Addrs = []string{addr}
	if !o.forward && len(o.sentinels) > 0 {
		opts.Addrs = o.sentinels
		opts.MasterName = o.master
		client = redis.NewFailoverClient(opts.Failover())
	} else {
		client = redis.NewClient(opts.Simple())
	}
	return func(server string) (cachedClusterInfo, error) {
		var info cachedClusterInfo
		key := "cluster|info|" + server + "|1.8.3"
		if o.compression == "gzip" {
			key += ".gz"
		}
		data, err := client.Get(c.Context(), key).Bytes()
		if errors.Is(err, redis.Nil) {
			return info, nil
		}
		if err != nil {
			return info, fmt.Errorf("read cluster cache: %w", err)
		}
		var reader io.Reader = bytes.NewReader(data)
		if o.compression == "gzip" {
			gz, err := gzip.NewReader(reader)
			if err != nil {
				return info, err
			}
			defer gz.Close()
			reader = gz
		}
		err = json.NewDecoder(reader).Decode(&info)
		return info, err
	}, func() { client.Close(); stop() }, nil
}
