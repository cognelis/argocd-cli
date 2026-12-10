# Kubernetes access and local comparison

Use the configured Argo CD profile for deployment status, health and ordinary diffs. For a stored reconciliation report, the default CLI can read Application status with `argocd-cli admin app get-reconcile-results "$report" --context "$ctx" --namespace "$ns"`. A fresh local comparison and Kubernetes-only API access require the full edition.

## Select the full edition

Use the user's existing full installation if available. When the task calls for setting up the full edition, handle the following steps. The public npm default and the full native package both provide an executable named `argocd-cli`. A separate npm prefix lets the user keep both.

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
- For a fresh comparison, choose a new report path and run `"$full" admin app get-reconcile-results "$report" --context "$ctx" --namespace "$ns" --refresh`. Read the report, identify the requested Application and summarize its sync status, health and conditions. The comparison does not deploy resources or sync the Application.
