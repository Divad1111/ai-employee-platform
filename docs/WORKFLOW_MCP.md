# 工作流MCP

Control Plane 内嵌的「工作流 / 技能包 / 知识库」管理子系统，参考 `PersonalWorkMCP`（只读）用 Go 重写，按工作流控制读取范围，按员工和文档单独授予写入权限。

## 权限模型

1. **Admin RBAC**：`workflow.read` / `workflow.write` / `workflow.delete` / `workflow.grant`
2. **员工授权**：`employee_workflows` 中的工作流通过 `skills` / `knowledge` 引用控制读取范围（`knowledge` 支持 `*` 通配）。写入还需要 `employee_knowledge_writes` 中的逐文档授权。
3. **MCP 双鉴权**
   - `aiemcp_` 前缀 Token：手动签发的 `EMPLOYEE/READ` 保持只读。调度器签发的 `EMPLOYEE/EMPLOYEE_WORKFLOW` 支持逐文档检查。
   - Admin 会话 Bearer：写操作需 `workflow.write`

## 授予数字员工知识库写入权限

1. 管理员需要对目标员工有 `workflow.grant` 权限，并拥有全局 `workflow.write` 权限。
2. 打开「数字员工 → 员工详情 → 知识库授权」，勾选工作流已允许读取的目标文档，点击「保存授权」。取消勾选并保存即可撤权。工作流可读取整个目录时也必须逐篇授权。
3. 员工任务通过内置工作流 MCP 读取 `get_knowledge` 返回的最新版本，用原始 `path`、完整 Markdown `content` 和 `expected_version` 调用 `upsert_knowledge`。版本不符时，重新读取并合并变更。员工不能新建、改名或删除文档。MCP 绑定的工具限制仍然生效。
4. 每次写入都重新校验当前读取范围和写入授权。部署前签发的只读凭证需要重新调度才能使用新权限。
5. 在「授权记录」查看授权、撤权与文档变更。授予和撤销权限不会生成文档版本，点击「查看授权」可定位当前文档。恢复历史版本会把原正文与元数据写为新版本，保留后续追溯记录。

### 工作流或技能变更后

授权列表显示员工所有已授权工作流的 `knowledge` 声明覆盖的可读文档，按文档 ID、路径或目录前缀匹配。它不能证明某次任务实际读取了文档。修改技能正文、技能包里的链接或工作流步骤说明不会改变权限。若技能需要新文档，请在工作流的 `knowledge` 中显式声明。

每次打开授权页、保存授权和发起 MCP 请求时，服务端都会重新计算范围。已打开的页面需要刷新才能看到其他人刚保存的变更。新文档默认只读。当所有已授权工作流都不再覆盖某篇文档，写入会立即被拒绝。原有勾选仍会保留，若以后恢复相同文档的读取范围，原有写入授权也会重新生效。要永久撤权，请取消勾选并保存。

## 存储

PostgreSQL 为权威（migration `000009_workflow_mcp.sql`）：

- `workflows` / `skill_packages` / `skill_package_files` / `knowledge_docs` / `knowledge_chunks`
- `employee_workflows` / `mcp_tokens`
- `employee_knowledge_writes` / `employee_knowledge_events`（迁移 `000048_employee_knowledge_write.sql`，初始无写入授权）
- 知识检索：自定义 CJK bigram + ASCII 分词 → `to_tsvector('simple', ...)`（不依赖 zhparser）

无 DB 时回退内存 Store。

## 端点

| 类型 | 路径 |
|------|------|
| REST | `/api/workflow-mcp/*`、`/api/employees/{id}/workflows`、`/api/employees/{id}/mcp-tokens` |
| MCP JSON-RPC | `POST /mcp`（Streamable HTTP） |

MCP tools：`list/get/search/upsert/delete` 覆盖工作流、技能、知识；`check_local_skills` 接受客户端上报清单；`sync_skill(s)` 经 gRPC 下发到工作站。

## 运行时链路

1. Job 可带 `workflow_id`；Scheduler 校验授权，组装 `StartJobPayload`（工作流 YAML、技能包、指向 CP `/mcp` 的 MCPServerSpec）
2. Workstation 收到后：`skillsync` 落盘到 `~/.cursor/skills`，再 `session/new` 注入 `mcpServers`
3. 独立命令：`COMMAND_TYPE_SYNC_SKILLS`

## Admin Web

侧栏「工作流管理」`/workflows`：三 Tab（工作流 / 技能包 / 知识库）。员工详情：授权工作流、有效技能闭包、MCP Token 签发/吊销。

## 外部 MCP 身份凭证

在「MCP 服务与能力扩展管理」的身份凭证表单中选择认证方式与注入方式，再在员工详情中绑定对应服务和凭证。密钥保存在 SecretManager；`metadata` 仅存放非敏感的注入设置。

- `bearer`、`oauth`、`pat`：默认发送 `Authorization: Bearer <密钥>`。`oauth` 目前仅接收已取得的访问令牌，不自动登录或续期。
- `token`：发送 `Authorization: Token <密钥>`。
- `basic`：密钥填写 `用户名:密码`，运行时编码为 `Authorization: Basic <Base64>`。
- `api_key`：为兼容已有配置，未配置注入设置时仍使用 Bearer。需要 API Key 请求头时填写 `header_name`，如 `X-API-Key`，默认直接发送密钥原值。
- `metadata.header_prefix`：可指定其它认证前缀；显式空字符串表示不加前缀。
- STDIO 服务：选择环境变量注入并填写 `metadata.env_name`，密钥原值将传入该变量。此方式不能同时配置请求头。

例如，API Key 凭证的非敏感配置为：

```json
{"header_name":"X-API-Key","header_prefix":""}
```

调度时，绑定凭证会覆盖同名请求头（不区分大小写）或同名环境变量，其它配置保留。凭证必须处于 `active` 状态，且 `expires_at` 未到期、密钥可读取；校验失败会阻止任务下发并立即将任务标记为 `FAILED`，保存具体原因，不再自动重试。修正凭证后需提交新任务。员工忙、会话排队、工作站离线或资源不足属于正常等待条件，仍保留排队状态。自动续期暂未实现，需要手动更新密钥及有效期。此检查发生在任务下发前，不会主动撤销已运行会话中的上游凭证。

Cursor 通过 ACP `session/new.mcpServers` 接收配置，请求头和环境变量转换为 name/value 列表。Codex 通过 `thread/start.config.mcp_servers` 接收 HTTP 的 `http_headers` 或 STDIO 的 `command/args/env`，不会写入用户全局配置文件。Codex 不支持旧版 SSE 服务，需改为 Streamable HTTP。

## 导入

`POST /api/workflow-mcp/import`（multipart `file`）：上传 PersonalWorkMCP 的 `data/` zip（`workflows/*.yaml`、`skills/<name>/SKILL.md`、`knowledge/**/*.md`）。

## 导出给外部 MCP 客户端

所有登录用户均可在「MCP 服务 → 导出 MCP」或「个人设置 → 外部 MCP 授权」下载本人的配置。弹窗选择服务；第三方 HTTP / SSE 服务选择本人凭证、录入自己的访问 Key（可配置请求头名称及前缀），或明确选择不附加凭证。内置服务按当前用户分别签发有效期 90 天的 Token。

- 个人入口：`GET /api/me/mcp-export-options` 仅返回服务目录及本人凭证摘要；`POST /api/me/mcp-credentials` 强制将新凭证归属当前用户；`POST /api/me/mcp-export` 接收 `format`、`scope`、`collector_scope` 和 `servers: [{server_id, credential_id}]`。
- 不再要求用户拥有全局工作流管理权限，不从员工绑定或管理员的全局导出选择中推断身份；共享请求头、环境变量和其他人的凭证不会进入个人导出。空 credential_id 明确表示不附加凭证。无需认证的服务可直接使用；需要认证的服务须在客户端另行填写。
- 内置 WRITE 权限仍由管理员分别授予；第三方的权限由用户 Key 决定。沿用管理会话的 MFA 和浏览器来源校验。校验失败不签发新 Token。
- 本地 STDIO 服务和地址含查询参数的服务不能通过个人目录直接导出，以免带出命令参数或 URL 中的共享密钥；管理员需另行提供无共享密钥的客户端配置。Codex 不支持 SSE，可改选 JSON。
- 原 `POST /api/mcp-servers/export` 管理员全服务导出接口保留兼容，仍要求全局权限并校验凭证归属；页面使用上述个人导出接口。
- 「外部授权」可查看和吊销自己的 Token；列表不返回明文。JSON 可导入 Cursor，TOML 请合并至 `~/.codex/config.toml`，不要覆盖其它设置。

- 第三方凭证权限、有效期和吊销由原服务控制，不受内置 MCP 的只读/90 天/吊销设置约束。下载文件包含连接凭证，仅交给获授权的使用者。导出响应禁止缓存，审计只记录导出人、格式、范围、数量和 Token ID。
- 地址优先使用 `AIE_MCP_PUBLIC_URL`，其次 `AIE_PUBLIC_SERVER_URL + /mcp`，否则使用当前浏览器访问地址。Admin Nginx 和开发代理已转发 `/mcp`。原来注册的第三方 URL 不会自动改写：本机地址、内网地址及 STDIO 命令仍需确保在目标电脑可用。
- 全部注册服务均会导出，已停用服务带 JSON `disabled: true` / TOML `enabled = false`，并提示检查客户端启用状态。Codex 格式遇到 SSE 服务会明确报错，不静默漏项；可切回 JSON 或将服务迁移到 HTTP。

该导出提供现有服务的客户端连接配置，内置 MCP 仍由 Control Plane 的 `/mcp` 提供服务。

## 用户自行创建外部授权

普通用户在「个人设置 → 外部 MCP 授权」填写客户端名称，选择工作流、工作采集器或两者，选择 JSON 或 TOML，点击「创建凭证并下载配置」。该入口只导出本人的内置 MCP 连接，不导出第三方服务凭证；默认只读，无需全局工作流管理权限。当前外部 MCP 连接使用个人 Bearer Token；采集器内部的个人飞书 OAuth 是另一个授权流程。

- `GET /api/me/mcp-policy`：读取本人可签发的权限。
- `POST /api/me/mcp-tokens`：请求 `{"label":"我的 Cursor","format":"json","scope":"READ"}`，创建独立的 90 天凭证并返回配置。`scope` 默认为 READ，WRITE 必须已有管理员授权。不能指定其他用户作为凭证主体。
- `GET /api/me/mcp-tokens` / `DELETE /api/me/mcp-tokens/{id}`：仅列出、吊销自己的外部凭证。明文只在创建响应中返回，数据库存储令牌哈希。
- 管理员在「用户管理 → 指定用户 → 外部 MCP 授权」授予或收回写权限。API 为 `GET/PUT /api/users/{id}/mcp-policy`，PUT 请求 `{"can_write":true}`。修改需要 mcp.grant 的全部资源权限。只有超级管理员可修改超级管理员的策略。
- 权限存储在迁移 `000037_mcp_external_user_policies.sql` 创建的表中。没有记录即只读，管理员账号也没有隐式外部写权限。外部写权限独立授予；服务访问和导出仍需满足当前角色授权，角色变化会在后续调用时重新校验。
- WRITE 包含新增、修改、技能同步及索引重建，不包含删除；READ 凭证不会因账号获得写授权而自动升级。收回写权限后已有 WRITE 凭证退为只读；重新授予后，尚未吊销或过期的 WRITE 凭证恢复写入。禁用用户后，其所有外部凭证不能继续调用。
- 旧版 EXTERNAL_USER / ADMIN 凭证不再被接受，需重新创建 READ 或 WRITE 凭证。员工 Token 和旧 USER Token 继续沿用原授权规则。
- 自助签发、列表、吊销及管理员授权入口均保留会话及 MFA 检查，浏览器写操作保留来源校验。第三方 MCP 的权限仍需在对应第三方服务管理。

## 两个内置 MCP 的统一授权

迁移 `000038_work_collector.sql` 新增内置 `personal-work-collector`（`/mcp/collector`）。它与 `workflow-mcp`（`/mcp`）共用鉴权代码，每份 Token 使用独立 `service` audience，不能跨服务使用。旧 Token 默认仅属于工作流。

- 个人签发支持 `{"services":[{"service":"workflow-mcp","scope":"READ"},{"service":"personal-work-collector","scope":"WRITE"}]}`；不传 `services` 时兼容原工作流单服务请求。
- 管理员策略支持 `{"service":"personal-work-collector","can_write":true}`；不传 `service` 时修改原工作流策略。两个写权限独立更新，不互相覆盖。
- 全服务导出中，`scope` 选择工作流权限，`collector_scope` 选择采集器权限，后者默认 READ；每个内置服务分别签发 Token。
- 员工绑定采集器后默认只读。所有者可按工具选择每次确认或直接执行。调度器使用 EMPLOYEE_COLLECTOR 会话凭证和独立的任务授权，每次写入复核当前所有者、绑定、任务和工具权限。详见[数字员工写入](PERSONAL_WORK_COLLECTOR.md#数字员工写入)。
- 收回写权限、吊销 Token、禁用用户、停用服务对相应 MCP 后续调用即时生效。采集器自动扫描单独由目标启用状态管理。
- 个人飞书身份、扫描与规则设置、迁移方法见 [PERSONAL_WORK_COLLECTOR.md](PERSONAL_WORK_COLLECTOR.md)。

## 服务角色与长期凭证

迁移 `000039_mcp_access_and_lifetime.sql` 将三类权限分开：

- **新建服务**：角色与权限中的 `mcp.create`；ADMIN、USER 默认拥有，USER 默认范围为 OWN，其他角色可由管理员授予。创建资格和管理资格分别配置。需同时配置 mcp.manage 的 OWN 范围，创建者才能管理本人服务。
- **访问服务**：每个服务的 `access_roles`，作用于服务列表、员工绑定及任务下发；内置 MCP 每次调用重新校验当前用户角色。
- **导出服务**：每个服务的 `export_roles`，须同时具有访问权限。访问角色不会自动获得导出或编辑权。mcp.manage 的 OWN 范围可管理、访问和导出本人创建的服务，ALL 范围覆盖全部服务。服务端记录创建者，客户端不能冒充或转移。撤销管理权限后，只保留服务本身显式授予的访问或导出权限。

两个内置服务的访问、导出角色默认都是 `["*"]`（包括以后新增的角色）。自定义服务默认均为 `[]`（仅具备该服务管理权限的用户）；有管理权限的用户可在服务编辑页分别勾选角色。升级时已有服务保留原来的全员访问、导出范围，避免切断已有员工绑定；新建服务才使用仅本人默认值。旧自定义服务从创建审计恢复创建者；无可用记录的服务由管理员调整角色。

导出弹窗可勾选「生成长期凭证」，请求字段为 `never_expires: true`，支持 JSON 和 TOML、两个内置服务。未勾选仍为 90 天。新签发的长期凭证明确保存 `never_expires` 标记、无到期时间；旧的无到期时间外部凭证不会因此自动升级。所有凭证仍检查用户状态、服务状态和吊销记录；从「外部授权」可随时吊销本人的单份凭证。

收回内置服务的访问或导出角色后，已导出的凭证在后续请求中立即拒绝访问；重新授权不会恢复已吊销的凭证。第三方 Key 的有效期和吊销由对应第三方服务管理，平台只控制谁能从平台导出配置，不改变第三方 Key 本身。

## 环境变量

| 变量 | 说明 |
|------|------|
| `AIE_MCP_PUBLIC_URL` | 下发给工作站的 MCP URL（默认 `http://127.0.0.1{HTTPAddr}/mcp`） |
| `CURSOR_SKILLS_DIR` | 工作站技能安装目录（默认 `~/.cursor/skills`） |

迁移 `000040_mcp_create_own_scope.sql` 修正此前 USER 的 `mcp.create` 默认范围。该权限无论配置为 OWN 或 ALL，都只允许创建归属当前用户的服务，不属于管理员级权限，不会单独触发强制 TOTP；启用强制 MFA 后，系统按通配授权及有效的全局管理权限判定，变更角色名称不影响结果。权限更正后，现有会话会在下一次请求重新判定，无需重新登录或绑定 TOTP。
