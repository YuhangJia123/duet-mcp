# 故障交接与宿主停止接口

只在该任务的 Worker 确实失败、且原始票据、完整 UID 和工作目录一致时使用。原要求、已交付的进度及补充指令会从原 Worker 任务中取出。图像、多根工作区、已恢复线程等复杂范围暂停自动交接并人工处理。

## 自动监听和交接

在出现临时 Subagent 后，记住原任务返回的完整 listen 票据、当前工作目录、完整子代理 ID 与宿主名。保持主会话的上下文和新用户指令。在原 Git 工作目录启动后台监听并将输出送回主聊天。TICKET、CHILD、HOST 分别替换为票据、子代理 ID 和宿主名。

    ~/.local/bin/duet handoff watch TICKET CHILD HOST

恢复连接时程序只发送轻量 Reply only OK 检测，并按事件继续等候。首次失败后，完整适配器每报告新增 24 步、同模型另一个任务成功或收到 wake 时才重新检测。同一服务同模型的探测结果缓存一分钟。没有完整适配器时，宿主应在网络恢复等事件后调用 wake。监听每次用原完整票据，不得跨任务复用。

如果 ~/.local/share/duet/handoff.json 已为该宿主配置自动适配器，程序会向适配器要求安全暂停，收集检查点，再请求精准停止。只有它明确确认目标子代理及其后台操作均已停止，程序才会核对文件并按原模式回派。完成、超时、退出状态不明、身份不符、上下文不全或文件变化时不会重复派工。

如果没有适配器，程序仅报告 ready_request_checkpoint。主聊天须在本会话原生管理工具中让该 Subagent 到安全点暂停，确认它不再写入或有后台命令运行，再把五数组检查点写到原目录：

    ~/.local/bin/duet handoff checkpoint TICKET CHILD --paused <<'DUET_PROGRESS'
    {"done":["已完成"],"remaining":["待做"],"checks":["实际测试及结果"],"updates":["用户的新增要求"],"files":["src/file.go"]}
    DUET_PROGRESS

随后由宿主原生接口精准停止该 Subagent 和其后台操作，确认已停止后，在同一个工作目录执行：

    ~/.local/bin/duet handoff stopped TICKET CHILD --quiescent

程序会先做文件指纹复核，再按原模式、沙箱和剩余时间派工。若 Subagent 已完成则直接验收。绝不在没有停止确认时重派。

收到 submitted 后，向主聊天汇报原子代理 ID 和新 Worker 票据，用 duet listen 新票据继续监听。收到 check_delivery 时直接验收。收到 budget_exhausted 时报告时限已到。子代理提前完成且未配置完整适配器时结束 watch 监听，直接验收，勿调用 stopped 或 resume。

## 宿主适配器

自动停止依赖各宿主公开且可用的管理接口。把自己的本地适配器写成可执行文件，并在 ~/.local/share/duet/handoff.json 单独配置宿主路径。文件由用户自行创建，不包含令牌：

    {
      "adapters": {
        "antigravity": "/绝对路径/antigravity-duet-bridge",
        "codex": "/绝对路径/codex-duet-bridge"
      },
      "stop_only": {}
    }

每次调用启动一次适配器进程，从标准输入读到 EOF 获取一条 JSON 请求，从标准输出只写一条 JSON 响应。每次响应都必须原样回显 action、ticket、child、host 和 cwd，绝不将不匹配的响应当成确认。status 可用 steps 返回累计步数，state 只能返回 running、paused、stopped 或 completed。pause 返回 paused、quiescent=true 和五数组 progress，或 completed。stop 返回 stopped 且 quiescent=true，或 completed。停止后程序还会要求一次 status=stopped 确认。watch 是监听本身。wake 是宿主外部事件通知，可调用 duet handoff wake TICKET CHILD HOST。

若宿主只提供停止接口，可把它放入 stop_only。主聊天收到检查点请求后，自己保存五数组检查点并处理 Subagent 的安全暂停，之后调用：

    ~/.local/bin/duet handoff resume TICKET CHILD HOST

适配器必须精准停止指定子代理，等待其所有后台命令退出，并返回 stopped 与 quiescent=true。这个模式依赖主聊天确认检查点，不会自动读取模型隐藏上下文。

适配器属于可信的宿主集成。Duet 能核对它回传的身份与状态格式，无法单独证明适配器是否真的完成了宿主侧停机。未找到公开宿主 API 时保留人工确认模式，不用强制杀进程或重复派工。绝不放入令牌、会话 Cookie 或原始对话日志。
