package commands

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"k8s.io/apimachinery/pkg/util/version"
)

type diagnosticCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

func releaseDiagnostic(ctx context.Context, skip bool, client *http.Client) diagnosticCheck {
	if skip {
		return diagnosticCheck{"package", "skipped", "disabled by --no-update-check"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/cognelis/argocd-cli/releases/latest", nil)
	unavailable := diagnosticCheck{"package", "skipped", "release lookup unavailable"}
	if err != nil {
		return unavailable
	}
	resp, err := client.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return unavailable
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	const maxResponse = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse || json.Unmarshal(body, &release) != nil {
		return unavailable
	}
	latest, err := version.ParseSemantic(release.Tag)
	if err != nil {
		return unavailable
	}
	if latest.GreaterThan(version.MustParseSemantic(productVersion)) {
		return diagnosticCheck{"package", "update_available", "newer release: " + latest.String()}
	}
	return diagnosticCheck{"package", "ok", "installed " + productVersion}
}
