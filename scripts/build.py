"""Build the native clients and test against the pinned Argo CD services in a disposable source checkout."""
import argparse
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from zipfile import BadZipFile, ZipFile

ROOT = Path(__file__).resolve().parents[1]
REVISION = "e95e1be88a2da6c06bff5c2fe1791e4d233ed810"
TAG = "v3.5.0"
URL = "https://github.com/argoproj/argo-cd.git"


def run(*args, cwd=None, env=None):
    subprocess.run(args, cwd=cwd, check=True, env=env)


def prepare_integration(source):
    package = source / "cmd/product-integration"
    shutil.copytree(ROOT / "native/cli", package, ignore=shutil.ignore_patterns("*_test.go"))
    for test in (ROOT / "extension").glob("*_test.go"):
        shutil.copyfile(test, package / test.name)


def prepare_ui(source, cache):
    # The native server used by CLI core mode embeds the upstream Web UI.
    app = source / "ui/dist/app"
    if cache.is_file():
        try:
            restored = source.parent / "restored-ui"
            with ZipFile(cache) as bundle:
                bundle.getinfo("index.html")
                bundle.extractall(restored)
            if app.exists():
                shutil.rmtree(app)
            app.parent.mkdir(parents=True, exist_ok=True)
            restored.rename(app)
            print("Reused upstream UI assets", flush=True)
            return
        except (BadZipFile, KeyError):
            print("Rebuilding incomplete UI cache", flush=True)
    run("make", "dep-ui-local", cwd=source)
    run("pnpm", "run", "build", cwd=source / "ui",
        env=dict(os.environ, NODE_ENV="production", NODE_ONLINE_ENV="online"))
    if not (app / "index.html").is_file():
        raise RuntimeError("Upstream UI build did not produce index.html")
    # Every checkout has a unique parent on the same volume as the cache.
    archive = shutil.make_archive(str(source.parent / "ui"), "zip", app)
    cache.parent.mkdir(parents=True, exist_ok=True)
    os.replace(archive, cache)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--upstream", help="local checkout containing the pinned Git revision")
    args = parser.parse_args()
    build = ROOT / ".build"
    build.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=build) as tmp:
        source = Path(tmp) / "upstream"
        if args.upstream:
            run("git", "clone", "--local", "--no-checkout", str(Path(args.upstream).resolve()), str(source))
        else:
            run("git", "clone", "--depth=1", "--branch", TAG, URL, str(source))
        run("git", "checkout", "--detach", REVISION, cwd=source)
        run("go", "mod", "edit", "-require=github.com/cognelis/argocd-cli@v0.0.0",
            "-replace=github.com/cognelis/argocd-cli=" + str(ROOT), cwd=source)
        run("go", "get", "github.com/cognelis/argocd-cli/native/cli@v0.0.0", cwd=source)
        run("go", "test", ".", "./cmd/...", "./native/...", cwd=ROOT)
        standalone = Path(tmp) / "native-cli"
        run("go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(standalone), "./cmd/argocd-cli", cwd=ROOT)
        prepare_ui(source, build / "ui-cache" / (REVISION + ".zip"))
        for source_map in (source / "ui/dist/app").rglob("*.map"):
            source_map.unlink()
        shutil.copytree(ROOT / "extension/engine", source / "cmd/product-engine")
        types = source / "pkg/apis/application/v1alpha1"
        shutil.copyfile(ROOT / "extension/kubeconfig/local.go", types / "product_local.go")
        app_types = types / "types.go"
        marker = "case c.Server == KubernetesInternalAPIServerAddr && env.ParseBoolFromEnv(EnvVarFakeInClusterConfig, false):"
        code = app_types.read_text()
        if code.count(marker) != 1:
            raise ValueError("upstream in-cluster config changed")
        app_types.write_text(code.replace("switch {\n\t" + marker, "switch local := productLocalKube.Load(); {\n\tcase c.Server == KubernetesInternalAPIServerAddr && local != nil:\n\t\tconfig = rest.CopyConfig(local)\n\t" + marker))
        # Point the in-process REST gateway at the actual port reserved by the OS.
        server = source / "server/server.go"
        marker = "metricsLn, err := startListener(server.ListenHost, server.MetricsPort)"
        code = server.read_text()
        if code.count(marker) != 1:
            raise ValueError("upstream server listener changed")
        code = code.replace(marker, "server.ListenPort = mainLn.Addr().(*net.TCPAddr).Port\n\t" + marker)
        marker = "return &httpS"
        if code.count(marker) != 1:
            raise ValueError("upstream HTTP handler changed")
        code = code.replace('import (', 'import (\n\tproductengine "github.com/cognelis/argocd-cli/native/engine"', 1)
        server.write_text(code.replace(marker, "httpS.Handler = productengine.Dashboard(server.ListenHost, server.ListenPort, httpS.Handler)\n\t" + marker))
        candidate = Path(tmp) / "argocd-cli"
        run("go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(candidate), "./cmd/product-engine", cwd=source)
        dist = ROOT / "dist"
        dist.mkdir(exist_ok=True)
        deps = subprocess.check_output(["go", "list", "-deps", "./cmd/product-engine"], cwd=source, text=True).splitlines()
        if any(p == "github.com/argoproj/argo-cd/v3/cmd/argocd" or p.startswith("github.com/argoproj/argo-cd/v3/cmd/argocd/") for p in deps):
            raise ValueError("the distributed executable links the upstream CLI")
        prepare_integration(source)
        run("go", "test", "./cmd/product-integration", "-run", "^TestProduct", "-count=1", cwd=source,
            env=dict(os.environ, PRODUCT_TEST_BINARY=str(candidate), PRODUCT_NATIVE_BINARY=str(standalone), PRODUCT_CRD_DIR=str(source/"manifests/crds")))
        for executable in (standalone, candidate):
            run("python3", str(ROOT/"scripts/compatibility.py"), "verify", str(executable), str(ROOT/"testdata/upstream-v3.5.0.json"))
            run("python3", str(ROOT/"scripts/smoke.py"), str(executable))
        standalone.replace(dist / "argocd-cli")
        candidate.replace(dist / "argocd-cli-core")


if __name__ == "__main__":
    main()
