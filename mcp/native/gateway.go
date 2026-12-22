package main

import (
	"context"

	"fmt"
	"github.com/buerka/codex-mcp/internal/codex"
	"github.com/buerka/codex-mcp/internal/gpu"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/output"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type hierarchy struct {
	dispatch     sync.Mutex
	pool         sync.Mutex
	capacity     int
	log          notebook
	trees        sync.Map
	parent       *App
	owner        jobs.Snapshot
	grant        string
	gpu          []int
	network      bool
	replacements map[string]string
}

func (a *App) unified() bool { return a.route == "antigravity" || a.route == "codex" }

type Assignment struct {
	Mode      string   `json:"mode" jsonschema:"主任务选开发或审计，子任务选实现或调研"`
	Cwd       string   `json:"cwd" jsonschema:"授权项目绝对目录"`
	Prompt    string   `json:"prompt"`
	ReadOnly  bool     `json:"read_only,omitempty"`
	Thread    string   `json:"thread_id,omitempty"`
	Replaces  string   `json:"replaces,omitempty"`
	Timeout   *int64   `json:"timeout_sec,omitempty" jsonschema:"整单默认1800秒，用户明确不限时传0。子任务默认300秒且不得超过父任务剩余时间"`
	GPU       []int    `json:"gpu_ids,omitempty"`
	Network   *bool    `json:"network,omitempty"`
	Images    []string `json:"images,omitempty"`
	Schema    string   `json:"output_schema,omitempty"`
	Ephemeral bool     `json:"ephemeral,omitempty"`
}

func gateway(a *App) *mcp.Server {
	hint := "按独立目标选择开发或审计。只读调查用开发加 read_only=true。重连后先查列表和 UID。"
	if a.route == "child" {
		hint = "按父任务授权用实现或调研。不得继续转派。权限=" + a.grant
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "duet", Version: version}, &mcp.ServerOptions{Instructions: hint})
	mcp.AddTool(s, &mcp.Tool{Name: "codex_run", Description: hint}, a.assign)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_watch", Description: "混合等待任一任务结束，查询 UID 和剩余时间"}, a.Watch)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_summary", Description: "查交付摘要、tree 任务树、work 工作日志或 all 证据"}, a.report)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_list", Description: "按时间合并各模式任务"}, a.List)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_result", Description: "读取交付原文"}, a.Result)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_status", Description: "查询任务状态"}, a.Status)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_output", Description: "按页取证"}, a.Output)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_cancel", Description: "取消任务和未结束的下游"}, a.Cancel)
	mcp.AddTool(s, &mcp.Tool{Name: "codex_time", Description: "按 UID 追加运行秒数"}, a.Time)
	if a.unified() {
		mcp.AddTool(s, &mcp.Tool{Name: "codex_handoff", Description: "确认故障后按宿主交接"}, a.Handoff)
		mcp.AddTool(s, &mcp.Tool{Name: "codex_steer", Description: "补充任务要求"}, a.Steer)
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
	in := RunIn{mode: q.Mode, Cwd: cwd, Prompt: q.Prompt, ThreadID: q.Thread, TimeoutSec: q.Timeout, GPUIds: q.GPU, Network: q.Network, Images: q.Images, OutputSchema: q.Schema, Ephemeral: q.Ephemeral, Sandbox: "read-only", Effort: "high"}
	if a.unified() {
		if q.Mode != "开发" && q.Mode != "审计" {
			return ToolError(fmt.Errorf("请选择开发或审计"))
		}
		if q.Mode == "开发" {
			if q.ReadOnly {
				in.Effort = "medium"
			} else {
				in.Sandbox = "workspace-write"
			}
		}
	} else {
		if q.Mode != "调研" && (q.Mode != "实现" || a.grant == "read-only") {
			return ToolError(fmt.Errorf("子任务模式超出授权"))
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
		in.Effort = "medium"
		if !a.network {
			v := false
			in.Network = &v
		}
		a.parent.pool.Lock()
		defer a.parent.pool.Unlock()
		limit := a.parent.capacity
		if limit <= 0 {
			limit = 4
		}
		active := 0
		a.parent.trees.Range(func(_, v any) bool { active += v.(*App).mgr.Activity(); return active < limit })
		if active >= limit || a.mgr.Activity() >= 3 {
			return ToolError(fmt.Errorf("BUSY"))
		}
		if q.Mode == "实现" && !q.ReadOnly {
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
				if !s.Terminal() || s.Cwd != cwd || s.Sandbox != in.Sandbox || !strings.HasPrefix(s.ID, map[string]string{"开发": "dev-", "审计": "audit-"}[q.Mode]) || q.Replaces != "" && (s.State == jobs.Succeeded || a.replacements[s.UID] != "") {
					return ToolError(fmt.Errorf("original job scope, mode or state mismatch"))
				}
				found = true
				break
			}
		}
		if !found {
			return ToolError(fmt.Errorf("unknown original task"))
		}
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

func (a *App) modeFlags(i *RunIn, h hostConfig) ([]string, error) {
	p, ok := profiles[i.mode]
	if !ok {
		return nil, fmt.Errorf("missing mode")
	}
	i.Model = h.Astra
	var parent *gpu.GrantContext
	if a.route == "child" {
		i.Model = h.Sol
		parent = &gpu.GrantContext{Cwd: a.owner.Cwd, IDs: a.gpu}
	}
	flags := []string{"-c", "features.multi_agent=false", "-c", "features.plugins=false", "-c", "mcp_servers={}"}
	role := templateText("rules") + "本次模式为" + i.mode + "。禁止加载 Duet Skill。" + modeText(p) + "未完成首行 STATUS: PARTIAL 或 STATUS: FAILED。"
	if a.unified() {
		role += templateText("tools/coord")
		if i.mode == "开发" && i.Sandbox == "read-only" {
			role += "本单只能下派调研。"
		}
	}
	role += templateText("tools/evidence")
	if i.Sandbox == "read-only" {
		role += "本单项目只读。"
	}
	if a.route == "child" {
		role += "不可再分派。"
	}
	if len(i.GPUIds) > 0 {
		g, e := gpu.Flags(h.GPU, i.Cwd, i.GPUIds, parent)
		if e != nil {
			return nil, e
		}
		flags = append(flags, g...)
		role += "实卡测试仅用 duet_gpu.gpu_test，限授权子集 " + quoted(i.GPUIds)
	}
	flags = append(flags, "-c", "developer_instructions="+quoted(role))
	return append(flags, hookFlags()...), nil
}

type coordinator struct {
	codex.Runner
	a *App
}

func (c *coordinator) Run(ctx context.Context, s codex.RunSpec, h codex.Hooks) (codex.RunResult, error) {
	dir := filepath.Dir(s.FinalPath)
	owner, ok := c.a.mgr.Snapshot(filepath.Base(dir))
	if !ok || owner.Paths.Dir != dir {
		return codex.RunResult{}, fmt.Errorf("missing parent")
	}
	cfg := c.a.cfg
	cfg.MaxConcurrency = 3
	cfg.Retention = 100
	cfg.JobsDir = filepath.Join(dir, "children")
	pol, e := policy.New(s.Cwd, false)
	if e != nil {
		return codex.RunResult{}, e
	}
	mgr, e := jobs.New(cfg, c.Runner)
	if e != nil {
		return codex.RunResult{}, e
	}
	grant := s.Sandbox
	if s.Mode == "审计" {
		grant = "test-only"
	}
	a := newApp(cfg, mgr, pol)
	a.route = "child"
	a.home = c.a.home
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
		return codex.RunResult{}, e
	}
	ready := make(chan error, 1)
	go func() {
		ready <- session.Serve(life, endpoint, func(l context.Context, conn net.Conn) {
			_ = newServer(a).Run(l, &mcp.IOTransport{Reader: conn, Writer: conn})
		})
	}()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return codex.RunResult{}, fmt.Errorf("child service startup timed out")
		case err := <-ready:
			return codex.RunResult{}, fmt.Errorf("child service unavailable: %v", err)
		case <-life.Done():
			return codex.RunResult{}, life.Err()
		case <-time.After(10 * time.Millisecond):
		}
		conn, err := session.Dial(endpoint)
		if err == nil {
			conn.Close()
			break
		}
	}
	s.Extra = append(s.Extra, "-c", "mcp_servers.duet_tasks.command="+quoted(exe), "-c", "mcp_servers.duet_tasks.args="+quoted([]string{"child", endpoint}), "-c", "mcp_servers.duet_tasks.enabled=true", "-c", "mcp_servers.duet_tasks.tool_timeout_sec=150")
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
	return c.Runner.Run(ctx, s, h)
}
