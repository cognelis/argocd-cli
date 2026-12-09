"""Snapshot or verify the complete native help tree. No server connection needed."""
import argparse
import json
import re
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


def inspect(binary, path):
    help_text = subprocess.check_output([binary, *path, "--help"], text=True)
    groups = {"Available Commands": [], "Flags": [], "Global Flags": [], "Aliases": []}
    section = None
    for line in help_text.splitlines():
        if line and not line[0].isspace() and line.endswith(":"):
            section = line[:-1]
        elif section in ("Flags", "Global Flags"):
            match = re.match(r"^\s+(?:-([\w]),\s+)?(--[\w-]+)(?=\s|$)", line)
            if match:
                groups[section].append((("-" + match[1] + ",") if match[1] else "") + match[2])
        elif section == "Available Commands":
            match = re.match(r"^  ([\w-]+)(?:\s|$)", line)
            if match:
                groups[section].append(match[1])
        elif section == "Aliases" and line.strip():
            groups[section].extend(s.strip() for s in line.split(","))
    return {k: sorted(v) for k, v in groups.items()}


def snapshot(binary):
    tree, todo = {}, [()]
    with ThreadPoolExecutor(max_workers=6) as pool:
        while todo:
            next_level = []
            for path, spec in zip(todo, pool.map(lambda p: inspect(binary, p), todo)):
                tree[" ".join(path)] = spec
                next_level.extend((*path, word) for word in spec["Available Commands"])
            todo = next_level
    return tree


def verify(binary, baseline):
    def verify_one(item):
        path, expected = item
        actual = inspect(binary, path.split())
        for field, entries in expected.items():
            missing = set(entries) - set(actual[field])
            if missing:
                raise ValueError(f"{path or '<root>'} {field} missing {sorted(missing)}")

    with ThreadPoolExecutor(max_workers=6) as pool:
        list(pool.map(verify_one, baseline.items()))
    print(f"{len(baseline)} official command paths retain their commands, flag names and aliases")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["snapshot", "verify"])
    parser.add_argument("binary")
    parser.add_argument("manifest", type=Path)
    args = parser.parse_args()
    if args.action == "snapshot":
        args.manifest.write_text(json.dumps(snapshot(args.binary), indent=1, sort_keys=True) + "\n")
    else:
        verify(args.binary, json.loads(args.manifest.read_text()))
