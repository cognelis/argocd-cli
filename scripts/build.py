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
    path = package / "root.go"
    text = path.read_text()
    start = text.index("func NewCommand() *cobra.Command {")
    end = text.index("\n}", start)
    body = text[start:end]
    anchor = "\n\treturn command"
    if body.count(anchor) != 1:
        raise RuntimeError("Upstream root constructor changed. Review the integration.")
    body = body.replace(anchor, "\n\taddProfileCommands(command, &clientOpts)" + anchor)
    path.write_text(text[:start] + body + text[end:])
    for file in (ROOT / "extension").glob("*.go"):
        shutil.copyfile(file, package / ("product_" + file.name))
    shutil.copytree(ROOT / "skills/argocd-cli", package / "product_skill", dirs_exist_ok=True)
    shutil.copyfile(ROOT / "extension/completion.tsv", package / "product_completion.tsv")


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
        prepare_ui(source, build / "ui-cache" / (REVISION + ".zip"))
        run("gofmt", "-w", *sorted(str(f) for f in (source/"cmd/argocd/commands").glob("product_*.go")))
        run("make", "argocd-all", "BIN_NAME=argocd-cli", "LDFLAGS=-s -w", "GIT_TAG=" + TAG, cwd=source)
        dist = ROOT / "dist"
        dist.mkdir(exist_ok=True)
        candidate = source / "dist/argocd-cli"
        run("go", "test", "./cmd/argocd/commands", "-run", "^TestProduct", "-count=1", cwd=source,
            env=dict(os.environ, PRODUCT_TEST_BINARY=str(candidate)))
        run("python3", str(ROOT/"scripts/compatibility.py"), "verify", str(candidate), str(ROOT/"testdata/upstream-v3.5.0.json"))
        run("python3", str(ROOT/"scripts/smoke.py"), str(candidate))
        candidate.replace(dist / "argocd-cli")


if __name__ == "__main__":
    main()
