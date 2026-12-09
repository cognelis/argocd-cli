package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func tlsEndpoint(t *testing.T, handler http.Handler) Server {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	return Server{Address: u.Host, CA: base64.StdEncoding.EncodeToString(ca), RootPath: "/argo"}
}

func TestRESTSession(t *testing.T) {
	pass, token := rand.Text(), rand.Text()
	var exchanges atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /argo/api/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential sent to discovery endpoint")
		}
		json.NewEncoder(w).Encode(map[string]string{"Version": "v2.14.15"})
	})
	mux.HandleFunc("POST /argo/api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["username"] != "user" || body["password"] != pass || r.Header.Get("Authorization") != "" {
			t.Error("invalid password exchange")
		}
		json.NewEncoder(w).Encode(map[string]string{"token": token})
	})
	mux.HandleFunc("GET /argo/api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "not authenticated", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(Identity{LoggedIn: true, Username: "user", Groups: []string{"developers"}})
	})
	c, err := New(tlsEndpoint(t, mux))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.Login(t.Context(), "user", pass)
	if err != nil || got != token || exchanges.Load() != 1 {
		t.Fatal("session exchange failed", err)
	}
	id, err := c.UserInfo(t.Context(), got)
	if err != nil || !id.LoggedIn || id.Username != "user" || len(id.Groups) != 1 {
		t.Fatal("identity mismatch", err)
	}
	if _, err = c.UserInfo(t.Context(), rand.Text()); err == nil || errors.Is(err, ErrNoGateway) {
		t.Fatal("401 must fail authentication")
	}
}

func TestSessionRedirectAndCancellation(t *testing.T) {
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed.Add(1) }))
	defer target.Close()
	from := tlsEndpoint(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/argo/api/version" {
			w.Write([]byte(`{"Version":"v3"}`))
			return
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	c, err := New(from)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pass := rand.Text()
	if _, err = c.Login(t.Context(), "user", pass); err == nil || strings.Contains(err.Error(), pass) || errors.Is(err, ErrNoGateway) {
		t.Fatal("unexpected redirected login result")
	}
	if _, err = c.UserInfo(t.Context(), rand.Text()); err == nil || followed.Load() != 0 {
		t.Fatal("redirected credentials")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = c.UserInfo(ctx, rand.Text()); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	from.Insecure = true
	c2, err := New(from)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err = c2.Login(t.Context(), "user", pass); err == nil {
		t.Fatal("accepted unverified password transport")
	}
}
