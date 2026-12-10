# argocd-cli

[简体中文](README.zh-CN.md)

A native client with named profiles, all 169 official Argo CD v3.5.0 command paths and an English Agent Skill. It calls REST, gRPC, gRPC-Web or Kubernetes directly. Install the default client when connecting to an existing Argo CD deployment.

Notification administration reads the selected Kubernetes namespace or local manifests. Use `admin notifications trigger run` to test a condition and `template notify` with the default console recipient to preview a message.

Use `--port-forward-namespace NAMESPACE --kube-context CONTEXT` to reach the API through a Kubernetes tunnel. The command authenticates to Kubernetes with that context and to Argo CD with the selected profile. `admin cluster stats` and `admin cluster shards` read the controller cache from Redis.

Administrative commands for cluster namespaces, kubeconfig generation, project RBAC updates and initial passwords use the selected Kubernetes context. Application, project and repository manifests can be generated offline. Application creation and source edits use the native client for single- and multi-source applications. Use `app manifests` to inspect live or desired resources. `--local` reads the local repository and invokes the local Helm or Kustomize executable when the project uses one.

Use `app sync --preview-changes` to review a sync and `app diff` to compare desired and live state. Ordinary comparisons work through REST. Explicit server-side diff and server-side local manifest generation use gRPC or gRPC-Web because the Argo CD REST gateway cannot represent these requests.

`admin export -o backup.yaml` writes a private backup. Preview a restore with `admin import backup.yaml --dry-run`. Use `admin settings rbac can` with `--policy-file` to check a local policy or `--namespace` to query a Kubernetes ConfigMap. The quiet check returns 0 for an allowed request and 1 for a denial.

Use `admin settings validate --argocd-cm-path FILE` to check local settings. The `resource-overrides` commands evaluate resource health, ignored fields and action previews against a manifest. Add `--load-cluster-settings` to read the configuration from Kubernetes.

## Install

Install from the public npm registry with Node.js 22.15 or newer. The small npm package downloads one matching native archive from GitHub Releases and verifies its pinned SHA-256. If install scripts are disabled, the first invocation downloads it. Subsequent commands work offline.

```sh
npm install --global @cognelis/argocd-cli
argocd-cli version
```

`version` reports the installed argocd-cli package offline. Use `--version` for the bare number, `version --client` for the pinned Argo CD client compatibility version, or `--profile NAME version --upstream` for the Argo CD client and server.

In pipelines, read the package version from `data.version`. `profile list` and `config show` return `data.current: null` when no default is selected. Management commands exit with 2 for usage errors and 3 for missing profiles or invalid profile configuration. Use `doctor --no-update-check` to skip the GitHub release lookup. `skills status --json` returns an array by agent with installed and bundled versions and relative paths in `changedFiles`, `missingFiles` and `unreadableFiles`.

For offline installation, download the native npm tarball matching your OS and CPU and `SHA256SUMS` from the project's GitHub Releases. Verify the archive against its checksum, then install it locally. The package includes the native executable, both plugin manifests and all Skill files.

```sh
npm install --global ./argocd-cli-0.2.2-darwin-arm64.tgz
argocd-cli --version
```

Choose the full archive for Kubernetes-only access with `--core` or local controller comparisons with `admin app get-reconcile-results --refresh`. For example, substitute `argocd-cli-core-0.2.2-darwin-arm64.tgz` in the install command above, adjusting the platform as needed. Both archives provide the same executable name, so install one edition. The default edition forwards the deployed dashboard and retains its login. The full edition serves a local dashboard with the selected Kubernetes identity. Both bind to loopback.

Release builds target macOS and Linux on x64 and ARM64. To build from source use Go 1.26.4, Git, Make, Python 3.9+, Node 24 and pnpm 10.28.1. The build fetches the pinned upstream commit and builds its UI from its lockfile.

The first source build caches the compiled upstream UI in `.build/ui-cache/`. Later builds of the same upstream revision reuse those assets and skip the frontend install and build. The offline npm archive needs only npm and the matching platform to install.

```sh
python3 scripts/build.py
python3 scripts/package.py dist/argocd-cli
```

## Connect

For unattended macOS runs, set `ARGOCD_CLI_KEYCHAIN_NO_UI=1` to return an error if accessing the Keychain would require interaction.

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test auth check
argocd-cli --profile test app list -o json
argocd-cli profile use test
```

Interactive setup hides the token and offers completion language and Skill targets. For scripts, pipe the token from your secret manager and supply `--token-stdin --language en --skill-target both`. Successful verification saves and selects the profile. Use `--replace` to update an existing profile, and `--server-crt PATH` for a private CA. A failed optional Skill installation prints its retry command after saving the verified connection.

For an Argo CD local account, save the password once. Replace `$ARGOCD_USERNAME` with your username. For an existing profile, start with the second command and enter the password at the hidden prompt.

```sh
argocd-cli profile add test --url https://test.example.org
argocd-cli --profile test auth set-password --username "$ARGOCD_USERNAME"
argocd-cli --profile test auth status
```

`autoRenew: true` confirms setup. The password lives in the profile's credential store, which defaults to the system keychain. The next server command renews an expired session using that password. Argo CD controls each session's lifetime. For a private CA, add `--server-crt PATH` to `set-password`. Run `set-password` again after a password change. Scripts can pipe a password from a credential manager with `--password-stdin`.

For SSO, use `--profile NAME login cd.example.org --sso`. For a temporary password session, use `--profile NAME login cd.example.org` and renew with `auth login`. Use `auth check` to verify the server identity. `auth logout` clears the saved password and tokens for the selected profile. A successful `auth set-token --token-stdin` switches it to token authentication. Select the default with `profile use NAME`. Use `--config PATH` for a native Argo CD config or `--config-file PATH` for a product registry.

## Credentials and output

New profiles use Keychain on macOS and Secret Service on Linux. For headless use, explicitly choose private plaintext files with `config set credential-store file --allow-plaintext`. An existing profile keeps its backend until an explicit migration. Run `config set credential-store keychain --migrate` to copy, verify, switch references, and clean up. Run the same command again if cleanup is pending. Deleting the current profile clears the default.

Management commands show tables and labeled fields in a terminal. Pipes default to JSON with `schemaVersion`, `command`, `data` and `meta`. Use `-o table` or `-o text` for readable output in a pipe, `--json` for structured output in a terminal, and `--raw` for just the payload. `--out-file PATH` exports the selected format atomically. `doctor` emits local diagnostics even when unhealthy. `profile add` and `profile remove` accept offline `--dry-run`. Native commands retain upstream flags and output. Use `--timeout-seconds N` for bounded identity checks.

The CLI uses the Argo CD REST gateway for API operations. On a gRPC-only endpoint it connects directly using HTTP/2 gRPC or gRPC-Web. A token identifies the caller on each transport. Successful automatic negotiation is silent. Use `--grpc-web` to request gRPC-Web explicitly.

## Shell completion

To keep zsh completion across sessions, save the generated function in a user-owned directory:

```zsh
mkdir -p ~/.zsh/completions && argocd-cli completion zsh --out-file ~/.zsh/completions/_argocd-cli
```

If this directory is new to your `fpath`, add this line to `${ZDOTDIR:-$HOME}/.zshrc` before the existing `compinit` call or the framework that runs it:

```zsh
fpath=(~/.zsh/completions $fpath)
```

If your startup file does not initialize completion yet, add `autoload -Uz compinit && compinit` immediately after that line. Open a new zsh, type `argocd-cli profile li` and press Tab to complete `list`. If a cached setup misses the new function, run `autoload -Uz compinit && compinit` once in that shell. Regenerate the file after upgrading the CLI.

For the current zsh session only, run `autoload -Uz compinit && compinit`, then `source <(argocd-cli completion zsh)`. The CLI also generates completion for bash, fish, powershell and elvish. Use `argocd-cli config set language zh` or `en` for common completion descriptions.

## Agent Skill

After installing the CLI, ask your agent to run `argocd-cli skills install --target codex` (or `--target claude`). Ask for “Argo help” to see two examples. “Check payments in test” starts a read-only investigation. Follow up with “Recalculate it” for a fresh comparison of the same application. Version 0.2.1 supports `--application NAME` for single-application reports, including applications without labels. The agent handles full-edition setup and asks for the Kubernetes context or namespace if the target is unclear. [Kubernetes access and local comparison](skills/argocd-cli/references/kubernetes.md)

`skills show` prints the English guide. `skills install --target codex|claude|both` installs the guide and its references. `skills status` shows the bundled version and one row per target with its status, current file count and directory. For a partially installed or modified Skill, it lists each affected relative path. `skills status --json` includes every managed file. See the [credential reference](skills/argocd-cli/references/profiles.md) and [validation and release workflow](CONTRIBUTING.md).

For application operations, the Skill covers verifying the deployed revision, promoting a release across environments, selecting a rollback target and tracing an unhealthy workload. [Release and rollback](skills/argocd-cli/references/releases.md) · [Application triage](skills/argocd-cli/references/triage.md)
