"""Publish verified GitHub Release archives to npm, preserving completed uploads on retry."""
import argparse
import base64
import hashlib
import json
from pathlib import Path
import subprocess
from urllib.error import HTTPError
from urllib.request import urlopen

from package import NAME

REGISTRY = "https://registry.npmjs.org"


def publish(directory, version):
    sums = {name: digest for digest, name in
            (line.split() for line in (directory / "SHA256SUMS").read_text().splitlines())}
    archive = directory / f"cognelis-argocd-cli-{version}.tgz"
    data = archive.read_bytes()
    if hashlib.sha256(data).hexdigest() != sums.get(archive.name):
        raise ValueError(f"SHA256SUMS mismatch for {archive.name}")
    integrity = "sha512-" + base64.b64encode(hashlib.sha512(data).digest()).decode()
    try:
        with urlopen(f"{REGISTRY}/{NAME.replace('/', '%2f')}/{version}", timeout=30) as response:
            existing = json.load(response)["dist"]["integrity"]
    except HTTPError as error:
        if error.code != 404:
            raise
    else:
        if existing != integrity:
            raise ValueError(f"Published {NAME}@{version} has different contents")
        print(f"Already published {NAME}@{version}", flush=True)
        return
    subprocess.run(["npm", "publish", str(archive.resolve()), "--access", "public",
                    "--registry", REGISTRY], check=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("version")
    args = parser.parse_args()
    publish(args.directory, args.version)
