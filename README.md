# argocd-cli

[简体中文](README.zh-CN.md)

A native Argo CD v3.5.0 CLI with named profiles and an English Agent Skill. The executable runs the official commands in-process, including interactive, streaming and Kubernetes-direct operations.

## Install

Install from the public npm registry with Node.js 22.15 or newer. The small npm package downloads one matching native archive from GitHub Releases and verifies its pinned SHA-256. If install scripts are disabled, the first invocation downloads it. Subsequent commands work offline.

```sh
npm install --global @cognelis/argocd-cli
argocd-cli --version
```

For offline installation, download the native npm tarball matching your OS and CPU and `SHA256SUMS` from the project's GitHub Releases. Verify the archive against its checksum, then install it locally. The package includes the native executable, both plugin manifests and all Skill files.

```sh
npm install --global ./argocd-cli-0.1.1-darwin-arm64.tgz
argocd-cli --version
```

Release builds target macOS and Linux on x64 and ARM64. To build from source use Go 1.26.4, Git, Make, Python 3.9+, Node 24 and pnpm 10.28.1. The build fetches the pinned upstream commit and builds its UI from its lockfile.

The first source build caches the compiled upstream UI in `.build/ui-cache/`. Later builds of the same upstream revision reuse those assets and skip the frontend install and build. The offline npm archive needs only npm and the matching platform to install.

```sh
python3 scripts/build.py
python3 scripts/package.py dist/argocd-cli
```

## Connect

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test auth check
argocd-cli --profile test app list -o json
argocd-cli profile use test
```

Interactive setup hides the token and offers completion language and Skill targets. For scripts, pipe the token from your secret manager and supply `--token-stdin --language en --skill-target both`. Successful verification saves and selects the profile. Use `--replace` to update an existing profile, and `--server-crt PATH` for a private CA. A failed optional Skill installation prints its retry command after saving the verified connection.

For password or SSO login, run `profile add NAME --url https://cd.example.org`, then `--profile NAME login cd.example.org` (add `--sso` for SSO). Select the default explicitly with `profile use NAME`. `auth login` renews a session. `auth status` describes local expiry, `auth check` queries the server and `auth logout` clears local tokens. Use `--profile NAME auth set-token --token-stdin` to verify and rotate a token. `--config PATH` selects a native Argo CD config. `--config-file PATH` selects a product registry.

## Credentials and output

New profiles use Keychain on macOS and Secret Service on Linux. For headless use, explicitly choose private plaintext files with `config set credential-store file --allow-plaintext`. An existing profile keeps its backend until an explicit migration. Run `config set credential-store keychain --migrate` to copy, verify, switch references, and clean up. Run the same command again if cleanup is pending. Deleting the current profile clears the default.

Piped management output is JSON with `schemaVersion`, `command`, `data` and `meta`. Use `--raw` for the payload, `-o text` for readable output or `--out-file PATH` for atomic export. `doctor` emits local diagnostics even when unhealthy. `profile add` and `profile remove` accept offline `--dry-run`. Native commands retain upstream flags and output. Use `--timeout-seconds N` for bounded identity checks.

## Completion and Skill

Generate completions for bash, zsh, fish, powershell or elvish. For zsh, run `autoload -Uz compinit && compinit`, then `source <(argocd-cli completion zsh)`, or place the script in an fpath directory as `_argocd-cli` before running compinit. Common command and option descriptions follow `config set language en|zh`.

`skills show` prints the English guide. `skills install --target codex|claude|both` installs the guide and its references. `skills status` reports directories, version and relative file differences. See the [credential reference](skills/argocd-cli/references/profiles.md) and [validation and release workflow](CONTRIBUTING.md).
