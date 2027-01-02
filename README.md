<div align="center">

# 🎭 Duet MCP

**一个聊天窗口指挥多个 AI：按 DAG 并行分工，交付前经过独立审计与实测验真。**

[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](mcp/native/go.mod)
[![Backends](https://img.shields.io/badge/Backends-Codex%20%7C%20Claude%20Code-6E56CF?style=flat-square)](docs/worker-config.md)
[![Clients](https://img.shields.io/badge/Clients-Antigravity%20%7C%20Codex%20%7C%20Claude%20Code-111827?style=flat-square)](#-安装)
[![License](https://img.shields.io/badge/License-MIT-22C55E?style=flat-square)](mcp/native/LICENSE)

[安装](#-安装) · [使用](#-使用) · [配置](#%EF%B8%8F-配置) · [工作流与门禁](#-工作流与门禁) · [架构](#-架构) · [文档](#-文档)

</div>

---

## ✨ 它是什么

Duet 由两部分组成：

- **一份 Skill**：告诉主聊天怎么拆任务、怎么派、怎么审；
- **一个 MCP 调度服务**：真正去启动 Codex / Claude Code 干活，管排队、并发、依赖、超时和回收。

你只和主聊天说话。它把活拆成一张任务图（DAG），派给后台的 worker 并行去做，每条线做完自动接上独立审计，过了门禁才往下走。

---

## 📦 安装

最省事的方式：把对应的一句话发给你的 AI，它会先只读检查你的环境、跟你确认配置，再安装并验活。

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

装完重新加载客户端、新开一个会话即可。安装不会覆盖你的其他 MCP，也不会动桌面端的 `~/.codex` / `~/.claude`。已有安装的升级见 [docs/mac-upgrade.md](docs/mac-upgrade.md)。

---

## 🚀 使用

**先验证接通**：新开对话说「用 Duet 的 `duet_list` 查一下任务列表，先别新建任务」，返回列表（`(no jobs)` 也算）就通了。

**然后直接说人话**：

| 你想做什么 | 这样说 | Duet 怎么跑 |
| :--- | :--- | :--- |
| 小活直接做 | 「派个叶子找出这个仓库的测试命令和入口文件，先别改代码」 | 一张 `leaf`，做完即焚 |
| 大模块交给总包 | 「给这个模块派个总包，看清代码后拆开并行改，测试全绿再交」 | 一个 `coordinator`，自己拆叶子、合流 |
| 先锁接口再并行 | 「先定好共享接口，再并行做 A 和 B，最后统一审计」 | `depends_on` 串起来，接口定好后自动并行 |
| 先侦察再施工 | 「先派 scout 查清要改的函数、行号和验收命令，再交给 build 去改」 | scout 的现场地图经 `context_from` 原样接给 build |
| 边做边审 | 「A、B 两条线都写成 build → verify，没过审的线先停，别的照跑」 | 审计入图，非 PASS 只挂起这一条线 |
| 途中调整 | 「给正在跑的任务补一句：顺便补空输入单测」/「再加 30 分钟」 | `duet_steer` / `duet_time` |

**排查时**：`~/.local/bin/duet doctor` 看环境与渠道；改完 `duet.json` 后 `pkill -TERM -f "duet resident"`，下次派单自动按新配置启动。

---

## ⚙️ 配置

全部配置只有一个文件：`~/.local/share/duet/duet.json`。

### 三个概念

| 概念 | 是什么 | 例子 |
| :--- | :--- | :--- |
| **provider** | 一个 CLI 的配置：后端、程序路径、独立 home、模型 | `codex`、`claude` |
| **channel** | provider 下的一条上游 API 渠道，各有并发上限 | `omni-mac`、`claude-official`、`relay` |
| **worker** | `[provider, channel]` 组合，任务真正跑在它上面 | `["codex", "omni-mac"]` |

### 最小配置

只有一个 CLI、一个账号时，一个 provider 就够了，所有任务都走它：

```json
{
  "providers": {
    "codex": {
      "backend": "codex",
      "cli": "/absolute/path/to/codex",
      "home": "/Users/<you>/.local/share/duet/homes/codex",
      "model": "<your-model>",
      "max_concurrency": 16
    }
  },
  "default_provider": "codex"
}
```

### 多渠道与按角色分流

给 provider 挂多条 `channels`，再用 `overrides` 按优先级列出每类任务用哪些 worker：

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
    "verify": [["codex"]],
    "antigravity": [["codex"]]
  }
}
```

- **键**：`mode`（`build` / `verify` / `scout`）、`scope`（`coordinator` / `leaf`）、`scope:mode`，或客户端名（`claude` / `antigravity` / `codex`，优先级最高）。没命中就走 `default_provider` 的全部渠道。
- **值**：worker 列表，每项写 `["provider", "channel"]`；没挂渠道的 provider 写 `["provider"]`。别的写法一律报错。
- **切换**：从第一个有空位的 worker 开始。遇 429 / 额度耗尽立即冷却、换下一个；遇 502/503/504 先原地重试，满 5 次再换。可以跨 CLI，例如 Claude 官方满了换 Codex。续跑的会话留在原 provider 里换渠道。
- **CC-Switch 导入**：`duet cc-switch list`、`duet cc-switch import <provider> --apply`，只读导入渠道。

推理强度（`effort`）按角色配、GPU 授权、Conda、同目录并行写、无沙箱机器等，见 [配置指南](docs/worker-config.md)。

---

## 🧭 工作流与门禁

### 分工

| | `build`（写代码） | `verify`（只读审计） | `scout`（只读侦察） |
| :--- | :--- | :--- | :--- |
| **`coordinator` 总包** | 负责一个逻辑域：能自己写就写，需要时拆叶子，合流收口 | 多路审计的汇总 | — |
| **`leaf` 叶子** | 一件事、1～2 个源码文件、一条验收命令 | 窄范围取证 | 画现场地图（文件、符号、行号、验收命令） |

- build / verify 派单必须写明 `scope`，不写直接报错；最多两层，叶子不能再派。
- 总包额度约 3～5 波、≤8 张叶子、30 分钟，超出就按依赖重新切分。
- 主聊天和总包都按速度决定自己写还是派：简单的直接写，不为派而派。

### DAG 调度

- **一次派出整张图**：`depends_on` 只标真依赖，前置过了门禁就自动启动下游；前置失败，下游级联取消。
- **审计入图**：每条线写成 build → verify，下游同时依赖两者。审计非 PASS 只停这条线，其余照跑。
- **交付接力**：下游用 `context_from` 直接拿前序交付原文，主聊天不转述；verify 一律冷启动。
- **决策点挂起**：需要人看的节点加 `hold=true`，复核后 `duet_release` 放行或 `duet_cancel` 否决。
- **同仓库并行写**：build 用 `writes` 声明路径，不重叠的同时跑，重叠的自动排队。
- **定时巡检**：任务跑满 3 分钟、之后每 15 分钟，监听自动返回一次摘要，偏离施工单当场纠正。

### 交付门禁

`duet_summary` 顶部会自动标出问题，未过门禁的任务停在 held，下游不启动：

| 标牌 | 含义 |
| :--- | :--- |
| `verdict=PASS / FAIL / INCOMPLETE` | 审计结论，非 PASS 即挂起 |
| `status=PARTIAL / FAILED`、`approval=NEED_APPROVAL` | build 没做完，或要加计划外防御代码，等批准 |
| `redlines=MISSING` | 总包没逐条写八项红线核查 |
| `proof=MISSING` | build 叶子缺【验证】或【防御净增】 |
| `map=MISSING` | scout 没交现场地图 |
| `audit_base=MISSING` | 审计没写基线（审到哪个 commit、哪些没过），复审无法增量 |
| `readonly=` / `writes=VIOLATED` | 只读任务改了文件，或写出了声明范围 |

### 开发宪法

内置八项红线与五条防线（A–E），原文只在 [`prompts/rules.txt`](mcp/native/prompts/rules.txt) 和 [`prompts/dispatch.txt`](mcp/native/prompts/dispatch.txt) 维护。要点：

- **按架构层级归因**：整体架构与边界 → 模块定义与输入输出 → 模块内部实现，能在上层解决的不降到下层打补丁；
- **按影响面分层跑测**：改模块内部跑本模块，改接口加跑调用方，合入主干或封版才跑全量，每层零跳过；
- **反防御膨胀**：禁止无根因吞错、静默兜底、兼容壳骗绿，计划外防御必须停手报批；
- **增量审计**：复审从上轮基线起，先审本次改动，再按波及面扩大；
- **计划文档 + 账本**：目标、问题分类表、里程碑和否决清单写进项目计划文档，各线进度记在 `duet_ledger`；派单前先查否决清单，证伪过的方向不重派。

---

## 🏗️ 架构

```mermaid
flowchart LR
    User["👤 你"] --> Main["🎯 主聊天\n拆域 · 定接口 · 验收"]
    Main -->|"scope=coordinator"| Boss["🏗️ 总包\n本域切分 · 合流"]
    Main -->|"scope=leaf"| Leaf0["⚡ 叶子"]
    Boss -->|"scope=leaf"| Leaf1["⚡ 叶子"]
    Main -->|"mode=verify"| Audit["🔍 独立审计"]
    Boss -.->|"listen 唤醒"| Main
    Audit -.->|"门禁标牌"| Main
```

四层解耦，每层只认下一层的接口：

1. **模式层**：build / verify / scout × coordinator / leaf，决定提示词、权限与回收策略；
2. **功能层**：DAG、门禁、巡检、账本、GPU 授权、证据凭据；
3. **worker 抽象层**（`internal/worker`）：统一的运行规格，上层不碰任何 CLI 参数；
4. **后端层**（`internal/backends/<cli>`）：Codex、Claude Code 各一个适配器，新增 CLI 只加一个目录。

**资源管理**：排队中的任务不占 API 名额，真正启动才领槽；任务编号在保留数量内循环复用，不会无限增长；已结束的总包超出 `coordinator_keep` 后，在空闲时自动回收会话。

---

## 📚 文档

| 文档 | 内容 |
| :--- | :--- |
| [docs/worker-config.md](docs/worker-config.md) | `duet.json` 全部字段、多渠道、effort、GPU、CC-Switch 导入 |
| [docs/architecture-blueprint.md](docs/architecture-blueprint.md) | 架构与通用开发工作流 |
| [docs/mac-upgrade.md](docs/mac-upgrade.md) | 已有 Mac 安装的升级步骤 |
| [docs/antigravity.md](docs/antigravity.md) | 手动接入 Antigravity |
| [skill/go/workers.md](skill/go/workers.md) | worker 操作细节：监听、加时、门禁、并行写与合并 |
| [skill/go/handoff.md](skill/go/handoff.md) | 服务故障时的交接与恢复 |
| [mcp/native/prompts](mcp/native/prompts) | 各角色提示词与开发宪法原文 |

---

<div align="center">
<sub>Go 原生服务基于 <a href="https://github.com/buerka/codex-mcp">buerka/codex-mcp</a> 演进，保留 <a href="mcp/native/LICENSE">原 MIT 许可</a>。</sub>
</div>
