# 单一配置 `duet.json`、CC-Switch 多 API 池与多客户端共用

Duet 废除了旧版分散的 `host.json`、`policies.json`、`modules.json`，全系统仅使用唯一配置源：

```text
~/.local/share/duet/duet.json
```

运行状态与任务记录统一保存在固定目录 `~/.local/share/duet/state/<client>/jobs`（不再按版本号裂变目录）；API 并发槽位文件锁位于 `~/.local/share/duet/state/slots/<provider>/`。

## 1. CC-Switch 多 API 并发池配置示例

同一个 CLI 二进制（例如 `codex`）可以绑定多个通过 CC-Switch 配置好的独立 `home` 目录，每个目录对应一个独立 API 渠道与真实并发上限：

```json
{
  "providers": {
    "codex-primary": {
      "backend": "codex",
      "cli": "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex",
      "home": "/Users/你的用户名/.codex-pool-primary",
      "model": "gpt-6.3-astra",
      "max_concurrency": 50
    },
    "codex-audit": {
      "backend": "codex",
      "cli": "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex",
      "home": "/Users/你的用户名/.codex-pool-audit",
      "model": "gpt-6.3-astra",
      "max_concurrency": 16
    }
  },
  "default_provider": "codex-primary",
  "overrides": {
    "coordinator:verify": "codex-audit"
  },
  "coordinator_keep": 200,
  "conda": "/Users/你的用户名/miniconda3/bin/conda",
  "modules": ["cc-switch", "gpu", "handoff", "research", "workspace"]
}
```

### 字段说明

- `providers.<name>`：
  - `backend`：CLI 后端类型（内置 `"codex"` 与 `"claude"`；未来新增其他 CLI 只需添加 `internal/backends/<name>` 并在 `settings.go` 登记）。
  - `cli`：CLI 可执行文件绝对路径（省略时从 `CODEX_BIN` / `CLAUDE_BIN` 或 `PATH` 查找）。
  - `home`：该 API 渠道专属的独立 Home 目录（必须已存在且为绝对路径；**强烈建议独立于个人桌面端 `~/.codex` / `~/.claude`**，实现 100% 隔离与零误伤自动回收）。
  - `model`：该渠道默认模型。
  - `effort`：可选默认推理档位（`low` / `medium` / `high` / `xhigh` / `max`）。
  - `max_concurrency`：该 API 渠道的真实并发上限（`1..256`，默认 `4`）。
- `overrides`：按 `scope:mode`（如 `coordinator:verify`）、`scope`（`coordinator` / `leaf`）或 `mode`（`build` / `verify`）把特定任务路由到指定 Provider；未命中时走 `default_provider`。
- `coordinator_keep`：每个客户端保留的已结束总包任务数（默认 `200`）；超过后自动淘汰最老任务目录，空闲时由对应后端的 `Reclaim` 自动回收对应会话。

### 并发与防阻塞机制

- **启动时领槽**：等待 `depends_on` 上游或同目录写入互斥的排队任务**不会提前占用 API 槽位**，真正启动执行时才领槽；
- **跨池零阻塞**：A 渠道满额不会阻塞路由到 B 渠道的任务；
- **无人为硬上限**：彻底移除旧版写死的每单 `3` 并发与全局 `16` 上限，完全由 `max_concurrency`、同目录可写互斥与 `depends_on` 共同调度。

## 2. Codex 与反重力共用同一份 `duet.json`

反重力按 [接入指南](antigravity.md) 配置 `args: ["serve", "antigravity"]`。若 Codex 也希望通过 MCP 调用 Duet：

```sh
mkdir -p ~/.codex/skills/duet/references
~/.local/bin/duet skill codex-mcp > ~/.codex/skills/duet/SKILL.md
cp skill/go/workers.md skill/go/handoff.md ~/.codex/skills/duet/references/
```

在 `~/.codex/config.toml` 添加：

```toml
[mcp_servers.duet]
command = "/absolute/path/to/duet"
args = ["serve", "codex"]
```

两个客户端的任务目录分别位于 `state/antigravity/jobs` 和 `state/codex/jobs`，同时共享 `state/slots/<provider>/` API 并发池，互不超额。修改 `duet.json` 后，等待运行中的任务结束再重启常驻服务即可生效。
