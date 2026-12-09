package api

import (
	"bytes"
	"encoding/json"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

func TestWireSchemaAndResourceJSON(t *testing.T) {
	files, err := descriptors()
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := routes()
	if err != nil {
		t.Fatal(err)
	}
	// Every generated public REST method must also have its pinned binary-wire schema.
	for method, entries := range bindings {
		desc, err := lookupMethod(method)
		if err != nil || desc.IsStreamingClient() != entries[0].ClientStream || desc.IsStreamingServer() != entries[0].ServerStream {
			t.Fatalf("wire and gateway disagree on %s: %v", method, err)
		}
	}
	for name, input := range map[string]string{
		metaPackage + "ObjectMeta":                                      `{"name":"one","generation":9007199254740993,"creationTimestamp":"2026-01-01T00:00:00Z","managedFields":[{"fieldsV1":{"f:spec":{"f:revision":{}}}}]}`,
		metaPackage + "MicroTime":                                       `"2026-01-01T00:00:00.123456Z"`,
		"k8s.io.apimachinery.pkg.util.intstr.IntOrString":               `"50%"`,
		"k8s.io.apimachinery.pkg.api.resource.Quantity":                 `"250m"`,
		"k8s.io.apiextensions_apiserver.pkg.apis.apiextensions.v1.JSON": `{"revision":9007199254740993}`,
		argoTypes + "ApplicationSourcePluginParameter":                  `{"name":"settings","map":{}}`,
		argoTypes + "ResourceNode":                                      `{"group":"apps","version":"v1","kind":"Deployment","namespace":"one","name":"work","uid":"uid"}`,
		argoTypes + "KustomizeSelector":                                 `{"group":"apps","version":"v1","kind":"Deployment","name":"work","labelSelector":"app=one"}`,
		argoTypes + "SyncStrategyHook":                                  `{"force":true}`,
		argoTypes + "OptionalArray":                                     `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			d, err := files.FindDescriptorByName(protoreflect.FullName(name))
			if err != nil {
				t.Fatal(err)
			}
			msg := dynamicpb.NewMessage(d.(protoreflect.MessageDescriptor))
			if err := decodeRequest([]byte(input), msg); err != nil {
				t.Fatal(err)
			}
			buf, err := proto.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			msg.Reset()
			if err := proto.Unmarshal(buf, msg); err != nil {
				t.Fatal(err)
			}
			result, err := json.Marshal(resourceJSON(msg.ProtoReflect()))
			if err != nil {
				t.Fatal(err)
			}
			canonical := func(raw []byte) string {
				// Sorting via maps also keeps integer precision.
				var obj any
				dec := json.NewDecoder(bytes.NewReader(raw))
				dec.UseNumber()
				if err := dec.Decode(&obj); err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(obj)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			if canonical(result) != canonical([]byte(input)) {
				t.Fatalf("round trip changed resource: %s", result)
			}
		})
	}
}
