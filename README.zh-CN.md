# argocd-cli

[English](README.md)

独立的 Argo CD 多 profile 客户端。构建时把 profile 和 Skill 命令加入官方 v3.5.0 的 Go 命令树，生成单个原生二进制。应用管理、集群管理、管理员操作、交互式和流式命令均走上游实现。

## 构建与验收

需要 Python 3.9+、Git、Make、上游 go.mod 要求的 Go，以及上游 UI 构建所需的 Node、Corepack 和 Yarn。运行下列命令会拉取固定提交的源码和依赖。已有上游仓库时可以加 `--upstream /path/to/argo-cd`。

```sh
python3 scripts/build.py
./dist/argocd-cli --version
```

构建脚本在临时副本中运行 Go 回归、169 个官方命令路径的兼容性检查和隔离环境安装后入口测试。成功产物为 `dist/argocd-cli`，可放到 PATH 目录使用。

## 沿用已有登录

```sh
argocd context
argocd-cli profile import test --context <测试环境的完整-context-名>
argocd-cli profile import prod --context <生产环境的完整-context-名>
argocd-cli profile list
argocd-cli --profile test auth status
argocd-cli --profile test auth login
argocd-cli --profile test auth check
argocd-cli --profile test app list -o json
argocd-cli profile use test
argocd-cli skills install --target both
```

也可用 `argocd-cli --profile test init --context CONTEXT` 初始化新 profile。命令会先向服务端验证身份，再保存并激活。

导入只复制选中的 context、服务器和用户。每个 profile 有独立配置，后续续登写入该副本。`--profile` 只作用于当前命令，`profile use` 持久切换默认值。上游 `--config` 可以直接选择原生配置，`--config-file` 用于隔离产品注册表及其 profile。直接使用 Kubernetes 凭据的原生命令仍可用 `--kube-context` 指定集群。

首次连接新环境可用 `profile add NAME --url https://cd.example.org`，然后运行 `--profile NAME login cd.example.org`，需要 SSO 时加 `--sso`。已有服务端签发的 API token 时，可以从凭据管理器通过管道传给 `argocd-cli --profile NAME auth set-token --token-stdin`，再用同一 profile 运行 `auth check`。服务端决定凭据的有效期和权限。当前草稿用 Unix 0600 私有文件保存凭据。

`profile list`、`profile show`、`config show` 和 `auth status` 返回本地元数据，支持通用 JSON 信封、`--raw` 和 `--out-file`。官方子命令保留原来的输出参数。`profile remove NAME` 删除本地副本，删除当前 profile 后清空默认选择。

## 当前进度

工程处于初始化阶段。已在 macOS 官方 v3.5.0 上提取兼容性基线并运行离线测试，派生二进制还需完成首次构建和验收。初始化中的语言与 Skill 选择、钥匙串迁移、五种 shell 双语补全和 npm 分发仍待对齐。参见[贡献说明](CONTRIBUTING.md)。
