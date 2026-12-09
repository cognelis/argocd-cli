# Contributing

Track the pinned Argo CD Git revision in scripts/build.py and its official command manifest in testdata/. Regenerate the manifest only when intentionally updating the reference version. Review the diff of paths, flags and aliases before accepting an upstream upgrade.

Run the available checks from the project root.

```sh
go test ./...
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


The full distribution uses the command tree in `extension/entrypoint`. Its compatibility commands retain the pinned command presentation and Kubernetes-specific implementations. All 13 generated Argo CD API services use the transport in `native/grpcclient`. The REST bindings in `native/api/routes.json` come from the pinned annotations and OpenAPI. Regenerate them with `python3 scripts/rest-routes.py PATH_TO_PINNED_CHECKOUT`. The standalone client reads a compressed wire descriptor for the same public APIs, including the imported Kubernetes object types. To regenerate it, download the pinned checkout's Go modules, install `grpcio-tools==1.71.0` in a development Python environment and run `python scripts/rpc-schema.py PATH_TO_PINNED_CHECKOUT` there. The installed CLI includes the descriptor.

For standalone-client development, build with `go build -o .build/native-cli ./cmd/argocd-cli`. The native client handles ApplicationSets, application inspection and resource operations, status watches, rollback and deletion. It also handles repository connections, credential templates, repository certificates, GPG keys, project roles, Git integrity policies and sync windows, and cluster list/get/set/rotate-auth. Password and SSO sessions, logout, OAuth callbacks and shared-context configuration use the same implementation in both binaries. The full release continues to use `python3 scripts/build.py`.

Both executables run against the official generated services through a REST-only gateway, an HTTP/2 gRPC server and a gRPC-Web-only ingress. The integration checks use disposable profiles, projects and credentials. They exercise reads and writes, resource-version watches and reconnection, scope selection and integer precision. No live cluster is needed for this gate.

The local application diff uses compact Kubernetes strategic-merge metadata. Regenerate it from the pinned Kubernetes v1.36.1 OpenAPI specifications with `python3 scripts/patch-schema.py PATH_TO_KUBERNETES/api/openapi-spec/v3`.

`python3 scripts/resource-rules.py PATH_TO_PINNED_CHECKOUT` refreshes the GitOps Engine health rules and compressed resource Lua scripts. The standalone evaluator uses these domain rules without linking the Argo CD API server.
