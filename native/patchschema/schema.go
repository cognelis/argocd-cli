// Package patchschema provides Kubernetes built-in list merge keys without
// linking every built-in resource type and its generated serialization code.
package patchschema

import (
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/kube-openapi/pkg/validation/spec"
)

//go:embed merge.json.gz
var compressed string

type catalog struct {
	Kinds   map[string]string
	Schemas map[string]*spec.Schema
}

var load = sync.OnceValues(func() (*catalog, error) {
	z, err := gzip.NewReader(strings.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	var result catalog
	err = json.NewDecoder(z).Decode(&result)
	return &result, err
})

// Lookup returns nil for custom resource types, which use JSON Merge Patch.
func Lookup(group, version, kind string) (strategicpatch.LookupPatchMeta, error) {
	c, err := load()
	if err != nil {
		return nil, err
	}
	schema := c.Schemas[c.Kinds[group+"/"+version+"/"+kind]]
	if schema == nil {
		return nil, nil
	}
	return strategicpatch.PatchMetaFromOpenAPIV3{SchemaList: c.Schemas, Schema: schema}, nil
}
