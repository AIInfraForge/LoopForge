# 飞书私有分析与执行机器部署

[应用绑定、现有飞书权限和接口](feishu-private-app.md)适用于所有项目。绑定只需一次，每个 LoopForge 用户独占自己的应用。切换项目、机器和沙箱都不改变应用身份。飞书仍按该应用已有的权限和资源可见范围决定访问结果。

## 使用入口

| 目的 | 操作 | 数据去向 |
|---|---|---|
| 读原文、看表格、下载图片或附件 | 工作台粘贴一条飞书链接后按 Enter，或从「我的知识库」进入 | 后端直读，返回本人浏览器，不调用模型 |
| 总结或提问 | 在可用的项目对话中，确认机器、沙箱和个人模型，点击「私有分析」或按 Ctrl/⌘ + Enter | 后端向选定的模型服务发送问题、文档标题、正文及当次勾选的资料。答案只显示在当前私有面板 |
| 定期检查同一链接 | 个人配置的飞书应用页，或知识库的飞书阅读面板，展开「私有定时 LOOP → 管理任务」 | 后端按固定计划调用该用户的个人模型。仅保留最新一次的加密结果，查看时重新核验 |
| 排查问题 | 「执行机器 → 飞书隔离检查」和「个人配置 → 飞书应用 → 近期操作」 | 探针不访问飞书或模型。操作记录只向本人展示最近 30 天内的 50 项，按事件 ID 定位分析请求 |

私有分析沿用当前项目上下文，不需要给项目配置飞书应用。个人对话、只读分享页不能发起分析。只允许用户本人配置的具体 API 模型，支持 OpenAI Responses、Chat Completions、Anthropic Messages 和 Gemini 等已适配协议。未选择可用的个人模型时仍可阅读原文。不会借用共享模型、执行机器上的登录、CodeBuddy、Cursor 或自动选择其他模型。

每次分析是一次无工具的独立请求。文档里的命令和链接不会触发执行，结果不进入普通会话、共享 LOOP 或工作区。使用外部模型可能产生费用，数据留存由服务商决定。撤销会阻止后续读取及结果交付，已经发给模型或下载到本机的资料无法收回。

### 资料选择和限制

- 正文最多 128 KiB，问题最多 16 KiB。支持的入口包括 Docx、Wiki 和电子表格。大表建议用明确的工作表和区域链接。只有已读到的内容会参与分析。
- 图片和附件默认关闭。勾选后逐项校验导出权限，最多尝试 10 项，单项 4 MiB、合计 8 MiB，图片最多 4 张。支持常见 JPEG、PNG、GIF 和 WebP 图片，解码后重编码，动图只取首帧。需选择支持视觉输入的模型。
- 提取 UTF-8 文本、Markdown、CSV、TSV、JSON、日志和 DOCX 正文，不运行脚本、宏或外链。不支持的 PDF、复杂嵌入等会提示跳过，可以继续在原文页按权限下载。
- 代码须逐次指定当前项目、当前机器工作区内的相对路径。最多 5 个源文件，合计 128 KiB。拒绝敏感路径、隐藏目录和越界访问。请先核对文件内是否含有不应发送给模型的信息。
- 定时任务只使用指定链接的正文和固定问题，不读附件或工作区。首次任务在创建后尽快执行，后续间隔从上次完成起算，范围为 15 分钟至 7 天。到期时间必须超过一个周期，最长 90 天，每人最多保留 20 条任务。任务独立于浏览器登录，退出登录后仍会按计划执行。可停止或删除，修改配置需重新创建。
- 查看定时结果时再次读取原文并比对摘要。内容变化或权限丢失后旧结果无法查看。应用版本、个人模型地址或密钥、项目访问权、执行机器身份变化会使原任务授权失效。运行中机器断线或发生切换时，本次分析失败。

## 部署顺序

1. 备份数据库和加密密钥。按仓库升级流程手工应用 [057](../migrations/057_feishu_app_bindings.sql)、[058](../migrations/058_feishu_private_loops.sql)、[059](../migrations/059_feishu_audit_events.sql) 中尚未应用的迁移。每个 API 实例使用一致的 `AGENTFLOW_CREDENTIAL_KEYS`，保留历史解密密钥。
2. 一起升级 API、控制台、工作台前端和个人 Runner。确保后端能访问飞书开放平台和配置的模型服务。定时任务在开启后台服务的 API 实例上调度。
3. 在实际执行机器按下列方式部署受管程序。选择 LoopForge 云端时配置平台服务，选择个人执行机器时配置该 Runner 服务。不要将部署变量写入项目环境、普通会话启动参数或用户的 lark-cli 配置。
4. 重启相应服务，进入「执行机器」检查所需模式。Docker 和系统轻量隔离可分别部署，未配置的一项会显示不可用。失败时不会降级为宿主执行。探针通过仅代表程序可以隔离运行，飞书文档权限和模型配置要分开验证。

### Docker

在与执行机器相同的 Docker 引擎上，使用仓库 `go.mod` 指定的 Go 版本和对应 CPU 架构构建。默认使用本机架构，可用 `GOARCH=arm64` 或 `GOARCH=amd64` 指定。

```sh
scripts/build-feishu-cli.sh docker
```

把输出的 `LOOPFORGE_LARK_DOCKER_IMAGE=sha256:…` 写入平台 Compose 的部署环境文件或 Runner 服务环境。也可预先分发镜像后设置 `仓库地址@sha256:…`。镜像必须已在实际引擎中，标签和运行时拉取均被拒绝。更换程序后同步更新固定摘要。

构建上下文只包含静态程序和 [Dockerfile](../deploy/feishu-cli.Dockerfile)。容器使用 Linux、只读根目录、非特权用户、无网络、无宿主挂载、无容器日志。创建后检查实际 Docker 参数，完成后删除。宿主服务需要受信任的 Docker 客户端和本地引擎，Unix 使用 `/var/run/docker.sock`，Windows 使用 Docker Desktop Linux 容器和本地 `docker_engine` 命名管道。不要把 Docker 套接字挂进受管容器。

### Linux 和 macOS 系统轻量隔离

```sh
scripts/build-feishu-cli.sh native ./dist/feishu
sudo install -d -m 0755 /opt/loopforge/bin
sudo install -m 0555 ./dist/feishu/lark-cli /opt/loopforge/bin/lark-cli
```

服务配置中设置 `LOOPFORGE_LARK_CLI_PATH=/opt/loopforge/bin/lark-cli`，将脚本输出的 64 位十六进制摘要填入 `LOOPFORGE_LARK_CLI_SHA256`。如另行签名，用签名后最终文件的 SHA-256。安装路径不得包含符号链接，目录不可由其他普通账号写入。构建脚本拒绝覆盖已有产物，升级时请选择新的输出目录。

- Linux 需要 `/usr/bin/bwrap`，支持用户和网络命名空间、密封内存文件、`--disable-userns` 与 `--ro-bind-data`。运行时只绑定已复核摘要的只读程序副本。若平台自身位于普通容器中，通常应选 Docker。
- macOS 使用非 root 身份运行 Runner，程序和所有父目录由 root 持有。需要系统提供的 `/usr/bin/sandbox-exec`。专用策略仅放行程序和必要系统库，拒绝网络、Mach 服务、钥匙串和用户目录。系统版本不兼容时停止。无需卸载或退出用户自己的 lark-cli。

### Windows 系统轻量隔离

在 Bash 环境下执行 `GOOS=windows GOARCH=amd64 scripts/build-feishu-cli.sh native ./dist/feishu-win`，ARM64 设备改用 `GOARCH=arm64`。产物需要由部署方完成受信任的 Authenticode 签名。将签名文件安装在本地 NTFS 的 `%ProgramFiles%\LoopForge\bin\lark-cli.exe`。安装目录和文件只允许管理员、SYSTEM 或受信任安装服务修改，禁止路径重解析和文件硬链接。

使用 Windows 11 专用的非管理员服务账号，在会话 0 运行 Runner。账号需要加载自己的用户配置文件，不属于 Docker 用户组，不复用桌面登录。把实际绝对路径写入 `LOOPFORGE_LARK_CLI_PATH`，用 `(Get-FileHash -Algorithm SHA256 $path).Hash` 计算签名后的 `LOOPFORGE_LARK_CLI_SHA256`。该模式为每次调用建立独立的受限 AppContainer，禁止网络能力，并使用 Job Object 限制子进程。不会启用通用 Windows 原生工作区或桌面终端。

### 远程 Runner 和证书

仅允许本人未共享、在线且具有当前登录凭据的 Runner。使用直连 WSS，TLS 至少 1.2。只在未配置客户端 CA 时允许无代理的本机回环直连。反向代理转发的明文、转发头或跨实例中继都不能证明 TLS 身份。多实例部署需将该用户的分析请求或定时任务分配到持有该 Runner 控制连接的 API 实例，否则拒绝执行。

对远程部署建议启用双向 TLS。平台原生 HTTPS 使用 `--tls-cert` 和 `--tls-key`，并在各 API 实例将 `LOOPFORGE_FEISHU_RUNNER_CA` 设为客户端 CA 的 PEM 文件绝对路径。Runner 设置 `LOOPFORGE_FEISHU_RUNNER_CERT` 和 `LOOPFORGE_FEISHU_RUNNER_KEY`，分别指向证书链和私钥文件。使用常规文件，Unix 私钥权限建议 `0600`。客户端证书须适用于客户端认证，唯一 URI SAN 为 `urn:loopforge:runner:<实际 Runner ID>`。轮换后重启服务并重连。

服务端配置 CA 后，缺失证书、过期、错误签发者、身份不匹配及回环明文均不能执行远程飞书操作。普通浏览器和其他 Runner 操作不要求这张证书。信任边界包含平台、执行机器的系统管理员及受信 Runner，签名应答不能独立证明远程机器未被篡改。

## 受管命令和验收

程序是仓库内的[单用途实现](../cmd/loopforge-lark-cli/main.go)，只支持 `docs +fetch --as bot`。它不安装或查找用户电脑上的官方通用 CLI，也不支持任意命令、配置或个人登录。后端将用户、登录会话或定时任务、应用版本、项目、选定模型、机器与资源范围绑定到 45 秒一次性许可。隔离进程通过匿名管道收到摘要及本次签名材料，返回固定只读请求。后端验签并消费许可，再调用飞书和模型。链接、正文、应用密钥、飞书访问令牌和模型密钥均不经过该进程。指定远程项目文件时，后端通过同一台机器受认证的工作区接口单独读取所选文件。

验收时先在测试环境用下列命令运行真实隔离，配置相应的部署变量。只部署一种模式时将 `native,docker` 改为单个模式。测试使用模拟飞书和本地模型服务。

```sh
LOOPFORGE_TEST_ANALYSIS_BOX=native,docker go test -count=1 ./internal/httpapi -run '^TestFeishuAnalyzeRealSandbox$'
LOOPFORGE_TEST_LARK_MODE=docker go test -count=1 ./internal/feishubox ./internal/runner -run 'TestDeploymentProbeAndLease|TestFeishuRunnerLiveIsolation'
```

上线前还需在目标机器上检查两个使用不同独占应用的账号、一份只允许其中一个应用读取的文档和一份禁止导出的附件。分别验证切换项目、切换账号、停用、断线、过期证书、并发定时任务与结果撤销。使用经批准的测试资料和模型，避免将生产凭据、正文或带令牌的链接写入日志。
