package commands

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestGenerateApplicationSourceOptions(t *testing.T) {
	for _, tt := range []struct {
		name  string
		args  []string
		check func(map[string]any) bool
	}{
		{"kustomize", []string{"--kustomize-replica", "frontend=2", "--kustomize-image", "frontend=sample:v2", "--kustomize-common-label", "env=dev"}, func(s map[string]any) bool {
			k := s["source"].(map[string]any)["kustomize"].(map[string]any)
			return k["replicas"].([]any)[0].(map[string]any)["count"] == float64(2) && k["commonLabels"].(map[string]any)["env"] == "dev"
		}},
		{"directory", []string{"--directory-recurse", "--jsonnet-ext-var-code", "instances=3", "--jsonnet-tla-str", "env=dev"}, func(s map[string]any) bool {
			d := s["source"].(map[string]any)["directory"].(map[string]any)
			return d["recurse"] == true && d["jsonnet"].(map[string]any)["extVars"].([]any)[0].(map[string]any)["code"] == true
		}},
		{"plugin", []string{"--config-management-plugin", "sample", "--plugin-env", "MODE=dev"}, func(s map[string]any) bool {
			p := s["source"].(map[string]any)["plugin"].(map[string]any)
			return p["name"] == "sample" && p["env"].([]any)[0].(map[string]any)["value"] == "dev"
		}},
		{"hydrator", []string{"--dry-source-path", "base", "--sync-source-branch", "target", "--hydrate-to-branch", "staging"}, func(s map[string]any) bool {
			h := s["sourceHydrator"].(map[string]any)
			return s["source"] == nil && h["syncSource"].(map[string]any)["targetBranch"] == "target"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewRoot()
			var out bytes.Buffer
			c.SetOut(&out)
			c.SetArgs(append([]string{"admin", "app", "generate-spec", "test", "-o", "json"}, tt.args...))
			if err := c.Execute(); err != nil {
				t.Fatal(err)
			}
			var doc struct{ Spec map[string]any }
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if !tt.check(doc.Spec) {
				t.Fatalf("unexpected generated %s configuration", tt.name)
			}
		})
	}
}
