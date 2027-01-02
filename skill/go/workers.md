# Worker 操作说明

按需查阅。执行前说明所用资源，遵守项目的沙箱、测试和删除授权。

```sh
D="$HOME/.local/bin/duet"
```

## 1. 统一入口：三模式 × 两层级

反重力和选用 MCP 的 Codex 统一通过中立工具 `duet_*` 派发任务：

- **`mode`**：`build`（构建、修改、联调与验证） \| `verify`（严格只读核查与独立审计，首段【审计基线】、末行必出 `VERDICT: PASS|FAIL|INCOMPLETE`） \| `scout`（只读侦察，只交现场地图，固定 `leaf`）。
- **`scope`**（build / verify 必写，不写报错）：`coordinator`（总包，默认 1800 秒，可再派 `leaf`，持久会话 + 空闲自动回收） \| `leaf`（叶子，默认 300 秒，用完即焚，物理禁止再转派；简单明确小活主聊天可直接派 `leaf` 自动退化为 1 层）。
- **DAG 依赖 (`depends_on`)**：提交任务时可传入前置任务 ID 数组；前置未全部成功前任务保持排队且**不占 API 槽位**；前置全部成功后立刻自动真并行启动；任一前置失败、超时或被取消，下游自动级联取消。
- **CC-Switch 多 API 并发池**：唯一配置源为 `~/.local/share/duet/duet.json`，所有客户端共享槽位池；一个 worker 是一个 `["provider", "channel"]`，`overrides` 按优先级列出 worker，限流或上游不可用时顺着列表切换。并发由各渠道的 `max_concurrency`、同目录可写互斥和 `depends_on` 决定。

总包（`coordinator`）通过 `duet_tasks.duet_run` 派发 `leaf`、通过 `duet_tasks.listen` 等待子任务、通过 `duet_tasks.work_log` 记账与恢复票据。主聊天用 `duet_summary(job,uid,section="work",since=0)` 查工作日志，续读传返回的 `cursor`。

测试凭据使用真实路径。运行 `"$D" evidence run RECEIPT --source FILE --result RESULT --context TEXT -- COMMAND ARG`，核对时用 `"$D" evidence check RECEIPT --root DIR --context TEXT`。

### 后台监听与时间预算

按派工返回的完整票据执行 `"$D" listen TICKET`；任务运行满 3 分钟、之后每 15 分钟，listen 提前返回 `PATROL` 巡检摘要，核对无偏离后对同一票据继续 listen。监听中断先查原服务（`duet_list` / `duet_watch`），勿重复派工。

### 时间管理

排队不扣时，运行中加时调用 `duet_time(job,uid,add_sec)`，回执丢失先查 `remaining`。`coordinator` 到期进入 `WRAP_UP`（最多留 30 秒总结，期间不再加时）；`leaf` 保留硬超时且子任务预算受父任务剩余时间约束。

### 补充指令与回执门禁

`duet_steer` 返回的 `steer_sent` 代表已入队，`steer_hook` 代表钩子已读取。查结果先看 `duet_summary` 顶部标牌：
- `verify` 任务必核对 `verdict=PASS|FAIL|INCOMPLETE`（若显示 `verdict=MISSING_VERDICT` 视为未合规）；
- `build` 任务若显示 `approval=NEED_APPROVAL`，代表 Worker 按防线 D 停手报批计划外防御性代码，需主协调者逐项审批后再决定放行或驳回；
- 其余标牌：`status=PARTIAL|FAILED`、`redlines=MISSING`（总包缺红线核查）、`proof=MISSING`（build 叶子缺验证或防御净增）、`map=MISSING`（scout 缺现场地图）、`audit_base=MISSING`（审计缺基线）、`readonly=` / `writes=VIOLATED`（越权写入）。未过门禁的任务挂起（held），下游不启动。

## 2. 准备并行写入

按写集互斥的文件/目录分工，共享接口和集成各定一位负责人。先用 `git rev-parse --show-toplevel` 核对仓库根，在项目内执行：

```sh
B=$("$D" workspace prepare 4)
```

- 上限自动读取 `duet.json` 中已配置 Provider 的最大 `max_concurrency`（默认 4）。未跟踪或被忽略的现有文件须逐个附在命令末尾（仓库相对路径）。
- 每个并行可写任务使用不同的绝对 `cwd`（如 `$B/w1`、`$B/w2`），`mode="build"`，禁止跨目录写原项目或同伴副本。

## 3. 断线与状态核对

在原服务上查 `duet_list` 和 `duet_watch`，核对目录、UID、依赖和票据后恢复监听。常驻服务退出后，检查固定路径 `~/.local/share/duet/state/<client>/jobs` 下日志和项目现场。

## 4. 合并与验证

先核查各工作树结果，只选已通过验证的副本；新增文件用 `--include 工作树 相对路径` 逐项指定：

```sh
"$D" workspace merge "$B" w1 w2 --include w1 src/new.go
```

在返回的 `$review/merged` 中运行分层零跳过回归测试，确认无误后在原仓库根目录运行 `"$D" workspace check "$review"` 并按授权执行 `git apply "$review/combined.patch"`。

## 5. 测试文件与回收

主聊天用 `"$D" scratch new` 获取独立输出目录，测试后 `"$D" scratch seal UID` 登记，验收后按授权 `"$D" scratch accept UID` 清理；并行工作树验收后用 `"$D" workspace finish "$B"` 回收干净副本。
`coordinator` 检测到上下文压缩后，在下一次工具调用时自动注入本单摘要、最近补充指令与子任务票据；也可随时用 `duet_tasks.work_log(action="overview")` 核对。
超过 `coordinator_keep` 的已结束总包会话会在全部任务空闲后由 `duet` 自动调用对应后端 `Reclaim` 清理；也可手动执行 `"$D" retention [antigravity|codex] [--apply]` 干跑或清理。
