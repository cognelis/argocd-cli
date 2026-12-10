// This build links the server and controller domain packages for Kubernetes-only operation.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/argoproj/argo-cd/v3/common"
	argo "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	apps "github.com/argoproj/argo-cd/v3/pkg/client/clientset/versioned"
	repo "github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	"github.com/argoproj/argo-cd/v3/server"
	servercache "github.com/argoproj/argo-cd/v3/server/cache"
	"github.com/argoproj/argo-cd/v3/util/cache"
	appcache "github.com/argoproj/argo-cd/v3/util/cache/appstate"
	utilio "github.com/argoproj/argo-cd/v3/util/io"
	argotls "github.com/argoproj/argo-cd/v3/util/tls"
	"github.com/cognelis/argocd-cli/native/engine"
	"github.com/redis/go-redis/v9"
	log "github.com/sirupsen/logrus"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	kcache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type localBackend struct{}

type repoConnection struct {
	open func() (repo.Clientset, error)
}

func (r repoConnection) NewRepoServerClient() (utilio.Closer, repo.RepoServerServiceClient, error) {
	c, err := r.open()
	if err != nil {
		return nil, nil, err
	}
	return c.NewRepoServerClient()
}

func repoPodSelector(ctx context.Context, o engine.Options, k kubernetes.Interface) (string, error) {
	if o.RepoName != "" {
		return common.LabelKeyAppName + "=" + o.RepoName, nil
	}
	svcs, err := k.CoreV1().Services(o.Namespace).List(ctx, meta.ListOptions{LabelSelector: common.LabelKeyComponentRepoServer + "=" + common.LabelValueComponentRepoServer})
	if err != nil {
		return "", err
	}
	switch len(svcs.Items) {
	case 0:
		return common.LabelKeyAppName + "=argocd-repo-server", nil
	case 1:
		if len(svcs.Items[0].Spec.Selector) == 0 {
			return "", errors.New("repo-server Service has no pod selector; specify --repo-server-name")
		}
		return labels.SelectorFromSet(svcs.Items[0].Spec.Selector).String(), nil
	default:
		return "", errors.New("multiple repo-server Services found; specify --repo-server-name")
	}
}

func localRepo(ctx context.Context, o engine.Options, k kubernetes.Interface, address string) repo.Clientset {
	return repoConnection{sync.OnceValues(func() (repo.Clientset, error) {
		if address == "" {
			selector, err := repoPodSelector(ctx, o, k)
			if err != nil {
				return nil, err
			}
			port, stop, err := o.Forward(ctx, 8081, selector)
			if err != nil {
				return nil, err
			}
			context.AfterFunc(ctx, stop)
			address = fmt.Sprintf("127.0.0.1:%d", port)
		}
		return repo.NewRepoServerClientset(address, 60, argotls.Configuration{}), nil
	})}
}

type localCache struct {
	open func() (cache.CacheClient, error)
}

func (c localCache) apply(fn func(cache.CacheClient) error) error {
	v, err := c.open()
	if err != nil {
		return err
	}
	return fn(v)
}
func (c localCache) Set(i *cache.Item) error {
	return c.apply(func(v cache.CacheClient) error { return v.Set(i) })
}
func (c localCache) Get(k string, out any) error {
	return c.apply(func(v cache.CacheClient) error { return v.Get(k, out) })
}
func (c localCache) Delete(k string) error {
	return c.apply(func(v cache.CacheClient) error { return v.Delete(k) })
}
func (c localCache) Rename(k, n string, expiry time.Duration) error {
	return c.apply(func(v cache.CacheClient) error { return v.Rename(k, n, expiry) })
}
func (c localCache) OnUpdated(ctx context.Context, k string, cb func() error) error {
	return c.apply(func(v cache.CacheClient) error { return v.OnUpdated(ctx, k, cb) })
}
func (c localCache) NotifyUpdated(k string) error {
	return c.apply(func(v cache.CacheClient) error { return v.NotifyUpdated(k) })
}

func (localBackend) Start(startup context.Context, o engine.Options) (string, func(), error) {
	// Kubernetes authenticates the operator. Keep the headless API on loopback.
	host := o.Host
	if host == "" || host == "localhost" {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return "", nil, errors.New("the Kubernetes-authenticated dashboard must listen on a loopback address")
	}
	compression, err := cache.CompressionTypeFromString(o.RedisCompression)
	if err != nil {
		return "", nil, err
	}
	app, err := apps.NewForConfig(o.Kube)
	if err != nil {
		return "", nil, err
	}
	k, err := kubernetes.NewForConfig(o.Kube)
	if err != nil {
		return "", nil, err
	}
	d, err := dynamic.NewForConfig(o.Kube)
	if err != nil {
		return "", nil, err
	}
	scheme := runtime.NewScheme()
	if err = argo.AddToScheme(scheme); err != nil {
		return "", nil, err
	}
	if err = core.AddToScheme(scheme); err != nil {
		return "", nil, err
	}
	ctl, err := client.New(o.Kube, client.Options{Scheme: scheme})
	if err != nil {
		return "", nil, err
	}
	if _, err = k.CoreV1().ConfigMaps(o.Namespace).Get(startup, "argocd-cm", meta.GetOptions{}); err != nil {
		return "", nil, err
	}
	memory, err := miniredis.Run()
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(startup))
	stopStartup := context.AfterFunc(startup, cancel)
	localRedis := redis.NewClient(&redis.Options{Addr: memory.Addr()})
	restoreKube := argo.BindLocalKube(o.Kube)
	closeBase := sync.OnceFunc(func() { cancel(); localRedis.Close(); memory.Close(); restoreKube() })
	ready := false
	defer func() {
		stopStartup()
		if !ready {
			closeBase()
		}
	}()
	cacheClient := localCache{sync.OnceValues(func() (cache.CacheClient, error) {
		opts := &redis.Options{}
		if err := common.SetOptionalRedisPasswordFromKubeConfig(ctx, k, o.Namespace, opts); err != nil {
			return nil, err
		}
		port, stop, err := o.Forward(ctx, 6379, common.LabelKeyAppName+"="+o.RedisProxy, common.LabelKeyAppName+"="+o.RedisName)
		if err != nil {
			return nil, err
		}
		opts.Addr = fmt.Sprintf("127.0.0.1:%d", port)
		r := redis.NewClient(opts)
		context.AfterFunc(ctx, func() { r.Close(); stop() })
		return cache.NewRedisCache(r, time.Hour, compression), nil
	})}
	log.SetLevel(log.ErrorLevel)

	state := appcache.NewCache(cache.NewCache(cacheClient), time.Hour)
	srv := server.NewServer(ctx, server.ArgoCDServerOpts{Namespace: o.Namespace, ListenHost: host, ListenPort: o.Port,
		AppClientset: app, KubeClientset: k, DynamicClientset: d, KubeControllerClientset: client.NewDryRunClient(ctl), RepoClientset: localRepo(ctx, o, k, ""),
		DisableAuth: true, Insecure: true, RedisClient: localRedis, Cache: servercache.NewCache(state, 0, 0)}, server.ApplicationSetOpts{})
	srv.Init(ctx)
	ln, err := srv.Listen()
	if err != nil {
		return "", nil, err
	}
	addr := ln.Main.Addr().String()
	go srv.Run(ctx, ln)
	if !kcache.WaitForCacheSync(startup.Done(), srv.Initialized) {
		ln.Close()
		return "", nil, errors.New("could not synchronize local server informers")
	}
	ready = true
	return addr, sync.OnceFunc(func() { closeBase(); srv.Shutdown() }), nil
}
