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
    "coordinator:verify": [["codex-audit"]]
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
  - `home`：该 provider 专属的独立 Home 目录（必须已存在且为绝对路径；**强烈建议独立于个人桌面端 `~/.codex` / `~/.claude`**，实现 100% 隔离与零误伤自动回收）。
  - `model`：该 provider 默认模型。
  - `effort`：可选默认推理档位（`low` / `medium` / `high` / `xhigh` / `max`）。
  - `max_concurrency`：单通道模式下的并发上限（`1..256`，默认 `4`）；若配置了 `channels`，有效总并发自动等于所有启用渠道的 `max_concurrency` 之和。
  - `channels`（可选，**provider 与上游渠道解耦**，每个 provider + 渠道组合就是一个 worker）：在同一个 provider（共用 `home`、会话与记忆）下挂接多条上游渠道，**严格按数组先后顺序依次顺延**，每条渠道独立设置：
    - `name`：渠道标识（槽位锁目录位于 `state/slots/<provider>__<channel>/`）。
    - `max_concurrency`：该渠道独立并发上限（例如官方 Pro 设 `2`，备用中转 API 设 `50`）。
    - `env` / `unset_env` / `settings_file`：子进程级环境变量注入与清理（直连官方订阅时通过 `unset_env` 清掉 `ANTHROPIC_BASE_URL`/`ANTHROPIC_AUTH_TOKEN` 走 Keychain，备用渠道通过 `env` 或 `settings_file` 注入中转地址与密钥，互不污染 `home/settings.json`）。
    - `require_proxy` / `proxy_lease_file` / `proxy_probe_host`（可选，**严格 Fail-Closed 反向隧道门禁**）：要求该渠道必须经指定 `http(s)://host:port` 代理转发才允许启用。每次领槽与启动前实时校验租约进程存活并经该代理执行 `HTTP CONNECT` 端到端握手（绝不从本机直连探测）；隧道断开或上游代理不可用时立即跳过本渠道顺延至下一渠道；运行期间强制锁死 `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY` 与 `NO_PROXY=127.0.0.1,localhost,::1`，断线只报代理拒绝连接、绝不回退直连，并自动顺延切备。
    - `model` / `effort`：可选的按渠道覆盖模型与推理档位。
    - `cooldown_sec`：遇 429 / 额度耗尽，或 502/503/504 连续 5 次后的自动冷却秒数（默认 `300`，跨客户端持久化到 `state/cooldowns/`）。
    - `disabled`：设为 `true` 临时停用该渠道。

### 1.1 多渠道顺序顺延与 CC-Switch 一键导入

同一个 provider 可以挂载“官方订阅主渠道 + 第三方 API 备用渠道”，每个 provider + 渠道组合就是一个 worker，按数组顺序从上到下顺延：

```json
"claude": {
  "backend": "claude",
  "cli": "/opt/homebrew/bin/claude",
  "home": "/Users/你的用户名/.local/share/duet/homes/claude",
  "model": "claude-opus-5-5",
  "effort": "high",
  "channels": [
    {
      "name": "claude-official",
      "max_concurrency": 2,
      "unset_env": ["ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"],
      "cooldown_sec": 300
    },
    {
      "name": "relay-api",
      "max_concurrency": 50,
      "env": {
        "ANTHROPIC_BASE_URL": "https://your-api.example.com",
        "ANTHROPIC_AUTH_TOKEN": "sk-..."
      },
      "cooldown_sec": 300
    }
  ]
}
```

- **并发溢出顺延**：前 2 个并发任务优先使用第 1 条 `claude-official`，第 3 个并发任务自动顺延占用第 2 条 `relay-api` 槽位。
- **限流自动冷却与切备**：前序渠道返回 429 / 额度耗尽（或 502/503/504 连续 5 次）时自动记入冷却并无缝顺延重跑至下一健康渠道；冷却期结束后自动恢复优先。
- **续接粘滞**：`resume` 同一 `thread_id` 时优先留在上次成功渠道以保留 Prompt Cache，仅当原渠道冷却时自动切换。
- **从 CC-Switch 只读导入**：
  ```sh
  ~/.local/bin/duet cc-switch list --app claude
  ~/.local/bin/duet cc-switch import claude          # 预览（不改文件）
  ~/.local/bin/duet cc-switch import claude --apply  # 写入 duet.json (chmod 600)
  ```
- `overrides`：按客户端路由（`claude` / `antigravity` / `codex`，优先级最高）、`scope:mode`（如 `coordinator:verify`）、`scope`（`coordinator` / `leaf`）或 `mode`（`build` / `verify` / `scout`）把任务路由到 worker 列表；未命中时走 `default_provider`（它的全部渠道按顺序）。一个 worker 是一个 `["provider", "channel"]`，没有 `channels` 的 provider 写成 `["provider"]`，其余写法一律报错：
  ```json
  "overrides": { "build": [["claude", "claude-official"], ["codex", "omni-mac"], ["codex", "relay"]] }
  ```
  任务从第一个有空位、未冷却的 worker 开始；遇 429 或 502/503/504 冷却它并换下一个，可跨 CLI，模型、effort 与沙箱随该 worker 的 provider 切换（派单显式给的 model / effort 与角色 effort 表除外）；续跑会话只在原 provider 的 worker 里换。停用的渠道（`disabled`）自动跳过。升级时 `install.sh` / `install-mac.sh` 会先备份 duet.json，再把旧写法（`"provider"`、`"provider/channel"`）改写成这种格式，单写 provider 的展开成它的全部渠道。
- `coordinator_keep`：每个客户端保留的已结束总包任务数（默认 `200`）；超过后自动淘汰最老任务目录，空闲时由对应后端的 `Reclaim` 自动回收对应会话。

### 并发与防阻塞机制

- **启动时领槽**：等待 `depends_on` 上游或同目录写入互斥的排队任务**不会提前占用 API 槽位**，真正启动执行时才领槽；
- **跨池零阻塞**：A 渠道满额不会阻塞路由到 B 渠道的任务；
- **无人为硬上限**：彻底移除旧版写死的每单 `3` 并发与全局 `16` 上限，完全由 `max_concurrency`、同目录可写互斥与 `depends_on` 共同调度。

### 按角色配推理强度（`effort`）与 leaf 轮数上限

`overrides` 只决定用哪些 worker；推理强度按角色单独配，键为 `scope:mode`、`scope` 或 `mode`，越具体越优先：

```json
"effort": { "scout": "medium", "leaf:build": "low", "coordinator:build": "medium", "verify": "high" },
"leaf_max_turns": 40
```

- 不写 `effort` 时就用上面这张默认表；写 `{}` 表示不按角色配，交给 provider 的 `effort` 或 CLI 默认。
- 生效顺序：派单 `effort` → `effort` 表 → provider `effort` → CLI 默认。
- `leaf_max_turns` 限制 Claude 后端 leaf 的工具轮数（默认 40，`0` 为不限），防止单张工单把上下文滚成雪球；Codex 无对应参数，不受影响。

### 同目录并行写（`writes`）

build 派单可声明 `writes`（相对 cwd 的文件或目录）。写集不重叠的 build 可在同一工作区同时跑，重叠的排队；不填则独占整个 cwd。总包派出的 leaf 必须写在总包自己的 `writes` 范围内，不填则继承。结束时引擎用 git 前后快照核对改动是否超出 `writes`，越界标 `writes=VIOLATED`；同期其他写任务范围内的改动不算越界。同一工作区并行的 build 只跑自己范围内的测试，集成测试放到合流节点。

### 没有沙箱的机器（`"sandbox": "off"`）

有的机器起不了 CLI 自带的操作系统沙箱（例如 Linux 禁用了 user namespace，Codex 报 `bwrap: Creating new namespace failed`）。在对应 provider 里加 `"sandbox": "off"`，Duet 会直接以无沙箱参数启动该 CLI，不需要任何外部包装脚本：

```json
"codex-primary": { "backend": "codex", "cli": "/absolute/path/to/codex", "sandbox": "off" }
```

此时只读由两层兜底：后端权限（Claude 后端禁用 Edit/Write；Codex 无工具级权限，只有提示词约束）与 git 前后快照校验（改动即 `readonly=VIOLATED`）。可写任务没有沙箱时能写到 `cwd` 之外，这是该机器本身的限制。

## 2. Codex 与反重力共用同一份 `duet.json`

反重力按 [接入指南](antigravity.md) 配置 `args: ["serve", "antigravity"]`。若 Codex 也希望通过 MCP 调用 Duet：

```sh
mkdir -p ~/.codex/skills/duet/references
~/.local/bin/duet skill > ~/.codex/skills/duet/SKILL.md
cp skill/go/workers.md skill/go/handoff.md ~/.codex/skills/duet/references/
```

在 `~/.codex/config.toml` 添加：

```toml
[mcp_servers.duet]
command = "/absolute/path/to/duet"
args = ["serve", "codex"]
```

两个客户端的任务目录分别位于 `state/antigravity/jobs` 和 `state/codex/jobs`，同时共享 `state/slots/<provider>/` API 并发池，互不超额。修改 `duet.json` 后，等待运行中的任务结束再重启常驻服务即可生效。
