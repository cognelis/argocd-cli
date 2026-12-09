# Profile credentials and recovery

Inspect the selected registry with `config path` and its redacted inventory with `config show`. Pass `--config-file PATH` to use a separate registry. Choose the profile explicitly for concurrent sessions. Configure a new environment with its HTTPS URL and a token from standard input, or use native password/SSO login after `profile add`. The server controls session validity. Use `--server-crt PATH` during initialization for a private certificate authority.

New profiles use the system keychain by default. Linux requires a working Secret Service. For a private plaintext file, explicitly run `config set credential-store file --allow-plaintext`. Previously saved profiles keep their backend. Use `config set credential-store keychain --migrate` to move them. Each destination is read back before the registry switches. Retry the same migration if cleanup is pending. A file migration also requires `--allow-plaintext`. Keep the registry and its adjacent profiles directory together. Keychain references are specific to the registry path and operating-system account.

`auth status` reports local expiry and the credential backend. `auth check --timeout-seconds 10` verifies the identity with the server. `auth logout` removes locally held tokens. Request server-side revocation separately when needed. Use native `--config PATH` for an existing upstream Argo CD configuration. Selected profiles isolate server and token environment overrides.

Use `profile list --out-file inventory.json` for atomic metadata export. `profile remove NAME --dry-run` previews removal offline. Native commands retain Argo CD output formats and dry-run semantics. Run `skills status` to inspect per-file differences and `skills install --target both` to restore managed files.
