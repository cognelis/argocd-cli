# Kubernetes access and local comparison

Use the configured Argo CD profile for deployment status, health and ordinary diffs. For a stored reconciliation report, the default CLI can read Application status with `argocd-cli admin app get-reconcile-results "$report" --application "$app_name" --context "$ctx" --namespace "$ns"`. A fresh local comparison and Kubernetes-only API access require the full edition.

## Select the full edition

Use the user's existing full installation if available. If `command -v argocd-cli-core` locates a local full build, set `full` to that path and proceed to the requested operation. To install the full edition, follow the steps below. The public npm default and the full native package both provide an executable named `argocd-cli`. A separate npm prefix lets the user keep both.

```sh
version=$(argocd-cli --version)
platform=$(node -p "process.platform + '-' + process.arch")
prefix="${XDG_DATA_HOME:-$HOME/.local/share}/argocd-cli/core/$version/$platform"
full="$prefix/bin/argocd-cli"
```

If `"$full" --version` already returns the requested version, reuse it. Otherwise select `argocd-cli-core-${version}-${platform}.tgz` from the [matching GitHub Release](https://github.com/cognelis/argocd-cli/releases). Releases support Darwin and Linux on arm64 and x64. Download the archive and `SHA256SUMS` from that tag into a temporary directory. Verify the SHA-256 entry for the exact filename, then set `archive` to the verified file's absolute path and install it:

```sh
npm install --global --prefix "$prefix" --offline --ignore-scripts "$archive"
"$full" --version
```

## Run the requested operation

Resolve the Kubernetes context (`ctx`) and Argo CD installation namespace (`ns`) from the request and kubeconfig. Profile names and Kubernetes context names are independent. Ask for the target only if it is ambiguous. Use an existing authenticated context and let the user handle any required identity-provider or device approval.

- For Kubernetes-only access, select a context whose configured namespace is the Argo CD installation namespace. For example, `"$full" --core --kube-context "$ctx" app list -o json` lists the Applications visible to that Kubernetes identity.
- For a fresh comparison, take `app_name` from the Application’s `metadata.name`. Check the selected binary’s command help for `--application`. Choose a new report path and run `"$full" admin app get-reconcile-results "$report" --application "$app_name" --context "$ctx" --namespace "$ns" --refresh`. Verify the report contains exactly that Application. Summarize its sync status, health and any comparison errors. This operation compares desired and live state without deploying resources.
- Older binaries, including 0.2.0, support label selection only. For a single-application request on these versions, use a scoped build or report that an upgrade is needed. Reserve namespace-wide reports for an explicit request.
