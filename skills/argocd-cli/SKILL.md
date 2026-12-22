---
name: argocd-cli
license: MIT
metadata:
  version: "0.6.0"
description: Use for Argo CD help, application triage, local reconciliation reports, release previews, deployment verification, rollbacks, profiles, sessions and cluster administration.
---

# Operate Argo CD

Run `argocd-cli skills targets` for local installation roots. Use `skills install --target agents` for the shared directory, `--target claude` for Claude Code, or `--dir ROOT` for a project or custom skills root. Do not combine `--dir` with `--target`. Preview changes with `skills install --dry-run` using the same selection. Check `skills status` before replacing local edits. The default (`all` or `both`) keeps the Codex and Claude destinations. For an existing legacy Codex copy, preview `argocd-cli skills migrate --dry-run` and migrate only on explicit request. Preserve modified files and conflicting copies for review.

For CI, run `argocd-cli skills status --check --dir ROOT --json` with the same root used for installation. Exit 0 means every selected Skill is current. Exit 1 with a status report means at least one is missing, different or unreadable. Review the file lists before reinstalling. Save reports outside managed files, including during a dry run.

For “Argo help” (「Argo 帮助」), give two examples in the user's language. A help request alone needs no cluster access.

- “Check payments in test” (「查一下 test 的 payments」) reads the Application. Report its namespace/name, sync, health, compared revision and any active condition. If an operation failed, include its revision and time.
- “Recalculate it” (「重算一下」) reuses the last identified profile and Application. Carry its namespace, name and UID into the [local comparison](references/kubernetes.md). If the conversation identified several Applications, resolve which one the user means first.

Match the requested environment to `argocd-cli profile list` and pass its `--profile` on remote commands. If the qualified Application is known, go directly to `app get`. Otherwise list Applications and match their project and `spec.destination` to the service's cluster and namespace. Add `--project` or `--cluster` when known. Ask for the target if several still fit. Reserve `profile use` for a requested default change.

```sh
argocd-cli --profile "$profile" app list -o json
argocd-cli --profile "$profile" app get "$app" -o json
```

Use `application-namespace/name` to address the Application. A workload can have a different namespace from both the Application and its default destination. Take the workload namespace from the resource tree.

- **Which version is running?** Read the source target, the comparison in `status.sync` and the deployment in `status.operationState` or `status.history`. For a workload image, follow its [resource tree to the running containers](references/triage.md#identify-the-running-image) and report their image IDs.
- **Preview, deploy, verify a merge or roll back.** Follow [release and rollback](references/releases.md). A preview ends with the diff. For a status-only request, read the controller's observations for the requested revision. Only run a change the user requested for that target.
- **Explain drift, a failed sync or an unhealthy service.** Follow [application triage](references/triage.md) to choose evidence from comparison conditions, operation results or individual workloads.
- **Connect an environment or diagnose login.** `auth status` reads the local session. `argocd-cli --profile "$profile" auth check` verifies the remote identity. See [profile credentials and recovery](references/profiles.md) for setup, SSO and storage. Keep tokens and passwords out of arguments, chat and diagnostics.

For ordinary application checks, use the configured Argo CD profile. If the user requests Kubernetes-only access (`--core`) or a fresh local controller comparison (`admin app get-reconcile-results PATH --refresh`), follow [Kubernetes access and local comparison](references/kubernetes.md). Handle edition selection, installation and report collection for the user. Use the requested Kubernetes identity and namespace. If a profile is denied access, report that result.

For other native operations, use the relevant command's `--help`. In reports, name the profile and Application and give the observed revision and finding that answer the user's question.

For management commands, use `--out-file` with a regular file outside profile storage. Keep it separate from both configuration files and their locks. For `app wait`, each positive resource selector must match a resource. Set `--timeout` to bound the wait. If a server deadline expires first, the CLI reconnects within the remaining time and reports the last observed state on timeout. A refresh timeout in `app get` warns on stderr before retrying without refresh.

To find unhealthy deployments, use `app list --health-status Degraded,Progressing --sync-status OutOfSync -o name`. Values within each filter are alternatives and the filters apply together. Missing status counts as `Unknown`. By default, `--repo` and `--path` inspect the first source. Use `app list --any-source --repo https://git.example.com/config --path prod` to match both on the same source anywhere in a multi-source app. Wide output shows the first match. JSON and YAML retain every source.
