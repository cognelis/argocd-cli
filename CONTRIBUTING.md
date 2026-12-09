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

The build uses Go 1.26.4, Node 24 and pnpm 10.28.1. It applies the pinned dependency and native config adapter patches, runs the actual binary against the official Argo CD session service on loopback with disposable in-memory Kubernetes settings, and checks the help manifest. Run `python3 scripts/package.py dist/argocd-cli` to pack and install an offline npm archive in a temporary prefix.

Main and pull requests run the Linux build and installed-package checks. A pushed version tag matching both plugin manifests (for example `v0.1.1`) runs native macOS/Linux x64 and ARM64 jobs. After all four succeed, GitHub Actions publishes their npm archives and SHA256SUMS in a GitHub Release. Tagging is a separate release action.

CI caches Go modules and compiled packages per toolchain and platform. The compiled upstream UI is platform-independent and is cached separately. All builds still run the binary and installed-package checks on cache hits.

Release builds strip debug information with `-s -w`. The four native archives ship on GitHub Releases. The release job packs a single npm entry package with their SHA-256 checksums. For the first npm publication, download the tagged `cognelis-argocd-cli-*.tgz` and `SHA256SUMS` into one directory and run `python3 scripts/publish.py DIRECTORY VERSION` with an npm account that can publish to the `@cognelis` scope. For subsequent tags, configure the npm trusted publisher for `@cognelis/argocd-cli` with repository `cognelis/argocd-cli` and workflow `release.yml`, then enable the GitHub repository variable `NPM_TRUSTED_PUBLISHING=true`.
