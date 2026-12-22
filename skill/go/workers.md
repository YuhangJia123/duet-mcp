# Worker 操作说明

按需查阅。执行前说明所用资源，遵守项目的沙箱、测试和删除授权。

```sh
D="$HOME/.local/bin/duet"
```

## 1. 统一入口

反重力调用 duet。开发和审计由 Astra 协调，实现和调研由 Sol 执行。子任务默认 300 秒，受父任务剩余时间约束。每单最多同时运行 3 个子任务，完成即释放名额。各负责人共用当前服务的 Sol 并发池，取 policies.json 的 direct.limit，默认 4。每单保留最近 100 个已结束子任务。

负责人通过 duet_tasks.listen 等待任一子任务，通过 work_log 记要点或恢复票据。主聊天用 codex_summary(job,uid,section="work",since=0) 查看工作日志，续读传返回的 cursor。日志序号与事件行号独立。重连到同一常驻进程可继续查询。进程重启后不自动恢复运行中的任务。

测试凭据使用真实路径。运行 `"$D" evidence run RECEIPT --source FILE --result RESULT --context TEXT -- COMMAND ARG`，核对时用 `"$D" evidence check RECEIPT --root DIR --context TEXT`。另核对预期命令、输入和覆盖范围。

### 后台监听与时间预算

按派工返回的完整票据执行 "$D" listen TICKET。监听中断先查原服务，勿重复派工。

### 时间管理

按 SKILL.md 选择。排队不扣时，运行中加时只调用一次，回执丢失先查 remaining。到期会终止任务，需提前留存进度。

### 补充指令

steer_sent 代表已入队，steer_hook 代表钩子已读取。结合结果复核是否落实。

### 摘要与证据

按完整 UID 核对 codex_summary 和 evidence 路径。长结果用 codex_result 分页，按实际文件验收。

## 2. 准备并行写入

按不重叠的文件分工，共享接口和集成各定一位负责人。先用 `git rev-parse --show-toplevel` 核对仓库根。在项目内执行，记下批次路径 `B`。

```sh
B=$("$D" workspace prepare 4)
```

- 选 1 到 policies.json 中 direct.limit 指定的上限，默认 4  个工作树。核对所需源码和测试，未跟踪或被忽略的现有文件须逐个附在命令末尾，用仓库相对路径。派前核实副本齐全。
- 快照保留当前文件内容，使用独立临时 Git 仓库，原仓库索引与历史不变。上限 128 MiB，遇到子模块、符号链接或冲突先停下检查。
- 每个独立开发单 使用不同的绝对 `cwd`，如展开后的 `$B/w1`、`$B/w2`，使用开发模式。引用各自副本，禁止写原项目或同伴目录。工作树不提供权限隔离。
- 大型输入只通过已授权的只读路径访问。本机使用 CPU 验证。

## 3. 派工与跟踪

### 断线处理

在原服务上查 codex_list 和 codex_watch。核对目录、UID、票据后恢复监听。常驻服务退出后，先检查 state-go 下日志和项目现场。

## 4. 合并与验证

**生成候选补丁。** 先核查结果，只选已通过检查的工作树。新增文件逐个用 `--include 工作树 相对路径` 指定，没有新增就省略。

```sh
"$D" workspace merge "$B" w1 w2 --include w1 src/new.py
```

- 缺少已跟踪文件时工具会停止。先核实用途和删除范围，再单独处理。冲突时保留现场，检查各工作树的补丁。
- 将返回的审查目录路径记为 `review`。检查 `combined.patch` 的范围、权限和文件模式，由开发负责人 在 `$review/merged` 运行集成测试。

**应用补丁。** 在原仓库根目录先运行 `"$D" workspace check "$review"`。检查通过并确认补丁与验收内容一致后，按授权执行 `git apply "$review/combined.patch"`。复核正式工作区差异，禁止强制覆盖。

## 5. 测试文件

主聊天用 "$D" scratch new 获取输出路径，父目录名为 UID。测试后用 "$D" scratch seal UID 登记。Worker 输出在自身的 DUET_TEST_DIR，重要结果在验收时另存。

## 6. 验收与回收

按用户删除权限，验收后可用 "$D" scratch accept UID 清理登记的未变文件。用 "$D" workspace finish "$B" 回收干净工作树，保留有修改的副本。
开发和审计负责人检测到上下文压缩后，在下一次工具调用前或调用后自动收到本单任务节选、最近补充、日志摘要和子任务票据。补充指令优先。若未收到摘要，可用 duet_tasks.work_log(action="overview") 核对。仅恢复已记录的信息，不会重放命令或重新派工。
