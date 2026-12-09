# Diagnose an Application

Start with `argocd-cli --profile "$profile" app get "$app" -o json`. Read `status.reconciledAt`, sync status, health, conditions and the last operation's phase, revision and timestamps. Match the operation to the incident's time and revision before attributing a current failure to it.

| Observation | Next evidence |
| --- | --- |
| OutOfSync and Healthy | Compare live resources to the desired revision with `app diff`. Identify the changed fields or removed objects. The running workload may still be healthy. |
| Synced and Degraded, or stalled Progressing | Start with the resource tree. Look for the unhealthy Deployment, Rollout, Job or Pod. Inspect its conditions and container state before proposing another sync. |
| Unknown sync status or ComparisonError | Read the Application condition message. Distinguish manifest generation or source access errors from failure to read the destination cluster. A failed comparison leaves drift undetermined. |
| Failed or Error operation | Inspect `status.operationState.message` and `status.operationState.syncResult.resources[]` for the resource, hook, sync phase and message. |

For a sync-window refusal, read `argocd-cli --profile "$profile" app get "$app" -o wide`. The `SyncWindow` field applies to this Application at query time. `Sync Allowed` and `Manual Allowed` both permit a manual sync through the window. `Sync Denied` blocks it. Use `Assigned Windows` and `proj windows list "$project"` if the user needs the underlying schedule.

For a permission denial, use the affected user's profile and the action and object from the error. For a sync, run `argocd-cli --profile "$profile" account can-i sync applications "$object"` and read its printed `yes` or `no`. The object is `project/app` in the Argo CD control-plane namespace or `project/application-namespace/app` for an Application in another namespace. A window and a user's RBAC permission can independently block the same sync.

For example, if a release reports Synced but the service is unhealthy, narrow the investigation to an affected Pod:

```sh
argocd-cli --profile "$profile" app resources "$app" --output tree=detailed
argocd-cli --profile "$profile" app get-resource "$app" --kind Pod --resource-name "$pod" --filter-fields metadata.namespace,metadata.name,status -o yaml
argocd-cli --profile "$profile" app logs "$app" --kind Pod --name "$pod" --namespace "$pod_namespace" --container "$container" --since-seconds 600 --tail 80
```

`get-resource` can return same-named Pods from several namespaces. Read the YAML document whose `metadata.namespace` matches the affected Pod, then select the named container within `status.containerStatuses`. Use that namespace and container for logs. For `CrashLoopBackOff`, check `restartCount` and `lastState.terminated`, then add `--previous` to read the prior instance's logs. For `ImagePullBackOff`, read the waiting message. For an HTTP 502, correlate the gateway's failed upstream with the Service endpoints and Pod readiness at the incident time. Report the observed error with sensitive values redacted.

## Identify the running image

For a Deployment, follow its ReplicaSet branches to Pods in the resource tree. An Application's image summary can include migration Jobs and sidecars. Historical ReplicaSets may appear healthy with no Pods. Query the active Pods by name with the command above, check Pod readiness, and read the intended container's `state.running`, `image` and `imageID`. Compare across ready replicas and report any mixed versions. A stale child can make a whole-kind lookup fail with `NotFound`. Re-read the tree and query the specific live child before drawing a conclusion.
