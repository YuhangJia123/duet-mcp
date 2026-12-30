# 升级已有的 Mac 安装到 Duet v2

适用于已配置反重力 / Codex 本地安装的 Mac。需要 Go 1.25.0+、`jq` 和 Node.js（仅用于升级后 MCP 握手烟雾测试）。

## 1. 准备 `~/.local/share/duet/duet.json`

Duet v2 只读取唯一配置 `~/.local/share/duet/duet.json`（不再读取旧的 `host.json`、`policies.json`、`modules.json`）。升级前请确认已按 [配置指南](worker-config.md) 创建 `duet.json`。

## 2. 编译、测试并原子切换

升级前先确认没有正在运行的旧任务；完成后退出旧的 `duet resident` 进程。

```sh
mkdir -p build/go
(cd mcp/native && go test -race ./... && go vet ./...)
(cd mcp/native && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=v2.0.0" -o ../../build/go/duet-darwin-arm64 .)
sh install-mac.sh
~/.local/bin/duet doctor
node tests/mac-go-smoke.mjs
```

Mac Intel 机器把上面命令中的 `arm64` 换成 `amd64`。

`install-mac.sh` 会自动：
1. 将旧二进制、`mcp_config.json` 与 Skill 目录备份至 `~/.local/share/duet-backups/go.*`；
2. 原子替换 `~/.local/share/duet/duet`；
3. 重新生成 v2 版 `antigravity` 与 `codex` Skill（含 `workers.md` / `handoff.md`）；
4. 将 `~/.gemini/config/mcp_config.json` 中 `duet.enabledTools` 切换为中立的 11 个 `duet_*` 工具；
5. 运行 `duet doctor` 与 `tests/mac-go-smoke.mjs` 握手自检（任意一步失败自动回滚）。

升级完成后重新加载反重力即可开始使用 Duet v2（`2×2` 正交模式、`depends_on` DAG 调度、多 API 池与自动会话回收）。
