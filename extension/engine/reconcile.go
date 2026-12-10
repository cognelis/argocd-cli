// Local comparison uses the pinned controller's state manager (Argo CD v3.5.0, Apache-2.0).
package main

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/cognelis/argocd-cli/native/engine"

	"github.com/argoproj/argo-cd/gitops-engine/pkg/health"
	"github.com/argoproj/argo-cd/gitops-engine/pkg/utils/kube"
	log "github.com/sirupsen/logrus"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kubecache "k8s.io/client-go/tools/cache"

	"github.com/argoproj/argo-cd/v3/controller"
	"github.com/argoproj/argo-cd/v3/controller/cache"
	"github.com/argoproj/argo-cd/v3/controller/metrics"
	"github.com/argoproj/argo-cd/v3/controller/sharding"
	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	appclientset "github.com/argoproj/argo-cd/v3/pkg/client/clientset/versioned"
	appinformers "github.com/argoproj/argo-cd/v3/pkg/client/informers/externalversions"
	reposerverclient "github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	"github.com/argoproj/argo-cd/v3/util/argo"
	"github.com/argoproj/argo-cd/v3/util/argo/normalizers"
	cacheutil "github.com/argoproj/argo-cd/v3/util/cache"
	appstatecache "github.com/argoproj/argo-cd/v3/util/cache/appstate"
	"github.com/argoproj/argo-cd/v3/util/db"
	kubeutil "github.com/argoproj/argo-cd/v3/util/kube"
	"github.com/argoproj/argo-cd/v3/util/settings"
)

type appReconcileResult struct {
	Name       string                          `json:"name"`
	Health     health.HealthStatusCode         `json:"health"`
	Sync       *v1alpha1.SyncStatus            `json:"sync"`
	Conditions []v1alpha1.ApplicationCondition `json:"conditions"`
}

type reconcileResults struct {
	Applications []appReconcileResult `json:"applications"`
}

func (localBackend) Compare(ctx context.Context, o engine.Options, address string, selection metav1.ListOptions, ssd bool, timeout time.Duration) (json.RawMessage, error) {
	level := log.ErrorLevel
	if o.LogLevel != "" {
		explicit, err := log.ParseLevel(o.LogLevel)
		if err != nil {
			return nil, err
		}
		level = explicit
	}
	log.SetLevel(level)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	restore := v1alpha1.BindLocalKube(o.Kube)
	defer restore()
	k, err := kubernetes.NewForConfig(o.Kube)
	if err != nil {
		return nil, err
	}
	app, err := appclientset.NewForConfig(o.Kube)
	if err != nil {
		return nil, err
	}
	items, err := reconcileApplications(ctx, k, app, o.Namespace, localRepo(ctx, o, k, address), selection, newLiveStateCache, ssd, normalizers.IgnoreNormalizerOpts{JQExecutionTimeout: timeout})
	if err != nil {
		return nil, err
	}
	return json.Marshal(reconcileResults{Applications: items})
}
func reconcileApplications(
	ctx context.Context,
	kubeClientset kubernetes.Interface,
	appClientset appclientset.Interface,
	namespace string,
	repoServerClient reposerverclient.Clientset,
	selection metav1.ListOptions,
	createLiveStateCache func(argoDB db.ArgoDB, appInformer kubecache.SharedIndexInformer, settingsMgr *settings.SettingsManager, server *metrics.MetricsServer) cache.LiveStateCache,
	serverSideDiff bool,
	ignoreNormalizerOpts normalizers.IgnoreNormalizerOpts,
) ([]appReconcileResult, error) {
	appsList, err := appClientset.ArgoprojV1alpha1().Applications(namespace).List(ctx, selection)
	if err != nil {
		return nil, fmt.Errorf("error listing namespaced apps: %w", err)
	}
	if selection.FieldSelector != "" && len(appsList.Items) == 0 {
		return nil, fmt.Errorf("no application matches %s and the supplied labels", selection.FieldSelector)
	}
	settingsMgr := settings.NewSettingsManager(ctx, kubeClientset, namespace)
	argoDB := db.NewDB(namespace, settingsMgr, kubeClientset)
	apps := appinformers.NewSharedInformerFactoryWithOptions(appClientset, time.Hour,
		appinformers.WithNamespace(namespace),
		appinformers.WithTweakListOptions(func(o *metav1.ListOptions) { o.FieldSelector = selection.FieldSelector }),
	).Argoproj().V1alpha1().Applications()
	projects := appinformers.NewSharedInformerFactoryWithOptions(appClientset, time.Hour, appinformers.WithNamespace(namespace)).Argoproj().V1alpha1().AppProjects()

	appInformer := apps.Informer()
	projInformer := projects.Informer()
	go appInformer.Run(ctx.Done())
	go projInformer.Run(ctx.Done())
	if !kubecache.WaitForCacheSync(ctx.Done(), appInformer.HasSynced, projInformer.HasSynced) {
		return nil, stderrors.New("failed to sync cache")
	}

	appLister := apps.Lister()
	projLister := projects.Lister()
	server, err := metrics.NewMetricsServer("", appLister, func(_ any) bool {
		return true
	}, func(_ *http.Request) error {
		return nil
	}, []string{}, []string{}, argoDB)
	if err != nil {
		return nil, fmt.Errorf("error starting new metrics server: %w", err)
	}
	stateCache := createLiveStateCache(argoDB, appInformer, settingsMgr, server)
	if err := stateCache.Init(); err != nil {
		return nil, fmt.Errorf("error initializing state cache: %w", err)
	}

	cache := appstatecache.NewCache(
		cacheutil.NewCache(cacheutil.NewInMemoryCache(1*time.Minute)),
		1*time.Minute,
	)

	appStateManager := controller.NewAppStateManager(
		argoDB,
		appClientset,
		repoServerClient,
		namespace,
		kubeutil.NewKubectl(),
		func(_ string) (kube.CleanupFunc, error) {
			return func() {}, nil
		},
		settingsMgr,
		stateCache,
		server,
		cache,
		time.Second,
		argo.NewResourceTracking(),
		false,
		0,
		serverSideDiff,
		ignoreNormalizerOpts,
	)

	sort.Slice(appsList.Items, func(i, j int) bool {
		return appsList.Items[i].Spec.Destination.Server < appsList.Items[j].Spec.Destination.Server
	})

	var items []appReconcileResult
	var previous *v1alpha1.Cluster
	for _, app := range appsList.Items {
		app.Spec.Project = app.Spec.GetProject()
		destCluster, err := argo.GetDestinationCluster(ctx, app.Spec.Destination, argoDB)
		if err != nil {
			return nil, fmt.Errorf("error getting destination cluster: %w", err)
		}

		if previous != nil && previous.Server != destCluster.Server {
			if clusterCache, err := stateCache.GetClusterCache(previous); err == nil {
				clusterCache.Invalidate()
			}
		}
		previous = destCluster

		proj, err := projLister.AppProjects(namespace).Get(app.Spec.Project)
		if err != nil {
			return nil, fmt.Errorf("error getting namespaced project: %w", err)
		}

		sources := app.Spec.GetSources()
		revisions := make([]string, len(sources))
		for i := range sources {
			revisions[i] = sources[i].TargetRevision
		}

		// A one-shot refresh needs the current revision and the first repo error; there is no controller retry.
		res, err := appStateManager.CompareAppState(&app, proj, revisions, sources, false, true, nil, app.Spec.HasMultipleSources())
		if err != nil {
			return nil, fmt.Errorf("error comparing app states: %w", err)
		}
		items = append(items, appReconcileResult{
			Name:       app.Name,
			Conditions: app.Status.Conditions,
			Health:     res.GetHealthStatus(),
			Sync:       res.GetSyncStatus(),
		})
	}
	return items, nil
}

func newLiveStateCache(argoDB db.ArgoDB, appInformer kubecache.SharedIndexInformer, settingsMgr *settings.SettingsManager, server *metrics.MetricsServer) cache.LiveStateCache {
	return cache.NewLiveStateCache(argoDB, appInformer, settingsMgr, server, func(_ map[string]bool, _ corev1.ObjectReference) {}, &sharding.ClusterSharding{}, argo.NewResourceTracking())
}
