package commands

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReleaseDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		skip             bool
	}{
		{"offline", "", "skipped", true},
		{"current", `{"tag_name":"v` + productVersion + `"}`, "ok", false},
		{"newer", `{"tag_name":"v999.0.0"}`, "update_available", false},
		{"malformed", `{"tag_name":"unknown"}`, "skipped", false},
		{"oversized", `{"tag_name":"v999.0.0"}` + strings.Repeat(" ", 64<<10), "skipped", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			transport := releaseTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != "https://api.github.com/repos/cognelis/argocd-cli/releases/latest" || r.Header.Get("Authorization") != "" {
					t.Fatal("unexpected release request")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			result := releaseDiagnostic(t.Context(), tc.skip, &http.Client{Transport: transport})
			if result.Status != tc.want || (tc.skip && calls != 0) || (!tc.skip && calls != 1) {
				t.Errorf("got status %q, request count %d", result.Status, calls)
			}
		})
	}
}
