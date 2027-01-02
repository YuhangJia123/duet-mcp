# Duet 架构与通用开发工作流

> **一句话定位**：**模式、功能、Worker（CLI）、API 渠道（CC-Switch）四层彻底解耦**，不背历史包袱、不留兼容补丁；内置一套**准确、全面、靠引擎与制度硬卡死**的通用多 Agent 开发工作流，适用于任意软件与科研工程项目（具体领域不变量由各项目文档单独提供，不硬编码进 Duet 本体）。

---

## 一、30 秒看懂 Duet（像盖一栋楼一样理解）

1. **主聊天（甲方）**：管大方向、拆独立大模块、定共享接口图纸，不读底层脏代码，上下文永远清爽。
2. **总包（`coordinator`）**：接复杂大模块，进现场看清细节后再按同一套规则把脏活/慢活分包给叶子，最后联调验收交干净成品。
3. **叶子（`leaf`）**：只干一件明确小活，干完即焚，**严禁再往下转包（2 层封顶）**；手头本来就是明确小活时，甲方**跳过总包直派叶子（自动退化为 1 层）**。
4. **施工工具（CLI 适配器）**：Codex / Claude Code / Gemini CLI 只是接口墙后面的翻译官，换工具只换适配器，上层一行不动。
5. **真实名额（worker = provider + 渠道）**：一个 provider（CLI 配置）下挂多条 API 渠道，每个组合就是一个 worker；`overrides` 按优先级列出 worker，限流就顺着换，**唯一并发限额就是各渠道的真实上限**。

---

## 二、四层零补丁系统架构

```mermaid
flowchart TB
    subgraph L1["L1 · 模式层 (2×2 正交) — 分工 / 权限 / 交付格式 / 回收策略"]
        M1["mode (做什么): build (构建可写) | verify (只读核查与审计)"]
        M2["scope (谁来做): coordinator (总包: 可分包 + 持久循环回收) | leaf (叶子: 禁转派 + 用完即焚)"]
        M3["提示词、权限边界、交付契约全挂在抽象层，零 CLI 参数"]
    end

    subgraph L2["L2 · 功能层 — DAG 拓扑调度 / 代码互斥 / 治理 / 回收编排"]
        F1["逻辑并行安全: DAG depends_on (先串行锁接口 -> 依赖就绪自动真并行)"]
        F2["代码并行安全: verify 只读免互斥 / build 同目录与 worktree 隔离"]
        F3["运行控制: 时间预算 WRAP_UP / 补充指令 / 工作日志 / 固定目录 state/<client>/jobs"]
    end

    subgraph L3["L3 · Worker 抽象层 (internal/worker) — 唯一标准接口墙"]
        W1["纯结构化 RunSpec (Instructions / Permissions / MCPServers / Hooks / Profile)"]
        W2["Backend 接口: Run / Probe / Reclaim / HandleHook"]
        W3["Capabilities 能力声明 (缺失某能力的 CLI 优雅降级)"]
    end

    subgraph L4["L4 · CLI 后端 × CC-Switch 独立 Home API 并发池"]
        B1["backends/codex"]
        B2["backends/claude (即插即用)"]
        B3["backends/gemini (即插即用)"]
        P1["Provider A · 独立 Home · API 上限 50"]
        P2["Provider B · 独立 Home · API 上限 16"]
        B1 --> P1
        B1 --> P2
        B2 --> P2
    end

    L1 --> L2 --> L3 --> L4
```

### 2.1 三模式（build / verify / scout）× 两层级 × 回收策略绑定（对外统一中立 `duet_*` 工具名）

对外工具统一为 `duet_run`、`duet_watch`、`duet_summary`、`duet_list`、`duet_result`、`duet_output`、`duet_cancel`、`duet_steer`、`duet_time`、`duet_handoff`（不再保留 `codex_*` 命名或旧 4 模式兼容映射）。

| 层级 `scope` ＼ 模式 `mode` | `build`（可写代码、联调、验证） | `verify`（严格只读源码，测试仅写独立测试区） | `scout`（只读侦察，只交现场地图） | 回收策略（策略绑定层级，动作由后端执行） |
| :--- | :--- | :--- | :--- | :--- |
| **`coordinator`（总包）** | 接复杂大模块，可拆 `leaf`，负责联调回归 | 独立只读审计，可拆只读 `leaf`，末行必出 `VERDICT` | —（固定 leaf） | **持久会话 + 循环保留 N 个 + 空闲自动调用 `Backend.Reclaim`** |
| **`leaf`（叶子）** | 单点修改 / 写测试，**物理不挂子派发工具** | 单点只读取证 / 读大日志，**物理不挂子派发工具** | 按符号定位、画现场地图，交付经 `context_from` 接力给 build | **一次性 `ephemeral`（用完即焚）** |

只读（scout、verify、只读 build）不依赖操作系统沙箱：引擎在开工前后各拍一次 git 工作区快照比对，改动即在回执标 `readonly=VIOLATED` 并列出文件。

### 2.2 CC-Switch 多 API 并发池与唯一配置 `duet.json`

- **唯一配置源**：全系统仅一份 `~/.local/share/duet/duet.json`（废除 `host.json` + `policies.json` + `modules.json` + 环境变量多源覆写）；状态固定存于 `~/.local/share/duet/state/<client>/jobs`（不再按版本号裂变空目录）。
- **独立 Home 强制隔离**：每个 CC-Switch Provider 使用专属独立 Home 目录，绝不混用个人桌面端 `~/.codex`；目录内 100% 为 Duet 任务，回收极简且绝对零误伤个人会话（无需任何外挂 `sqlite3` 或孤儿清扫补丁）。
- **零阻塞领槽**：通用文件锁池 `state/slots/<provider>/` 直接对齐该 API 的 `max_concurrency`；排队等待上游 `depends_on` 或等同目录写入锁的任务**不提前占 API 槽位**，真正启动执行时才领槽。

```json
{
  "providers": {
    "codex-primary": {
      "backend": "codex",
      "cli": "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex",
      "home": "/Users/<your-user>/.codex-pool-primary",
      "model": "gpt-6.3-astra",
      "max_concurrency": 50
    },
    "codex-audit": {
      "backend": "codex",
      "cli": "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex",
      "home": "/Users/<your-user>/.codex-pool-audit",
      "model": "gpt-6.3-astra",
      "max_concurrency": 16
    }
  },
  "default_provider": "codex-primary",
  "overrides": {
    "coordinator": [["codex-audit"]]
  },
  "coordinator_keep": 200
}
```

### 2.3 统一拓扑串并行（DAG）调度流

主聊天与总包共用同一套 DAG 规则（仅模块级 vs 任务级粒度差异）：**逻辑未解耦先串行锁接口 → 依赖就绪且写集互斥即真并行 → 同一核心文件重活按窄上下文串行分波 → 汇合回归与多路并行只读终审**。

```mermaid
flowchart LR
    S1["前置串行\n锁共享接口契约 / 基线\n(未解耦绝不硬并行)"]
    P1["真并行 A\nbuild (独立 worktree)"]
    P2["真并行 B\nbuild (无重叠目录)"]
    P3["真并行 C\nverify (只读取证控上下文)"]
    S2["串行汇合\n合并联调 / 分层 0 跳过实测\n(等待期间不占 API 槽)"]
    A1["多路并行只读审计\nverify -> VERDICT: PASS\n空闲自动回收旧会话"]

    S1 -->|"depends_on 解锁"| P1
    S1 -->|"depends_on 解锁"| P2
    S1 -->|"depends_on 解锁"| P3
    P1 --> S2
    P2 --> S2
    P3 --> S2
    S2 --> A1
```

---

## 三、通用开发宪法（原文只在提示词源头维护）

宪法正文只有一个真源：[`mcp/native/prompts/rules.txt`](../mcp/native/prompts/rules.txt)（全员：八项红线 #1–#8、五条防线 A–E、回执硬格式）与 [`mcp/native/prompts/dispatch.txt`](../mcp/native/prompts/dispatch.txt)（主聊天与总包：三步走、分工并行、施工单、终审）。`duet skill` 生成的 Skill 与每张派单注入的提示词都由它们拼出，本文档不再复述，避免两份打架。

## 四、四阶段严格执行闭环与防走过场硬机制

### 4.1 四阶段标准闭环

1. **Stage 0 · 动手前（归因 → 闸门 → 对齐）**
   - **三层递进归因**：按「① 整体架构与边界 → ② 模块定义与广义输入输出 → ③ 模块内部实现」追根因，坚持架构自然消解优先。
   - **动接口/工具前三问**：① 能否靠闭口强类型 Schema 在校验期直接消灭非法入参？② 能否靠纯减法拆分组/懒加载让无关能力不出现在桌面？③ 连续失败是否缺统一熔断而非靠文字劝阻？
   - **方案复核**：确认方案零兼容壳、零脑补双形态、通过「删一半测试」、已知对称位置已纳入、并行写集与串行分波无冲突（受影响的旧测试留待改完跑测暴露后在 Stage 2 统一清理对齐）。
   - **生硬补丁三审准入（仅别无他法时启用）**：确证架构无法消解时，须依次通过「主协调者写前复核 → 功能域只读审计 → 专项架构宪法只读审计」并写明原因。
   - **用户对齐与必须汇报**：每批动手或派单前，必须**把用户当小白、用大白话**汇报清楚 4 件事（① 本批改什么、为什么改；② 动哪几块、不动哪几块；③ 怎么分批/并行；④ 怎么验收）；**汇报是硬要求，拍板按需**——仅遇到重大架构分岔、破坏性变更或方案取舍时停等用户拍板，已明确的批次汇报清楚后即可顺滑推进。
2. **Stage 1 · 契约冻结与拓扑派发**
   - 前置串行锁死共享接口、数据结构与基线；
   - 解锁后互斥逻辑域真并行；同一核心文件连续重活按窄上下文分波串行（Wave 1 → Wave 2），绝不硬塞单个 Worker；
   - 按 2 层封顶派发（大模块 `coordinator`，明确小活直派 `leaf`）。
3. **Stage 2 · 集成汇合与分层零跳过验真**
   - 合并分支并按 **防线 A** 交叉核对无真源分裂；
   - 按 **防线 B** 按影响面分层零跳过测试（模块内部跑本模块，接口改动加跑调用方，合入主干或封版才跑全量）（附真实命令与实测统计，优先走 `duet evidence` 凭据验真），如涉及算法/语义内核同步跑黄金基准与不变量对拍，并一次性对齐过时旧测试。
4. **Stage 3 · 多路并行终审、审后反向复核与滚动收尾**
   - 主聊天先完成 **防线 E-4 全量 `git diff` 自审** 并锚定变更文件向用户交底；
   - 大重构终审按逻辑域/视角 **多路并行派发冷启动窄上下文只读审计（`verify`）**（至少分「功能实证与反例」和「架构边界 + 反防御膨胀 + 四反专项」两路）；
   - **审后反向复核（硬门槛）**：主协调者逐条甄别审计缺口——真缺陷从根修净并复审直至全员 **`VERDICT: PASS`**；审计员提出的无反例怪边界防御加码明确拒收并说明依据；
   - **大白话批末汇报 + 讨论嵌入工作流 + 一批一批推进**：每批终审通过后，必须用**小白能懂的大白话**汇报本批实际改动、实测结果与剩余事项；随时承接用户新增的讨论、修正或想法，将「本批审核结论 + 用户新增讨论 + 剩余待办」直接合流更新进权威计划文档（已完成细节归档 Git 历史），生成下一批范围后顺滑推进，绝不丢弃用户新洞察。

### 4.2 防走过场硬执行矩阵（靠引擎与制度卡死，不靠自觉）

| 角色 | 引擎精准注入的核心红线（不灌无关墙文） | 引擎/沙箱物理硬拦截 | 强制证据锚点与回执硬门槛（禁空口打钩） |
| :--- | :--- | :--- | :--- |
| **主聊天 / 总包 (`coordinator`)** | Stage 0 归因与删一半测试、小白大白话批前必报（按需拍板）、DAG 拆波、防线 A 合流核对、防线 E-4 全量 diff 自审、审后反向复核、讨论嵌入分批推进 | `depends_on` 未齐自动阻塞且不占 API 槽；同目录可写互斥硬锁 | 动手前大白话汇报 4 要素（重大分岔/高风险再请示拍板）；收尾必附完整 `git diff --stat` + **防御性代码四类净增数目统计**逐项交底、审计缺口修/拒依据，以及大白话批末汇报与嵌入用户新讨论后的下一批方案 |
| **构建执行 (`build`)** | 入口硬报错、防线 C 禁骗绿、防线 D 禁擅自加防御、核心算法不变量零漂移 | `policy` 写集路径白名单硬拦；`leaf` 物理不挂 `duet_run` 禁 3 层转派 | 必附真实测试命令与 `passed/failed/skipped` 实测（或 `duet evidence` 凭据）；计划外防御须 `STATUS: NEED_APPROVAL` 停手报批 |
| **只读侦察 (`scout`)** | 只读、只交现场地图、不做审计与自审 | git 前后快照校验只读（不依赖沙箱）；固定 `leaf` | 回执缺【现场地图】标 `map=MISSING`；越权写入标 `readonly=VIOLATED` |
| **只读审计 (`verify`)** | 冷启动零历史偏见、实证反例、防线 D 反防御膨胀一票否决 + 双向约束、防线 E 四反巡检 | 默认强制 `read-only` 操作系统沙箱（物理禁改源码）；独立测试区隔离 | 首段【审计基线】（缺标 `audit_base=MISSING`）+ 固定结构化回执 + **防御性代码四类净增数目核验** + 末行强校验 `VERDICT: PASS \| FAIL \| INCOMPLETE`；任何阻断或防御建议必附**可复现失效路径**，无反例“万一论”无效 |

---

## 五、分阶段实施路线图

| 阶段 | 改造内容 | 验收标准 |
| :--- | :--- | :--- |
| **Phase 1：抽象层与后端下沉** | 新建 `internal/worker`；将 `internal/codex` 迁至 `internal/backends/codex`；将 `Reclaim` 与 `Probe` 收进后端并删掉 `sqlite3` 外挂和 `--adopt-orphans` 补丁 | 功能层零 `codex` 依赖，`go test -race ./...` 与三平台 `CGO_ENABLED=0` 全过 |
| **Phase 2：消灭 CLI 参数泄漏** | 移除 `spec.Extra`；提示词、权限、子 MCP、钩子意图全进 `worker.RunSpec`；`runHook` 与压缩检测下沉后端 | 换任意新 CLI 只需新增 `internal/backends/<name>` |
| **Phase 3：单一配置 + CC-Switch API 池** | 上线单一 `duet.json` 与固定 `state/<client>/jobs`；通用 `provider` 文件锁池替代 `astra/sol`；移除硬编码 `3`/`16`；启动执行时领槽 | 同 CLI 多 API 渠道按真实上限独立限流，零队头阻塞、零桌面目录污染 |
| **Phase 4：2×2 正交模式 + 中立接口 + DAG + 硬执行工作流** | 对外统一 `duet_*` 与 `mode(build\|verify)` × `scope(coordinator\|leaf)`；支持主聊天直派 `leaf`（退化 1 层）；调度器原生支持 `depends_on` 与上游失败级联取消；落地 4.2 节分角色提示词注入与 `VERDICT`/`NEED_APPROVAL` 回执校验 | 跑通 1 层直派、2 层总包分包、DAG 自动解锁与多路只读审计终审闭环 |
