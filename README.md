<div align="center">

# 🎭 Duet MCP

**让多个 AI 按清晰的层级与依赖分工协作，最后在一个聊天窗口里交付经过独立审计与实测验真的结果。**

[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](mcp/native/go.mod)
[![Backends](https://img.shields.io/badge/Backends-Codex%20%7C%20Claude%20Code-6E56CF?style=flat-square)](docs/worker-config.md)
[![Clients](https://img.shields.io/badge/Clients-Antigravity%20%7C%20Codex%20%7C%20Claude%20Code-111827?style=flat-square)](#-一句话安装直接发给-ai)
[![License](https://img.shields.io/badge/License-MIT-22C55E?style=flat-square)](mcp/native/LICENSE)

[一句话安装（发给 AI）](#-一句话安装直接发给-ai) · [怎么使用](#-怎么使用) · [配置与多 API 池](#-配置-worker多-api-池与环境duetjson) · [四层架构](#-四层架构) · [进阶文档](#-进阶文档)

</div>

---

## 🤖 一句话安装（直接发给 AI）

> **Duet 本身只提供「规则 Skill + MCP 调度框架」**，底层的 Worker（Codex / Claude Code / CC-Switch 多 API 池）和本机环境（CPU / GPU / Conda）按你的机器灵活挂载。

不需要自己敲命令，直接把下面**一句话**复制发给你的 AI，它会自动探测你的本机环境、跟你确认要接的 Worker 与算力配置，再完成安装、配置和验活：

### 安装到 Antigravity（反重力 · macOS / Linux）

```text
请帮我安装并配置 Duet MCP（https://github.com/YuhangJia123/duet-mcp）：先只读检查我本机的 Go 1.25+、已安装的 CLI（Codex / Claude Code）、CC-Switch 渠道以及 CPU/GPU/Conda 环境，跟我确认要用哪个 Worker、模型、并发上限和是否开启 GPU 后，再运行仓库的 install.sh（curl -fsSL https://raw.githubusercontent.com/YuhangJia123/duet-mcp/main/install.sh | sh）安装程序与 Skill，按我的确认写好 ~/.local/share/duet/duet.json（多 API 渠道使用独立隔离目录，不碰桌面端配置），最后运行 duet doctor 和一次最小只读测试验收并向我汇报。
```

> 装完后**重新加载一次 Antigravity** 即可生效；不会覆盖已有的其他 MCP 服务，也不会动你的桌面端 `~/.codex` / `~/.claude`。

### 安装到 Codex（同一份 MCP Skill）

Duet 只维护一份基于 MCP 的 Skill，Codex 与 Antigravity 共用；宿主差异（工具调用方式、后台监听命令）由安装的 AI 按「工具接入」一节自行适配。

```text
请帮我为 Codex 安装 Duet MCP（https://github.com/YuhangJia123/duet-mcp）：先按上面同样的只读检查与确认流程运行仓库的 install.sh 装好 duet 程序和 ~/.local/share/duet/duet.json，再按仓库 docs/worker-config.md 第 2 节用 duet skill 生成 ~/.codex/skills/duet/SKILL.md（把「工具接入」一节按 Codex 的实际工具名适配）、复制 references，并在 ~/.codex/config.toml 添加 mcp_servers.duet（args = ["serve", "codex"]），最后运行 duet doctor 并让 Codex 调一次 duet_list 验收。
```

### 安装到 Claude Code

先按上面任一方式装好 `~/.local/share/duet/duet.json`，再运行：

```sh
curl -fsSL https://raw.githubusercontent.com/YuhangJia123/duet-mcp/main/install.sh | sh -s claude
```

它把 Skill 装到 `~/.claude/skills/duet`（工具接入段已按 Claude Code 适配），并在用户级注册 MCP `duet serve claude`。Claude 派出的任务用哪个 worker，由 `duet.json` 的 `overrides` 里以 `claude` 为键的一项决定（优先于按模式的覆盖），例如 `"claude": "codexworker"`。

<details>
<summary><b>如果你想自己手动在终端安装（展开查看命令）</b></summary>

- **Antigravity**：
  ```sh
  curl -fsSL https://raw.githubusercontent.com/YuhangJia123/duet-mcp/main/install.sh | sh
  ```
- **Codex**：先运行上面同一条命令，再按 [docs/worker-config.md](docs/worker-config.md) 第 2 节接入 Codex 的 MCP 与 Skill。

</details>

---

## 🚀 怎么使用

装好并重新加载客户端后，不需要记任何复杂参数，直接用自然语言指挥即可。

### 第 1 步：验证接通

在项目里新开一个对话，直接说：

> 用 Duet 的 `duet_list` 查一下当前任务列表，先不要新建任务。

能返回列表（`(no jobs)` 也算正常）就说明已经接通。

### 第 2 步：按场景直接说话

Duet 内置**三模式 × 两层级分工**（`mode`: `build` 写代码 / `verify` 只读审计 / `scout` 只读侦察 × `scope`: `coordinator` 总包 / `leaf` 叶子；只读由 git 前后快照校验，不依赖沙箱）和原生 **`depends_on` 拓扑依赖**：

| 你想做什么 | 直接对 AI 这样说 | 底层自动怎么跑 |
| :--- | :--- | :--- |
| **简单小活（1 层直派）** | `用 Duet 派一个只读叶子任务，找出这个仓库的测试命令和入口文件，先别改代码。` | 直接派 `mode=verify, scope=leaf`（用完即焚，不套总包） |
| **复杂模块（2 层总包分包）** | `用 Duet 给这个大模块派一个总包，先看清代码再按目录拆分并行修改，联调测试全绿后交付。` | `mode=build, scope=coordinator`，总包自行拆 `leaf` 并联调 |
| **先串行锁接口，再并行开发** | `用 Duet 先串行定好共享接口契约，再通过 depends_on 并行推进模块 A 和模块 B，最后统一跑独立只读审计。` | 前置未完下游阻塞且**不占 API 槽**；前置一完成立刻自动并行解锁 |
| **先侦察再施工（省掉冷启动白读）** | `用 Duet 先派一个 scout 侦察，查清要改的函数、行号和验收命令；结束后把它的结果用 context_from 交给 build 叶子去改。` | `mode=scout`（只读、固定 leaf、只交现场地图）；build 单按 `context_from=[{job,uid}]` 由服务端注入侦察原文，主聊天不转述，verify 仍冷启动 |
| **独立只读审计** | `用 Duet 对刚才的改动跑独立只读审计，检查有没有回归和防御性代码膨胀，最后给出 VERDICT。` | `mode=verify` 只读沙箱，回执顶部自动校验 `verdict=PASS\|FAIL\|INCOMPLETE` |
| **在途补充 / 加时 / 断线续查** | `给正在跑的任务补充要求：顺便补空输入单测` / `再加 30 分钟` / `先查上次任务还在不在，别重派` | 自动走 `duet_steer`、`duet_time`、`duet_list` / `duet_watch` |

### 第 3 步：想改配置或排查时（也可以直接让 AI 帮你做）

- **查环境与渠道状态**：让 AI 或在终端跑 `~/.local/bin/duet doctor`
- **查看/手动触发过期会话回收**：`~/.local/bin/duet retention antigravity`（加 `--apply` 立即清理；平时所有任务空闲后会自动回收）
- **修改 `duet.json` 后生效**：`pkill -TERM -f "duet resident"`（下次派单自动按新配置拉起）

---

## ⚙️ 配置 Worker、多 API 池与环境（`duet.json`）

全系统只有唯一配置文件 **`~/.local/share/duet/duet.json`**。换模型、调并发上限、切 CLI，或者通过 CC-Switch 接入多个 API 池，**都只需要改这一份 JSON，完全不需要改代码**。

### 1. 常见用法：单 CLI 开箱配置

只装了一种 CLI（例如 Codex 或 Claude Code）时，只需配置一个 Provider，所有 `build` / `verify` 任务默认共用它：

```json
{
  "providers": {
    "primary": {
      "backend": "codex",
      "cli": "/absolute/path/to/codex",
      "home": "/Users/<your-user>/.local/share/duet/homes/primary",
      "model": "<your-model>",
      "effort": "high",
      "max_concurrency": 16
    }
  },
  "default_provider": "primary",
  "coordinator_keep": 200
}
```

### 2. 可选进阶：多 API 池或按模式分流（`overrides`）

如果你用 CC-Switch 挂了多个 API 渠道，或者同时装了多种 CLI（支持 `"codex"` / `"claude"`），可以在 `providers` 里并列声明多个渠道，再按需用 `overrides` 按 `mode`（`build` / `verify`）、`scope`（`coordinator` / `leaf`）或 `scope:mode` 灵活分流：

```json
{
  "providers": {
    "pool-a": {
      "backend": "codex",
      "cli": "/absolute/path/to/codex",
      "home": "/Users/<your-user>/.local/share/duet/homes/pool-a",
      "max_concurrency": 32
    },
    "pool-b": {
      "backend": "claude",
      "cli": "/absolute/path/to/claude",
      "home": "/Users/<your-user>/.local/share/duet/homes/pool-b",
      "channels": [
        { "name": "official", "max_concurrency": 2 },
        { "name": "relay", "max_concurrency": 25, "env": { "ANTHROPIC_BASE_URL": "https://relay.example" } }
      ]
    }
  },
  "default_provider": "pool-a",
  "overrides": {
    "build": [["pool-b", "official"], ["pool-b", "relay"], ["pool-a"]],
    "verify": [["pool-b", "relay"]]
  },
  "coordinator_keep": 200
}
```

- **worker = [provider, channel]**：`overrides` 的值是按优先级排好的 worker 列表，每个 worker 写成 `["provider", "channel"]`；没有 `channels` 的 provider 写成 `["provider"]`，其余写法一律报错。任务从第一个有空位的 worker 开始，遇限流（429）或上游不可用（502/503/504）就冷却它、顺着换到下一个，可跨 CLI（例如 Claude 官方满了换 Codex）；续跑的会话只在原 provider 的 worker 里换；
- **`home` 隔离**：建议每个 Worker 使用独立 Home 目录，绝不混用个人桌面端 `~/.codex` / `~/.claude`，保证自动回收零误伤；
- **`channels` 顺序顺延与限流切备**：同一个 Worker 下可挂载多条上游渠道（如第 1 条官方 Pro 订阅 `max_concurrency: 2`、第 2 条第三方中转 API `max_concurrency: 50`），共用同一个 `home` 与会话，按数组顺序依次顺延领槽、遇 429/额度耗尽自动冷却切备，并支持 `duet cc-switch list` / `duet cc-switch import <provider> --apply` 从 CC-Switch 只读导入；
- **CPU / GPU 与 Conda**：默认纯 CPU 零依赖运行；如需实卡测试或环境发现，在 `duet.json` 中按需补充 `gpu`（GPU 授权配置）和 `conda`（绝对路径）即可。详见 [配置与多 API 池指南](docs/worker-config.md)。

---

## 🧭 四层架构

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

- **模式、功能、Worker 抽象、CLI 后端 × API 池四层解耦**：上层零 CLI 参数泄漏，新增其他 CLI 只需添加 `internal/backends/<name>` 并在 `settings.go` 登记。
- **启动领槽 + 空闲自动回收**：排队等待 `depends_on` 或同目录写入锁的任务不提前占 API 槽；总包任务超出 `coordinator_keep` 后在空闲时自动清理对应独立 Home 的旧会话。
- **通用开发宪法硬门禁**：内置五条架构防线（A–E）、算法/语义内核 ≠ 代码实现壳、防御性代码净增核验，以及 `verdict=` / `approval=NEED_APPROVAL` 回执标牌。

---

## 📚 进阶文档

| 文档 | 内容 |
| :--- | :--- |
| [docs/architecture-blueprint.md](docs/architecture-blueprint.md) | Duet 四层架构与通用开发工作流终稿 |
| [docs/worker-config.md](docs/worker-config.md) | 单一配置 `duet.json` 与 CC-Switch 多 API 并发池指南 |
| [docs/antigravity.md](docs/antigravity.md) | Mac / Linux 手动接入反重力分步指南 |
| [docs/mac-upgrade.md](docs/mac-upgrade.md) | 已有 Mac 安装的平滑升级步骤 |
| [skill/go/workers.md](skill/go/workers.md) | `2×2` 模式、DAG 依赖、时间预算与测试凭据规范 |
| [skill/go/handoff.md](skill/go/handoff.md) | 服务故障时的安全交接与恢复流程 |
| [mcp/native/prompts](mcp/native/prompts) | 分角色提示词与共同协作宪法原文 |
| [mcp/native](mcp/native) | Go 原生 MCP 服务源码 |

---

<div align="center">
<sub>Go 原生服务基于 <a href="https://github.com/buerka/codex-mcp">buerka/codex-mcp</a> 演进，保留 <a href="mcp/native/LICENSE">原 MIT 许可</a>。</sub>
</div>
