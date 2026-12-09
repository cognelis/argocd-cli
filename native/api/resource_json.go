package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	metaPackage = "k8s.io.apimachinery.pkg.apis.meta.v1."
	argoTypes   = "github.com.argoproj.argo_cd.v3.pkg.apis.application.v1alpha1."
)

// Embedded fields in the Go API model are nested messages on the protobuf wire.
var inlineFields = map[protoreflect.FullName]protoreflect.Name{
	argoTypes + "ResourceNode": "resourceRef", argoTypes + "SyncStrategyHook": "syncStrategyApply",
	argoTypes + "KustomizeSelector": "resId", argoTypes + "KustomizeResId": "gvk",
}

func hasInlineField(d protoreflect.MessageDescriptor, key string) bool {
	for {
		if d.Fields().ByName(protoreflect.Name(key)) != nil {
			return true
		}
		member := d.Fields().ByName(inlineFields[d.FullName()])
		if member == nil {
			return false
		}
		d = member.Message()
	}
}

// The Argo REST gateway uses Kubernetes JSON. ProtoJSON uses strings for int64
// and objects for timestamps, JSON documents and several Kubernetes scalar types.
func resourceJSON(m protoreflect.Message) any {
	d := m.Descriptor()
	field := func(n protoreflect.Name) protoreflect.Value { return m.Get(d.Fields().ByName(n)) }
	switch d.FullName() {
	case metaPackage + "Time", metaPackage + "MicroTime":
		if !m.Has(d.Fields().ByName("seconds")) && !m.Has(d.Fields().ByName("nanos")) {
			return nil
		}
		t := time.Unix(field("seconds").Int(), field("nanos").Int()).UTC()
		if d.Name() == "MicroTime" {
			return t.Format("2006-01-02T15:04:05.000000Z07:00")
		}
		return t.Format(time.RFC3339)
	case metaPackage + "Duration":
		return time.Duration(field("duration").Int()).String()
	case "k8s.io.apimachinery.pkg.api.resource.Quantity":
		return field("string").String()
	case "k8s.io.apimachinery.pkg.util.intstr.IntOrString":
		if field("type").Int() == 1 {
			return field("strVal").String()
		}
		return field("intVal").Int()
	case metaPackage + "FieldsV1", "k8s.io.apimachinery.pkg.runtime.RawExtension", "k8s.io.apiextensions_apiserver.pkg.apis.apiextensions.v1.JSON":
		raw := m.Get(d.Fields().ByNumber(1)).Bytes()
		if len(raw) == 0 {
			return nil
		}
		return json.RawMessage(raw)
	case argoTypes + "OptionalArray", argoTypes + "OptionalMap":
		f := d.Fields().ByNumber(1)
		return fieldJSON(f, m.Get(f))
	}
	obj := make(map[string]any)
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		value := fieldJSON(f, v)
		if f.Name() == inlineFields[d.FullName()] {
			maps.Copy(obj, value.(map[string]any))
		} else {
			obj[string(f.Name())] = value
		}
		return true
	})
	return obj
}

func fieldJSON(f protoreflect.FieldDescriptor, v protoreflect.Value) any {
	if f.IsMap() {
		m := make(map[string]any, v.Map().Len())
		v.Map().Range(func(k protoreflect.MapKey, value protoreflect.Value) bool {
			m[k.String()] = scalarJSON(f.MapValue(), value)
			return true
		})
		return m
	}
	if f.IsList() {
		list := v.List()
		result := make([]any, list.Len())
		for i := range result {
			result[i] = scalarJSON(f, list.Get(i))
		}
		return result
	}
	return scalarJSON(f, v)
}

func scalarJSON(f protoreflect.FieldDescriptor, v protoreflect.Value) any {
	if f.Message() != nil {
		return resourceJSON(v.Message())
	}
	return v.Interface()
}

// decodeRequest translates Kubernetes JSON scalars to their protobuf messages before marshaling.
func decodeRequest(data []byte, msg *dynamicpb.Message) error {
	var value any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return err
	}
	converted, err := wireValue(msg.Descriptor(), value)
	if err != nil {
		return err
	}
	data, err = json.Marshal(converted)
	if err != nil {
		return err
	}
	return protojson.Unmarshal(data, msg)
}

func wireValue(d protoreflect.MessageDescriptor, value any) (any, error) {
	if d == nil || value == nil {
		return value, nil
	}
	switch d.FullName() {
	case metaPackage + "Time", metaPackage + "MicroTime":
		if s, ok := value.(string); ok {
			t, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				return nil, err
			}
			return map[string]any{"seconds": t.Unix(), "nanos": t.Nanosecond()}, nil
		}
	case metaPackage + "Duration":
		if s, ok := value.(string); ok {
			dur, err := time.ParseDuration(s)
			return map[string]int64{"duration": int64(dur)}, err
		}
	case "k8s.io.apimachinery.pkg.api.resource.Quantity":
		switch value.(type) {
		case string, json.Number:
			return map[string]string{"string": fmt.Sprint(value)}, nil
		default:
			return nil, errors.New("invalid Kubernetes Quantity")
		}
	case "k8s.io.apimachinery.pkg.util.intstr.IntOrString":
		switch v := value.(type) {
		case string:
			return map[string]any{"type": 1, "strVal": v}, nil
		case json.Number:
			return map[string]any{"type": 0, "intVal": v}, nil
		default:
			return nil, errors.New("invalid Kubernetes IntOrString")
		}
	case metaPackage + "FieldsV1", "k8s.io.apimachinery.pkg.runtime.RawExtension", "k8s.io.apiextensions_apiserver.pkg.apis.apiextensions.v1.JSON":
		data, err := json.Marshal(value)
		return map[string][]byte{string(d.Fields().ByNumber(1).Name()): data}, err
	case argoTypes + "OptionalArray", argoTypes + "OptionalMap":
		return map[string]any{string(d.Fields().ByNumber(1).Name()): value}, nil
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return value, nil
	}
	if member := d.Fields().ByName(inlineFields[d.FullName()]); member != nil {
		inner := map[string]any{}
		for key, v := range obj {
			if hasInlineField(member.Message(), key) {
				inner[key] = v
				delete(obj, key)
			}
		}
		if len(inner) > 0 {
			obj[string(member.Name())] = inner
		}
	}
	for key, v := range obj {
		f := d.Fields().ByJSONName(key)
		if f == nil {
			f = d.Fields().ByName(protoreflect.Name(key))
		}
		if f == nil {
			// Kubernetes TypeMeta is carried by JSON only, outside the protobuf schema.
			if (key == "kind" || key == "apiVersion") && d.Fields().ByName("metadata") != nil {
				delete(obj, key)
			}
			continue
		}
		if f.IsMap() {
			values, _ := v.(map[string]any)
			for k, value := range values {
				elem, err := wireValue(f.MapValue().Message(), value)
				if err != nil {
					return nil, err
				}
				values[k] = elem
			}
		} else if f.IsList() {
			values, _ := v.([]any)
			for i, value := range values {
				elem, err := wireValue(f.Message(), value)
				if err != nil {
					return nil, err
				}
				values[i] = elem
			}
		} else if f.Message() != nil {
			elem, err := wireValue(f.Message(), v)
			if err != nil {
				return nil, err
			}
			obj[key] = elem
		}
	}
	return obj, nil
}
