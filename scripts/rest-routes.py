"""Regenerate REST routes from the pinned upstream protobuf annotations and OpenAPI."""
import json
from pathlib import Path
import re
import sys


def extract(source):
    spec = json.loads((source / "assets/swagger.json").read_text())
    operations = {op["operationId"].split("_", 1)[0]: True
                  for methods in spec["paths"].values() for op in methods.values()}
    routes = {}
    missing = {(verb, path) for path, methods in spec["paths"].items() for verb in methods}
    for file in sorted((source / "server").glob("*/*.proto")):
        text = re.sub(r"//[^\n]*", "", file.read_text())
        service = re.search(r"\bservice\s+(\w+)\s*\{", text)
        if not service or service[1] not in operations:
            continue
        package = re.search(r"\bpackage\s+([\w.]+);", text)[1]
        for method in re.finditer(r"\brpc\s+(\w+)\s*\(([^)]+)\)\s*returns\s*\(([^)]+)\)(.*?)(?=\brpc\s+\w+|\Z)", text, re.S):
            name, req, res, options = method.groups()
            for verb, path in re.findall(r'\b(get|post|put|patch|delete)\s*[:=]\s*"([^"]+)"', options):
                public = re.sub(r"=\*\*", "", path)
                missing.discard((verb,public))
                op = spec["paths"][public][verb]
                if not op["operationId"].startswith(service[1] + "_" + name):
                    raise ValueError(f"route mismatch at {verb} {path}")
                row = {"method": verb.upper(), "path": path}
                body = re.search(r'\bbody\s*:\s*"([^"]+)"', options)
                if body:
                    row["body"] = body[1]
                query = [p["name"] for p in op.get("parameters", []) if p["in"] == "query"]
                # The gateway accepts the same ClusterQuery on these bodyless POSTs as on Get.
                if req == "ClusterQuery" and verb == "post" and not body and not query:
                    query = [p["name"] for p in spec["paths"]["/api/v1/clusters/{id.value}"]["get"]["parameters"] if p["in"] == "query"]
                if query:
                    row["query"] = query
                if "stream " in req:
                    row["clientStream"] = True
                if "stream " in res:
                    row["serverStream"] = True
                routes.setdefault(f"/{package}.{service[1]}/{name}", []).append(row)
    if missing:
        raise ValueError(f"unmapped OpenAPI operations {sorted(missing)}")
    return routes


if __name__ == "__main__":
    routes = extract(Path(sys.argv[1]))
    target = Path(__file__).resolve().parents[1] / "native/api/routes.json"
    target.write_text(json.dumps(routes, separators=(",", ":"), sort_keys=True).replace('],"/', '],\n"/') + "\n")
