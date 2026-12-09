# Contributing

Track the pinned Argo CD Git revision in scripts/build.py and its official command manifest in testdata/. Regenerate the manifest only when intentionally updating the reference version. Review the diff of paths, flags and aliases before accepting an upstream upgrade.

Run the available checks from the project root.

```sh
python3 -m unittest discover -s test -v
python3 scripts/build.py
python3 scripts/compatibility.py verify ./dist/argocd-cli testdata/upstream-v3.5.0.json
python3 scripts/smoke.py ./dist/argocd-cli
git diff --check
```

Use disposable configs for login and profile tests. Remote operations that write data require an explicitly designated integration environment. Preserve native flags, hooks, exit codes, interactive streams and stdout for upstream commands. Keep both README files, the English Skill and both plugin versions synchronized. Record user-visible changes in CHANGELOG.md. The reference manifest checks discoverability and does not establish end-to-end server behavior.
