"""Build the pinned Argo CD CLI in a disposable source checkout."""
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


def extend(source):
    package = source / "cmd/argocd/commands"
    shutil.copyfile(ROOT / "extension/apiclient/endpoint.go", source / "pkg/apiclient/product_endpoint.go")
    for file in (ROOT / "extension").glob("*.go"):
        shutil.copyfile(file, package / ("product_" + file.name))
    # Shared profile storage and REST code also compile independently of the upstream module.
    for file in (ROOT / "native/cli").glob("*.go"):
        if file.name not in ("standalone.go",) and not file.name.endswith("_test.go"):
            shutil.copyfile(file, package / ("product_shared_" + file.name))
    shutil.copyfile(ROOT / "native/cli/completion.tsv", package / "completion.tsv")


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
        extend(source)
        for patch in ("dependencies.patch", "native.patch"):
            run("git", "apply", "--whitespace=nowarn", str(ROOT / "extension" / patch), cwd=source)
        for file in (ROOT / "extension/entrypoint").glob("*.go"):
            shutil.copyfile(file, source / "cmd" / file.name)
        run("go", "mod", "edit", "-require=github.com/cognelis/argocd-cli@v0.0.0",
            "-replace=github.com/cognelis/argocd-cli=" + str(ROOT), cwd=source)
        run("go", "get", "github.com/cognelis/argocd-cli/native/grpcclient@v0.0.0", cwd=source)
        run("go", "test", ".", "./cmd/...", "./native/...", cwd=ROOT)
        standalone = Path(tmp) / "native-cli"
        run("go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(standalone), "./cmd/argocd-cli", cwd=ROOT)
        prepare_ui(source, build / "ui-cache" / (REVISION + ".zip"))
        # Browser debugging maps are not needed by the local admin dashboard.
        for source_map in (source / "ui/dist/app").rglob("*.map"):
            source_map.unlink()
        run("gofmt", "-w", *sorted(str(f) for f in (source/"cmd/argocd/commands").glob("product_*.go")))
        run("make", "argocd-all", "BIN_NAME=argocd-cli", "LDFLAGS=-s -w", "GIT_TAG=" + TAG, cwd=source)
        dist = ROOT / "dist"
        dist.mkdir(exist_ok=True)
        candidate = source / "dist/argocd-cli"
        run("go", "test", "./cmd/argocd/commands", "-run", "^TestProduct", "-count=1", cwd=source,
            env=dict(os.environ, PRODUCT_TEST_BINARY=str(candidate), PRODUCT_NATIVE_BINARY=str(standalone)))
        run("python3", str(ROOT/"scripts/compatibility.py"), "verify", str(candidate), str(ROOT/"testdata/upstream-v3.5.0.json"))
        run("python3", str(ROOT/"scripts/smoke.py"), str(candidate))
        candidate.replace(dist / "argocd-cli")


if __name__ == "__main__":
    main()
