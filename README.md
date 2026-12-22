# Duet Go 本地版

Mac 已安装版使用 Go 入口。Codex 仅使用原生 Skill。反重力通过统一的 duet serve antigravity 调度。共同规则在 mcp/native/prompts/rules.txt，四种模式在同目录的 develop、review、implement、research 文本中。工具适配单独放在 tools 子目录。重新构建并安装即可同时生成两端 Skill。MCP 通过 host.json 的 cli 路径或 PATH 查找本地 Codex CLI。无需 Python 管理进程。项目解释器、Conda 和 Linux NVIDIA 隔离测试程序独立配置。

## 构建和验证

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

## 旧版 Python 文档

以下命令仅供维护旧版本，勿在已升级的 Mac 上运行。



Codex 只安装 Skill，使用宿主的内置子智能体。反重力安装 Skill 和 Worker MCP，Sol 负责执行，Astra 负责审计。二者默认使用本机 Codex CLI 的账号和默认模型。派工说明和验收规则来自 `skill/common`，客户端适配在 `skill/adapters`。

## 平时怎么用

- 在 Codex 里说“用 Duet 并行检查这两个模块，最后统一汇总”。
- 在反重力里说“用 Sol 做测试，让 Astra 只读审计”。默认 30 分钟，也可以说“这次不限时”或“给正在跑的 sol-3 加 30 分钟”。
- 重新连接时请先让反重力查询原任务。常驻服务支持管理连接断开后重新订阅。主机重启或服务进程被终止后，需重新检查任务现场。故障交接需要宿主确认临时代办已停止。
- 运行 `~/.local/bin/duet doctor` 查看已装模块、版本和 GPU 配置状态。运行 `~/.local/bin/duet research envs` 查看本机已有的 Conda 环境。不会自动安装科研依赖或切换终端环境。

## 首次安装

在本目录运行。反重力需要已有的 MCP 配置文件和可用的 Codex CLI。默认安装全部模块。

```sh
python3 -B build.py
python3 -B install.py
```

只选下表的一种组合。构建时选择模块，安装时沿用构建结果。现有运行目录受保护，勿重复执行首次安装覆盖正在运行的任务。

| 需要的功能 | 构建命令 | 首次安装命令 |
| --- | --- | --- |
| Codex 独立 Skill | `python3 -B build.py codex` | `python3 -B install.py codex` |
| 反重力核心版 | `python3 -B build.py antigravity --with none` | `python3 -B install.py antigravity` |
| 反重力加工作树和交接 | `python3 -B build.py antigravity --with workspace,handoff` | `python3 -B install.py antigravity` |
| 反重力全部功能 | `python3 -B build.py antigravity --with all` | `python3 -B install.py antigravity` |

可选项可用逗号组合。GPU 和 Conda 可以单独选择。

| 名称 | 作用 |
| --- | --- |
| workspace | 为并行写入准备独立 Git 副本，检查和合并补丁 |
| handoff | 故障后按需探测和登记交接，不常驻消耗模型请求 |
| research | 列出 Conda 环境与解释器 |
| gpu | 实卡授权、空闲卡选择、锁、测试调用和项目解释器启动器，需另接宿主 runner |
| cc-switch | 仅检查本机 CC Switch 目录。实际供应商沿用 Codex CLI 的配置，不读写密钥或切换供应商 |

## 版本与移植

- Codex Skill 生成和安装脚本可用 Python 3.9。生成的 Skill 运行时无需 Python、Go 或 Worker 服务。反重力通过 MCP 和公开命令 `~/.local/bin/duet` 使用工具。
- Worker 管理程序支持 Python 3.9 或更新版本。Python 3.9 随包带有兼容的纯 Python TOML 解析器，不依赖联网或科研环境。生成的入口绑定构建用解释器。切换解释器时用目标 Python 重构建并增量升级。升级保留 host.json 和 state。独立可执行文件仍是后续可选方向，本版本不承诺无需 Python 的二进制部署。
- 从源码构建 MCP 需要 Go。构建脚本按 mcp/native/go.mod 检查实际工具链，当前最低为 1.27.4。已编译程序运行时无需 Go。构建产物按本机平台生成，不要把 Mac 二进制直接复制到 Linux。
- 项目 Python 与管理程序独立。实卡启动器采用 POSIX sh，按项目使用指定 Python 可执行文件。项目库、CUDA 和驱动的兼容性需单独核实。详见[给 AI 的 GPU 接入说明](skill/optional/gpu.md)。Mac 默认禁用实卡入口。
- 配置解耦已落在代码中：host.json 记录本机 Codex CLI、Conda 和可选 GPU runner 路径；policies.json 管并发、角色和日志保留；state 单独保存任务状态与证据。构建记录使用的 Python、Go、操作系统和架构。Codex 登录凭据和 CC Switch 密钥不会复制；模型空值表示复用本机 Codex CLI 的默认账号与模型。科研项目环境与 Worker Python 分开。
- 主机配置和任务数据保留在本机。备份位于 `~/.local/share/duet-backups`，可能含私有配置，请勿发布。首次安装回退命令为 `python3 -B install.py rollback 备份时间戳`。检测到安装后改动或 Worker 记录时会停止，先保留现场。
- Go 服务基于 buerka/codex-mcp 的 8e2c7f1fc402fbdec6185c69f362fc667a500e71，保留[原许可](mcp/native/LICENSE)。本地加入了任务时间管理。

## 验证

完整构建后执行下列检查。断线测试使用模拟 Worker，解释器测试用占位设备标识，不申请 GPU。

```sh
python3 -B tests/check.py
python3 -B tests/versions.py
python3 -B tests/reconnect.py
python3 -B tests/check.py --installed
(cd mcp/native && go test ./...)
```
