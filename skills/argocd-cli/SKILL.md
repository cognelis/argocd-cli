---
name: argocd-cli
description: Use for Argo CD application status, GitOps operations, project and cluster administration with the argocd-cli binary, especially when choosing among multiple saved environments or diagnosing session expiry.
---

# Operate Argo CD

Run `argocd-cli profile list` to see local profile names, servers and expiry. Match the requested environment explicitly. Ask for the target if multiple profiles fit. Pass `--profile NAME` on each command so parallel tasks can use different environments. Reserve `profile use` for an explicit request to change the default.

Use `argocd-cli --profile NAME app list -o json` to inspect applications and `argocd-cli --profile NAME app get APP -o json` for details. Check sync status, health and revision separately. Native command groups expose upstream help through `--help`. Use a write operation such as `app sync` only for a requested change to that application and environment.

`auth status` describes the local credential. Use `argocd-cli --profile NAME auth check` to verify the remote identity. An expired interactive login can be renewed with `argocd-cli --profile NAME auth login` in the user's terminal. Keep passwords and tokens out of command arguments, chat and diagnostics. An explicit profile uses its own Argo CD config, including its current context.

For first-time setup, use `argocd-cli --profile NAME init --url https://cd.example.org` with an API token in the user’s terminal. For SSO, use `profile add NAME --url https://cd.example.org` and then `--profile NAME login cd.example.org --sso`.

Use `config set language en` or `config set language zh` for completion descriptions. Export redacted profile metadata with `profile list --out-file inventory.json`. See [profile credentials and recovery](references/profiles.md) for credential stores, migration and identity verification.
