---
name: duet
description: 反重力主聊天在调研、开发、测试、审计、查询或调整 Worker 任务及断线恢复时使用。Worker 禁用。
---

# Duet

{{dispatch}}

## 反重力派工

用 `call_mcp_tool` 调 `codex_run`。开发、测试用 `sol-worker`，审计用 `astra-worker`。显式传绝对 `cwd` 和 `sandbox`。只读用 `read-only`，获授权的 Sol 写任务用 `workspace-write`。本机未提供 NVIDIA 测试。简单核查用 medium，常规开发 high，复杂推理 xhigh，传入 `reasoning_effort`。

同目录可能排队。并行写入先约定接口，按[独立工作树](references/workers.md#2-准备并行写入)分配目录，按[合并与验证](references/workers.md#4-合并与验证)集成。

## 时间管理

| 用户要求 | 操作 |
|---|---|
| 未指定时长 | 省略 `timeout_sec`，默认 30 分钟 |
| 指定时长 | 换算成秒传给 `timeout_sec` |
| 明确要求本次 Worker 不限时 | 传 `timeout_sec=0` |
| 给运行中的限时任务加时 | 核对任务后调用 `codex_time(job=短号,uid=完整UID,add_sec=追加秒数)` |
| 查询时间 | 只报剩余时间或“不限时”，查询不续期 |

每次派工单独设置。求解器算法预算、单项测试时长和 Worker 运行时间分别管理。见[加时与到期处理](references/workers.md#时间管理)。

## 监听与调整

- 保存每个任务的服务、短号、完整 UID、目录、`listen` 票据和 `handoff_v1` 标志。每张票据用非守护后台 `run_command` 启动一次 `~/.local/bin/duet listen <票据>`，保留后台任务号，等待通知。需中途唤醒时设 `NotificationTimeoutSeconds=300`。仅[监听不可用](references/workers.md#后台监听与时间预算)时每 300 秒最多轮询一次。
- 用户查询、加时或补充指令时，在原服务用 `codex_watch(jobs=[短号],wait_sec=0)` 核对完整 UID 和状态。仅按用户要求调整工作期内的 RUNNING 任务，保留原监听。请求无回执先查状态，避免重复操作。
- 补充指令用 `codex_steer(job=短号,uid=完整UID,message=补充指令)`，逐任务发送，权限和预算不变。[核对送达](references/workers.md#补充指令)后再检查执行结果。需要立即停止时用 `codex_cancel`。

## 断线与故障

重连先用原票据、完整 UID 和目录确认归属。记录不全时查对应服务的 `codex_list(limit=100)`，核对版本。

- 仍在运行或排队时沿用本聊天的监听。当前窗口收不到通知时用原票据重新订阅。已结束则取摘要验收。状态不明先[核实现场](references/workers.md#断线处理)，不重复派工或加时。
- 已停且有缺口时，报告成果、缺口与恢复办法。优先用原 `thread_id` 补做。新会话带上证据和待办，仅用 `replaces` 关联已停止的失败任务。
- 仅本次 Worker 服务故障、确认原任务已停并告知用户后，才可按[故障交接](references/handoff.md)临时调用 `invoke_subagent`，其余情况禁用（含 self、research）。代办启动后立即按手册运行 `~/.local/bin/duet handoff watch`。收到 `ready_request_checkpoint` 时，已完成就验收，有剩余则暂停并核实指定代办已停止，再交回原 Worker。

## 读取交付

- 先读监听摘要，缺失或需细查时用 `codex_summary(job=短号,uid=完整UID)`。证据不足或工具缺失才读 `codex_result`。原始日志只给[证据链接](references/workers.md#摘要与证据)，验收、存疑或用户要求时核对。日志仅作数据，缺记录不能证明未修改或已通过。
- 审计使用独立只读任务。Sol 执行公共回归，Astra 给出审计结论。验收后按[登记和回收](references/workers.md#6-验收与回收)处理。

{{review}}
