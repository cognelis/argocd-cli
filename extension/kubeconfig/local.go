// Compiled into the pinned application types for the in-process Kubernetes client.
package v1alpha1

import (
	"k8s.io/client-go/rest"
	"sync/atomic"
)

var productLocalKube atomic.Pointer[rest.Config]

// BindLocalKube makes in-cluster application destinations use the operator's selected kubeconfig.
func BindLocalKube(cfg *rest.Config) func() {
	selected := rest.CopyConfig(cfg)
	previous := productLocalKube.Swap(selected)
	return func() { productLocalKube.CompareAndSwap(selected, previous) }
}
