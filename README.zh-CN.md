# argocd-cli

[English](README.md)

支持命名 profile 的原生 Argo CD 客户端，包含 Argo CD v3.5.0 的 169 个官方命令路径和英文 Agent Skill。CLI 直接调用 REST、gRPC、gRPC-Web 或 Kubernetes API。在服务器上使用已有 Argo CD 部署时，只需安装默认客户端。

## 快速开始

在 macOS 或 Linux 上可通过 [Homebrew](https://github.com/cognelis/homebrew-tools) 安装，包含 Bash、Zsh 和 Fish 补全。Homebrew 安装标准版。需要 `--core` 时请使用下方的完整版压缩包。

```sh
brew install cognelis/tools/argocd-cli
argocd-cli --version
```

也可以通过 npm 安装，需要 Node.js 22.15 或更高版本。

```sh
npm install --global @cognelis/argocd-cli
argocd-cli version
```

将示例地址替换为自己的服务地址，在提示中输入 `test` profile 的 token。验证成功后，列出该环境的应用。

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile test app list -o json
```

`version` 离线显示已安装的 argocd-cli 包版本。`--version` 只输出版本号，`version --client` 查看所兼容的 Argo CD 客户端版本，`--profile NAME version --upstream` 查看 Argo CD 客户端和服务端版本。

### 脚本速查

| 命令 | 脚本读取的结果 |
| --- | --- |
| `argocd-cli --version` | 仅包版本号。 |
| `argocd-cli version --json` | 包版本号在 `.data.version`。 |
| `argocd-cli profile list --json`、`argocd-cli config show --json` | 空配置的 `.data.current` 为 `null`，`.data.profiles` 为 `[]`。 |
| `argocd-cli skills status --json` | 逐项读取 `.data[].status`。检查成功返回 0，其中仍可有 `missing` 项。 |

管理命令遇到用法错误返回 2，缺少 profile 或已保存的配置无效时返回 3。

## 安装

公共 npm 包按系统和 CPU 从 GitHub Releases 下载原生包，并按包内固定的 SHA-256 校验。禁用安装脚本时会在首次运行时下载，之后本地命令可离线运行。

如需离线安装，从本项目的 GitHub Releases 下载与系统、CPU 匹配的原生 npm 压缩包和 `SHA256SUMS`。核对校验和后运行以下命令。包内含原生二进制、两份插件清单及完整 Skill。

```sh
npm install --global ./argocd-cli-0.7.0-darwin-arm64.tgz
argocd-cli --version
```

只有使用 Kubernetes 凭据运行本地 Argo CD 服务（`--core`），或使用 `admin app get-reconcile-results --refresh` 在本地重新计算应用状态时，才需要完整包。此时选择同一发行版的 `argocd-cli-core-0.7.0-darwin-arm64.tgz`（按平台替换后缀），用上面的 npm 命令安装。两个包提供同名可执行文件，任选其一。默认包的 `admin dashboard` 将已部署的 UI 转发到本机并保留原有登录；完整包使用所选 Kubernetes 身份在本机提供 UI。两种模式都只监听回环地址。

发布流程面向 macOS、Linux 的 x64 和 ARM64。源码构建需要 Go 1.26.4、Git、Make、Python 3.9+、Node 24 和 pnpm 10.28.1。脚本固定上游 Git 提交，按锁文件构建 UI。

首次源码构建将编译好的上游 UI 存入 `.build/ui-cache/`。相同上游版本的后续构建直接复用，省去前端依赖安装和编译。安装离线 npm 包只需要 npm 和匹配的平台。

```sh
python3 scripts/build.py
python3 scripts/package.py dist/argocd-cli
```

## 连接与切换

在 macOS 上，运行 `argocd-cli config set credential-store security --migrate` 可通过系统的 `/usr/bin/security` 访问钥匙串，减少升级后的重复授权。不加 `--migrate` 时只改变新 profile 的默认值。加上该选项后，`keychain` 与 `security` 之间的切换会保留原条目，复制数量为 0。文件中的 profile 会复制并验证。首次访问或大配置需要原生接口写入时，系统可能请求授权。安排后台任务前，建议先在终端验证访问。

在 macOS 上无人值守运行时，可设置 `ARGOCD_CLI_KEYCHAIN_NO_UI=1`。如果钥匙串需要人工授权，命令会直接返回错误。此模式仅使用进程内原生接口，无法沿用系统工具的授权。

如需添加第二个环境，再切回上面创建的 `test`，可运行以下命令。

```sh
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test auth check
argocd-cli profile use test
```

交互初始化隐藏 token，支持选择补全语言和 Skill 安装目标。脚本可从凭据管理器通过管道输入 token，传入 `--token-stdin --language zh --skill-target both`。身份验证通过后保存并选中 profile。更新已有项时加 `--replace`，私有 CA 用 `--server-crt PATH` 指定。若 Skill 安装失败，已验证的连接会保留，错误信息给出重试命令。

本地账号可以配置一次，让 CLI 自动续期。将 `$ARGOCD_USERNAME` 换成你的 Argo CD 用户名。已有 profile 直接执行第二条，在本机提示符输入密码。

```sh
argocd-cli profile add test --url https://test.example.org
argocd-cli --profile test auth set-password --username "$ARGOCD_USERNAME"
argocd-cli --profile test auth status
```

`autoRenew: true` 表示已启用。密码保存在该 profile 的凭据后端，默认是系统钥匙串。CLI 在下次访问服务端时用已保存的密码换取新会话，服务端仍决定每个会话的有效期。使用私有 CA 时给 `set-password` 加 `--server-crt PATH`。密码轮换后重新执行 `set-password`。脚本可由凭据管理器向 `--password-stdin` 提供密码。

SSO 使用 `--profile NAME login cd.example.org --sso`。临时密码登录使用 `--profile NAME login cd.example.org`，通过 `auth login` 手动续期。`auth check` 验证服务端身份。`auth logout` 清除该 profile 的密码及 token。`auth set-token --token-stdin` 验证成功后切换为 token 认证。`profile use NAME` 选择默认项。`--config-file PATH` 选择产品配置，`--config PATH` 选择原生 Argo CD 配置。

### 连接诊断

运行 `argocd-cli doctor --no-update-check --json` 可跳过 GitHub 版本查询。检查失败时，`--out-file report.json` 仍会用诊断报告替换原文件，stdout 为空。脚本应检查退出码，并从报告读取 `.data.ok` 和 `.data.checks`。

## 凭据与输出

长凭据可粘贴到隐藏输入框，也可通过 `--token-stdin` 或 `--password-stdin` 传入单行文本。64 KiB 上限不计末尾的 LF 或 CRLF。

新 profile 默认使用 macOS 钥匙串或 Linux Secret Service。无桌面环境时可执行 `config set credential-store file --allow-plaintext`，明确选择私有明文文件。已有 profile 继续使用原后端。运行 `config set credential-store keychain --migrate` 可复制并读回验证，切换全部引用后再清理旧副本。如果清理未完成，可重复同一命令。删除当前 profile 后清空默认选择。

管理命令在终端里默认显示表格和带标签的字段，管道中默认输出含 `schemaVersion`、`command`、`data`、`meta` 的 JSON。用 `-o table` 或 `-o text` 可在管道中保留可读格式，`--json` 强制输出 JSON，`--raw` 仅输出数据。`--out-file PATH` 按所选格式原子导出。`doctor` 在诊断失败时也输出结果。`profile add` 和 `profile remove` 支持离线 `--dry-run`。官方命令保留上游参数和输出。身份检查可用 `--timeout-seconds N` 设置时限。

管理命令的 `--out-file` 只接受普通文件路径。请避开 profile 存储目录、两份配置及其锁文件。`app wait` 的每个包含条件都需要匹配到资源，建议用 `--timeout` 限制等待时间。如果服务端率先超时，CLI 会在剩余时间内重连。达到等待上限时，CLI 会输出最后一次读取到的应用状态。`app get` 刷新超时后会先向 stderr 发出警告，再读取缓存。

用 `app list --health-status Degraded,Progressing --sync-status OutOfSync -o name` 查找异常部署。同一筛选项中的多个状态满足任一即可，不同筛选项须同时满足。缺失的状态按 `Unknown` 处理。`--repo` 和 `--path` 默认只检查第一个来源。用 `app list --any-source --repo https://git.example.com/config --path prod` 匹配多源应用中的任一来源，仓库和路径必须属于同一个来源。宽表显示首个命中的来源，JSON 和 YAML 保留全部来源。

CLI 优先使用 Argo CD 的 REST API。只开放 RPC 的入口会使用原生 HTTP/2 gRPC 或 gRPC-Web。三种方式都能用同一个 profile 的 token 验证身份。自动选择成功时保持静默；需要指定 gRPC-Web 时可以传 `--grpc-web`。

## Shell 自动补全

要让新开的 zsh 都能用 Tab 补全，先把脚本保存到自己的补全目录：

```zsh
mkdir -p ~/.zsh/completions && argocd-cli completion zsh --out-file ~/.zsh/completions/_argocd-cli
```

如果这个目录还没加入 `fpath`，在 `${ZDOTDIR:-$HOME}/.zshrc` 里加入下面这行，放在已有的 `compinit` 或调用它的框架之前：

```zsh
fpath=(~/.zsh/completions $fpath)
```

如果启动文件还没有初始化补全，就在下一行加上 `autoload -Uz compinit && compinit`。新开 zsh，输入 `argocd-cli profile li` 再按 Tab，应补全为 `list`。如果缓存漏掉了新脚本，在这个终端运行一次 `autoload -Uz compinit && compinit` 即可刷新。升级 CLI 后重新执行生成脚本的命令。

只想在当前 zsh 临时使用时，执行 `autoload -Uz compinit && compinit`，再执行 `source <(argocd-cli completion zsh)`。也支持为 bash、fish、powershell 和 elvish 生成脚本。运行 `argocd-cli config set language zh` 或把 `zh` 换成 `en`，可切换常用补全项的说明语言。

## 高级操作

通知管理支持读取指定 Kubernetes 命名空间或本地清单。用 `admin notifications trigger run` 验证条件，用 `template notify` 的默认控制台目标预览消息。

使用 `--port-forward-namespace NAMESPACE --kube-context CONTEXT` 可通过 Kubernetes 隧道访问 API。CLI 使用所选 Kubernetes 上下文建立连接，再用所选 Argo CD profile 认证。`admin cluster stats` 和 `admin cluster shards` 从 Redis 读取控制器缓存。

集群命名空间管理、kubeconfig 导出、项目 RBAC 更新和初始密码操作直接使用所选 Kubernetes 上下文。应用、项目和仓库清单可离线生成。单源和多源应用的创建、参数设置和移除直接使用原生客户端。`app manifests` 可读取实际资源或期望清单。使用 `--local` 时从本地仓库读取文件，Helm 和 Kustomize 项目会调用本机对应的渲染工具。

只读比较期望与实际状态，用 `app diff APP`。运行 `app sync APP --preview-changes` 时，有差异会提示确认，确认后提交同步。加上 `--assumeYes` 会跳过询问并提交同步。普通比较支持 REST。显式要求服务端计算差异或上传本地文件生成清单时，客户端使用 gRPC 或 gRPC-Web，因为 Argo CD 的 REST 网关无法完整传递这些请求。

`admin export -o backup.yaml` 会写入仅当前用户可读写的备份文件，可用 `admin import backup.yaml --dry-run` 预览恢复。检查 RBAC 时，给 `admin settings rbac can` 传 `--policy-file` 可离线读取策略，传 `--namespace` 会读取 Kubernetes ConfigMap。静默模式允许时退出码为 0，拒绝时为 1。

用 `admin settings validate --argocd-cm-path FILE` 检查本地配置。`resource-overrides` 可以对清单计算健康状态、查看忽略的字段和预览资源操作。加 `--load-cluster-settings` 可从 Kubernetes 读取配置。

## Agent Skill

默认安装到共享目录 `~/.agents/skills/` 和 Claude Code 的 `~/.claude/skills/`。`all` 与 `both` 都只选这两处。设置 `CLAUDE_CONFIG_DIR` 后，Claude 副本改用该目录下的 `skills/`。`skill` 和 `skills` 两种命令写法都可用。

```sh
argocd-cli skills targets
argocd-cli skills install --target agents --dry-run
argocd-cli skills install --target agents
argocd-cli skills install --target trae-cn
argocd-cli skills install --dir "$PWD/.agents/skills"
argocd-cli skills status --dir "$PWD/.agents/skills" --check --json
```

在 CI 中加上 `--check`。所有选中的 Skill 都是 `current` 时返回 0。只要有一项缺失、内容不同或不可读，就返回 1 并保留完整报告。省略该选项时，检查完成仍返回 0。状态检查、安装和预览的报告请保存到托管文件之外。

- `agents`、`codex`、`cursor`、`gemini`、`copilot`、`opencode`、`kimi` 和 `qwen` 等名称共用一个目录。其他读取该目录的本地 Agent 也能看到这些文件。`skills targets` 列出每个名称和解析后的根目录，不检测客户端是否已安装。
- `claude`、`antigravity`、`trae`、`trae-cn`、`codebuddy`、`hermes`、`qoder`、`windsurf` 各用专属目录。按需指定，避免在同一客户端中重复加载。
- `--dir ROOT` 只写指定根目录下的 `<Skill 名>/`，可以使用相对路径。不要同时传 `--target`。检查或更新自定义目录时需再次指定该路径。
- `skills install --dry-run` 只比较文件，JSON 命令名为 `skills.plan`。确认差异后，去掉 `--dry-run` 执行安装。安装会替换有改动的托管文件，保留额外文件。`current` 只说明内容匹配，更新后请重新加载 Agent。

### 迁移旧版 Codex 目录

已有 `~/.codex/skills/argocd-cli` 时，旧的 `codex` 和默认命令继续原位维护该副本。要让多个 Agent 共用它，先运行 `argocd-cli skills migrate --dry-run`，确认后再运行 `argocd-cli skills migrate`。迁移会核对完整目录和文件哈希，把当前随包内容安装到共享目录，并将旧目录完整备份到 `~/.codex/argocd-cli-backup-*/argocd-cli`。回执的 `backup` 给出备份位置，重跑返回 `no-legacy`。

若两处已共存，先用 `skills status` 查看两个路径。来源不明、文件有改动、缺失、多余或含链接时，迁移会停止。请先在扫描目录之外备份并人工合并定制。显式指定非默认 `CODEX_HOME` 时，`codex` 仍使用其 `skills/`，迁移命令拒绝操作。`agents` 始终指向共享根目录。

### 使用指南

安装 CLI 后，可以让 Agent 执行 `argocd-cli skills install --target codex`（Claude Code 用 `--target claude`）。对 Agent 说「Argo 帮助」可查看两个例子。说「查一下 test 的 payments」开始只读排查，接着说「重算一下」会对同一应用生成新的比较报告。从 0.2.1 起支持用 `--application NAME` 生成单应用报告，没有标签的应用也可以精确重算。Agent 会处理完整版安装，无法确定目标时再询问 Kubernetes context 或命名空间。[Kubernetes 访问与本地重算指南](skills/argocd-cli/references/kubernetes.md)

`skills show` 显示英文指南。`skills install --target NAME` 安装指南及参考文件。`skills status` 先显示随包版本，再按安装目标各列一行，显示状态、与随包内容一致的文件数和目录。`changedFiles`、`missingFiles` 和 `unreadableFiles` 分别列出变动、缺失和不可读文件的相对路径。`skills status --json` 包含全部托管文件。详见[凭据参考](skills/argocd-cli/references/profiles.md)和[验收与发布流程](CONTRIBUTING.md)。

应用运维指南覆盖线上版本核对、跨环境发布、回滚目标选择，以及从异常资源定位到 Pod 和容器日志。[发布与回滚](skills/argocd-cli/references/releases.md) · [应用排障](skills/argocd-cli/references/triage.md)

## 许可证

本项目的原创代码和文档采用 [MIT 许可证](LICENSE)。上游代码及第三方组件保留各自原有的许可和版权声明。

Argo CD、GitOps Engine 和 UI 保留原有的 Apache-2.0 许可。详见[第三方许可声明](THIRD_PARTY_NOTICES.md)。
