package api

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestGeneratedGatewayBindings(t *testing.T) {
	var calls atomic.Int32
	token := rand.Text()
	server := tlsEndpoint(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing profile identity")
		}
		switch r.URL.EscapedPath() {
		case "/argo/api/v1/repositories/https%3A%2F%2Fgit.invalid%2Fa%2Bb.git":
			if r.Method != "GET" || r.URL.Query().Get("forceRefresh") != "true" {
				t.Error("bad repository query")
			}
		case "/argo/api/v1/applications/demo":
			var body map[string]any
			if r.Method != "PUT" || json.NewDecoder(r.Body).Decode(&body) != nil || body["metadata"] == nil || body["application"] != nil {
				t.Error("invalid nested update")
			}
			if got := r.URL.Query(); !reflect.DeepEqual(got, url.Values{"validate": {"true"}}) {
				t.Errorf("update query %s", got.Encode())
			}
		case "/argo/api/v1/projects":
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(token))
			return
		default:
			t.Error("unexpected gateway path", r.URL.EscapedPath())
		}
		w.Write([]byte("{}"))
	}))
	c, err := New(server)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	m := map[string]any{"repo": "https://git.invalid/a+b.git", "forceRefresh": true}
	if err := c.InvokeREST(t.Context(), "/repository.RepositoryService/Get", token, m, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	m = map[string]any{"application": map[string]any{"metadata": map[string]string{"name": "demo"}}, "validate": true}
	if err := c.InvokeREST(t.Context(), "/application.ApplicationService/Update", token, m, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	m = map[string]any{"project": map[string]any{"metadata": map[string]string{"name": "demo"}}}
	err = c.InvokeREST(t.Context(), "/project.ProjectService/Create", token, m, &struct{}{})
	var status HTTPError
	if !errors.As(err, &status) || status.Status != 409 {
		t.Fatalf("lost API status: %v", err)
	}
	for _, name := range []string{"..", "."} {
		m = map[string]any{"name": name}
		if err := c.InvokeREST(t.Context(), "/application.ApplicationService/Delete", token, m, &struct{}{}); !errors.Is(err, ErrUseRPC) {
			t.Fatal("unsafe path")
		}
	}
	for _, field := range []string{"password", "bearerToken", "sshPrivateKey", "tlsClientCertKey", "gcpServiceAccountKey", "proxy", "azureServicePrincipalClientSecret"} {
		req := map[string]any{"repo": "https://git.invalid/demo", "project": "demo", field: token}
		if err := c.InvokeREST(t.Context(), "/repository.RepositoryService/ValidateAccess", token, req, nil); !errors.Is(err, ErrUseRPC) {
			t.Errorf("sensitive query field %q accepted", field)
		}
	}
	req := map[string]any{"appName": "demo", "liveResources": []map[string]string{{"name": "demo"}}, "targetManifests": []string{token}}
	if err := c.InvokeREST(t.Context(), "/application.ApplicationService/ServerSideDiff", token, req, nil); !errors.Is(err, ErrUseRPC) {
		t.Fatal("server-side diff requires a protobuf request body")
	}
	if calls.Load() != 3 {
		t.Fatalf("expected three requests, got %d", calls.Load())
	}
}
