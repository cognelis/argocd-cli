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

## 配置环境

为每个环境运行一次初始化，输入服务器地址和 API token。交互终端隐藏 token，脚本可通过 `--token-stdin` 传入。服务端验证成功后保存并激活该 profile。

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test app list -o json
argocd-cli profile use test
```

首次连接新环境可用 `profile add NAME --url https://cd.example.org`，然后运行 `--profile NAME login cd.example.org`，需要 SSO 时加 `--sso`。已有服务端签发的 API token 时，可以从凭据管理器通过管道传给 `argocd-cli --profile NAME auth set-token --token-stdin`，再用同一 profile 运行 `auth check`。服务端决定凭据的有效期和权限。当前草稿用 Unix 0600 私有文件保存凭据。

`profile list`、`profile show`、`config show` 和 `auth status` 返回本地元数据，支持通用 JSON 信封、`--raw` 和 `--out-file`。官方子命令保留原来的输出参数。`profile remove NAME` 删除本地副本，删除当前 profile 后清空默认选择。

## 当前进度

工程处于初始化阶段。已在 macOS 官方 v3.5.0 上提取兼容性基线并运行离线测试，派生二进制还需完成首次构建和验收。初始化中的语言与 Skill 选择、钥匙串迁移、五种 shell 双语补全和 npm 分发仍待对齐。参见[贡献说明](CONTRIBUTING.md)。
