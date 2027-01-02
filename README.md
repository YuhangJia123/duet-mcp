<div align="center">

# 🎭 Duet MCP

**给 AI 编程团队立一部宪法：一个主聊天按 DAG 调度多个 AI 并行开发，每一步都过独立审计和实测门禁。**

[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](mcp/native/go.mod)
[![Workers](https://img.shields.io/badge/Workers-any%20agent%20CLI-6E56CF?style=flat-square)](#%EF%B8%8F-架构)
[![Clients](https://img.shields.io/badge/Clients-Antigravity%20%7C%20Codex%20%7C%20Claude%20Code-111827?style=flat-square)](#-快速开始)
[![License](https://img.shields.io/badge/License-MIT-22C55E?style=flat-square)](mcp/native/LICENSE)

[为什么需要](#-为什么需要-duet) · [开发宪法](#%EF%B8%8F-开发宪法) · [工作流](#-工作流) · [门禁](#-交付门禁) · [快速开始](#-快速开始) · [配置](#%EF%B8%8F-配置) · [架构](#%EF%B8%8F-架构)

</div>

---

## 💡 为什么需要 Duet

让 AI 写代码，单兵很快；让几个 AI 一起写，常见的是这些问题：

- **打地鼠**：一个 bug 修好了冒出两个，补丁一层叠一层；
- **防御膨胀**：到处加 try/except、兜底值和兼容壳，测试是绿了，代码越来越脏；
- **骗绿**：改测试迁就代码，跳过失败用例，"全部通过"不可信；
- **空口交付**：说"已完成、已验证"，拿不出真实命令和结果；
- **上下文失忆**：对话一长，目标、约定和已经证伪的方案都忘了；
- **乱并行**：几个 AI 改同一个文件，互相覆盖。

Duet 的办法是**两件东西配合**：

1. **一部开发宪法 + 一套工作流**：写进 Skill 和每张派单的提示词，规定主聊天怎么拆、怎么派、怎么审，worker 怎么做、怎么交；
2. **一个 MCP 调度引擎**：把命令行 AI 编程工具（CLI）接进来当 worker 干活——只要是 CLI 就能接，目前内置 Codex 和 Claude Code；同时把宪法里能机器检查的部分变成**硬门禁**——交付缺项会被标红，下游不会启动。

你只和主聊天说话，剩下的由它按宪法调度。

---

## ⚖️ 开发宪法

宪法对主聊天、总包、叶子和所有模式一律生效。原文只在 [`prompts/rules.txt`](mcp/native/prompts/rules.txt) 和 [`prompts/dispatch.txt`](mcp/native/prompts/dispatch.txt) 维护，项目自己的规则可以合并进来。

### 八项红线

| # | 红线 | 一句话 |
| :-: | :--- | :--- |
| 1 | 锁语义，不锁字面 | 核心算法、不变量、精度和黄金基准不许漂移；代码可以大胆等价重构，但要实测对拍 |
| 2 | 减法优先，零兼容壳 | 单向依赖、无导入环；旧兼容壳、双轨路径直接删，优先靠架构消解问题 |
| 3 | 分层零跳过验证 | 分清是代码、环境还是过时测试的问题；0 failed / 0 errors / 0 skipped，不为旧测试放松门禁 |
| 4 | 硬错误与警告分清 | 非法输入、正确性底线在入口直接报错并标明归属；非致命情况诚实给 WARNING / PARTIAL |
| 5 | 单一真源 | 每类配置、状态、契约全仓只有一个出口，下游只读，不许二次推导或黑名单堵洞 |
| 6 | 真解耦才并行 | 先锁共享接口；写集、测试、运行状态完全互斥才并行，同一文件的重活按顺序分波 |
| 7 | 消灭浪费与失真 | 不重复计算、不空占名额、不往上下文灌长日志，不用润色代替原始实测 |
| 8 | 消灭隐性假设 | 不写死特例和旧假设；显式声明优先，统一"验证通过才启用 / 未命中走安全默认 / 矛盾直接报错" |

### 五条防线

| 防线 | 防什么 | 怎么防 |
| :-: | :--- | :--- |
| **A** | 真源分裂 | 同一规则全仓唯一实现，合流时交叉核对 |
| **B** | 测试不可信 | 按影响面分层跑测：改模块内部跑本模块，改接口加跑调用方，合入主干或封版跑全量；偶发失败先查根因，不靠重跑凑绿 |
| **C** | 骗绿 | 禁止在生产代码加 monkey-patch、兼容壳去迁就写集外的旧测试 |
| **D** | 防御膨胀 | 禁止无根因吞错、静默兜底、怪边界防御；计划外的防御代码必须停手报批；每次合流统计四类防御代码的净增量 |
| **E** | 作者盲区 | 四反自审：能上游根治就不在下游补；校验膨胀成手搓解析器就砍掉换白名单；新接口做"删一半"测试；送审前把自己当成会乱打补丁的人，逐行审 diff |

### 归因分三层

每个问题进分类表时，自上而下找根因，能在上层消解的不降到下层打补丁：

> **整体架构与边界** → **模块定义与输入输出** → **模块内部实现**（外加一类：过时测试对齐）

---

## 🔄 工作流

### 角色

| | `build`（写代码） | `verify`（只读审计） | `scout`（只读侦察） |
| :--- | :--- | :--- | :--- |
| **主聊天** | 大脑：守目标、拆逻辑域、定接口、派单、核验、集成、汇报；简单的自己做 | | |
| **`coordinator` 总包** | 负责一个逻辑域：能自己写就写，需要时拆叶子，合流收口 | 多路审计的汇总 | — |
| **`leaf` 叶子** | 一件事、1～2 个源码文件、一条验收命令；不能再派 | 窄范围取证 | 交现场地图：文件、符号、行号、验收命令 |

最多两层。主聊天按速度决定写还是派：自己做比写施工单再等交回更快，就自己做；重的、能并行的、要通读大量代码或跑长测试的才派。

### 主聊天五项准则

| | 准则 | 要点 |
| :-: | :--- | :--- |
| **M1** | 目的锚定 | 开工先建（或接手已有的）计划文档：目标、可测指标、基线、验收口径、问题分类表、里程碑、**否决清单**。每个决策只按"推进目的多少"算收益 |
| **M2** | 先证据后投入 | 以提速、省资源为理由的改动，先用只读侦察在真实规模上拿到收益证据，不值就不派 |
| **M3** | 状态外置 | 长期内容进计划文档，各线进度进账本（`duet_ledger`），不靠对话记忆；到点全量整理，新想法、审计发现、原有待办逐条归类 |
| **M4** | 交付即核验 | 先查完成度，再审全量 diff，再合独立审计；全员 PASS 就合入主干，集成债不跨批 |
| **M5** | 决定权与汇报 | 架构分岔、破坏性变更、会改变既有产出的修复停下等你拍板；批前、批末各用大白话汇报四件事 |

### 一批工作怎么走

```mermaid
flowchart LR
    P["📋 计划文档\n目标 · 分类表 · 否决清单"] --> T["✍️ 三步走\n红线逐条 → 分类归因 → 派前检查"]
    T --> D["🕸️ 派出整张 DAG"]
    D --> B1["build A"] --> V1["verify A"]
    D --> B2["build B"] --> V2["verify B"]
    V1 --> M["🔀 合流 · 分层实测"]
    V2 --> M
    M --> F["🔍 多路终审"] --> R["📣 批末汇报\n写回计划文档"]
    R -.->|"下一批"| P
```

1. **三步走**：每批派单前写出①八项红线逐条"涉及/不涉及"，②问题分类表（按三层归因），③派前检查（写集互斥、施工单齐全）和送审前的全量 diff 六问。
2. **一次派出整张 DAG**：`depends_on` 只标真依赖，前置通过就自动启动下游，前置失败就级联取消；不逐波手动派。
3. **审计入图**：每条线写成 build → verify，下游同时依赖两者。审计没过只停这一条线，其余照跑。
4. **交付接力**：下游用 `context_from` 直接拿到前序交付原文，主聊天不转述；审计一律冷启动，避免被前序带偏。
5. **决策点挂起**：需要人看的节点加 `hold=true`，复核后放行或否决，不切断整张图。
6. **同仓库并行写**：build 声明 `writes` 路径，不重叠的同时跑，重叠的自动排队。
7. **定时巡检**：任务跑满 3 分钟、之后每 15 分钟，监听自动返回摘要，偏离施工单当场纠正。

### 审计与防打地鼠

- **多路终审**：大改动至少派两路冷启动审计——"功能实证与反例"和"架构边界 + 反防御膨胀"。
- **增量审计**：审计首段写【审计基线】（审到哪个 commit、哪些条目没过）；复审从基线起，先审本次改动，再按波及面扩大。
- **双向约束**：审计提出的防御加码如果拿不出可复现的反例，一律拒收。
- **补丁熔断**：同一目标连续两轮 FAIL、每轮都是新反例，就停止派修补单，先做架构复盘：是不是同一类问题、是不是在用黑名单堵洞、换成白名单契约能不能让整类反例不成立。

---

## 🚦 交付门禁

宪法里能机器检查的部分，由引擎硬性执行。`duet_summary` 顶部自动标出问题，未过门禁的任务停在 held，下游不会启动：

| 标牌 | 含义 |
| :--- | :--- |
| `verdict=PASS / FAIL / INCOMPLETE` | 审计结论；非 PASS 即挂起，证据不足只能给 INCOMPLETE |
| `status=PARTIAL / FAILED` | build 没做完 |
| `approval=NEED_APPROVAL` | worker 要加计划外防御代码，停手等批准 |
| `redlines=MISSING` | 总包没逐条写八项红线核查 |
| `proof=MISSING` | build 叶子缺真实测试命令与结果，或缺防御净增统计 |
| `map=MISSING` | scout 没交现场地图 |
| `audit_base=MISSING` | 审计没写基线，复审无法增量 |
| `readonly=VIOLATED` / `writes=VIOLATED` | 只读任务改了文件（引擎前后拍 git 快照比对），或写出了声明范围 |

此外：build / verify 派单必须写明 `scope`；叶子物理上拿不到派单工具；只读不依赖沙箱，靠 git 快照校验。

---

## 🚀 快速开始

### 安装

把对应的一句话发给你的 AI，它会先只读检查环境、跟你确认，再安装并验活。

**Antigravity（macOS / Linux）**

```text
请帮我安装并配置 Duet MCP（https://github.com/YuhangJia123/duet-mcp）：先只读检查我本机的 Go 1.25+、已安装的 CLI（Codex / Claude Code）、CC-Switch 渠道以及 CPU/GPU/Conda 环境，跟我确认要用哪些 provider、渠道、模型、并发上限和是否开启 GPU 后，再运行仓库的 install.sh（curl -fsSL https://raw.githubusercontent.com/YuhangJia123/duet-mcp/main/install.sh | sh）安装程序与 Skill，按我的确认写好 ~/.local/share/duet/duet.json（独立 home 目录，不碰桌面端配置），最后运行 duet doctor 和一次最小只读测试验收并向我汇报。
```

**Codex**（和 Antigravity 共用同一份 Skill）

```text
请帮我为 Codex 安装 Duet MCP（https://github.com/YuhangJia123/duet-mcp）：先按同样的只读检查与确认流程运行仓库的 install.sh 装好 duet 程序和 ~/.local/share/duet/duet.json，再按仓库 docs/worker-config.md 第 2 节用 duet skill 生成 ~/.codex/skills/duet/SKILL.md（把「工具接入」一节按 Codex 的实际工具名适配）、复制 references，并在 ~/.codex/config.toml 添加 mcp_servers.duet（args = ["serve", "codex"]），最后运行 duet doctor 并让 Codex 调一次 duet_list 验收。
```

**Claude Code**（先用上面任一方式装好 `duet.json`）

```sh
curl -fsSL https://raw.githubusercontent.com/YuhangJia123/duet-mcp/main/install.sh | sh -s claude
```

装完重新加载客户端、新开会话。安装不会覆盖你的其他 MCP，也不会动桌面端的 `~/.codex` / `~/.claude`。升级见 [docs/mac-upgrade.md](docs/mac-upgrade.md)。

### 使用

先说「用 Duet 的 `duet_list` 查一下任务列表，先别新建任务」，能返回列表就通了。之后直接说人话：

| 你想做什么 | 这样说 |
| :--- | :--- |
| 小活直接做 | 「派个叶子找出这个仓库的测试命令和入口文件，先别改代码」 |
| 大模块交给总包 | 「给这个模块派个总包，看清代码后拆开并行改，测试全绿再交」 |
| 先锁接口再并行 | 「先定好共享接口，再并行做 A 和 B，最后统一审计」 |
| 先侦察再施工 | 「先派 scout 查清要改的函数和验收命令，再交给 build 去改」 |
| 边做边审 | 「A、B 两条线都写成 build → verify，没过审的线先停」 |
| 途中调整 | 「给正在跑的任务补一句：顺便补空输入单测」/「再加 30 分钟」 |

排查用 `~/.local/bin/duet doctor`；改完 `duet.json` 后 `pkill -TERM -f "duet resident"`，下次派单按新配置启动。

---

## ⚙️ 配置

全部配置只有一个文件：`~/.local/share/duet/duet.json`。

| 概念 | 是什么 | 例子 |
| :--- | :--- | :--- |
| **provider** | 一个接入的 CLI 的配置：后端、程序路径、独立 home、模型 | `codex`、`claude` |
| **channel** | provider 下的一条上游 API 渠道，各有并发上限 | `official`、`relay` |
| **worker** | `[provider, channel]` 组合，任务真正跑在它上面 | `["claude", "official"]` |

```json
{
  "providers": {
    "claude": {
      "backend": "claude",
      "cli": "/absolute/path/to/claude",
      "home": "/Users/<you>/.local/share/duet/homes/claude",
      "channels": [
        { "name": "official", "max_concurrency": 2 },
        { "name": "relay", "max_concurrency": 25, "env": { "ANTHROPIC_BASE_URL": "https://relay.example" } }
      ]
    },
    "codex": { "backend": "codex", "cli": "/absolute/path/to/codex", "home": "/Users/<you>/.local/share/duet/homes/codex" }
  },
  "default_provider": "codex",
  "overrides": {
    "build":  [["claude", "official"], ["claude", "relay"], ["codex"]],
    "verify": [["codex"]]
  }
}
```

- **`overrides`**：按 `mode`、`scope`、`scope:mode` 或客户端名（`claude` / `antigravity` / `codex`）列出 worker，按优先级排；没命中就走 `default_provider` 的全部渠道。
- **自动切换**：遇 429 / 额度耗尽立即换下一个 worker；遇 502/503/504 先原地重试，满 5 次再换；可以跨 CLI。
- **适配 CC-Switch**：Duet 直接读取 [CC-Switch](https://github.com/farion1231/cc-switch) 里的渠道配置（只读）。你在 CC-Switch 的界面里可视化管理 API 渠道，再用 `duet cc-switch import <provider> --apply` 一键导入，不用手写密钥和地址。

全部字段、按角色配推理强度、GPU 授权、Conda、无沙箱机器等，见 [配置指南](docs/worker-config.md)。

---

## 🏗️ 架构

四层解耦，每层只认下一层的接口：

1. **模式层**：build / verify / scout × coordinator / leaf，决定注入哪些宪法条款、权限和回收策略；
2. **功能层**：DAG 调度、交付门禁、巡检、账本、GPU 授权、证据凭据；
3. **worker 抽象层**（`internal/worker`）：统一的运行规格，上层不碰任何 CLI 参数；
4. **后端层**（`internal/backends/<cli>`）：每个 CLI 一个适配器，只负责把统一的运行规格翻译成这个 CLI 的命令行、会话续接和回收。目前内置 Codex 和 Claude Code；接入新的 CLI 只需加一个适配器目录并在 `settings.go` 登记，宪法、工作流和门禁原样适用。

排队中的任务不占 API 名额，真正启动才领槽；任务编号在保留数量内循环复用；已结束的总包在空闲时自动回收会话。

---

## 📚 文档

| 文档 | 内容 |
| :--- | :--- |
| [mcp/native/prompts](mcp/native/prompts) | 宪法与各角色提示词原文 |
| [docs/architecture-blueprint.md](docs/architecture-blueprint.md) | 架构与工作流详解 |
| [docs/worker-config.md](docs/worker-config.md) | `duet.json` 全部字段与 CC-Switch 导入 |
| [skill/go/workers.md](skill/go/workers.md) | 监听、加时、门禁、并行写与合并的操作细节 |
| [skill/go/handoff.md](skill/go/handoff.md) | 服务故障时的交接与恢复 |
| [docs/mac-upgrade.md](docs/mac-upgrade.md) | 已有 Mac 安装的升级 |
| [docs/antigravity.md](docs/antigravity.md) | 手动接入 Antigravity |

---

<div align="center">
<sub>Go 原生服务基于 <a href="https://github.com/buerka/codex-mcp">buerka/codex-mcp</a> 演进，保留 <a href="mcp/native/LICENSE">原 MIT 许可</a>。</sub>
</div>
