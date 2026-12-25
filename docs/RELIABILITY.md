# 可靠通信约定（M3）

> 对应任务：T-0803 乱序策略文档化。

## 序号与幂等

| 方向 | 序号 | 重复键 | 行为 |
|------|------|--------|------|
| Server→Worker Command | 每 Workstation 单调递增 | `command_id` / `message_id` | 重复 → 幂等成功（不重复执行）；`sequence <= last` → REJECT |
| Worker→Server Event | 每 Workstation 单调递增 | `event_id` / `message_id` | 同上 |

## 乱序策略（已决）

**严格递增，拒绝乱序，不缓冲。**

- 期望 `sequence == last_sequence + 1`
- 跳号 / 乱序 → REJECT（`accepted=false` + error_message）
- 理由：V1 单流有序投递；缓冲会增加状态复杂度与重复执行风险

## ACK

ACK 表示「本地 SQLite（或等价 Journal）已 COMMIT」，不是「收到」。COMMIT 失败不发送 ACK；崩溃恢复后未 ACK 命令可由 Server Resume 重投，靠 `command_id` 幂等。

## Resume

Connect 首帧 `WorkerHello.last_acked_command_sequence = N` → Server 从 `N+1` 续传未确认 Command。

## Heartbeat / Offline

- 默认心跳间隔约 **5s**，约 **15s** 无心跳 → `OFFLINE`（可配置）
- Offline 后 Scheduler（M6）不得分配新 Job；已有 RUNNING → `UNKNOWN`（不立即 FAILED）

## Codex 断线和结果补传

- AEW 用单独的中转进程持有 Codex app-server 的输入输出管道。工作站主进程退出时，中转进程继续排空输出，保持当前回合运行。机器关机、整棵进程树被结束或 Codex 自身退出时，无法保证继续执行。
- 每个注册身份的本地 SQLite 日志保存在工作站数据目录的 `execution-*.db`。任务记录包含员工、工作区、会话、线程、回合、进程 ID、启动时间和最近进展。终态结果和待发事件在同一事务中保存。每次启动清理已确认且超过 30 天的记录。
- 工作站按 SQLite 提交顺序发送事件，收到服务端确认再出队。服务端在返回终态确认前核实任务已结束。重复终态不会覆盖已取消的任务，也不会再次计入用量、通知或触发日历接续。
- Codex 通信中断后先上报 `UNKNOWN`，保留员工和工作区占用。重启、重连和后台「核实并补传结果」都只核对原执行。不会重发提示词，也不会按最近修改时间猜测会话。缺少已绑定的线程或没有可信的回合证据时，不会补报成功。
- Codex 实时回合和断线恢复共用最终结果校验。有效的 `incomplete` 结果必须有任务类型、答复和依据。平台保留答复，标为带结束时间的 `BLOCKED`（任务受阻），释放占用并停止日历接续。缺少必要字段、未取得操作成功证据或回合执行出错仍按失败处理。手动取消、空闲和总时限分别处理。重启后无法重新接管旧管道里的交互审批。
- 累计 diff 分段丢弃，进度文本分块发送。超出传输限制的最终结果在时间线中标明截断，完整回复保留在本机执行日志和结果制品中。只核对匹配线程的必要字段，不上传原始会话日志。

## Reconnect

状态：`CONNECTED → DISCONNECTED → RECONNECTING → CONNECTED`；退避 1s/2s/4s/…，默认上限 60s。
