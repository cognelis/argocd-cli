# argocd-cli

[简体中文](README.zh-CN.md)

An independent native Argo CD client with named profiles, local expiry reporting and a bundled Agent Skill. The build extends the official v3.5.0 Cobra command tree in the upstream Go module. The resulting executable runs the official implementations in-process, including gRPC, Kubernetes-direct commands, local commands and interactive sessions.

## Build and validate

Use Python 3.9+, Git, Make, Go compatible with the pinned upstream go.mod, and the Node/Corepack/Yarn environment required by its UI build. The Homebrew formula for this version builds UI assets before the CLI. The default build downloads the upstream source and dependencies.

```sh
python3 scripts/build.py
./dist/argocd-cli --version
```

For an existing checkout, pass `--upstream /path/to/argo-cd`. The build uses a temporary clone and pins commit `e95e1be88a2da6c06bff5c2fe1791e4d233ed810`. After building it runs the profile tests, the 169-path compatibility gate and an isolated binary smoke test. The successful executable is available in `dist/argocd-cli`. Copy it to a directory on PATH to use the examples below.

## Configure environments

Initialize each environment once with its HTTPS server address and API token. The interactive prompt hides the token. Scripts can pipe it through `--token-stdin`. Successful server verification saves and activates the profile.

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test app list -o json
argocd-cli profile use test
```

To configure a new server, run `profile add NAME --url https://cd.example.org` and then `--profile NAME login cd.example.org` (optionally with `--sso`). For an issued API token, pipe it from your secret manager into `argocd-cli --profile NAME auth set-token --token-stdin`, then run `auth check` on the same profile. Tokens keep the validity and permissions granted by the server. Profiles store credentials in mode-0600 files on Unix. Apply Keychain requirements before adopting this draft where OS credential storage is required.

`profile list`, `profile show`, `config show` and `auth status` report local metadata in a JSON envelope and accept `--raw` and `--out-file`. Native operations retain their upstream output flags and behavior. To remove the local copy, run `profile remove NAME`. It clears the default when removing the selected profile.

## Verification status

This is an initialization draft. The reference inventory and offline tests were run on macOS with official Argo CD v3.5.0. The derived binary still needs its first successful build and execution against the compatibility manifest. Shared CLI conventions awaiting acceptance include language and Skill choices during onboarding, Keychain migration, bilingual five-shell completion and npm distribution. See [contributing](CONTRIBUTING.md).
