package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/cognelis/argocd-cli/native/api"
)

func TestWaitNeedsEveryPositiveResourceSelector(t *testing.T) {
	var app applicationRow
	api := appSelection{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api"}
	worker := api
	worker.Name = "worker"
	wait := appWaitConditions{sync: true}
	if wait.ready(app, []appSelection{api}) {
		t.Fatal("missing deployment passed")
	}
	app.Status.Resources = []appResourceStatus{{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "api", Status: "Synced"}}
	if !wait.ready(app, []appSelection{api}) || wait.ready(app, []appSelection{api, worker}) {
		t.Fatal("wait did not distinguish partial resource matches")
	}
	worker.Exclude = true
	if !wait.ready(app, []appSelection{api, worker}) {
		t.Fatal("an exclusion required a match")
	}
}

func TestWaitServerDeadlineBeforeLocalTimer(t *testing.T) {
	for _, tc := range []struct {
		name, timeout string
		readyOnRetry  bool
	}{
		{"timeout retains last state", "1", false},
		{"ready after reconnect", "5", true},
		{"no local timeout", "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var watches atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/applications/demo", func(w http.ResponseWriter, r *http.Request) {
				sync := "OutOfSync"
				if tc.readyOnRetry && watches.Load() > 0 {
					sync = "Synced"
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"metadata":{"name":"demo"},"status":{"sync":{"status":"` + sync + `"}}}`))
			})
			mux.HandleFunc("GET /api/v1/stream/applications", func(w http.ResponseWriter, r *http.Request) {
				watches.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"error":{"grpc_code":4}}`))
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			client, err := api.New(api.Server{Address: server.Listener.Addr().String(), Plaintext: true})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			c := nativeAppWait().command
			var out bytes.Buffer
			c.SetOut(&out)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			c.SetContext(ctx)
			if err := c.ParseFlags([]string{"--timeout", tc.timeout, "-o", "json"}); err != nil {
				t.Fatal(err)
			}
			_, err = waitNativeApplication(c, &profileAPI{client: client}, map[string]string{"name": "demo"}, appWaitConditions{sync: true}, nil, true)
			switch {
			case tc.timeout == "0":
				if connect.CodeOf(err) != connect.CodeDeadlineExceeded || watches.Load() != 1 {
					t.Fatalf("unbounded wait hid server error: %v, watches %d", err, watches.Load())
				}
				return
			case tc.readyOnRetry:
				if err != nil || !strings.Contains(out.String(), `"Synced"`) {
					t.Fatalf("reconnected wait: %v, output %s", err, out.String())
				}
			default:
				if err == nil || !strings.Contains(err.Error(), `timed out (1s) waiting for app "demo"`) || !strings.Contains(out.String(), "OutOfSync") {
					t.Fatalf("bounded wait: %v, output %s", err, out.String())
				}
			}
			if !json.Valid(out.Bytes()) || watches.Load() == 0 {
				t.Fatalf("expected a watch and one JSON result, got %d, %s", watches.Load(), out.String())
			}
		})
	}
}
