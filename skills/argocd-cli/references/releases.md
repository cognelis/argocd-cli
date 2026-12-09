# Release and rollback

## Preview the requested release

Read `argocd-cli --profile "$profile" app get "$app" -o json`. Verify the destination, repo and path or chart. Check `spec.syncPolicy.automated`, any ApplicationSet owner in `metadata.ownerReferences`, and whether a sync is already running. For a request like “promote checkout from staging to production”, inspect both Applications, then preview the candidate against the **production** destination. A chart and its environment-specific values can come from different repositories.

For a single Git source with a known candidate commit:

```sh
argocd-cli --profile "$profile" app diff "$app" --revision "$revision" --diff-exit-code 42
```

Here 0 means no displayed differences and 42 means differences were found. Treat any other exit as a failed comparison and read stderr. Summarize affected resources and deletions without including secret values. Omit `--revision` to compare against the configured desired state.

For “promote what's deployed in staging and keep production values”, take the chart version from staging's successful deployment and the values commit from production's successful deployment. `status.sync.revisions` describes the controller's comparison and may already point ahead. Match each revision to the source in that deployment's `sources` by repo and chart, path or ref. Then find those sources' one-based positions in the **current production** `spec.sources`. The order can differ between environments or history entries.

```sh
argocd-cli --profile "$profile" app diff "$app" \
  --source-positions "$chart_position" --revisions "$chart_version" \
  --source-positions "$values_position" --revisions "$values_commit" --diff-exit-code 42
```

A Helm values repo can have only `ref` and no manifest path. The `ref` in a value-file path such as `$values/prod.yaml` identifies the repo. Only an explicit source `name` can be passed to `--source-names`. Use positions for unnamed sources. For a requested manual sync, use the same source/revision pairs.

## Verify a merge without deploying

Read `argocd-cli --profile "$profile" app get "$app" -o json`. Compare the requested commit with `status.sync.revision` (or the matching entry in `revisions`) and check `status.reconciledAt`. A green result for an older commit is still pending. `app wait --sync --health` can return for that older commit. For an observation-only request, re-read after normal reconciliation, up to the requested deadline or a bounded timeout.

Once the controller compares the requested revision, report sync status and health. To confirm a deployment ran, also match the revision and successful phase in `status.operationState.syncResult` and `status.operationState.phase`, or find it in the successful deployment history. If the new revision is Synced and Healthy but the last applied revision is older, the desired resources match and a new sync is unconfirmed. A change that renders identical manifests may need no sync. If the revision is still missing at timeout, report the last compared and applied revisions.

If only the values commit moved, compare the configured target and, when relevant, the last successfully deployed chart/values pair against live resources using the diff commands above. An empty diff establishes agreement for the resources Argo CD compared. Determining which Git files changed requires the repository diff.

## Apply and verify

For a Git-managed promotion, change the declaration that owns the desired revision when that change is in scope. For an ApplicationSet-generated app, inspect its generator or template. With auto-sync enabled, watch reconciliation to the new desired state. For a requested manual sync of the configured target:

```sh
argocd-cli --profile "$profile" app sync "$app" --timeout 300
argocd-cli --profile "$profile" app wait "$app" --operation --sync --health --timeout 300
argocd-cli --profile "$profile" app get "$app" -o json
```

For a manual single-source deployment pinned to a specific revision, pass the reviewed `--revision` to sync as well. Check the revision actually applied in `status.operationState.syncResult.revision` (or `revisions`) and the operation phase. A branch may move between preview and sync. A deliberate one-off sync to a different revision can leave the Application OutOfSync with its configured target. In that case wait for operation and health, then report the divergence. On timeout, inspect the operation before retrying. Use pruning only when deleting the listed resources is part of the requested change.

## Sync one workload

An explicit `--resource` sync skips lifecycle hooks and creates no deployment history entry. If the release depends on a `PreSync` migration or needs a new history ID for rollback, explain the conflict before running anything. A whole-Application sync requires broader scope.

For an authorized single-source update, confirm the workload's group, kind, namespace and name in `status.resources`. Use that exact selector and the reviewed commit. For example:

```sh
argocd-cli --profile "$profile" app sync "$app" --revision "$revision" --resource 'apps:Deployment:blue/api' --timeout 300
argocd-cli --profile "$profile" app wait "$app" --resource 'apps:Deployment:blue/api' --health --timeout 300
argocd-cli --profile "$profile" app get "$app" -o json
```

Match the completed operation's time, phase, revision and `syncResult.resources[]` to the request. Check the selected workload's health. Other resources can remain OutOfSync or change through independent auto-sync.

## Recover a previous deployment

Read `argocd-cli --profile "$profile" app history "$app"` and match the requested known-good deployment to its history ID and revision(s). Read `status.history` in the Application JSON when the source details matter. “Previous” alone does not establish that a deployment was healthy.

Check the Application's effective policy and the server version (`argocd-cli --profile "$profile" version --upstream --short`). On Argo CD 3.5, a missing or null `spec.syncPolicy.automated`, or explicit `automated.enabled: false`, permits manual rollback when authorized. With an `automated` object, omitted, null or true `enabled` activates auto-sync. On 2.14 the server treats any `automated` object as enabled. [Argo CD 2.14 rollback implementation](https://github.com/argoproj/argo-cd/blob/v2.14.15/server/application/application.go#L1924-L1936)

When auto-sync is active, restore the desired revision in the owning declaration. An ApplicationSet owner identifies where to make a lasting change. For an immediate manual rollback, use the selected numeric history ID:

```sh
argocd-cli --profile "$profile" app rollback "$app" "$history_id" --timeout 300
argocd-cli --profile "$profile" app wait "$app" --operation --health --timeout 300
```

Read the Application again. Report the applied revision, workload health and any remaining drift from Git. A successful rollback can leave that drift until the declaration changes. [Upstream automated sync policy](https://argo-cd.readthedocs.io/en/release-3.5/user-guide/auto_sync/)

For a permission question about a policy under review, run `admin settings rbac can SUBJECT ACTION RESOURCE OBJECT --policy-file policy.csv -q`. An exit status of 1 with empty stderr means denied. For a restore, use the designated Kubernetes context and `admin import BACKUP --dry-run` to review changed resources and pruning. Backup files can contain credentials. Give the operator the file path and change summary.
