package commands

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
)

func TestForwardUsesSelectedKubeAndArgoIdentities(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(dir, "registry"))
	t.Setenv("ARGOCD_SERVER", "")
	t.Setenv("ARGOCD_AUTH_TOKEN", "")
	kubeToken, argoToken := rand.Text(), rand.Text()
	var kubeCalls, argoCalls atomic.Int32
	argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "delivery.invalid" || r.URL.Path != "/api/v1/session/userinfo" || r.Header.Get("Authorization") != "Bearer "+argoToken {
			http.Error(w, "wrong Argo CD identity or endpoint", 403)
			return
		}
		argoCalls.Add(1)
		io.WriteString(w, `{"loggedIn":true,"username":"tunnel-user"}`)
	}))
	defer argo.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/delivery/pods", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("labelSelector") != "app.kubernetes.io/name=custom-api" {
			http.Error(w, "wrong selector", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"old","deletionTimestamp":"2026-01-01T00:00:00Z"},"status":{"phase":"Running"}},{"metadata":{"name":"up"},"status":{"phase":"Running"}}]}`)
	})
	mux.HandleFunc("GET /api/v1/namespaces/delivery/pods/up/portforward", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "SPDY only", http.StatusBadRequest) })
	mux.HandleFunc("POST /api/v1/namespaces/delivery/pods/up/portforward", func(w http.ResponseWriter, r *http.Request) {
		_, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"})
		if err != nil {
			return
		}
		conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, ready <-chan struct{}) error {
			if stream.Headers().Get("port") != "8080" {
				return fmt.Errorf("unexpected pod port")
			}
			if stream.Headers().Get("streamType") == "data" {
				go func() {
					<-ready
					defer stream.Close()
					target, err := net.DialTimeout("tcp", argo.Listener.Addr().String(), time.Second)
					if err != nil {
						return
					}
					defer target.Close()
					go func() { io.Copy(target, stream); target.(*net.TCPConn).CloseWrite() }()
					io.Copy(stream, target)
				}()
			}
			return nil
		})
		if conn != nil {
			<-conn.CloseChan()
		}
	})
	kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+kubeToken {
			http.Error(w, "wrong Kubernetes identity", 403)
			return
		}
		kubeCalls.Add(1)
		mux.ServeHTTP(w, r)
	}))
	defer kube.Close()
	kcfg := filepath.Join(dir, "kube")
	kdata := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"other","clusters":[{"name":"other","cluster":{"server":"https://127.0.0.1:1"}},{"name":"test","cluster":{"server":%q,"insecure-skip-tls-verify":true}}],"contexts":[{"name":"other","context":{"cluster":"other"}},{"name":"test","context":{"cluster":"test","user":"temporary"}}],"users":[{"name":"temporary","user":{"token":%q}}]}`, kube.URL, kubeToken)
	if err := os.WriteFile(kcfg, []byte(kdata), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kcfg)
	root := NewRoot()
	root.SetArgs([]string{"account", "get-user-info", "--config", filepath.Join(dir, "empty"), "--server", "delivery.invalid", "--auth-token", argoToken, "--kube-context", "test", "--server-name", "custom-api", "--port-forward-namespace", "delivery", "--plaintext", "-o", "json"})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var out, log bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&log)
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	var info struct{ Username string }
	if json.Unmarshal(out.Bytes(), &info) != nil || info.Username != "tunnel-user" || kubeCalls.Load() < 2 || argoCalls.Load() != 1 || strings.Contains(log.String(), kubeToken) || strings.Contains(log.String(), argoToken) {
		t.Fatal("incorrect forwarding or credential isolation")
	}
}
