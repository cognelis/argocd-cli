# argocd-cli

[English](README.md)

支持多 profile 的原生 Argo CD v3.5.0 客户端，随包提供英文 Agent Skill。官方命令直接在进程内运行，包括交互、流式和直连 Kubernetes 的操作。

## 安装

使用 Node.js 22.15 或更高版本从公共 npm 安装。小型 npm 包按系统和 CPU 从 GitHub Releases 下载一个原生包，并按包内固定的 SHA-256 校验。禁用安装脚本时会在首次运行时下载，之后可以离线使用。

```sh
npm install --global @cognelis/argocd-cli
argocd-cli --version
```

如需离线安装，从本项目的 GitHub Releases 下载与系统、CPU 匹配的原生 npm 压缩包和 `SHA256SUMS`。核对校验和后运行以下命令。包内含原生二进制、两份插件清单及完整 Skill。

```sh
npm install --global ./argocd-cli-0.1.1-darwin-arm64.tgz
argocd-cli --version
```

发布流程面向 macOS、Linux 的 x64 和 ARM64。源码构建需要 Go 1.26.4、Git、Make、Python 3.9+、Node 24 和 pnpm 10.28.1。脚本固定上游 Git 提交，按锁文件构建 UI。

首次源码构建将编译好的上游 UI 存入 `.build/ui-cache/`。相同上游版本的后续构建直接复用，省去前端依赖安装和编译。安装离线 npm 包只需要 npm 和匹配的平台。

```sh
python3 scripts/build.py
python3 scripts/package.py dist/argocd-cli
```

## 连接与切换

```sh
argocd-cli --profile test init --url https://test.example.org
argocd-cli --profile prod init --url https://prod.example.org
argocd-cli --profile test auth check
argocd-cli --profile test app list -o json
argocd-cli profile use test
```

交互初始化隐藏 token，支持选择补全语言和 Skill 安装目标。脚本可从凭据管理器通过管道输入 token，传入 `--token-stdin --language zh --skill-target both`。身份验证通过后保存并选中 profile。更新已有项时加 `--replace`，私有 CA 用 `--server-crt PATH` 指定。若 Skill 安装失败，已验证的连接会保留，错误信息给出重试命令。

密码或 SSO 登录先执行 `profile add NAME --url https://cd.example.org`，随后运行 `--profile NAME login cd.example.org`，SSO 加 `--sso`。`profile use NAME` 显式选择默认项。`auth login` 续期，`auth status` 检查本地有效期，`auth check` 验证服务端身份，`auth logout` 清除本地 token。轮换 token 使用 `--profile NAME auth set-token --token-stdin`。`--config-file PATH` 选择产品配置，`--config PATH` 选择原生 Argo CD 配置。

## 凭据与输出

新 profile 默认使用 macOS 钥匙串或 Linux Secret Service。无桌面环境时可执行 `config set credential-store file --allow-plaintext`，明确选择私有明文文件。已有 profile 继续使用原后端。运行 `config set credential-store keychain --migrate` 可复制并读回验证，切换全部引用后再清理旧副本。如果清理未完成，可重复同一命令。删除当前 profile 后清空默认选择。

管理命令在管道中默认输出含 `schemaVersion`、`command`、`data`、`meta` 的 JSON。`--raw` 只输出数据，`-o text` 使用文本，`--out-file PATH` 原子导出。`doctor` 在诊断失败时也输出结果。`profile add` 和 `profile remove` 支持离线 `--dry-run`。官方命令保留上游参数和输出。身份检查可用 `--timeout-seconds N` 设置时限。

## 补全与 Skill

支持 bash、zsh、fish、powershell、elvish。在 zsh 执行 `autoload -Uz compinit && compinit` 后可用 `source <(argocd-cli completion zsh)`，也可在执行 compinit 前把脚本存到 fpath 中的 `_argocd-cli`。通用命令与选项说明随 `config set language en|zh` 切换。

`skills show` 显示英文指南。`skills install --target codex|claude|both` 安装指南及参考文件。`skills status` 显示版本、目标目录和相对文件差异。详见[凭据参考](skills/argocd-cli/references/profiles.md)和[验收与发布流程](CONTRIBUTING.md)。
