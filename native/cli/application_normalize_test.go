package commands

import (
	"context"
	"encoding/json"
	"github.com/spf13/cobra"
	"testing"
	"time"
)

func TestNativeDiffPreservesControllerFields(t *testing.T) {
	read := func(data string) map[string]any {
		t.Helper()
		v, err := parseManifest([]byte(data))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// The sidecar and memory default were never declared by the application.
	live := read(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"svc"},"spec":{"replicas":4,"template":{"spec":{"containers":[{"name":"app","image":"old","resources":{"limits":{"memory":"10Mi"}}},{"name":"sidecar","image":"extra"}]}}}}`)
	target := read(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"svc"},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"app","image":"new"}]}}}}`)
	pair := &appComparison{manifestRef(live), live, target}
	c := &cobra.Command{}
	c.SetContext(context.Background())
	c.Flags().Duration("ignore-normalizer-jq-execution-timeout", time.Second, "")
	err := normalizeAppPair(c, pair, []appIgnoreRule{{Group: "apps", Kind: "Deployment", JSONPointers: []string{"/missing"}, JQPathExpressions: []string{".spec.replicas"}}})
	if err != nil {
		t.Fatal(err)
	}
	spec := pair.target["spec"].(map[string]any)
	if spec["replicas"] != nil {
		t.Fatal("ignored field in predicted state")
	}
	containers := spec["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
	if len(containers) != 2 || containers[0].(map[string]any)["image"] != "new" || containers[0].(map[string]any)["resources"] == nil {
		t.Fatal("incorrect strategic merge for container list")
	}
	live = read(`{"apiVersion":"example.io/v1","kind":"Sample","metadata":{"name":"demo","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{\"spec\":{\"owned\":1}}"}},"spec":{"owned":1,"serial":9007199254740993}}`)
	target = read(`{"apiVersion":"example.io/v1","kind":"Sample","metadata":{"name":"demo"},"spec":{"new":true}}`)
	pair = &appComparison{manifestRef(live), live, target}
	if err := normalizeAppPair(c, pair, nil); err != nil {
		t.Fatal(err)
	}
	spec = pair.target["spec"].(map[string]any)
	if spec["owned"] != nil || spec["serial"] != json.Number("9007199254740993") || spec["new"] != true {
		t.Fatal("custom resource merge lost field ownership or integer precision")
	}
}
