# Antigravity 工作站 1.0.2 检查记录

## 已交付与使用条件

- 后台下发的 Streamable HTTP MCP 服务在每轮执行前按授权配置启动。工作区的 `.agents/mcp_config.json` 只含服务名和短期回环地址。工作站进程为发往指定上游的请求附加认证头。任务结束关闭转发，清理未被改动的临时文件。遇到已有配置时停止并提示，避免覆盖用户文件。进程异常退出后可能留下已失效的配置，请在确认工作区空闲且核实来源后处理。请勿将临时文件提交到版本库。
- 依照 [Antigravity MCP 配置说明](https://antigravity.google/docs/mcp/?tab=cli)，工作区必须经过用户审查和信任。AEW 不会自动授信或变更全局 MCP。运行工作站的用户仍可能配置全局工具，员工授权列表只控制平台下发的工具。对敏感任务使用专用账号和独立工作区。回环地址在任务期间可供能读到该文件的本地进程使用。HTTP 上游链路不加密，带凭据的 Jira MCP 建议迁移至 HTTPS。
- 按 [agy 无界面执行协议](https://antigravity.google/docs/cli/headless/) 从标准输入发送任务，读取流事件。最终成功但内容为空时，仅采用本轮最后一段已完成的模型回答。忽略中间工具输出、推理及未完成片段。仍须有任务完成依据。空回复、会话失效或执行中断均不在工作站自动重发。
- 缓存位于工作站数据目录的 `antigravity-sessions`，文件只保存原生会话 ID，按工作站、员工、平台会话代次、工作区和模型区分。超过七天不再读取。恢复原生会话时不重复注入平台历史。旧版从未保存的 ID 无法补回。切换员工权限或信任边界时建议开启新会话。
- 错误日志提供平台会话号、耗时、退出码、是否恢复、是否收到结果和 MCP 请求情况。排障时可使用 `aew logs --tail 100`。没有 MCP 请求可能是工作区未授信、模型未调用工具或 CLI 不支持该配置。HTTP 401/403 请检查绑定凭据，502 请核实上游可达性及系统证书信任。

## 尚未实现或有限支持

| 优先级 | 能力 | 当前限制与代码位置 |
| --- | --- | --- |
| 高 | 断电或进程崩溃后的任务核对 | 只能续接会话。运行记录、断线探测和中断任务核对仍依赖 Codex 路径，见 [daemon.go](../workstation/internal/daemon/daemon.go)。重试前需核实代码、Jira 和工作流是否已产生变更。 |
| 高 | 逐工具权限确认 | 支持平台 Webhook 审核和模型提出的用户选择。尚未把 agy 原生工具审批逐项转发到飞书。平台批准不能代替 agy 的工具权限。受限 Webhook 仍只允许只读 Codex。 |
| 中 | MCP 传输和配置兼容 | 暂无 stdio 动态注入、旧式 SSE 适配及已有工作区配置的合并。见 [mcp.go](../workstation/internal/providers/antigravity/mcp.go)。 |
| 中 | 真实 Token 用量 | [运行管理器](../workstation/internal/runtime/managers.go) 的采集器只注册 Codex 和 Cursor。Antigravity 尚未汇总 result.usage，缺失用量不能按零消耗解读。 |
| 中 | 技能包分发 | [技能同步](../workstation/internal/skillsync/sync.go) 默认写入 Cursor 目录，缺少按 Antigravity 工作区分发和加载验证。 |
| 中 | 安装及健康检查 | [Provider](../workstation/internal/providers/antigravity/provider.go) 暂无官方 CLI 自动下载安装、升级或卸载。通用签名本地包是独立功能。doctor 检测安装和语言服务，不能证明账号已登录或 MCP 可调用。 |
| 低 | 进度及状态 | 已将步骤事件用于无进展超时计时，尚未按工具展示完整耗时和结果。Provider 状态查询对已存在的会话统一报告 READY，不能单独用来判断任务是否仍在执行。 |

## 验证范围

工作站及服务端 Go 测试通过，Windows 上通过模拟 CLI、MCP 回环隔离、模型格式、旧版记录解析和输出限制测试。已验证本机工作站版本、心跳、TLS 和 mTLS。未在 zhangwei-pc 上安装，也未用真实账号执行 Jira 修改。

目标机升级后先在运行工作站的账号下执行 `agy models`，检查 `aew status` 和 `aew agent models --provider antigravity`。先做只读工具验证，例如只列出授权工作流名称，不启动工作流。核实工具端访问日志，再决定是否执行修改任务。
