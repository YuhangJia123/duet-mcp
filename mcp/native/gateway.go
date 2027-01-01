package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/buerka/codex-mcp/internal/gpu"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/output"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type hierarchy struct {
	dispatch     sync.Mutex
	log          notebook
	ledgers      sync.Map // name -> *notebook, the dispatcher's external memory
	trees        sync.Map
	parent       *App
	owner        jobs.Snapshot
	grant        string
	gpu          []int
	network      bool
	replacements map[string]string
}

func (a *App) unified() bool { return a.route == "antigravity" || a.route == "codex" }

// Assignment is the unified dispatch schema (mode x scope + DAG depends_on).
type Assignment struct {
	Mode      string   `json:"mode" jsonschema:"build (可写构建/验证)、verify (严格只读核查/审计) 或 scout (只读侦察，只交现场地图，固定 leaf)"`
	Scope     string   `json:"scope,omitempty" jsonschema:"coordinator (总包: 可分派 leaf + 持久循环回收，主聊天默认) 或 leaf (叶子: 禁转派 + 用完即焚，子任务强制)"`
	Cwd       string   `json:"cwd" jsonschema:"授权项目绝对目录"`
	Prompt    string   `json:"prompt"`
	DependsOn []string `json:"depends_on,omitempty" jsonschema:"前置依赖任务 ID 列表；全部成功（过了交付门禁或已被放行）后自动解锁，阻塞期间不占 API 槽"`
	Hold      bool     `json:"hold,omitempty" jsonschema:"复核关卡：即使交付过了门禁也先挂起（held），派单方复核后 duet_release 放行下游、duet_cancel 否决并级联取消"`
	ReadOnly  bool     `json:"read_only,omitempty"`
	Thread    string   `json:"thread_id,omitempty"`
	Replaces  string   `json:"replaces,omitempty"`
	Timeout   *int64   `json:"timeout_sec,omitempty" jsonschema:"coordinator 默认1800秒(0=不限时)；leaf 默认300秒且子任务不得超过父任务剩余时间"`
	GPU       []int    `json:"gpu_ids,omitempty"`
	Network   *bool    `json:"network,omitempty"`
	Images    []string `json:"images,omitempty"`
	Schema    string   `json:"output_schema,omitempty"`
	Ephemeral bool     `json:"ephemeral,omitempty"`
	// ContextFrom names finished jobs whose deliveries the gateway injects server-side,
	// so the dispatcher passes IDs instead of retyping their findings.
	Writes      []string `json:"writes,omitempty" jsonschema:"仅 build：本单会改的文件或目录（相对 cwd）；写集不重叠的 build 可在同一目录并行，越界会被 git 校验标出。不填则独占整个 cwd"`
	Effort      string   `json:"effort,omitempty" jsonschema:"推理强度 low|medium|high|xhigh|max；不填用 provider 配置"`
	ContextFrom []Key    `json:"context_from,omitempty" jsonschema:"仅 mode=build：同一 cwd 下已结束任务的 job+uid（如侦察 leaf）；服务端把其交付原文注入本单，派单方无需转述。verify 禁用"`
}

func gateway(a *App) *mcp.Server {
	hint := "派单：mode=build|verify|scout(只读侦察，固定 leaf)，scope=coordinator(复杂模块，默认)|leaf(明确小活直派，自动退化1层)。支持 depends_on 拓扑依赖与 context_from 交付接力。重连后先查列表和 UID。"
	if a.route == "child" {
		hint = "按父任务授权派发 leaf 子任务（mode=build|verify|scout，禁止 coordinator 递归转派）。支持 depends_on 与 context_from。权限=" + a.grant
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "duet", Version: version}, &mcp.ServerOptions{Instructions: hint})
	mcp.AddTool(s, &mcp.Tool{Name: "duet_run", Description: hint}, a.assign)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_watch", Description: "混合等待任一任务结束，查询 UID、依赖和剩余时间"}, a.Watch)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_summary", Description: "查交付摘要（含 verdict/approval 门禁标牌）、tree 任务树、work 工作日志或 all 证据"}, a.report)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_list", Description: "按时间列出各任务状态与依赖"}, a.List)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_result", Description: "读取交付原文"}, a.Result)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_status", Description: "查询单个任务状态"}, a.Status)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_output", Description: "按页取证（final/events/stderr）"}, a.Output)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_cancel", Description: "取消任务（含否决挂起任务）并级联取消依赖它的下游"}, a.Cancel)
	mcp.AddTool(s, &mcp.Tool{Name: "duet_release", Description: "复核通过后放行挂起（held）任务，下游随即启动"}, a.Release)
	if a.route != "child" {
		mcp.AddTool(s, &mcp.Tool{Name: "duet_ledger", Description: "派单方账本（外部记忆，摘要+内容两层）：summary 只看摘要层——置顶 goal、每条线最新一句 brief、待入账任务、距上次整理条数与提醒；put 必填 brief（一句≤80字）与 text（内容），jobs 结清任务，kind=整理 记一次全量整理；history（可加 key）看内容层。上下文压缩后先读 summary"}, a.ledgerTool)
	}
	mcp.AddTool(s, &mcp.Tool{Name: "duet_time", Description: "按 UID 追加运行秒数"}, a.Time)
	if a.unified() {
		mcp.AddTool(s, &mcp.Tool{Name: "duet_handoff", Description: "确认故障后按宿主交接"}, a.Handoff)
		mcp.AddTool(s, &mcp.Tool{Name: "duet_steer", Description: "补充运行中任务要求"}, a.Steer)
	}
	if a.route == "child" {
		mcp.AddTool(s, &mcp.Tool{Name: "work_log", Description: "本单 overview、summary、put、resolve、history、children、request、steering"}, a.workLog)
		mcp.AddTool(s, &mcp.Tool{Name: "listen", Description: "等待任一完整子任务票据完成或返回等待提醒"}, a.listenChildren)
	}
	return s
}

func (a *App) budget() (int64, error) {
	p, ok := a.parent.mgr.Snapshot(a.owner.ID)
	if !ok || p.UID != a.owner.UID || p.State != jobs.Running || p.CancelRequested {
		return 0, fmt.Errorf("parent stopped")
	}
	if p.Timeout == 0 {
		return 2147483647, nil
	}
	n := int64(time.Until(p.Started.Add(p.Timeout)) / time.Second)
	if n < 1 {
		return 0, fmt.Errorf("parent deadline")
	}
	return n, nil
}

func (a *App) assign(ctx context.Context, r *mcp.CallToolRequest, q Assignment) (*mcp.CallToolResult, any, error) {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	if !filepath.IsAbs(q.Cwd) {
		return ToolError(fmt.Errorf("absolute cwd required"))
	}
	cwd, e := a.policy.Dir(q.Cwd)
	if e != nil {
		return ToolError(e)
	}
	if _, ok := modeProfiles[q.Mode]; !ok {
		return ToolError(fmt.Errorf("mode must be build, verify or scout"))
	}

	scope := q.Scope
	if q.Mode == "scout" {
		// Scouting is a short read-only leaf by definition: it maps code for a later build.
		if scope == "coordinator" {
			return ToolError(fmt.Errorf("scout runs as scope=leaf only"))
		}
		scope = "leaf"
	}
	in := RunIn{
		mode:         q.Mode,
		Cwd:          cwd,
		Prompt:       q.Prompt,
		DependsOn:    q.DependsOn,
		Hold:         q.Hold,
		ThreadID:     q.Thread,
		TimeoutSec:   q.Timeout,
		GPUIds:       q.GPU,
		Network:      q.Network,
		Images:       q.Images,
		OutputSchema: q.Schema,
		Ephemeral:    q.Ephemeral,
		Effort:       q.Effort,
		Sandbox:      "read-only",
	}
	switch q.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return ToolError(fmt.Errorf("effort must be low, medium, high, xhigh or max"))
	}

	if a.unified() {
		if scope == "" {
			scope = "coordinator"
		}
		if scope != "coordinator" && scope != "leaf" {
			return ToolError(fmt.Errorf("scope must be coordinator or leaf"))
		}
		in.scope = scope
		if q.Mode == "build" && !q.ReadOnly {
			in.Sandbox = "workspace-write"
		}
		if scope == "leaf" {
			if q.Thread != "" || q.Replaces != "" {
				return ToolError(fmt.Errorf("ephemeral leaf tasks cannot resume or replace"))
			}
			in.Ephemeral = true
			if q.Timeout == nil {
				n := int64(300)
				in.TimeoutSec = &n
			}
		}
	} else {
		if scope == "" {
			scope = "leaf"
		}
		if scope != "leaf" {
			return ToolError(fmt.Errorf("child tasks must use scope=leaf (max depth is 2)"))
		}
		in.scope = "leaf"
		if q.Mode == "build" && !q.ReadOnly && a.grant == "read-only" {
			return ToolError(fmt.Errorf("parent is read-only; writable build leaf not permitted"))
		}
		if q.Thread != "" || q.Replaces != "" {
			return ToolError(fmt.Errorf("child tasks must be new"))
		}
		left, err := a.budget()
		if err != nil {
			return ToolError(err)
		}
		n := min(int64(300), left)
		if q.Timeout != nil {
			n = *q.Timeout
		}
		if n < 1 || n > left {
			return ToolError(fmt.Errorf("child timeout exceeds remaining=%ds", left))
		}
		in.TimeoutSec = &n
		in.Ephemeral = true
		if !a.network {
			v := false
			in.Network = &v
		}
		if q.Mode == "build" && !q.ReadOnly {
			in.Sandbox = "workspace-write"
			if a.grant == "test-only" {
				if len(q.GPU) > 0 {
					return ToolError(fmt.Errorf("use read-only gpu test on authorized project"))
				}
				dir, err := os.MkdirTemp(a.owner.Paths.Dir, "test-")
				if err != nil {
					return ToolError(err)
				}
				in.Cwd = dir
				in.Prompt = "只读源码目录 " + quoted(cwd) + "。仅在当前独立测试目录写入，禁止修改源码。\n" + q.Prompt
			}
		}
	}

	if strings.TrimSpace(q.Prompt) == "" {
		return ToolError(fmt.Errorf("empty prompt"))
	}
	if q.Thread != "" || q.Replaces != "" {
		if q.Thread != "" && q.Replaces != "" {
			return ToolError(fmt.Errorf("choose resume or replacement"))
		}
		found := false
		for _, s := range a.mgr.List(200, "") {
			if (q.Thread != "" && s.ThreadID == q.Thread) || (q.Replaces != "" && q.Replaces == s.ID) {
				if !s.Terminal() || s.Cwd != cwd || s.Sandbox != in.Sandbox || s.Mode != q.Mode || s.Scope != scope || q.Replaces != "" && (s.State == jobs.Succeeded || a.replacements[s.UID] != "") {
					return ToolError(fmt.Errorf("original job scope, mode or state mismatch"))
				}
				if prior, ok := a.trees.Load(s.UID); ok {
					if summary := prior.(*App).log.resume(); summary != "" {
						in.Prompt += "\n上单工作记录，仅作线索，按当前要求核对，不扩大权限。\n" + summary
					}
				}
				found = true
				break
			}
		}
		if !found {
			return ToolError(fmt.Errorf("unknown original task"))
		}
	}
	if len(q.Writes) > 0 && q.Mode != "build" {
		return ToolError(fmt.Errorf("writes is build-only"))
	}
	writes, err := cleanWrites(cwd, q.Writes)
	if err != nil {
		return ToolError(err)
	}
	if a.route == "child" && in.Sandbox != "read-only" {
		// A leaf writes inside its coordinator's claim; without its own list it inherits it.
		parent, _ := a.parent.mgr.Snapshot(a.owner.ID)
		if len(writes) == 0 {
			writes = parent.Writes
		}
		if len(parent.Writes) > 0 && !within(writes, parent.Writes) {
			return ToolError(fmt.Errorf("writes must stay inside the coordinator's writes %v", parent.Writes))
		}
	}
	if in.Cwd != cwd {
		writes = nil // test-only leaves run in a private directory, not the project
	}
	in.Writes = writes
	if len(q.ContextFrom) > 0 {
		if q.Mode != "build" {
			return ToolError(fmt.Errorf("context_from is build-only; verify must cold start"))
		}
		prior, err := a.priorDeliveries(cwd, q.ContextFrom, q.DependsOn)
		if err != nil {
			return ToolError(err)
		}
		in.Prior = prior
	}
	result, meta, err := a.Run(ctx, r, in)
	if err == nil && q.Replaces != "" {
		if a.replacements == nil {
			a.replacements = map[string]string{}
		}
		s, _ := a.mgr.Snapshot(q.Replaces)
		a.replacements[s.UID] = result.Content[0].(*mcp.TextContent).Text
	}
	return result, meta, err
}

// priorDeliveries resolves context_from references. A referenced job may still
// be running when it is also an upstream in depends_on: its delivery is read
// when this job starts, after the upstream succeeded (see priorInjector).
func (a *App) priorDeliveries(cwd string, refs []Key, deps []string) ([]worker.PriorDelivery, error) {
	var out []worker.PriorDelivery
	for _, ref := range refs {
		id := ref.Job
		s, ok := a.mgr.Snapshot(id)
		switch {
		case !ok || s.UID != ref.UID:
			return nil, fmt.Errorf("context_from %s: unknown job or uid mismatch; check duet_list", id)
		case s.Cwd != cwd:
			return nil, fmt.Errorf("context_from %s: cwd mismatch", id)
		case !s.Terminal() && !slices.Contains(deps, id):
			return nil, fmt.Errorf("context_from %s: still running; also list it in depends_on", id)
		}
		out = append(out, worker.PriorDelivery{Job: s.ID, Mode: s.Mode, Path: s.Paths.Final})
	}
	return out, nil
}

func (a *App) modeConfig(i *RunIn) (managedSpec, error) {
	p, ok := modeProfiles[i.mode]
	if !ok {
		return managedSpec{}, fmt.Errorf("missing mode %q", i.mode)
	}
	var parent *gpu.GrantContext
	if a.route == "child" {
		parent = &gpu.GrantContext{Cwd: a.owner.Cwd, IDs: a.gpu}
	}
	head := "本次任务 mode=" + i.mode + " scope=" + i.scope + "。禁止加载 Duet Skill。\n"
	// Build and scout leaves are workers on a work order: they get a short brief
	// instead of the constitution, which verify and coordinators still carry.
	role := templateText("rules") + head + modeText(p)
	if i.scope == "leaf" && i.mode != "verify" {
		if i.mode == "build" {
			p = leafBuildProfile
		}
		role = templateText("base") + head + modeText(p)
	}
	if i.scope == "coordinator" {
		role += templateText("dispatch") + templateText("coordinator") + templateText("tools/coord")
		if i.mode == "build" && i.Sandbox == "read-only" {
			role += "本单只读授权，子任务禁止修改源码。"
		}
	} else {
		role += templateText("leaf")
	}
	if i.mode != "scout" {
		role += templateText("tools/evidence")
	}
	if i.Sandbox == "read-only" {
		role += "本单项目只读。"
	}
	var servers []worker.MCPServer
	if len(i.GPUIds) > 0 {
		srv, e := gpu.MCPServer(a.duetCfg.GPU, i.Cwd, i.GPUIds, parent)
		if e != nil {
			return managedSpec{}, e
		}
		if srv != nil {
			servers = append(servers, *srv)
		}
		role += "实卡测试仅用 duet_gpu.gpu_test，限授权子集 " + quoted(i.GPUIds)
	}
	return managedSpec{
		managed:      true,
		instructions: role,
		mcpServers:   servers,
		enableHooks:  true,
	}, nil
}

type coordinator struct {
	base worker.Runner
	a    *App
}

func (c *coordinator) Run(ctx context.Context, s worker.RunSpec, h worker.Hooks) (worker.RunResult, error) {
	// Leaf tasks never mount duet_tasks and never start a child MCP server.
	if s.Scope != "coordinator" {
		return c.base.Run(ctx, s, h)
	}
	dir := filepath.Dir(s.FinalPath)
	owner, ok := c.a.mgr.Snapshot(filepath.Base(dir))
	if !ok || owner.Paths.Dir != dir {
		return worker.RunResult{}, fmt.Errorf("missing parent")
	}
	cfg := c.a.cfg
	if cap := c.a.duetCfg.totalCapacity(); cap > 0 {
		cfg.MaxConcurrency = cap
	}
	cfg.Retention = 100
	cfg.JobsDir = filepath.Join(dir, "children")
	pol, e := policy.New(s.Cwd, false)
	if e != nil {
		return worker.RunResult{}, e
	}
	mgr, e := jobs.New(cfg, c.base)
	if e != nil {
		return worker.RunResult{}, e
	}
	grant := s.Sandbox
	if s.Mode == "verify" {
		grant = "test-only"
	}
	a := newApp(cfg, mgr, pol)
	a.route = "child"
	a.home = c.a.home
	a.duetCfg = c.a.duetCfg
	a.backends = c.a.backends
	a.backend = c.a.backend
	a.channels = c.a.channels
	a.hierarchy = &hierarchy{parent: c.a, owner: owner, grant: grant, gpu: s.GPU, network: s.Network}
	c.a.trees.Range(func(k, v any) bool {
		if _, ok := c.a.mgr.Snapshot(v.(*App).owner.ID); !ok {
			c.a.trees.Delete(k)
		}
		return true
	})
	a.log.request = output.Redact(s.Prompt)
	c.a.trees.Store(owner.UID, a)
	life, stop := context.WithCancel(ctx)
	defer func() { stop(); mgr.Shutdown(context.Background()) }()
	endpoint := filepath.Join(dir, owner.UID)
	exe, e := os.Executable()
	if e != nil {
		return worker.RunResult{}, e
	}
	ready := make(chan error, 1)
	go func() {
		ready <- session.ServeEphemeral(life, endpoint, func(l context.Context, conn net.Conn) {
			_ = newServer(a).Run(l, &mcp.IOTransport{Reader: conn, Writer: conn})
		})
	}()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return worker.RunResult{}, fmt.Errorf("child service startup timed out")
		case err := <-ready:
			return worker.RunResult{}, fmt.Errorf("child service unavailable: %v", err)
		case <-life.Done():
			return worker.RunResult{}, life.Err()
		case <-time.After(10 * time.Millisecond):
		}
		conn, err := session.Dial(endpoint)
		if err == nil {
			conn.Close()
			break
		}
	}
	s.MCPServers = append(s.MCPServers, worker.MCPServer{
		Name:           "duet_tasks",
		Command:        exe,
		Args:           []string{"child", endpoint},
		Enabled:        true,
		ToolTimeoutSec: 150,
	})
	signal := compactSignal{UID: owner.UID, Thread: s.ThreadID, Started: time.Now().UTC()}
	h.OnEvent = func(kind, thread string) {
		switch kind {
		case "thread.started":
			if thread == "" {
				return
			}
			signal.Thread = thread
		case "context_compacted", "context.compacted", "compacted":
			signal.Count++
		default:
			return
		}
		saveRecovery(dir, "compact.json", signal)
	}
	defer os.Remove(filepath.Join(dir, "compact.json"))
	return c.base.Run(ctx, s, h)
}

// cleanWrites turns declared write paths into cleaned cwd-relative paths and
// rejects any that leave cwd.
func cleanWrites(cwd string, paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			return nil, fmt.Errorf("empty writes path")
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		rel, err := filepath.Rel(cwd, filepath.Clean(p))
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("writes path %q is outside cwd", p)
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out, nil
}

// within reports whether every path in a lies inside some path of b.
func within(a, b []string) bool {
	if len(a) == 0 {
		return false
	}
	for _, x := range a {
		ok := false
		for _, y := range b {
			if y == "." || x == y || strings.HasPrefix(x, y+"/") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
