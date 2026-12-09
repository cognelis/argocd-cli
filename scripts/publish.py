"""Publish verified GitHub Release archives to npm, preserving completed uploads on retry."""
import argparse
import base64
import hashlib
import json
from pathlib import Path
import subprocess
from urllib.error import HTTPError
from urllib.request import urlopen

from package import NAME, PLATFORMS

REGISTRY = "https://registry.npmjs.org"


def publish(directory, version):
    sums = {name: digest for digest, name in
            (line.split() for line in (directory / "SHA256SUMS").read_text().splitlines())}
    packages = [(f"{NAME}-{target}", f"argocd-cli-{version}-{target}.tgz") for target in PLATFORMS]
    packages.append((NAME, f"cognelis-argocd-cli-{version}.tgz"))
    if set(sums) != {filename for _, filename in packages}:
        raise ValueError("Release checksums do not match the expected package names")
    verified = []
    for name, filename in packages:
        archive = directory / filename
        sha256, sha512 = hashlib.sha256(), hashlib.sha512()
        with archive.open("rb") as stream:
            for data in iter(lambda: stream.read(1024 * 1024), b""):
                sha256.update(data)
                sha512.update(data)
        if sha256.hexdigest() != sums[filename]:
            raise ValueError(f"SHA256SUMS mismatch for {filename}")
        verified.append((name, archive, "sha512-" + base64.b64encode(sha512.digest()).decode()))
    for name, archive, integrity in verified:
        try:
            with urlopen(f"{REGISTRY}/{name.replace('/', '%2f')}/{version}", timeout=30) as response:
                existing = json.load(response)["dist"]["integrity"]
        except HTTPError as error:
            if error.code != 404:
                raise
        else:
            if existing != integrity:
                raise ValueError(f"Published {name}@{version} has different contents")
            print(f"Already published {name}@{version}", flush=True)
            continue
        subprocess.run(["npm", "publish", str(archive.resolve()), "--access", "public",
                        "--registry", REGISTRY], check=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("version")
    args = parser.parse_args()
    publish(args.directory, args.version)
