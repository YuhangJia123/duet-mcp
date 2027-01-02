# 升级已有的 Mac 安装

适用于已配置反重力 / Codex 本地安装的 Mac。需要 Go 1.25.0+、`jq` 和 Node.js（仅用于升级后 MCP 握手烟雾测试）。

## 1. 准备 `~/.local/share/duet/duet.json`

Duet 只读取唯一配置 `~/.local/share/duet/duet.json`（不再读取旧的 `host.json`、`policies.json`、`modules.json`）。升级前请确认已按 [配置指南](worker-config.md) 创建 `duet.json`。

## 2. 编译、测试并原子切换

升级前先确认没有正在运行的旧任务；完成后退出旧的 `duet resident` 进程。

```sh
mkdir -p build/go
(cd mcp/native && go test -race ./... && go vet ./...)
(cd mcp/native && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=duet" -o ../../build/go/duet-darwin-arm64 .)
sh install-mac.sh
~/.local/bin/duet doctor
node tests/mac-go-smoke.mjs
```

Mac Intel 机器把上面命令中的 `arm64` 换成 `amd64`。

`install-mac.sh` 会自动：
1. 将旧二进制、`duet.json`、`mcp_config.json` 与 Skill 目录备份至 `~/.local/share/duet-backups/go.*`；
2. 把 `duet.json` 里 `overrides` 的旧写法（`"provider"`、`"provider/channel"`）改写成 worker 列表 `[["provider", "channel"], ...]`，单写 provider 的展开成它的全部渠道，再跑 `duet doctor` 校验；
3. 原子替换 `~/.local/share/duet/duet`；
4. 重新生成 `antigravity` 与 `codex` Skill（含 `workers.md` / `handoff.md`）；
5. 将 `~/.gemini/config/mcp_config.json` 中 `duet.enabledTools` 切换为 `contracts/tools.json` 列出的全部 `duet_*` 工具；
6. 运行 `duet doctor` 与 `tests/mac-go-smoke.mjs` 握手自检（任意一步失败自动回滚）。

升级前用 `jq` 核对 `~/.local/share/duet/state/*/jobs/*/job.json` 的 `State` 没有 `running` / `queued`。升级完成后重新加载反重力并新开会话：新 Skill 要求 build / verify 派单写明 `scope`，旧会话不写会被拒。
