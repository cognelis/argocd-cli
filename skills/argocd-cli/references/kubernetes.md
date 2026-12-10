# Kubernetes access and local comparison

Use the configured Argo CD profile for deployment status, health and ordinary diffs. For a stored reconciliation report, the default CLI can read Application status with `argocd-cli admin app get-reconcile-results "$report" --application "$app_name" --context "$ctx" --namespace "$ns"`. A fresh local comparison and Kubernetes-only API access require the full edition.

## Select the full edition

Get the desired version from `argocd-cli --version`. Look for `argocd-cli-core` on PATH, then for the separately installed full binary below. Reuse a matching version. For single-application reports its command help must also list `--application`.

```sh
version=$(argocd-cli --version)
platform=$(node -p "process.platform + '-' + process.arch")
prefix="${XDG_DATA_HOME:-$HOME/.local/share}/argocd-cli/core/$version/$platform"
full="$prefix/bin/argocd-cli"
```

For a missing full edition on Darwin or Linux (arm64 or x64), fetch `argocd-cli-core-${version}-${platform}.tgz` and `SHA256SUMS` from the [matching GitHub Release](https://github.com/cognelis/argocd-cli/releases). Verify the archive against the checksum entry for that exact filename. Install the verified archive at its absolute path into the separate prefix.

```sh
npm install --global --prefix "$prefix" --offline --ignore-scripts "$archive"
"$full" --version
```

## Run the requested operation

For Kubernetes-only access (`--core`), use a context whose configured namespace is the Argo CD installation namespace. For example, `"$full" --core --kube-context "$ctx" app list -o json` lists Applications visible to that identity.

For a single-application recalculation:

1. Resolve the Kubernetes context from the user's mapping. An Argo CD profile name, a kubeconfig context name and an application's destination cluster can all differ. Use the installation namespace containing the Application and Argo CD settings. If the Application CR lives outside the installation namespace, this local comparison cannot target it. Explain the limitation and provide the stored status from the profile.
2. When following a profile-based check, compare its `metadata.uid` with `kubectl --context "$ctx" -n "$ns" get applications.argoproj.io "$app_name" -o jsonpath='{.metadata.uid}'`. Stop on a mismatch or permission denial. If a confirmed context requires a local tunnel, reuse the configured connection and close any tunnel opened for the check.
3. Use a fresh private report directory. On 0.2.0 or earlier request an upgrade for a single-application comparison. Reserve namespace-wide comparisons for explicit requests.

```sh
report="$(mktemp -d)/recomputed.json"
"$full" admin app get-reconcile-results "$report" --application "$app_name" \
  --context "$ctx" --namespace "$ns" --o json --refresh
```

Read the report only when the command succeeds. Require exactly one row matching `app_name`. Report sync, health, revision (or ordered revisions for multiple sources) and comparison conditions alongside the previous observation. `OutOfSync` reports drift. `Unknown` or `ComparisonError` leaves drift undetermined even when the command exits successfully.

If several repo-server Services exist, identify the intended pod label before retrying with `--repo-server-name`. If a port-forward emits `broken pipe`, check the exit status and report before retrying. A failed connection leaves the last stored status as the available observation. A fresh comparison does not deploy resources.
