"""Create and test a self-contained, platform-specific npm installation tarball."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    version = json.loads((ROOT / ".codex-plugin/plugin.json").read_text())["version"]
    os_name = {"Darwin": "darwin", "Linux": "linux"}[platform.system()]
    cpu = {"x86_64": "x64", "aarch64": "arm64", "arm64": "arm64"}[platform.machine().lower()]
    dist = ROOT / "dist"
    dist.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=dist) as tmp:
        work = Path(tmp)
        pkg = work / "package"
        (pkg / "bin").mkdir(parents=True)
        shutil.copy2(binary, pkg / "bin/argocd-cli")
        for directory in ("skills", ".codex-plugin", ".claude-plugin"):
            shutil.copytree(ROOT / directory, pkg / directory)
        for name in ("LICENSE", "README.md", "README.zh-CN.md"):
            shutil.copy2(ROOT / name, pkg / name)
        manifest = {"name": "argocd-cli", "version": version, "license": "Apache-2.0",
                    "os": [os_name], "cpu": [cpu], "bin": {"argocd-cli": "bin/argocd-cli"}}
        (pkg / "package.json").write_text(json.dumps(manifest, indent=2) + "\n")
        env = dict(os.environ, npm_config_cache=str(work / "cache"), npm_config_userconfig=os.devnull,
                   npm_config_offline="true", npm_config_audit="false", npm_config_fund="false")
        subprocess.run(["npm", "pack", "--ignore-scripts", "--silent", "--pack-destination", str(work)],
                       cwd=pkg, env=env, check=True)
        archive, = work.glob("*.tgz")
        prefix = work / "install"
        subprocess.run(["npm", "install", "--global", "--prefix", str(prefix), "--ignore-scripts", str(archive)],
                       cwd=work, env=env, check=True)
        installed = prefix / "bin/argocd-cli"
        module = prefix / "lib/node_modules/argocd-cli"
        for source in pkg.rglob("*"):
            if source.is_file() and source.parent != pkg / "bin":
                assert source.read_bytes() == (module / source.relative_to(pkg)).read_bytes(), source.name
        subprocess.run([sys.executable, str(ROOT / "scripts/smoke.py"), str(installed)], check=True)
        # The installed entry is the exact executable which passed the native compatibility gate.
        with binary.open("rb") as built, installed.open("rb") as entry:
            assert digest(built) == digest(entry)
        name = f"argocd-cli-{version}-{os_name}-{cpu}.tgz"
        archive.replace(dist / name)
        with (dist / name).open("rb") as packaged:
            checksum = digest(packaged)
        (dist / (name + ".sha256")).write_text(f"{checksum}  {name}\n")
        print(name, checksum)


def digest(stream):
    result = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        result.update(chunk)
    return result.hexdigest()


if __name__ == "__main__":
    main()
