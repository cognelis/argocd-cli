# Profile credentials and recovery

On macOS, run `argocd-cli config set credential-store security --migrate` to use `/usr/bin/security` across CLI upgrades. Without `--migrate`, only new profiles use the new default. Switching between `keychain` and `security` with `--migrate` keeps the same Keychain items and reports zero copies. File profiles are copied and verified. Test access in a terminal before scheduling a job. macOS may request approval on first access or when a large profile needs a native write.

For unattended macOS runs, set `ARGOCD_CLI_KEYCHAIN_NO_UI=1` to return an error if accessing the Keychain would require interaction. This mode stays in process and requires native access even if the system tool has been approved.

Inspect the selected registry with `config path` and its redacted inventory with `config show`. Pass `--config-file PATH` to use a separate registry. Choose the profile explicitly for concurrent sessions. Configure a new environment with its HTTPS URL and a token from standard input, or configure a local account after `profile add`. The server controls session validity. Use `--server-crt PATH` during initialization for a private certificate authority.

For a local account, have the user run `argocd-cli --profile "$profile" auth set-password --username "$username"` in their own terminal. Use the existing profile. The hidden prompt saves the password to that profile's credential backend. When `auth status` shows `autoRenew: true`, run the requested server command even if the cached token shows `expired`. The CLI renews it on demand. If the password changes, repeat setup. Successful `auth set-token` and `auth logout` remove the saved password.

For interactive token setup, use `argocd-cli --profile "$profile" init --url "$url"` in the user's terminal. For SSO, run `argocd-cli profile add "$profile" --url "$url"` and then `argocd-cli --profile "$profile" login "$server" --sso`, with the server host and port for that URL. To renew a temporary password or SSO session manually, run `argocd-cli --profile "$profile" auth login` in the user's terminal. Set completion descriptions with `config set language en` or `config set language zh`.

New profiles use the system keychain by default. Linux requires a working Secret Service. For a private plaintext file, explicitly run `config set credential-store file --allow-plaintext`. Previously saved profiles keep their backend. Use `config set credential-store keychain --migrate` to move them. Each destination is read back before the registry switches. Retry the same migration if cleanup is pending. A file migration also requires `--allow-plaintext`. Keep the registry and its adjacent profiles directory together. Keychain references are specific to the registry path and operating-system account.

`auth status` reports local expiry and the credential backend. `auth check --timeout-seconds 10` verifies the identity with the server. `auth logout` removes locally held credentials. Request server-side revocation separately when needed. Use native `--config PATH` for an existing upstream Argo CD configuration. Selected profiles isolate server and token environment overrides.

Use `profile list --out-file inventory.json` for atomic metadata export. `profile remove NAME --dry-run` previews removal offline. Native commands retain Argo CD output formats and dry-run semantics. Run `skills status` to inspect per-file differences and `skills install --target both` to restore managed files.

Read `data.current` as nullable when choosing a profile. Use `doctor --no-update-check` for local-only diagnostics. Read the package version at `data.version` and Skill status by agent in the `data` array.
