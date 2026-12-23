<div align="center">

# 🎭 Duet MCP

**让多个 AI 像乐团一样分工协作，最后在一个聊天窗口里交付经过独立审计的结果。**

[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](mcp/native/go.mod)
[![MCP](https://img.shields.io/badge/Protocol-MCP%20Native-6E56CF?style=flat-square)](mcp/native)
[![Clients](https://img.shields.io/badge/Clients-Antigravity%20%7C%20Codex-111827?style=flat-square)](#我该装哪个)
[![License](https://img.shields.io/badge/License-MIT-22C55E?style=flat-square)](mcp/native/LICENSE)

[快速开始（AI 全自动安装）](#-给-ai-的全自动安装提示词) · [协作架构](#-协作架构) · [日常用法](#-日常怎么用) · [手动安装](#-手动安装) · [进阶文档](#-进阶文档)

</div>

---

## ✨ 为什么用 Duet？

写代码、做科研或重构大项目时，单个 AI 容易上下文爆炸、既当运动员又当裁判员。**Duet** 把协作拆成清晰的两层：

- **主聊天只抓主线**：保留目标、约束、关键决定与最终验收，长日志和局部试错留在子任务里。
- **开发与审计天然分离**：开发负责人协调实现与联调；独立审计只读核证，必须给出明确的 `VERDICT: PASS / FAIL / INCOMPLETE`。
- **原生 Go 单文件运行**：编译后零 Python / Conda 依赖，支持后台事件监听（不轮询）、在途补充指令（`steer`）、动态加时（`time`）、增量工作日志（`work`）与断线续接。

---

## 🧭 协作架构

```mermaid
flowchart LR
    User["👤 你（主聊天）"] --> Coord["🎯 主助手\n拆解独立目标 · 验收汇总"]
    Coord -->|"mode=开发"| Dev["🛠️ 开发负责人 (Astra)\n联调 · 集成 · 回归"]
    Coord -->|"mode=审计（只读）"| Audit["🔍 独立审计 (Astra)\n反例核证 · VERDICT"]
    Dev -->|"实现 / 调研"| Sol1["⚡ 执行代理 (Sol)"]
    Audit -->|"只读调研 / 独立测试"| Sol2["⚡ 核证代理 (Sol)"]
    Dev -.->|"duet listen 后台唤醒"| Coord
    Audit -.->|"duet listen 后台唤醒"| Coord
```

---

## 🧩 我该装哪个？

| 你平时使用的客户端 | 需要安装什么 | 依赖要求 | 谁来执行子任务 |
| :--- | :--- | :--- | :--- |
| **Antigravity（反重力）** | Go 原生 `duet` 程序 + Skill | Go `1.25.0+`（仅编译时需要）+ 已登录的 Codex CLI | Astra 协调开发/独立审计，Sol 负责实现与调研 |
| **Codex** | 一份 Skill 文件夹 | **零额外依赖**（无需 Go / Python / MCP） | Codex 原生子代理 |

> 只用一个客户端就只装那一个；两个都用可以都装，两边共用同一套工作模式与验收规则。

---

## 🤖 给 AI 的全自动安装提示词

**懒得手动敲命令？直接把下面整段提示词复制发给你的 AI，它会自动检查环境、备份原配置、编译安装并完成验收。**

### 方式一：安装到 Antigravity（反重力 · macOS / Linux 通用）

```text
请帮我全自动安装并配置 Duet MCP（仓库地址：https://github.com/YuhangJia123/duet-mcp）到当前机器的 Antigravity 客户端，严格按以下步骤执行：

1. 环境检查：
   - 检查 `go version`（需 Go 1.25.0 或更高版本）以及 `command -v codex`（确认 Codex CLI 存在）。如缺少依赖，先明确告知我缺失项并停止。
   - 检查 `~/.local/bin/duet` 和 `~/.gemini/config/skills/duet` 是否已存在；若已有旧安装，先自动备份到 `~/.local/share/duet-backups/backup-<时间戳>/`，不要直接覆盖丢失原配置。

2. 获取源码并编译 Go 原生程序：
   - 将 https://github.com/YuhangJia123/duet-mcp 克隆到临时目录（或拉取最新 main）。
   - 进入 `mcp/native` 执行 `go build -o ~/.local/bin/duet .`，并运行 `~/.local/bin/duet doctor` 验证程序可用。

3. 安装 Antigravity Skill：
   - 创建 `~/.gemini/config/skills/duet/references`。
   - 运行 `~/.local/bin/duet skill antigravity > ~/.gemini/config/skills/duet/SKILL.md`。
   - 将仓库中的 `skill/go/workers.md` 和 `skill/go/handoff.md` 复制到 `~/.gemini/config/skills/duet/references/`。

4. 安全写入 MCP 配置：
   - 找到 Antigravity 的 MCP 配置文件（默认 `~/.gemini/config/mcp_config.json`），先备份原文件。
   - 在保留我原有所有 `mcpServers` 配置的前提下，合并添加 `"duet"` 项：
     - `command`: `~/.local/bin/duet` 的绝对路径
     - `args`: `["serve", "antigravity"]`
     - `env`: `{ "CODEX_BIN": "<command -v codex 的绝对路径>", "CODEX_MCP_ALLOW_NON_GIT": "1", "CODEX_MCP_MAX_FINAL": "4096" }`

5. 验收并汇报：
   - 用 `duet doctor` 及一次 `tools/list` 探测验证 MCP 服务能正常返回全部工具（含 `codex_run`、`codex_watch`、`codex_summary`、`codex_steer`、`codex_time` 等）。
   - 最后用简洁中文告诉我安装路径、备份路径，以及是否需要重新加载 Antigravity 生效。
```

### 方式二：安装到 Codex（零依赖，仅安装 Skill）

```text
请帮我从 https://github.com/YuhangJia123/duet-mcp 全自动安装 Duet 的 Codex Skill：

1. 克隆（或更新）该仓库到临时目录，定位到 `skill/codex/duet`。
2. 如果 `~/.codex/skills/duet` 已存在，先备份到 `~/.codex/skills-backup-duet-<时间戳>`。
3. 将 `skill/codex/duet` 完整复制到 `~/.codex/skills/duet`。
4. 验证 `~/.codex/skills/duet/SKILL.md` 存在且可读，然后告诉我已完成，提醒我重开 Codex 对话即可使用。
```

---

## 💬 日常怎么用？

装好并重新加载客户端后，直接用自然语言发指令即可：

| 常见场景 | 直接这样说 |
| :--- | :--- |
| **并行开发 + 审计** | `用 Duet 检查这次改动。请一个助手跑测试，另一个独立审计有没有漏掉的边界风险，最后汇总告诉我结果。` |
| **只读排障** | `用 Duet 只读查一下测试失败的根因，先别改代码，给出文件行号和最小复现证据。` |
| **在途补充要求** | `给正在跑的开发任务补充一条要求：顺便把空输入的单测也补上。` |
| **动态加时 / 不限时** | `给正在跑的任务再加 30 分钟` 或 `这次重构任务不限时，跑完测试再汇报。` |
| **断线恢复** | `先查上次的 Duet 任务还在不在，别重复开工，把最新进度汇总给我。` |

> 反重力派发的主任务默认预算 **30 分钟**；断线后只要后台 resident 仍在，重连即可查回原任务进度与工作日志。

---

## 🛠️ 手动安装

<details>
<summary><b>展开查看手动安装步骤（Antigravity & Codex）</b></summary>

### 1. Codex 手动安装
1. 点击页面右上角 **Code → Download ZIP** 并解压（或 `git clone https://github.com/YuhangJia123/duet-mcp.git`）。
2. 将 `skill/codex/duet` 整个文件夹复制到 `~/.codex/skills/duet`（若已有同名目录请先备份）。
3. 重开 Codex，在新对话中测试：
   > 用 Duet，允许你调用两个子代理。一个找项目入口，一个找测试命令。只读查看，不改文件，最后合并成一份入门指南。

### 2. Antigravity 手动安装
需要 **Go `1.25.0+`** 和已登录的 **Codex CLI**，在仓库根目录执行：

```sh
mkdir -p "$HOME/.local/bin" "$HOME/.gemini/config/skills/duet/references"
(cd mcp/native && go build -o "$HOME/.local/bin/duet" .)
"$HOME/.local/bin/duet" doctor
"$HOME/.local/bin/duet" skill antigravity > "$HOME/.gemini/config/skills/duet/SKILL.md"
cp skill/go/workers.md skill/go/handoff.md "$HOME/.gemini/config/skills/duet/references/"
```

然后在 `~/.gemini/config/mcp_config.json` 中合并加入 `duet`（详见 [首次接入指南](docs/antigravity.md)）。

</details>

---

## 📚 进阶文档

| 文档 | 内容 |
| :--- | :--- |
| [docs/antigravity.md](docs/antigravity.md) | Mac / Linux 首次接入反重力完整指南 |
| [docs/mac-upgrade.md](docs/mac-upgrade.md) | 已有 Mac 完整安装的平滑升级步骤 |
| [skill/go/workers.md](skill/go/workers.md) | 任务管理、并发监听、时间预算与测试凭据规范 |
| [skill/go/handoff.md](skill/go/handoff.md) | 服务故障时的安全交接与恢复流程 |
| [mcp/native/prompts](mcp/native/prompts) | 四种工作模式与共同协作规则原文 |
| [mcp/native](mcp/native) | Go 原生 MCP 服务源码 |

---

<div align="center">
<sub>Go 原生服务基于 <a href="https://github.com/buerka/codex-mcp">buerka/codex-mcp</a> 开发，保留 <a href="mcp/native/LICENSE">原 MIT 许可</a>。</sub>
</div>
