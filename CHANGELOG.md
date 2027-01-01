# Changelog

## Unreleased

## 0.7.0 — 2027-01-01

### Added

- On macOS, use `argocd-cli config set credential-store security --migrate` to access existing Keychain profiles through `/usr/bin/security`. This can reduce approval prompts after upgrades. Switching between Keychain access methods retains the same items and reports zero copies.

### Fixed

- Shell completion accepts an explicit `--config-file` without reporting a duplicate flag.

## 0.6.2 — 2027-01-01

### Fixed

- Preserve long tokens and passwords pasted at the hidden login prompt. The 64 KiB input limit now excludes a final LF or CRLF, including when piping credentials from a secret manager.

## 0.6.1 — 2026-12-22

### Fixed

- Handle spaces around comma-separated application statuses and show missing sync or health values as `Unknown` in the table. JSON and YAML preserve the server response.

### Documentation

- Document `brew install cognelis/tools/argocd-cli` in both the English and Simplified Chinese READMEs.

## 0.6.0 — 2026-12-22

### Added

- Filter `app list` by health and sync status with `--health-status` and `--sync-status`. Combine `--any-source` with repository and path filters to inspect multi-source applications without mixing fields from different sources. The default remains first-source matching.

## 0.5.1 — 2026-12-22

This release includes the Skill changes from the v0.5.0 tag, which did not reach GitHub Releases or npm.

### Added

- Run `skills status --check` in CI. It keeps the full report and exits 1 if any selected Skill is missing, different or unreadable. Plain `skills status` keeps its existing exit behavior.

### Fixed

- Keep `app wait --timeout` within the original time limit when a server deadline expires first. Reconnect while time remains and include the last observed application state on timeout.
- Reject status, preview and installation reports that would overwrite managed Skill files. The check runs before writing to any selected target.
- Recognize unmodified legacy Codex installations from v0.4.1 through v0.4.3 and keep migration reports outside both Skill trees.

## 0.4.3 — 2026-12-16

- Check managed export destinations before changing profiles. Reject directories, special files and conflicts with configuration, locks or profile storage. For pipes, redirect standard output instead of passing a FIFO as an output file.

## 0.4.2 — 2026-12-15

- Prevent exports from overwriting the profile registry or upstream configuration.
- Wait for each requested resource to match and reject an empty application selection. Set `--timeout` to bound waits for missing resources.
- Warn on stderr when application refresh times out and the result may be stale.

## 0.4.1 — 2026-12-11

- License the CLI's original code and Skill under MIT. Both native editions and the npm launcher include the original Argo CD Apache-2.0 license and attribution in `THIRD_PARTY_NOTICES.md`.

## 0.4.0 — 2026-12-11

- List local Skill roots with `skills targets`. Use `skills install` or `skills status` with `--target agents`, a named client, or `--dir ROOT`. Preview installation with `--dry-run`. Existing `codex`, `claude` and default two-destination calls remain supported. `all` and `both` select only those two destinations.
- New Codex installations use `~/.agents/skills`. Existing copies stay in place until `skills migrate` verifies and backs them up. Run `skills migrate --dry-run` first. Custom `CODEX_HOME` installations remain isolated.

## 0.3.0 — 2026-12-10

- Read the piped package version from `data.version` and the unset default profile as `data.current: null`. Clearing the default with `profile use ''` also returns `null`. Usage and profile configuration errors exit with 2 and 3 respectively. Invalid credential stores and stale default profiles are reported by configuration checks and can be corrected with `config set`.
- Preserve upstream `version` error output when `--client` or `--upstream` follows an invalid flag. Flag-like filenames and profile names retain their meaning when formatting errors.
- Read `skills status` and `skills install` results from the `data` array by `agent`. Each row reports file differences and installed and bundled versions. Install receipts distinguish `installed`, `updated` and `unchanged`.
- Doctor checks the latest package release. Use `--no-update-check` for offline diagnostics.

## 0.2.2 — 2026-12-10

- Show a target summary and file differences for Skill status and installation in the terminal. Profile inventories and doctor diagnostics have dedicated text layouts. Piped management commands preserve their JSON schemas. Use `--json` for structured errors with a terminal and `--raw` for the unwrapped payload.

## 0.2.1 — 2026-12-10

- Select a single Application by Kubernetes name with `admin app get-reconcile-results --application NAME` for stored reports and fresh comparisons. Successful local comparisons are quiet by default. Pass an explicit `--loglevel` to inspect controller logs.

- Use the default Argo CD project when an Application leaves its project empty. Respect the selected repo-server and use the Service pod selector for discovery.
- Refresh the source revision and report the first repository error in single-run comparisons.
- Guide agents through confirming the Application UID, interpreting comparison errors, and selecting and installing the full edition for Kubernetes-only access and local reconciliation reports while keeping the default npm client available.

## 0.2.0 — 2026-12-10

- Ship all 169 official command paths using the native command tree. The default npm installation connects to deployed APIs. The optional full archive also runs the Kubernetes-only local server and controller.

- Evaluate notification triggers and render or deliver templates using the notifications engine, local manifests, Kubernetes and direct repo-server gRPC.

- Read Redis cluster statistics and reproduce controller shard assignments. Forward API traffic directly through the selected Kubernetes context with independent TLS and credentials.

- Send API requests through the product REST, gRPC and gRPC-Web transports. Keep successful negotiation silent.
- Handle application logs, deployment history, patches, operation termination, live Kubernetes resource reads/patches/deletion and actions, GPG keys and project updates including source and resource permissions through the native API client. Preserve log filters and resume following a temporarily unavailable stream.
- Operate ApplicationSets directly, including multi-document previews, generation and resource-version watches. Read application details and trees, wait for selected workloads, delete applications and roll back to a deployment history ID.
- Create applications from flags or multi-document manifests, update and unset individual sources, and generate application manifests offline.
- Sync selected resources and source revisions, wait for the submitted operation, preview changes and compare manifests through the native client. Server-side comparisons and filtered manifest uploads use protobuf.
- Evaluate local and Kubernetes settings, GitOps Engine health rules, resource Lua actions and ignore rules directly. Include the pinned built-in scripts for custom resource health and action previews.
- Export and restore Argo CD backups directly through Kubernetes, including namespace filters, private backup files, dry runs and conflict retries. Validate file or ConfigMap RBAC policies and check permissions with the pinned Casbin model.
- Register or remove cluster credentials, manage service account permissions and generate a declarative cluster Secret using the selected Kubernetes context.
- Read live and desired manifests, resolve named source revisions and render local directory, Jsonnet, Helm and Kustomize projects. Keep source files intact during local Kustomize overrides.
- Manage repository registrations, credential templates and trusted SSH/TLS certificates through the native client. Preserve repository URLs containing slashes, colons and plus signs in REST requests.
- Manage project destinations, service accounts, orphaned-resource rules, roles and sync windows through the project API. Query, update and rotate registered clusters through the cluster API.
- Operate cluster namespaces, kubeconfig export, initial passwords and bulk project RBAC updates directly through Kubernetes. Generate project and repository manifests offline.
- Manage Git source integrity policies, including GPG keyring checks and atomic project updates.
- Handle password and SSO login, refresh, token display, password changes, logout and local context settings directly. Keep OAuth callbacks on loopback and verify the OIDC issuer, audience, signature and nonce.
- Build a dedicated CLI entry point and omit dashboard browser source maps from the installed binary.
- Save a local account password with `auth set-password` and renew expired sessions automatically within that profile.

- Show the local argocd-cli package version with `version`. Use `version --upstream` for the upstream client and server versions. Both executables query the server version directly.
- Expand the Agent Skill with release verification, multi-source promotion, rollback selection and workload troubleshooting.
- Cover application sync windows, account permissions and single-workload syncs that skip hooks and deployment history.
- Document persistent zsh completion in both READMEs.

## 0.1.1 — 2026-12-09

- Strip debug information from the full upstream binary for smaller downloads and installations.
- Publish one small npm package. It verifies and installs only the matching native archive from GitHub Releases.

## 0.1.0 — 2026-12-09

- Publish `@cognelis/argocd-cli` with native npm packages for macOS and Linux on ARM64 and x64. npm selects the matching binary without an install script.

- Initialize the native command-tree extension pinned to Argo CD v3.5.0.
- Add isolated profiles, session status, native identity checks and profile-specific token input.
- Bundle an English Argo CD Agent Skill for Codex and Claude Code.
- Configure each profile directly with its server URL and credentials. Use `init --url` or `profile add` for new environments. Existing saved profiles remain usable.
- Build the pinned UI with pnpm and verify native login, renewal and token rotation against a disposable Argo CD session service.
- Add verified initialization with language and Skill choices, bilingual common completion descriptions, five shell generators, atomic exports and offline profile previews.
- Default new profiles to the OS credential store. Existing file profiles remain readable. Explicitly enable plaintext files with `config set credential-store file --allow-plaintext` or migrate with `config set credential-store keychain --migrate`.
- Ship a platform-specific offline npm archive with the native CLI, plugin manifests and Skill references. Release automation builds macOS and Linux x64/ARM64 packages from version tags.
- Reuse the compiled UI on subsequent builds of the same upstream revision. CI also caches Go dependencies and compiled packages.
