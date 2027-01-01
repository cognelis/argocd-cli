# argocd-cli

[简体中文](README.zh-CN.md)

A native client with named profiles, all 169 official Argo CD v3.5.0 command paths and an English Agent Skill. It calls REST, gRPC, gRPC-Web or Kubernetes directly. Install the default client when connecting to an existing Argo CD deployment.

## Quick start

On macOS and Linux, install with [Homebrew](https://github.com/cognelis/homebrew-tools) to include Bash, Zsh and Fish completions. Homebrew installs the standard edition. For `--core`, use the full archive described below.

```sh
brew install cognelis/tools/argocd-cli
argocd-cli --version
```

Alternatively, install with npm using Node.js 22.15 or later.

```sh
npm install --global @cognelis/argocd-cli
argocd-cli version
```

Replace the example URL with your server URL. At the prompt, enter the token for the `test` profile. After verification, list its applications.

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile test app list -o json
```

`version` reports the installed argocd-cli package offline. Use `--version` for the bare number, `version --client` for the pinned Argo CD client compatibility version, or `--profile NAME version --upstream` for the Argo CD client and server.

### Scripting quick reference

| Command | Result to read |
| --- | --- |
| `argocd-cli --version` | Bare package version. |
| `argocd-cli version --json` | Package version in `.data.version`. |
| `argocd-cli profile list --json`, `argocd-cli config show --json` | An empty configuration returns `.data.current` as `null` and `.data.profiles` as `[]`. |
| `argocd-cli skills status --json` | Read `.data[].status` for each installation. A `missing` entry can accompany exit code 0 when inspection succeeds. |

Management commands exit with 2 for usage errors and 3 for missing profiles or invalid saved configuration.

## Install

The public npm package downloads the native archive for your platform from GitHub Releases and verifies its pinned SHA-256. If install scripts are disabled, the first invocation downloads it. Local commands can then run offline.

For offline installation, download the native npm tarball matching your OS and CPU and `SHA256SUMS` from the project's GitHub Releases. Verify the archive against its checksum, then install it locally. The package includes the native executable, both plugin manifests and all Skill files.

```sh
npm install --global ./argocd-cli-0.7.0-darwin-arm64.tgz
argocd-cli --version
```

Choose the full archive for Kubernetes-only access with `--core` or local controller comparisons with `admin app get-reconcile-results --refresh`. For example, substitute `argocd-cli-core-0.7.0-darwin-arm64.tgz` in the install command above, adjusting the platform as needed. Both archives provide the same executable name, so install one edition. The default edition forwards the deployed dashboard and retains its login. The full edition serves a local dashboard with the selected Kubernetes identity. Both bind to loopback.

Release builds target macOS and Linux on x64 and ARM64. To build from source use Go 1.26.4, Git, Make, Python 3.9+, Node 24 and pnpm 10.28.1. The build fetches the pinned upstream commit and builds its UI from its lockfile.

The first source build caches the compiled upstream UI in `.build/ui-cache/`. Later builds of the same upstream revision reuse those assets and skip the frontend install and build. The offline npm archive needs only npm and the matching platform to install.

```sh
python3 scripts/build.py
python3 scripts/package.py dist/argocd-cli
```

## Connect

On macOS, run `argocd-cli config set credential-store security --migrate` to use `/usr/bin/security` across CLI upgrades. Without `--migrate`, only new profiles use the new default. Switching between `keychain` and `security` with `--migrate` keeps the same Keychain items and reports zero copies. File profiles are copied and verified. Test access in a terminal before scheduling a job. macOS may request approval on first access or when a large profile needs a native write.

For unattended macOS runs, set `ARGOCD_CLI_KEYCHAIN_NO_UI=1` to return an error if accessing the Keychain would require interaction. This mode stays in process and requires native access even if the system tool has been approved.

To add a second environment and switch back to the `test` profile created above, run the following commands.

```sh
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test auth check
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

### Connection diagnostics

Run `argocd-cli doctor --no-update-check --json` to skip the GitHub release lookup. Even when the checks fail, `--out-file report.json` replaces the file with the diagnostic report and leaves stdout empty. Check the exit code and read `.data.ok` and `.data.checks` from the report.

## Credentials and output

For long secrets, paste at the hidden prompt or pipe a single line with `--token-stdin` or `--password-stdin`. The 64 KiB limit excludes a trailing LF or CRLF.

New profiles use Keychain on macOS and Secret Service on Linux. For headless use, explicitly choose private plaintext files with `config set credential-store file --allow-plaintext`. An existing profile keeps its backend until an explicit migration. Run `config set credential-store keychain --migrate` to copy, verify, switch references, and clean up. Run the same command again if cleanup is pending. Deleting the current profile clears the default.

Management commands show tables and labeled fields in a terminal. Pipes default to JSON with `schemaVersion`, `command`, `data` and `meta`. Use `-o table` or `-o text` for readable output in a pipe, `--json` for structured output in a terminal, and `--raw` for just the payload. `--out-file PATH` exports the selected format atomically. `doctor` emits local diagnostics even when unhealthy. `profile add` and `profile remove` accept offline `--dry-run`. Native commands retain upstream flags and output. Use `--timeout-seconds N` for bounded identity checks.

For management commands, use `--out-file` with a regular file outside profile storage. Keep it separate from both configuration files and their locks. For `app wait`, each positive resource selector must match a resource. Set `--timeout` to bound the wait. If a server deadline expires first, the CLI reconnects within the remaining time and reports the last observed state on timeout. A refresh timeout in `app get` warns on stderr before retrying without refresh.

To find unhealthy deployments, use `app list --health-status Degraded,Progressing --sync-status OutOfSync -o name`. Values within each filter are alternatives and the filters apply together. Missing status counts as `Unknown`. By default, `--repo` and `--path` inspect the first source. Use `app list --any-source --repo https://git.example.com/config --path prod` to match both on the same source anywhere in a multi-source app. Wide output shows the first match. JSON and YAML retain every source.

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

## Advanced operations

Notification administration reads the selected Kubernetes namespace or local manifests. Use `admin notifications trigger run` to test a condition and `template notify` with the default console recipient to preview a message.

Use `--port-forward-namespace NAMESPACE --kube-context CONTEXT` to reach the API through a Kubernetes tunnel. The command authenticates to Kubernetes with that context and to Argo CD with the selected profile. `admin cluster stats` and `admin cluster shards` read the controller cache from Redis.

Administrative commands for cluster namespaces, kubeconfig generation, project RBAC updates and initial passwords use the selected Kubernetes context. Application, project and repository manifests can be generated offline. Application creation and source edits use the native client for single- and multi-source applications. Use `app manifests` to inspect live or desired resources. `--local` reads the local repository and invokes the local Helm or Kustomize executable when the project uses one.

Use `app diff APP` for a read-only comparison of desired and live state. With `app sync APP --preview-changes`, a difference prompts for confirmation and accepting it submits a sync. Adding `--assumeYes` submits it without prompting. Ordinary comparisons work through REST. Explicit server-side diff and server-side local manifest generation use gRPC or gRPC-Web because the Argo CD REST gateway cannot represent these requests.

`admin export -o backup.yaml` writes a private backup. Preview a restore with `admin import backup.yaml --dry-run`. Use `admin settings rbac can` with `--policy-file` to check a local policy or `--namespace` to query a Kubernetes ConfigMap. The quiet check returns 0 for an allowed request and 1 for a denial.

Use `admin settings validate --argocd-cm-path FILE` to check local settings. The `resource-overrides` commands evaluate resource health, ignored fields and action previews against a manifest. Add `--load-cluster-settings` to read the configuration from Kubernetes.

## Agent Skill

The default installs to the shared `~/.agents/skills/` directory and Claude Code’s `~/.claude/skills/`. Both `all` and `both` select just these two destinations. Set `CLAUDE_CONFIG_DIR` to use its `skills/` subdirectory for Claude. The `skill` alias also works.

```sh
argocd-cli skills targets
argocd-cli skills install --target agents --dry-run
argocd-cli skills install --target agents
argocd-cli skills install --target trae-cn
argocd-cli skills install --dir "$PWD/.agents/skills"
argocd-cli skills status --dir "$PWD/.agents/skills" --check --json
```

Use `--check` in CI. It exits 0 when every selected Skill is `current`, or 1 with the full report if any is missing, different or unreadable. Without this flag, a completed inspection still exits 0. Save status, install and preview reports separately from managed files.

- `agents`, `codex`, `cursor`, `gemini`, `copilot`, `opencode`, `kimi` and `qwen` share a directory. Other local agents that read this directory can see the same files. `skills targets` lists names and resolved roots without probing for installed clients.
- `claude`, `antigravity`, `trae`, `trae-cn`, `codebuddy`, `hermes`, `qoder` and `windsurf` use dedicated directories. Select them individually when needed to avoid duplicate discovery.
- `--dir ROOT` writes only to `<skill-name>/` under that root. Relative paths work. Omit `--target` and pass the same root again to check or refresh it.
- `skills install --dry-run` compares files without installing them. Its JSON command is `skills.plan`. Review differences before dropping `--dry-run`. Installation replaces edited managed files and preserves extra files. Reload the agent afterward. `current` means the files match the bundle.

### Migrate the legacy Codex directory

If `~/.codex/skills/argocd-cli` exists, `codex` and default commands keep using it in place. Preview `argocd-cli skills migrate --dry-run`, then run `argocd-cli skills migrate` to share the Skill. Migration verifies the entire source tree against known file hashes, installs the current bundle in the shared root and keeps the original at `~/.codex/argocd-cli-backup-*/argocd-cli`. The receipt reports `backup`. Repeating the command returns `no-legacy`.

If both copies exist, inspect both paths with `skills status`. Migration stops for conflicts, unknown content, edits, missing or extra files, and links. Back up customizations outside scanned directories and reconcile them manually. With a non-default `CODEX_HOME`, `codex` continues using its `skills/` and migration is disabled. `agents` always selects the shared root.

### Using the guide

After installing the CLI, ask your agent to run `argocd-cli skills install --target codex` (or `--target claude`). Ask for “Argo help” to see two examples. “Check payments in test” starts a read-only investigation. Follow up with “Recalculate it” for a fresh comparison of the same application. Version 0.2.1 supports `--application NAME` for single-application reports, including applications without labels. The agent handles full-edition setup and asks for the Kubernetes context or namespace if the target is unclear. [Kubernetes access and local comparison](skills/argocd-cli/references/kubernetes.md)

`skills show` prints the English guide. `skills install --target NAME` installs the guide and its references. `skills status` shows the bundled version and one row per target with its status, current file count and directory. The `changedFiles`, `missingFiles` and `unreadableFiles` lists contain relative paths. `skills status --json` includes every managed file. See the [credential reference](skills/argocd-cli/references/profiles.md) and [validation and release workflow](CONTRIBUTING.md).

For application operations, the Skill covers verifying the deployed revision, promoting a release across environments, selecting a rollback target and tracing an unhealthy workload. [Release and rollback](skills/argocd-cli/references/releases.md) · [Application triage](skills/argocd-cli/references/triage.md)

## License

The project's original code and documentation are available under the [MIT License](LICENSE). Upstream code and third-party components retain their original licenses and copyright notices.

Argo CD, GitOps Engine and the UI retain their Apache-2.0 license. See [third-party notices](THIRD_PARTY_NOTICES.md).
