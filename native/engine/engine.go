// Package engine defines the operations that need a local Argo CD server or controller.
package engine

import (
	"context"
	"encoding/json"
	"time"

	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

type Options struct {
	Kube                                                         *rest.Config
	Namespace, RepoName, RedisName, RedisProxy, RedisCompression string
	Host                                                         string
	LogLevel                                                     string
	Port                                                         int
	// Forward opens a loopback tunnel using the same kubeconfig and namespace as the operation.
	Forward func(context.Context, int, ...string) (int, func(), error)
}

type Backend interface {
	Start(context.Context, Options) (address string, close func(), err error)
	Compare(context.Context, Options, string, meta.ListOptions, bool, time.Duration) (json.RawMessage, error)
}

// The controller-enabled build supplies the backend at startup.
var Local Backend
