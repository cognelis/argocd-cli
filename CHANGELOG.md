# Changelog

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
