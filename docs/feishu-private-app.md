# 飞书应用与私有阅读

每位 LoopForge 用户绑定一个独占的飞书企业自建应用。绑定一次，所有项目自动生效，后来新建和加入的项目也一样。同一个 App ID 在同一套 LoopForge 数据库中只能归一个账号。停用应用不会释放 App ID。此约束只涵盖本部署中的飞书私有阅读、分析和私有定时任务，不能阻止外部工具或另一个独立部署使用同一份 Secret。

## 绑定与使用

1. 在[飞书开发者后台](https://open.feishu.cn/app)打开本人独占的企业自建应用，查看「凭证与基础信息」。请勿把 Secret 写进对话、项目变量或代码仓库。
2. 登录 LoopForge，在「设置 → 个人配置 → 飞书应用」输入该应用的 App ID 和 App Secret。先测试连接，再保存。五分钟内须在同一登录会话完成保存。已保存的 Secret 不会再次显示。未保存的临时密文到期后由后台每分钟清理一次。
3. 在工作台粘贴一条 HTTPS 飞书链接，或从「我的知识库」进入阅读。用自己的应用浏览已获授权的知识空间和节点。目录权限缺失时仍可直接尝试普通云文档链接。
4. 查看正文和表格。图片和附件按需预览或下载。文件读取凭证十分钟有效，超时后重新读取原文。部分内容无权访问、格式不支持或达到读取上限时，查看分项提示。
5. 更新密钥时保持 App ID 不变，测试成功后再替换。停用后所有项目停止新的读取。密钥更新、停用或重新启用都会使旧文件读取凭证失效。已下载到本人设备的副本无法收回。

受支持的链接示例为 `https://example.feishu.cn/docx/<token>`、`https://example.feishu.cn/wiki/<token>` 和 `https://example.feishu.cn/sheets/<token>?sheet=<id>&range=A1:D50`。仅处理中国大陆版飞书域名上的已支持链接。文档中的普通外链不会被自动跟踪。

## 现有权限决定结果

连接测试仅验证企业自建应用凭据。后端以该应用的 `tenant_access_token` 调用固定的只读接口，不使用个人 OAuth，也不更改飞书权限、协作者或分享范围。个人账号能打开某份文档，不代表应用也能。反之，若应用被授予了更大的访问范围，它可以读到个人账号不可见的内容。管理员需要确保应用的资源范围适合使用人。

| 操作 | 用于排查的权限 | 权限缺失时 |
|---|---|---|
| 新版文档和原生表格 | `docx:document:readonly` | 无法读取正文 |
| Wiki 节点 | `wiki:node:read` 或 `wiki:wiki:readonly` | 无法将 Wiki 链接解析为真实文档或表格 |
| 知识空间与目录 | 对应列表接口允许的应用权限，如 `wiki:wiki:readonly` | 不自动改用别的连接器 |
| 图片和附件 | `docs:permission.member:auth` 和 `docs:document.media:download` | 无法验证导出资格或禁止导出时跳过素材，保留允许读取的正文 |
| 电子表格 | `sheets:spreadsheet:read` | 提示无法读取该表 |

无需为绑定申请整张表中的权限。知识空间、文档和独立表格还必须允许应用访问。仅访问已验证的嵌入素材，不扩展为抓取整个知识空间。多维表格、第三方嵌入和独立 OCR 暂不支持。私有分析可以提取部分格式的附件文字。

## 部署与升级

飞书功能随平台一次部署。腾讯云部署当前分支时，在仓库根目录运行 `./start.sh dev`。服务端需要能访问 `https://open.feishu.cn` 和使用者选择的模型服务。预览、私有分析和定时任务均无需单独配置执行环境。

- 新安装沿用[平台部署流程](deployment.md#private-feishu-documents)。已有数据库升级前备份数据库和加密密钥，按顺序应用尚未执行的 [057 应用绑定](../migrations/057_feishu_app_bindings.sql)、[058 私有任务](../migrations/058_feishu_private_loops.sql)、[059 操作记录](../migrations/059_feishu_audit_events.sql)。前后端同步升级，避免混用仍能写入旧连接器的实例。
- 安装脚本会生成 `AGENTFLOW_CREDENTIAL_KEYS`。所有 API 实例应使用同一组密钥。第一把加密新数据，轮换时保留解密存量数据所需的旧密钥。生产环境使用 HTTPS，反向代理保留原始 Host 和 Origin。
- 旧飞书连接器保留本人查看名称和删除入口。多人共用过 App ID 时，先核对归属，再分别绑定独占应用。旧密钥、角色和 LOOP 不会自动获得新授权。旧版绑定沙箱的私有定时计划失效，须由本人重新确认后新建。

## 私有分析与操作记录

在可用的项目对话中粘贴链接，按 Enter 预览。发起「私有分析」时，平台才向本人选定的个人模型发送问题和资料。图片、附件及工作区代码均须手动选择。仅选取代码时使用现有工作区文件接口，远程工作区需要原有 Runner 可用。详见[私有分析与定时任务](feishu-private-analysis.md)。

在「个人配置 → 飞书应用 → 近期操作」查看本人的操作状态、阶段与追踪号。最多展示最近 30 天内的 50 条记录。应用、资源和项目以摘要标识，审计记录不含问题、链接原文、模型输出或凭据。

## 后端约定

`/api/me/feishu-app` 仅接受有效的浏览器登录。GET 获取脱敏状态，其余请求须使用同源 JSON，并携带上次 GET 返回的 `ownerUserId`。后端从签名会话确定凭据所有者，客户端的 ID 只用于识别过期页面。禁止通过 Bearer token 或项目角色改选应用。

| 方法 | 子路径 | 其他参数 |
|---|---|---|
| GET | 根路径 | 返回 `configured`、`enabled`、`ownerUserId`、`appId`、`version`、`updatedAt` |
| POST | `/test` | `appId`、`appSecret`、`version`，首次版本为 0。连接成功才返回随机的短期 `ticket` |
| PUT | 根路径 | `ticket`，首次启用 |
| POST | `/rotate` | `ticket`，原子更新同一应用的密钥 |
| POST | `/enable` 或 `/disable` | `version`，冲突时重新加载状态 |
| POST | `/catalog` | `version` 和可选的 `spaceId`、`parent`、`cursor`，一次只列一页 |
| POST | `/read` | `version`、`url`，返回正文、标题、分项状态和可用素材的私有引用 |
| POST | `/media` | `url`、`version`、`index`、`mediaRef`。每次重新核对当前身份、原文与导出权限，拒绝直接传入素材 token |
| GET | `/audit` | 本人近期操作，按时间倒序 |
| POST | `/analyze` | `version`、`url`、`question`、`projectId`、`model`。选取素材时传 `includeMedia: true`。仅选取工作区代码时一并传 `workspaceRunId` 和 `paths` |
| GET | `/loops` | 本人任务，列表不含分析结果 |
| POST | `/loops` | `version`、`url`、`question`、`projectId`、`model`、`intervalMinutes` 和 `expiresAt`（RFC 3339），不接受素材、代码或收件人 |
| POST | `/loops/:id/result`、`/loops/:id/stop`、`/loops/:id/delete` | 检查本人身份，分别查看最新结果、停止任务或删除任务 |

分析和定时任务均不接受机器或沙箱参数。分析响应包括 `answer`、`model`、`requestId`、`partial` 和 `warnings`，不返回执行驱动。

正文默认最多 128 KiB，单个素材最多 20 MiB。一次文档读取最多发起 20 次子资源查询，达到限制后报告部分结果。目录按需翻页，每页最多 50 条。
