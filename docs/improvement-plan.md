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

## 五、第二轮整体计划：切分、并行、防长思考

**目标**：尽可能并行加速；worker 不陷入长思考；leaf 不偷懒、不加防御代码。
**来由**：UCAS8 上 build-71 思考写满 10 万 token、未改一行就退出；build-72 跑了 94 轮、会话滚到 2.8MB；对照组 scout-70 目标单一，不到 2 分钟交卷。根因是单子太大、方案未定、推理强度没有上限，提示词也在催它「先想清楚」。

### 5.1 切分：两层派单逻辑相同，只有粒度不同

| 层 | 按什么切 | 定什么方案 | 节点 | 验收单位 |
| :--- | :--- | :--- | :--- | :--- |
| 主聊天 | 逻辑域与接口边界 | 域与域之间的接口契约 | scout、总包、直派 leaf、verify | 集成测试与跨域不变量 |
| 总包 | 文件、函数与工序 | 本域实现方案 | scout、leaf | 本域测试 |

- **主聊天三问**：①坐标已知、只碰 1～2 个源码文件、一条命令能验收 → 直派 leaf；②一个域、需要设计和多张 leaf → 一个总包；③跨多个域或接口未定 → 先锁接口，再每个域一个总包。
- **总包上限**：约 3～5 波、≤8 张 leaf、≤30 分钟；超出拆成前后几段总包，用 `context_from` 接力，每段上下文从零开始。
- **leaf 尺度**：1 件事、1～2 个源码文件（测试另算）、1 条验收命令；方案必须已定。
- **交接单**（主聊天 → 总包）：范围、冻结的共享接口、不准碰、验收命令与不变量、预算。总包交回完成项、接口是否未变、现场地图、测试证据、剩余项。必须改共享接口时以 `STATUS: NEED_APPROVAL` 交回，不自己改。
- **施工单**（→ build leaf）：文件路径 + 符号名（行号仅辅助）、必保接口与不改范围、已定方案、验收命令、写集 `writes`；只写坐标不贴代码。

### 5.2 DAG：一次派完，引擎自动最大并行

1. **一次派出整张 DAG**（两层相同）：每张单子用 `depends_on` 标明真依赖；前置成功即自动启动下游，等待不占 API 槽，上游失败级联取消。
2. **串行只留给真依赖**：锁接口的串行头尽量短；没有依赖的单子不连，同时跑。总耗时取决于最长串行链。
3. **能预见的依赖先切开**（档 1）：下游只依赖上游的一小部分时，把上游拆成「被依赖部分」和「其余部分」两张单，下游只依赖前者。
4. **交付接力**：`context_from=[{job,uid}]`；被引用的单子未结束时必须同时在 `depends_on` 里，引擎在下游启动时注入其交付原文。verify 不接收前序交付。
5. **决策点切开**：需要派单方当场拍板的节点（看了 scout 才能定接口、要用户审批）无法事先派，DAG 切成前后两段，各自一次派完。
6. **写锁按路径**（档 2）：build 声明 `writes`，写集不重叠的 build 在同一工作区并行，重叠的排队；不填 `writes` 时按整个 cwd 加锁（现状）。git 校验检查 build 是否写出 `writes`，越界标 `writes=VIOLATED`。
7. **测试放到最后**：并行 build 只跑不触及他人 `writes` 的自测；会用到别人正在改的代码的测试一律推迟到合流节点统一跑（leaf 在【验证】写「推迟到合流：命令」），合流节点跑完全部推迟测试与分层实测，失败再派单修；不为测试而串行或拆 worktree。
8. **只读随时并行**：scout、verify 不占写锁；git 前后快照校验只读，不依赖沙箱。
9. **补丁熔断**：同一目标 verify 连续 2 轮 FAIL 且都是新反例时，上一级（leaf 由总包、总包由主聊天）先停派修补单做架构复盘（反例是否同类、是否黑名单门控、白名单或来源契约能否消除整类反例、净增是否逐轮上涨），再二选一：写明理由继续修，或按 3.2.1 重定契约并清掉旧补丁。审计只报事实，不替上一级下结论。
10. **里程碑式动态依赖**（档 3）：上游中途宣布某路径完成即释放给下游。暂不做，档 1、档 2 不够用时再评估。

### 5.3 提示词注入

| 角色 | 注入 |
| :--- | :--- |
| build leaf | 短工单说明：小步落笔 + 防偷懒 + 防防御；不注入宪法 |
| scout | 侦察要求；不注入宪法 |
| verify | 完整宪法 + 红线逐条核查 |
| 总包 | 完整宪法 + 调度规则 + 职责：只调度不施工、先派 scout 拿事实再定方案、只定到下一个决策点、少装上下文、三步走写短表、超限交回接力 |

### 5.4 effort 与 worker 分离

- `providers` 只管用哪个 worker；`effort` 表按角色配置，键为 `scope:mode` / `scope` / `mode`，越具体越优先。
- 生效顺序：派单 `effort` → `effort` 表 → provider 自带 → CLI 默认。duet.json 不写 `effort` 时用内置默认表；写 `{}` 表示不按角色配。
- **默认表**：scout `medium`、leaf build `low`、总包 build `medium`、verify `high`。
- 删除引擎里写死的「总包 high、其余 medium」兜底，由默认表取代。

### 5.5 引擎与门禁

- Claude leaf 加轮数上限 `--max-turns`，默认 40（duet.json `leaf_max_turns`，0 表示不限）；Codex 无对应参数，不受影响。
- Claude 输出到上限被截断（`stop_reason=max_tokens`）判为失败并写明原因，不再显示成功。
- 门禁：verify 与总包查 `redlines=`；build leaf 查【验证】【防御净增】（`proof=MISSING`）；scout 查【现场地图】；只读任务 `readonly=`；新增 build `writes=`。
- 已上线：3 分钟早检（首次 `duet listen` 满 3 分钟提前返回一次 `EARLY_CHECK`）。
- 已上线：早检扩为定时巡检（满 3 分钟、此后每 15 分钟 `duet listen` 提前返回 `PATROL`，对照施工单目的查偏离）。

### 5.6 进度

全部落地（见对应提交），全量 `go test` 通过。注入长度：build leaf 2609→941、scout 2119→444、verify 2558→2549、总包 4856→6269（多出的是切分表、DAG 派单逻辑与交接单）。

| 项 | 位置 |
| :--- | :--- |
| 截断识别（`stop_reason=max_tokens` 判失败） | `internal/backends/claude/runner.go` |
| 派单 `effort`、`effort` 表与默认值、删除写死兜底 | `gateway.go`、`settings.go`、`server.go` |
| Claude leaf 轮数上限 `leaf_max_turns`（默认 40） | `settings.go`、`internal/backends/claude/runner.go` |
| leaf 精简注入（`base.txt`、`leaf-build.txt`）、门禁按角色拆分（`proof=`） | `gateway.go`、`control.go`、`prompts/` |
| `context_from` 启动时注入（`priorInjector`） | `prior.go`、`gateway.go` |
| 写锁按路径 `writes`、越界校验（`writes=`，同期写任务范围内的改动不算越界） | `internal/jobs/manager.go`、`guard.go`、`gateway.go` |
| 调度规则（切分表、三问、DAG 派单逻辑、施工单、交接单）、总包职责 | `prompts/dispatch.txt`、`prompts/coordinator.txt` |
| 主聊天与总包工具说明、Skill 增加 leaf 工单段落 | `prompts/tools/managed.txt`、`prompts/tools/coord.txt`、`skill.go` |

### 5.7 部署（推送后）

- **Mac**：重新编译 `duet`、`duet skill` 重新生成 Skill，重启常驻服务，开新 Antigravity 对话。
- **UCAS8**：同上；`claudeworker` 若需单独强度可写进 `effort` 表；起不了沙箱时 provider 加 `"sandbox": "off"` 并删掉 `codex-no-bwrap`。
- 第一批实测：一张「scout → build」接力 DAG 一次派出，看早检、`context_from` 注入、`proof=`、`writes=` 标牌是否正常。

## 六、待你确认

- 你说的「9 核心」：现在的红线是 **#1–#8 共八项**。如果你想加第 9 条（比如把「施工单 / 不白读」升为红线），告诉我内容，门禁会同步改成检查 #1–#9。
