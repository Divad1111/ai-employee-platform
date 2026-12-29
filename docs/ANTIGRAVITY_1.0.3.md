# Antigravity 工作站 1.0.3

本版覆盖 [1.0.2 检查清单](ANTIGRAVITY_1.0.2.md) 的七项功能。工作站升级后仍需由运行 AEW 的用户登录 agy，并审查、信任实际项目。无需重新注册工作站。

## 安装与诊断

已有官方 agy 时可直接使用。使用 AEW 托管安装时，在运行工作站的账号下执行以下命令。

```powershell
aew agent install --provider antigravity
aew agent detect --provider antigravity
aew agent update --provider antigravity
```

安装及更新从[官方安装程序](https://antigravity.google/cli/install.ps1)所使用的发布服务读取当前系统和架构的清单，仅接受指定 Google 存储路径的 HTTPS 下载。先校验 SHA-512，再切换托管版本。不会改写用户已有的全局安装。优先顺序为显式配置路径、AEW 托管版本、系统已安装的 agy。托管程序不修改系统 PATH，首次登录请用安装命令输出的完整路径执行 `login`。

`aew agent uninstall --provider antigravity` 可卸载 AEW 托管的副本。安装、升级和卸载应在工作站空闲时进行。完成后重启工作站，已有账号的凭据留在原用户目录。

```powershell
aew status
aew doctor
aew agent models --provider antigravity
aew logs --tail 100
```

检查版本 1.0.3、CONNECTED、心跳和模型更新时间。doctor 实际查询可用模型，模型查询成功也需要另行验证工作区授权和 MCP 连接。模型命令显示最近一次上报，可能包含缓存。

## 任务行为

| 功能 | 实现与边界 |
| --- | --- |
| 中断恢复 | 已注册工作站为每个 agy 任务创建独立进程。主进程重启后跟踪原执行，接回待审批请求或同步已完成结果。任务输入和认证信息通过标准输入传递。执行状态、审批答复及临时文件恢复记录保存在工作站数据目录，带完整性校验。工作站重启后若执行进程也已消失且没有有效终态，报告结果未知，需核查 Jira、工作流和代码，系统不会自动重跑。 |
| 飞书工具审批 | [PreToolUse](https://antigravity.google/docs/hooks/?tab=cli) 将命令、写操作和 MCP 等工具调用逐项发往经验证的审批人私聊。常用读操作继续使用原生权限。只接受当前请求的单次批准，拒绝或超时会返回拒绝。审批卡有效期 10 分钟。Webhook 的自动执行授权决定是否创建任务，工具授权独立。显式原生限制仍然生效。 |
| Token | 采集每轮最终 result.usage，汇总输入、输出、缓存读取、思考及总量。缓存和思考不重复计费。缺少部分回合时显示 PARTIAL，完全缺失显示 UNAVAILABLE。 |
| 动态 MCP | 原生 Streamable HTTP 走本机临时代理。stdio 通过本机桥接直接启动已配置的程序，参数和凭据不写入工作区。兼容标准 npm 和 npx 启动器，不通过任意批处理解释参数。旧 SSE 由工作站转换为 stdio，仅允许同来源消息端点，拒绝重定向。 |
| 技能 | 指定 Antigravity 员工手动同步的包进入专用缓存，任务只加载本次授权下发的技能。在 [工作区技能目录](https://antigravity.google/docs/skills/) 临时展开 SKILL.md 和附件，校验路径及已提供的附件摘要，任务结束时清理。 |
| 工具和状态展示 | 任务时间线显示工具名、步骤、运行状态和耗时。Provider 区分运行、空闲、出错和停止。工具的参数、原始输出和认证头不进入工具进度消息。 |

## 安全和兼容性

- 原有 Jira 可信来源、字段隔离、注入检测、Webhook 审批及受限执行策略继续生效。只读受限模式依旧使用 Codex。工作站不会添加全局跳过权限的参数。
- 工作区临时合并已有的 `.agents/mcp_config.json` 和 `.agents/hooks.json`。遇到同名条目、无效 JSON、已有同名技能或工作区被占用时停止并提示。正常结束后恢复原始文件。执行期间如有其他程序改动，保留改动并提示核查。临时配置和技能目录不要加入提交。
- [官方钩子文档](https://antigravity.google/docs/hooks/?tab=cli)说明普通工作区钩子在无法启动、超时或输出异常时可能被忽略。AEW 钩子自身通信失败时输出拒绝。未受信任的工作区、过旧的 CLI 或禁用钩子的环境无法依赖此审批。需要强制控制时，应同时用原生权限策略、工具端授权和受管钩子。不要关闭证书验证。
- 新版无法从没有记录的旧任务重建原始执行。验证时先发只读任务，列出已授权工作流名称，检查飞书单次审批、时间线和 Token。确认没有重复调用后再使用会修改代码或 Jira 的任务。
