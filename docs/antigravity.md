# 在 Mac 上首次接入反重力（Duet v2）

这份指南使用 Mac 上的默认目录。已经装过旧版 Duet 的用户请看 [Mac 升级指南](mac-upgrade.md)。仓库根目录的 Python 脚本用于[历史部署](legacy-python.md)，首次接入 Go v2 版时不需要运行。

## 1. 检查准备工作

打开「终端」，进入仓库目录，逐行检查环境：

```sh
go version
command -v codex
codex login status
```

需要 Go 1.25.0+（见 [go.mod](../mcp/native/go.mod)）以及已登录的 Codex CLI。

## 2. 编译安装本地程序与 Skill

在仓库根目录运行下面整段（遇到已有安装会停下避免误覆盖）：

```sh
(
  set -eu
  bin="$HOME/.local/bin/duet"
  skill="$HOME/.gemini/config/skills/duet"
  if [ -e "$bin" ] || [ -L "$bin" ] || [ -e "$skill" ] || [ -L "$skill" ]; then
    echo '已有 Duet 文件，请先检查原安装或使用 mac-upgrade.md 升级。'
    exit 1
  fi
  command -v codex >/dev/null
  mkdir -p "$HOME/.local/bin" "$HOME/.local/share/duet"
  (cd mcp/native && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=v2.0.0" -o "$bin" .)
  "$bin" doctor
  mkdir -p "$skill/references"
  "$bin" skill antigravity > "$skill/SKILL.md"
  cp skill/go/workers.md skill/go/handoff.md "$skill/references/"
  echo "$bin"
  command -v codex
)
```

## 3. 创建唯一配置 `~/.local/share/duet/duet.json`（可选，多 API / 自定义模型推荐）

不创建时默认使用 `PATH` 或 `CODEX_BIN` 下的 `codex`，并发上限为 4。若需指定模型、提高并发上限或接入 CC-Switch 多 API 池，创建 `~/.local/share/duet/duet.json`（详见 [多 API 池配置指南](worker-config.md)）：

```json
{
  "providers": {
    "codex-primary": {
      "backend": "codex",
      "cli": "/absolute/path/to/codex",
      "model": "gpt-6.3-astra",
      "max_concurrency": 16
    }
  },
  "default_provider": "codex-primary",
  "coordinator_keep": 200
}
```

## 4. 在反重力中接入 Duet MCP

编辑 `~/.gemini/config/mcp_config.json`（先备份原文件），将 `"duet"` 合并到 `mcpServers` 中：

```json
{
  "mcpServers": {
    "duet": {
      "command": "/Users/你的用户名/.local/bin/duet",
      "args": ["serve", "antigravity"],
      "enabledTools": [
        "duet_run",
        "duet_status",
        "duet_list",
        "duet_output",
        "duet_cancel",
        "duet_result",
        "duet_watch",
        "duet_summary",
        "duet_steer",
        "duet_time",
        "duet_handoff"
      ]
    }
  }
}
```

## 5. 检查是否成功

重新加载反重力，在新对话里说：

> 请用 Duet 的 duet_list 查看任务列表，先不要创建任务。

能返回列表（`(no jobs)` 也算成功）说明服务已接通。再试一次 1 层只读直派：

> 用 Duet 派一个只读叶子任务（mode=verify, scope=leaf），找出当前项目 README 里的测试命令，只报告命令和出处，不改文件。
