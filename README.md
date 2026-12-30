<div align="center">

# 🎭 Duet MCP (v2)

**让多个 AI 按清晰的层级与依赖分工协作，最后在一个聊天窗口里交付经过独立审计与实测验真的结果。**

[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](mcp/native/go.mod)
[![MCP](https://img.shields.io/badge/Protocol-MCP%20Native-6E56CF?style=flat-square)](mcp/native)
[![Clients](https://img.shields.io/badge/Clients-Antigravity%20%7C%20Codex-111827?style=flat-square)](#-我该装哪个)
[![License](https://img.shields.io/badge/License-MIT-22C55E?style=flat-square)](mcp/native/LICENSE)

[快速开始（AI 全自动安装）](#-给-ai-的全自动安装提示词) · [v2 四层架构](#-v2-四层零补丁架构) · [日常用法](#-日常怎么用) · [手动安装](#-手动安装) · [进阶文档](#-进阶文档)

</div>

---

## ✨ 为什么用 Duet v2？

写代码、做科研或重构大项目时，单个 AI 容易上下文爆炸、既当运动员又当裁判员。**Duet v2** 做了彻底的四层解耦重构：

- **模式、功能、Worker（CLI）、API 渠道（CC-Switch）四层分离**：上层零 CLI 参数泄漏，换新 CLI 只需新增 `internal/backends/<name>` 适配器。
- **`2×2` 正交分工（2 层封顶，小活自动退化为 1 层）**：
  - **`mode`**：`build`（构建、修改、联调与验证） \| `verify`（严格只读核查与独立审计，末行必出 `VERDICT: PASS / FAIL / INCOMPLETE`）
  - **`scope`**：`coordinator`（总包：可拆分 `leaf`，持久会话 + 空闲自动回收） \| `leaf`（叶子：物理禁止再转派，用完即焚；简单明确小活主聊天可直接派 `leaf`）
- **原生 DAG `depends_on` 拓扑调度**：未解耦的接口先串行锁定；依赖就绪自动真并行；排队等待期间**不提前占 API 槽位**；上游失败自动级联取消下游。
- **单一配置 `duet.json` + CC-Switch 多 API 并发池**：同一个 CLI 可绑定多个独立 Home 目录对应不同 API，按各渠道真实 `max_concurrency` 独立限流，彻底告别写死的 `3` / `16` 上限与桌面会话污染。
- **硬执行通用开发工作流**：内置五条架构防线（A–E）、算法/语义内核 ≠ 代码实现壳、防御性代码四类净增统计，以及 `duet_summary` 自动亮牌 `verdict=` / `approval=NEED_APPROVAL`。

详见 [Duet v2 架构与通用开发工作流终稿](docs/architecture-blueprint.md)。

---

## 🧭 v2 四层零补丁架构

```mermaid
flowchart LR
    User["👤 你（主聊天）"] --> Coord["🎯 主助手\n拆独立模块 · 定接口 · 验收汇总"]
    Coord -->|"mode=build / verify\nscope=coordinator"| Boss["🏗️ 总包 (coordinator)\nDAG 分波 · 联调 · 自动回收"]
    Coord -->|"小活直派 (1 层)\nscope=leaf"| DirectLeaf["⚡ 叶子 (leaf)\n用完即焚 · 禁转派"]
    Boss -->|"depends_on 并行\nscope=leaf"| Leaf1["⚡ 构建叶子 (build)"]
    Boss -->|"只读隔离上下文\nscope=leaf"| Leaf2["🔍 核查叶子 (verify)"]
    Boss -.->|"duet listen 后台唤醒"| Coord
    DirectLeaf -.->|"duet listen 后台唤醒"| Coord
```

---

## 🧩 我该装哪个？

| 你平时使用的客户端 | 需要安装什么 | 依赖要求 | 谁来执行子任务 |
| :--- | :--- | :--- | :--- |
| **Antigravity（反重力）** | Go 原生 `duet` 程序 + Skill | Go `1.25.0+`（仅编译时需要）+ 已登录的 Codex CLI（或已实现后端的 CLI） | `duet` MCP 通过 `duet.json` 调度已配置的 CLI × CC-Switch API 池 |
| **Codex** | 一份 Skill 文件夹 | **零额外依赖**（无需 Go / Python / MCP） | Codex 原生子代理 |

> 只用一个客户端就只装那一个；两个都用可以都装，两边共用同一套 `2×2` 工作模式与验收宪法。

---

## 🤖 给 AI 的全自动安装提示词

**懒得手动敲命令？直接把下面整段提示词复制发给你的 AI，它会自动检查环境、备份原配置、编译安装并完成验收。**

### 方式一：安装到 Antigravity（反重力 · macOS / Linux 通用）

```text
请帮我全自动安装并配置 Duet MCP v2（仓库地址：https://github.com/YuhangJia123/duet-mcp）到当前机器的 Antigravity 客户端，严格按以下步骤执行：

1. 环境检查：
   - 检查 `go version`（需 Go 1.25.0 或更高版本）以及 `command -v codex`（确认 Codex CLI 存在）。如缺少依赖，先明确告知我缺失项并停止。
   - 检查 `~/.local/bin/duet` 和 `~/.gemini/config/skills/duet` 是否已存在；若已有旧安装，先自动备份到 `~/.local/share/duet-backups/backup-<时间戳>/`，不要直接覆盖丢失原配置。

2. 获取源码并编译 Go 原生程序：
   - 将 https://github.com/YuhangJia123/duet-mcp 克隆到临时目录（或拉取最新 main）。
   - 进入 `mcp/native` 执行 `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=v2.0.0" -o ~/.local/bin/duet .`，并运行 `~/.local/bin/duet doctor` 验证程序可用。

3. 安装 Antigravity Skill：
   - 创建 `~/.gemini/config/skills/duet/references`。
   - 运行 `~/.local/bin/duet skill antigravity > ~/.gemini/config/skills/duet/SKILL.md`。
   - 将仓库中的 `skill/go/workers.md` 和 `skill/go/handoff.md` 复制到 `~/.gemini/config/skills/duet/references/`。

4. 生成或保留单一配置 `~/.local/share/duet/duet.json`：
   - 若 `~/.local/share/duet/duet.json` 不存在，创建一个默认单 Provider 配置（`backend: "codex"`、`cli` 填 `command -v codex` 绝对路径、`max_concurrency: 16`、`default_provider: "codex-primary"`、`coordinator_keep: 200`）。

5. 安全写入 MCP 配置：
   - 找到 Antigravity 的 MCP 配置文件（默认 `~/.gemini/config/mcp_config.json`），先备份原文件。
   - 在保留我原有所有 `mcpServers` 配置的前提下，合并添加 `"duet"` 项：
     - `command`: `~/.local/bin/duet` 的绝对路径
     - `args`: `["serve", "antigravity"]`
     - `enabledTools`: `["duet_run","duet_status","duet_list","duet_output","duet_cancel","duet_result","duet_watch","duet_summary","duet_steer","duet_time","duet_handoff"]`

6. 验收并汇报：
   - 用 `duet doctor` 及一次 `tools/list` 探测验证 MCP 服务能正常返回全部 11 个 `duet_*` 工具。
   - 最后用简洁中文告诉我安装路径、备份路径，以及是否需要重新加载 Antigravity 生效。
```

### 方式二：安装到 Codex（零依赖，仅安装 Skill）

```text
请帮我从 https://github.com/YuhangJia123/duet-mcp 全自动安装 Duet v2 的 Codex Skill：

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
| **串并行 DAG 拆活** | `用 Duet 先串行锁好共享接口，再通过 depends_on 并行推进模块 A 和模块 B，最后跑独立只读审计。` |
| **1 层直派小活** | `用 Duet 派一个只读叶子任务（mode=verify, scope=leaf），查出测试失败根因，先别改代码。` |
| **在途补充要求** | `给正在跑的任务补充一条要求：顺便把空输入的单测也补上。` |
| **动态加时 / 不限时** | `给正在跑的任务再加 30 分钟` 或 `这次重构任务不限时，跑完测试再汇报。` |
| **断线恢复** | `先用 duet_list 查上次的任务还在不在，别重复开工，把最新进度汇总给我。` |

> `coordinator` 默认预算 **30 分钟**（明确不限时传 `timeout_sec=0`）；`leaf` 默认 **5 分钟** 且用完即焚。

---

## 🛠️ 手动安装

<details>
<summary><b>展开查看手动安装步骤（Antigravity & Codex）</b></summary>

### 1. Codex 手动安装
1. 点击页面右上角 **Code → Download ZIP** 并解压（或 `git clone https://github.com/YuhangJia123/duet-mcp.git`）。
2. 将 `skill/codex/duet` 整个文件夹复制到 `~/.codex/skills/duet`（若已有同名目录请先备份）。
3. 重开 Codex，在新对话中测试：
   > 用 Duet，允许你调用两个只读子代理（mode=verify, scope=leaf）。一个找项目入口，一个找测试命令，只读查看不改文件，最后合并成一份入门指南。

### 2. Antigravity 手动安装
需要 **Go `1.25.0+`** 和已登录的 **Codex CLI**，在仓库根目录执行：

```sh
mkdir -p "$HOME/.local/bin" "$HOME/.gemini/config/skills/duet/references"
(cd mcp/native && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=v2.0.0" -o "$HOME/.local/bin/duet" .)
"$HOME/.local/bin/duet" doctor
"$HOME/.local/bin/duet" skill antigravity > "$HOME/.gemini/config/skills/duet/SKILL.md"
cp skill/go/workers.md skill/go/handoff.md "$HOME/.gemini/config/skills/duet/references/"
```

然后在 `~/.gemini/config/mcp_config.json` 中合并加入 `duet`（详见 [首次接入指南](docs/antigravity.md) 与 [多 API 池配置指南](docs/worker-config.md)）。

</details>

---

## 📚 进阶文档

| 文档 | 内容 |
| :--- | :--- |
| [docs/architecture-blueprint.md](docs/architecture-blueprint.md) | Duet v2 四层架构与通用开发工作流终稿 |
| [docs/worker-config.md](docs/worker-config.md) | 单一配置 `duet.json` 与 CC-Switch 多 API 并发池指南 |
| [docs/antigravity.md](docs/antigravity.md) | Mac / Linux 首次接入反重力完整指南 |
| [docs/mac-upgrade.md](docs/mac-upgrade.md) | 已有 Mac 完整安装升级到 v2 步骤 |
| [skill/go/workers.md](skill/go/workers.md) | `2×2` 模式、DAG 依赖、时间预算与测试凭据规范 |
| [skill/go/handoff.md](skill/go/handoff.md) | 服务故障时的安全交接与恢复流程 |
| [mcp/native/prompts](mcp/native/prompts) | 分角色提示词与共同协作宪法原文 |
| [mcp/native](mcp/native) | Go 原生 MCP 服务源码 |

---

<div align="center">
<sub>Go 原生服务基于 <a href="https://github.com/buerka/codex-mcp">buerka/codex-mcp</a> 演进，保留 <a href="mcp/native/LICENSE">原 MIT 许可</a>。</sub>
</div>
