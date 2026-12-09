#!/usr/bin/env python3
"""Extract strategic-merge metadata from the pinned Kubernetes OpenAPI v3 schemas."""
import gzip
import json
import sys
from pathlib import Path


def patch_fields(schema):
    result = {k: schema[k] for k in (
        "$ref", "type", "x-kubernetes-patch-strategy", "x-kubernetes-patch-merge-key"
    ) if k in schema}
    if "properties" in schema:
        result["properties"] = {k: patch_fields(v) for k, v in schema["properties"].items()}
    if "items" in schema:
        result["items"] = patch_fields(schema["items"])
    if "allOf" in schema:
        result["allOf"] = [patch_fields(v) for v in schema["allOf"]]
    return result


def main(directory):
    kinds, schemas = {}, {}
    for file in sorted(directory.glob("*_openapi.json")):
        document = json.loads(file.read_bytes())
        for name, schema in document.get("components", {}).get("schemas", {}).items():
            compact = patch_fields(schema)
            if schemas.setdefault(name, compact) != compact:
                raise ValueError(f"inconsistent Kubernetes schema {name}")
            for resource in schema.get("x-kubernetes-group-version-kind", []):
                key = "/".join(resource[k] for k in ("group", "version", "kind"))
                if kinds.setdefault(key, name) != name:
                    raise ValueError(f"ambiguous Kubernetes GVK {key}")
    if "apps/v1/Deployment" not in kinds or "/v1/Pod" not in kinds:
        raise ValueError("expected the Kubernetes OpenAPI v3 directory")
    data = json.dumps({"kinds": kinds, "schemas": schemas}, separators=(",", ":"), sort_keys=True)
    path = Path(__file__).resolve().parents[1] / "native/patchschema/merge.json.gz"
    path.write_bytes(gzip.compress(data.encode(), compresslevel=9, mtime=0))


if __name__ == "__main__":
    main(Path(sys.argv[1]))
