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
NAME = "@cognelis/argocd-cli"
PLATFORMS = ("darwin-arm64", "darwin-x64", "linux-arm64", "linux-x64")
REPOSITORY = {"type": "git", "url": "git+https://github.com/cognelis/argocd-cli.git"}


def pack_launcher(work, dist, version, checksums):
    pkg = work / "launcher"
    (pkg / "bin").mkdir(parents=True)
    launcher = pkg / "bin/argocd-cli.cjs"
    shutil.copyfile(ROOT / "scripts/npm-cli.cjs", launcher)
    shutil.copyfile(ROOT / "scripts/npm-install.cjs", pkg / "install.cjs")
    launcher.chmod(0o755)
    for name in ("LICENSE", "THIRD_PARTY_NOTICES.md", "README.md", "README.zh-CN.md"):
        shutil.copy2(ROOT / name, pkg / name)
    for directory in ("skills", ".codex-plugin", ".claude-plugin"):
        shutil.copytree(ROOT / directory, pkg / directory)
    manifest = {"name": NAME, "version": version, "license": "MIT", "repository": REPOSITORY,
                "description": "Native Argo CD CLI with isolated profiles and an Agent Skill.",
                "bin": {"argocd-cli": "bin/argocd-cli.cjs"}, "engines": {"node": ">=22.15.0"},
                "os": ["darwin", "linux"], "cpu": ["arm64", "x64"],
                "releaseChecksums": checksums, "scripts": {"postinstall": "node install.cjs"},
                "publishConfig": {"access": "public", "registry": "https://registry.npmjs.org/"}}
    (pkg / "package.json").write_text(json.dumps(manifest, indent=2) + "\n")
    subprocess.run(["npm", "pack", "--ignore-scripts", "--silent", "--pack-destination", str(dist)],
                   cwd=pkg, check=True, env=dict(os.environ, npm_config_cache=str(work / "cache"),
                                                 npm_config_offline="true", npm_config_userconfig=os.devnull))
    return dist / f"cognelis-argocd-cli-{version}.tgz"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    inputs = parser.add_mutually_exclusive_group(required=True)
    inputs.add_argument("binary", type=Path, nargs="?")
    inputs.add_argument("--release-dir", type=Path, help="assemble the public npm package from all native archives")
    args = parser.parse_args()
    version = json.loads((ROOT / ".codex-plugin/plugin.json").read_text())["version"]
    if args.release_dir:
        dist = args.release_dir.resolve(strict=True)
        checksums = {}
        for target in PLATFORMS:
            archive = dist / f"argocd-cli-{version}-{target}.tgz"
            with archive.open("rb") as stream:
                checksums[archive.name] = digest(stream)
        with tempfile.TemporaryDirectory(dir=dist) as tmp:
            print(pack_launcher(Path(tmp), dist, version, checksums))
        return
    binary = args.binary.resolve(strict=True)
    pack_native(binary, version, "")
    core = binary.with_name("argocd-cli-core")
    if core.is_file() and core != binary:
        pack_native(core, version, "-core")


def pack_native(binary, version, edition):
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
        for name in ("LICENSE", "THIRD_PARTY_NOTICES.md", "README.md", "README.zh-CN.md"):
            shutil.copy2(ROOT / name, pkg / name)
        native_name = f"{NAME}{edition}-{os_name}-{cpu}"
        manifest = {"name": native_name, "version": version, "license": "MIT", "repository": REPOSITORY,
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
        module = prefix / "lib/node_modules" / native_name
        assert json.loads((module / "package.json").read_text())["license"] == "MIT"
        for name in ("LICENSE", "THIRD_PARTY_NOTICES.md"):
            assert (module / name).read_bytes() == (ROOT / name).read_bytes()
        for source in pkg.rglob("*"):
            if source.is_file() and source.parent != pkg / "bin":
                assert source.read_bytes() == (module / source.relative_to(pkg)).read_bytes(), source.name
        subprocess.run([sys.executable, str(ROOT / "scripts/smoke.py"), str(installed)], check=True)
        # The installed entry is the exact executable which passed the native compatibility gate.
        with binary.open("rb") as built, installed.open("rb") as entry:
            assert digest(built) == digest(entry)
        name = f"argocd-cli{edition}-{version}-{os_name}-{cpu}.tgz"
        archive.replace(dist / name)
        with (dist / name).open("rb") as packaged:
            checksum = digest(packaged)
        if not edition:
            launcher = pack_launcher(work, work, version, {name: checksum})
            project = work / "registry-install"
            subprocess.run(["npm", "install", "--prefix", str(project), "--ignore-scripts", "--offline",
                            str(launcher)], cwd=work, env=env, check=True)
            module = project / "node_modules" / NAME
            subprocess.run(["node", str(ROOT / "test/npm-install.cjs"), str(module), str(dist / name)], check=True)
            entry = module / "bin/argocd-cli.cjs"
            subprocess.run([sys.executable, str(ROOT / "scripts/smoke.py"), str(entry)], check=True)
        (dist / (name + ".sha256")).write_text(f"{checksum}  {name}\n")
        print(name, checksum)


def digest(stream):
    result = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        result.update(chunk)
    return result.hexdigest()


if __name__ == "__main__":
    main()
