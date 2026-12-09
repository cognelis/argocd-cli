#!/usr/bin/env python3
"""Extract the pinned GitOps Engine health algorithms and built-in Lua rules."""
import gzip
import json
import re
import subprocess
import sys
from pathlib import Path

root = Path(__file__).resolve().parents[1]
source = Path(sys.argv[1]).resolve()
version = subprocess.check_output(["git", "-C", source, "rev-parse", "HEAD"], text=True).strip()
if version != "e95e1be88a2da6c06bff5c2fe1791e4d233ed810":
    raise SystemExit("expected the pinned Argo CD v3.5.0 source")
header = "// Code generated from Argo CD v3.5.0 GitOps Engine (Apache-2.0) by scripts/resource-rules.py. DO NOT EDIT.\n"
imports, bodies = set(), []
for p in sorted((source / "gitops-engine/pkg/health").glob("*.go")):
    if p.name.endswith("_test.go"):
        continue
    s = p.read_text()
    chunk = re.search(r'import \((.*?)\n\)', s, re.S)
    imports.update(line.strip() for line in chunk[1].splitlines() if line.strip())
    s = s[chunk.end():].strip()
    s = re.sub(r'kube\.(\w+)Kind\b', r'"\1"', s)
    s = s.replace("hook.HasHookFinalizer(obj)", 'slices.Contains(obj.GetFinalizers(), "argocd.argoproj.io/hook-finalizer")')
    bodies.append(s)
imports = {i for i in imports if "/gitops-engine/" not in i}
imports.add('"slices"')
out = root / "native/health"
out.mkdir(exist_ok=True)
go = header + "package health\n\nimport (\n" + "\n".join(sorted(imports)) + "\n)\n\n" + "\n\n".join(bodies) + "\n"
(out / "builtin.go").write_text(go)
subprocess.run(["gofmt", "-w", out / "builtin.go"], check=True)

base = source / "resource_customizations"
scripts = {p.relative_to(base).as_posix(): p.read_text() for p in sorted(base.rglob("*.lua"))
           if "testdata" not in p.parts and p.name in {"action.lua", "health.lua", "discovery.lua"}}
target = root / "native/customize"
target.mkdir(exist_ok=True)
with (target / "scripts.json.gz").open("wb") as f, gzip.GzipFile(filename="", fileobj=f, mode="wb", mtime=0) as g:
    g.write(json.dumps(scripts, separators=(",", ":"), sort_keys=True).encode())
