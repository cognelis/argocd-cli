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

The build uses Go 1.26.4, Node 24 and pnpm 10.28.1. It builds the two native editions, runs the actual binary against the official Argo CD session service on loopback with disposable in-memory Kubernetes settings, and checks the help manifest. Run `python3 scripts/package.py dist/argocd-cli` to pack and install an offline npm archive in a temporary prefix.

Main and pull requests run the Linux build and installed-package checks. A pushed version tag matching both plugin manifests (for example `v0.2.0`) runs native macOS/Linux x64 and ARM64 jobs. After all four succeed, GitHub Actions publishes their npm archives and SHA256SUMS in a GitHub Release. Tagging is a separate release action.

CI caches Go modules and compiled packages per toolchain and platform. The compiled upstream UI is platform-independent and is cached separately. All builds still run the binary and installed-package checks on cache hits.

Release builds strip debug information with `-s -w`. The eight native archives ship on GitHub Releases. The release job packs a single npm entry package with SHA-256 checksums for the four default platform archives. For the first npm publication, download the tagged `cognelis-argocd-cli-*.tgz` and `SHA256SUMS` into one directory and run `python3 scripts/publish.py DIRECTORY VERSION` with an npm account that can publish to the `@cognelis` scope. For subsequent tags, configure the npm trusted publisher for `@cognelis/argocd-cli` with repository `cognelis/argocd-cli` and workflow `release.yml`. The tag workflow requests an OIDC identity after verifying the GitHub Release artifacts.

After npm publishes, the read-only `homebrew` job checks the same tag and tests the candidate formula on macOS. The [tap workflow](https://github.com/cognelis/homebrew-tools/actions/workflows/sync.yml) checks npm every ten minutes and publishes verified upgrades. To retry Homebrew alone, run **Sync CLI releases** on the tap's `main` branch. Leave the published tag and npm package unchanged.


Both editions use the product command tree in `native/cli` and the transports in `native/api`. Build the default client with `go build -o .build/native-cli ./cmd/argocd-cli`. The full archive also links the pinned server, dashboard and comparison controller in `extension/engine`. The build checks that the official CLI is absent from the dependency graph. The full server uses the selected kubeconfig for in-cluster operations and an OS-allocated loopback port.

The REST bindings in `native/api/routes.json` come from the pinned annotations and OpenAPI. Regenerate them with `python3 scripts/rest-routes.py PATH_TO_PINNED_CHECKOUT`. The client uses a compressed protobuf descriptor including the Kubernetes object types. To regenerate it, download the pinned checkout's Go modules, install `grpcio-tools==1.71.0` in a development Python environment and run `python scripts/rpc-schema.py PATH_TO_PINNED_CHECKOUT`.

Set `KUBEBUILDER_ASSETS` to the absolute directory containing the envtest kube-apiserver and etcd binaries (tested with Kubernetes 1.35.0) to include the disposable Kubernetes-only comparison and dashboard tests in a source build.

Both executables run against the official generated services through a REST-only gateway, an HTTP/2 gRPC server and a gRPC-Web-only ingress. The integration checks use disposable profiles, projects and credentials. They exercise reads and writes, resource-version watches and reconnection, scope selection and integer precision. No live cluster is needed for this gate.

The local application diff uses compact Kubernetes strategic-merge metadata. Regenerate it from the pinned Kubernetes v1.36.1 OpenAPI specifications with `python3 scripts/patch-schema.py PATH_TO_KUBERNETES/api/openapi-spec/v3`.

`python3 scripts/resource-rules.py PATH_TO_PINNED_CHECKOUT` refreshes the GitOps Engine health rules and compressed resource Lua scripts. The standalone evaluator uses these domain rules without linking the Argo CD API server.
