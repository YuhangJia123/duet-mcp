# 升级已有的 Mac 全模块安装

仅适用于已配置两个客户端、备份目录和程序软链接的 Mac。请先准备 Go、jq 和 Node.js。新用户请看[首页](../README.md)。

从 duet 目录运行，编译器要求见 mcp/native/go.mod。Mac Intel 机器把 arm64 换成 amd64。安装脚本仅适合本项目已有的 Mac Go 全模块安装，保留原 host.json、policies.json 和 state。安装前结束旧任务。更新已运行的统一服务前，先等待任务结束并退出旧常驻进程。

```sh
mkdir -p build/go
(cd mcp/native && go test -race ./... && go vet ./...)
(cd mcp/native && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=go-local-4" -o ../../build/go/duet-darwin-arm64 .)
sh install-mac.sh
~/.local/bin/duet doctor
node tests/mac-go-smoke.mjs
```

最后一项是开发用的 MCP 握手检查。日常使用无需 Node。更新后重新加载反重力。默认运行 30 分钟，明确要求不限时传 timeout_sec=0。运行期间按请求用 codex_time 加时，codex_watch 查询剩余时间。常驻服务保留断线中的任务，主机或常驻服务重启后无法自动续跑。

Go 版已接入故障任务的事件监听、模型恢复检测、上下文检查点、文件指纹核对和回派原 Sol/Astra。自动停机需用户按 skill 文档为各宿主配置可信适配器。未配置时走宿主原生停机确认流程，不会未经确认重派。开发和审计共用入口，子任务按父任务隔离。旧版任务保留在 state，Go 任务独立保存在 state-go，长期保留的成果应复制到项目授权目录。模块用 modules.json 选择，GPU 另需 host.json 授权和配套 launcher。Windows 和 Linux 尚未实机验证。
