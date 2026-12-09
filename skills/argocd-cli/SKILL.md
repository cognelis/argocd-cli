---
name: argocd-cli
description: Use argocd-cli to identify what is deployed, preview and verify an Argo CD release, diagnose drift or unhealthy workloads, and select a rollback path. Also use it for Argo CD profiles, sessions, projects and cluster administration.
---

# Operate Argo CD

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

For a Kubernetes-only deployment, use the full archive and explicitly select the kubeconfig context and namespace. A profile token identifies the Argo CD user. Kubernetes administration uses the chosen Kubernetes identity. To inspect reconciliation, use the stored report first. Use `admin app get-reconcile-results PATH --refresh` in the full edition for a local comparison without deploying desired resources.

For other native operations, use the relevant command's `--help`. In reports, name the profile and Application and give the observed revision and finding that answer the user's question.
