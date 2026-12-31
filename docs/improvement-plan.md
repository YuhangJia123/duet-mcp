# Duet 改进计划（临时文档）

> 临时滚动计划：记录本轮提示词与回执整理的动机、已做改动、待办与待决问题。全部落地后删除本文件，过程交 Git 历史留档。

## 一、要解决的问题

1. **build worker 冷启动白读**：派单不给位置，worker 通读几千行的大文件，15～30 分钟写不出一行代码；做了一半的剖析被停掉后就丢了。
2. **规则重复**：同一条防线在 rules / build / verify / coordinator / 主聊天说明里各写一遍（旧 Skill 里「四反」出现 9 次、「VERDICT」9 次），改一条要改五处，worker 每单还要读两遍。
3. **worker 收到用不上的调度规则**：叶子不能派单，却每单都被注入三步走送审、多路终审、施工单等主聊天规则。
4. **侦察没有合适的模式**：借用 verify 会被迫写审计报告，借用只读 build 会被迫跑测试、做自审。
5. **只读依赖沙箱**：有的后端或平台没有操作系统沙箱（例如 Claude 后端的只读只禁用了 Edit/Write 工具，Bash 照样能写文件）。
6. **「逐条」靠自觉**：三步走和八项红线要求逐条核对，但 AI 会忘，只能靠提示词一遍遍重复。
7. **文档与真源打架**：架构文档第三章复述了一份「五条根准则」版宪法，实际生效的是 rules.txt 里的「八项红线」；两边的 3.1 / 3.2 也指不同的东西。

## 二、已完成（本轮）

| # | 改动 | 位置 |
| :--- | :--- | :--- |
| 1 | `context_from=[{job,uid}]`：服务端把已结束任务的交付原文注入 build；必须带 uid，防止编号回收后指错任务；verify 禁用 | `gateway.go` |
| 2 | 施工单规则：文件路径 + 函数/符号名（行号只作辅助）、必保接口、不改范围、验收命令；只写坐标不贴代码 | `prompts/dispatch.txt` |
| 3 | 新模式 `mode=scout`：只读、固定 leaf、只交【现场地图】【未查清】，不做审计和自审，不注入 evidence 工具说明 | `modes.go`、`prompts/scout.txt`、`internal/jobs` |
| 4 | 规则拆分：`rules.txt` 只放全员要守的（红线 #1–#8、防线 A–E、回执硬格式）；`dispatch.txt` 放调度规则，只注入主聊天 Skill 和总包 | `prompts/` |
| 5 | 角色文件去重：build / verify / coordinator / leaf 只写本角色特有的要求，防线一律按编号引用 | `prompts/*.txt` |
| 6 | 回执格式统一：说明文字移到【】外面；交付格式另起一行；verify 字段合并为【红线核查】【发现】【防御膨胀核验】【验收缺口】【后续步骤】+ 末行 VERDICT | `modes.go`、`report.go` |
| 7 | **红线逐条门禁**：build 与 verify 的交付必须有 `#1`～`#8` 各一行「涉及/不涉及」，缺哪条在 `duet_summary` 标 `redlines=MISSING#n`；scout 缺现场地图标 `map=MISSING` | `control.go` |
| 8 | **git 只读校验（不依赖沙箱）**：只读任务开工前后各拍一次 git 工作区快照（私有临时 index，不动项目 index），有改动标 `readonly=VIOLATED` 并列出文件；没有 git 或不是仓库标 `readonly=UNCHECKED` | `guard.go` |
| 9 | 只维护一份 MCP Skill；删掉 Codex 原生子代理版本 | `skill.go`、`prompts/tools/mcp.txt` |
| 10 | 沙箱可选：provider 写 `"sandbox": "off"` 时 Codex 以无沙箱参数启动（取代外部 `codex-no-bwrap` 包装脚本）；只读靠权限 + git 校验；`readonly=VIOLATED` 的 verify 结论作废 | `settings.go`、`internal/backends/codex/args.go` |
| 11 | 修改期间派审计看现场照旧允许（工作流约定，引擎不加锁）；此时 git 校验标 `readonly=UNCHECKED`（改动来源无法区分），不冤枉审计 | `internal/jobs/manager.go`、`guard.go` |
| 12 | 3 分钟早检：首次 `duet listen` 在任务运行满 3 分钟仍未结束时提前返回一次 `EARLY_CHECK` 快照，主聊天核对是否正常运行后再 listen 一次；状态行新增 `elapsed=` | `cli.go`、`server.go`、`prompts/tools/managed.txt` |
| 13 | 架构文档第三章改为指向 `rules.txt` / `dispatch.txt`，不再复述；2.1、4.2 补上 scout 与 git 校验 | `docs/architecture-blueprint.md` |

**注入长度（字符）**

| 角色 | 改前 | 改后 |
| :--- | ---: | ---: |
| build leaf | 3891 | 2609 |
| verify leaf | 3729 | 2558 |
| scout leaf | — | 2119 |
| build coordinator | 5137 | 4856（多出的是三步走等调度规则，总包确实要用） |
| 主聊天 Skill | 15713 | 14543（新增 scout 与 git 校验说明后仍更短） |

旧规则逐条核对过：扩展宪法、三步走 3.1–3.3、六问、过程账清理、2 层封顶、depends_on、窄上下文分波、多路终审、git 工作树隔离、断线核对、NEED_APPROVAL、删一半测试、双向约束、四类防御净增、不扩大父级权限、保留同伴改动、严禁泄露密钥，在新 Skill 里都至少保留一处。

## 三、关于「逐条强制」的建议（已部分落地）

现在的做法是用提示词反复强调「逐条」，问题有两个：一是重复越多，越像背景噪音；二是模型容易写成整段套话，每条打个勾了事。

建议改成**格式强制 + 引擎校验**，不靠反复提醒：

1. **把清单放进交付格式，不放进说明文字**。模型照着模板填空，比记住一条抽象规则可靠得多。现在 build / verify 的交付格式里固定有【红线核查】。
2. **每条一行，允许「不涉及」**。「#5 不涉及：本次没碰配置」一行就够，只有「涉及」才需要写做法和证据位置。逐条覆盖保留下来，成本却很低，也能挡住整段套话。
3. **引擎检查有没有漏条**（已落地 #7）。缺哪条，主聊天在 `duet_summary` 上直接看到 `redlines=MISSING#3`，可以 steer 让 worker 补上，不用自己逐份读报告去查。
4. **主聊天的三步走用固定格式写出来**。3.1 红线八行、3.2 分类表、3.3 检查项，写进计划文档或本轮回复，派单时引用，不在每张派单里重抄。主聊天的输出引擎拦不住，固定格式是最可靠的办法。
5. **可选的下一步**：worker 想结束时，用 Stop hook 检查回执；缺红线行就拦下来要求补齐，等于在 worker 交付前自动返工一次。见待办 3。

## 四、待办

1. **在真机上冒烟**：在 Mac / Antigravity 上跑 `install-mac.sh` 和一次 scout → build 接力，看 `readonly=`、`redlines=` 标牌是否正常显示；在禁用 bwrap 的机器上把 `duet.json` 的 `cli` 指回真正的 codex、provider 加 `"sandbox": "off"`，删掉 `codex-no-bwrap`，重派一次 verify。
2. **git 校验的开销**：快照会对整个工作区做一次 `git add -A`（写进项目 `.git/objects` 的只是可回收的松散对象），超大仓库每单可能多花几秒；不在 `.gitignore` 里的大数据文件会更慢。如有需要，可以给 duet.json 加开关。
3. **Stop hook 回执自检**（建议三-5）：需要先确认 Codex / Claude 的 Stop 事件能不能拿到最后一条消息。
4. **剩余重复**：「四类防御净增」还出现 7 次，多数已经是引用而非复述，可以再压一轮。
5. **`focus` 坐标校验字段（可选）**：派单时校验施工单里的路径和符号是否存在，写错当场报错。先观察施工单写错坐标的频率再决定。
6. **旧版 Python 那套**（`mcp/runtime`、`skill/adapters`、`build.py`）是否删除，待定。

## 五、待你确认

- 你说的「9 核心」：现在的红线是 **#1–#8 共八项**。如果你想加第 9 条（比如把「施工单 / 不白读」升为红线），告诉我内容，门禁会同步改成检查 #1–#9。
