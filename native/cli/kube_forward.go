package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

var kubePods = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

// Use the selected kubeconfig for both pod discovery and the tunnel.
func openKubeForward(ctx context.Context, cfg *rest.Config, ns, address string, local, remote int, selectors ...string) (port int, done <-chan error, stop func(), err error) {
	k, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return 0, nil, nil, err
	}
	var name string
	for _, selector := range selectors {
		pods, err := k.Resource(kubePods).Namespace(ns).List(ctx, meta.ListOptions{LabelSelector: selector})
		if err != nil {
			return 0, nil, nil, err
		}
		slices.SortFunc(pods.Items, func(a, b unstructured.Unstructured) int { return strings.Compare(a.GetName(), b.GetName()) })
		for _, pod := range pods.Items {
			phase, _, _ := unstructured.NestedString(pod.Object, "status", "phase")
			if pod.GetDeletionTimestamp() == nil && phase == "Running" {
				name = pod.GetName()
				break
			}
		}
		if name != "" {
			break
		}
	}
	if name == "" {
		return 0, nil, nil, errors.New("no running pod matched the port-forward target")
	}
	u, err := url.Parse(cfg.Host)
	if err != nil {
		return 0, nil, nil, err
	}
	u = u.JoinPath("api", "v1", "namespaces", ns, "pods", name, "portforward")
	tr, up, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return 0, nil, nil, err
	}
	ws, err := portforward.NewSPDYOverWebsocketDialer(u, cfg)
	if err != nil {
		return 0, nil, nil, err
	}
	dial := portforward.NewFallbackDialer(ws, spdy.NewDialer(up, &http.Client{Transport: tr, Timeout: cfg.Timeout}, http.MethodPost, u), func(e error) bool { return httpstream.IsUpgradeFailure(e) || httpstream.IsHTTPSProxyError(e) })
	ready, quit := make(chan struct{}), make(chan struct{})
	pf, err := portforward.NewOnAddresses(dial, []string{address}, []string{fmt.Sprintf("%d:%d", local, remote)}, quit, ready, io.Discard, io.Discard)
	if err != nil {
		return 0, nil, nil, err
	}
	closeTunnel := sync.OnceFunc(func() { close(quit) })
	result := make(chan error, 1)
	onCancel := context.AfterFunc(ctx, closeTunnel)
	go func() { defer onCancel(); defer close(result); result <- pf.ForwardPorts() }()
	select {
	case <-ctx.Done():
		closeTunnel()
		return 0, nil, nil, ctx.Err()
	case err := <-result:
		closeTunnel()
		if err == nil {
			err = errors.New("port forwarding stopped before it was ready")
		}
		return 0, nil, nil, err
	case <-ready:
		ports, err := pf.GetPorts()
		if err != nil || len(ports) != 1 {
			closeTunnel()
			return 0, nil, nil, errors.New("no forwarded port")
		}
		// The client owns the ready tunnel for the duration of watches and streams.
		onCancel()
		return int(ports[0].Local), result, closeTunnel, nil
	}
}
