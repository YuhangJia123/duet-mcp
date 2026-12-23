# 在 Mac 上首次接入反重力

这份指南使用 Mac 上的默认目录。已经装过 Duet 的用户请先核对[升级条件](mac-upgrade.md)。仓库根目录的 Python 脚本用于[历史部署](legacy-python.md)，首次接入 Go 版时不需要运行。

## 1. 检查准备工作

打开「终端」，输入 `cd` 和一个空格，把解压后的仓库文件夹拖进终端，按回车。逐行运行下面的命令。

```sh
go version
command -v codex
codex login status
```

需要 Go 1.25.0 或符合 [go.mod](../mcp/native/go.mod) 要求的更新工具链，以及已登录的 Codex CLI。如果找不到命令或尚未登录，先完成相应安装或登录。首次编译可能需要联网下载依赖。

## 2. 安装本地程序和分工说明

在同一个终端里复制运行下面整段。遇到已有安装会停下，避免覆盖。最后两行输出的路径下一步要用。

```sh
(
  set -eu
  bin="$HOME/.local/bin/duet"
  skill="$HOME/.gemini/config/skills/duet"
  if [ -e "$bin" ] || [ -L "$bin" ] || [ -e "$skill" ] || [ -L "$skill" ]; then
    echo '已有 Duet 文件，请先检查原安装。'
    exit 1
  fi
  command -v codex >/dev/null
  mkdir -p "$HOME/.local/bin"
  (cd mcp/native && go build -o "$bin" .)
  "$bin" doctor
  mkdir -p "$skill/references"
  "$bin" skill antigravity > "$skill/SKILL.md"
  cp skill/go/workers.md skill/go/handoff.md "$skill/references/"
  echo "$bin"
  command -v codex
)
```

看到 `gpu=false` 表示没有启用 GPU，不影响普通代码任务。如果命令报错，先处理错误，再继续配置。

## 3. 让反重力找到 Duet

打开反重力的 MCP 配置文件。这里使用 `~/.gemini/config/mcp_config.json`。如果客户端显示了其他路径，以客户端为准。先备份原文件。

把下面两处示例路径分别换成上一步输出的两行完整路径。若已有其他服务，只把 `"duet"` 这一项合并到已有的 `mcpServers` 中，保留其他配置。

```json
{
  "mcpServers": {
    "duet": {
      "command": "/Users/你的用户名/.local/bin/duet",
      "args": ["serve", "antigravity"],
      "env": {
        "CODEX_BIN": "/这里填第二行输出的完整路径/codex"
      }
    }
  }
}
```

## 4. 检查是否成功

重新加载反重力，打开一个 Git 项目，在新对话里说：

> 请用 Duet 的 codex_list 查看任务列表，先不要创建任务。

能返回列表（空列表也可以）说明服务已接通。接下来试一次真正的派工，这会使用你的 Codex 额度。

> 用 Duet 只读检查当前项目，找出 README 里的测试命令，只报告命令和出处，不执行测试。

能收到任务编号和最终结果，说明派工和回传都能用。自动停止临时子代理需要另外配置[宿主适配器](../skill/go/handoff.md)。
