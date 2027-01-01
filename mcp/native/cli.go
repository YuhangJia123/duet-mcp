package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/gpu"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/modules"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func homeDir() (string, error) {
	if h := os.Getenv("DUET_HOME"); h != "" {
		return filepath.Abs(h)
	}
	h, e := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "duet"), e
}

// clientRoute names the chat hosts that get the unified dispatcher gateway.
func clientRoute(s string) bool { return s == "antigravity" || s == "codex" || s == "claude" }

func validRoute(s string) bool {
	return clientRoute(s) || s == "direct" || s == "review" || s == "audit"
}

func serviceDir(home, route string) string {
	return filepath.Join(home, "state", route)
}

func duet(args []string) error {
	if args[0] == "skill" && len(args) == 1 {
		return renderSkill(os.Stdout, "")
	}
	if args[0] == "skill" && len(args) == 2 && clientRoute(args[1]) {
		return renderSkill(os.Stdout, args[1])
	}
	if args[0] == "child" && len(args) == 2 {
		return session.Child(args[1])
	}
	if args[0] == "evidence" {
		return evidence(args[1:])
	}
	if args[0] == "hook" {
		return hook()
	}
	home, e := homeDir()
	if e != nil {
		return e
	}
	dcfg, e := loadDuetConfig(home)
	if e != nil {
		return e
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 2 && validRoute(args[1]) {
		route := args[1]
		dir := serviceDir(home, route)
		switch args[0] {
		case "serve":
			return session.ProxyContext(ctx, dir, []string{"resident", route})
		case "resident":
			return runService(ctx, home, route, dcfg, false)
		}
	}
	switch args[0] {
	case "handoff":
		if len(args) >= 3 && (args[1] == "watch" || args[1] == "resume" || args[1] == "wake" || (args[1] == "finish" && len(args) == 5) || args[1] == "state" || args[1] == "stopped") {
			if len(args) != 5 || (args[1] == "stopped" && args[4] != "--quiescent") {
				return fmt.Errorf("usage: handoff watch|state|finish|wake|resume TICKET CHILD HOST or stopped TICKET CHILD --quiescent")
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			return connectTicket(ctx, home, args[2], &Fallback{Action: args[1], Ticket: args[2], Child: args[3], Host: args[4], Cwd: cwd})
		}
		return modules.Run(args, home)
	case "listen":
		if len(args) == 2 {
			return listen(ctx, home, args[1])
		}
	case "audit":
		return runService(ctx, home, "audit", dcfg, true)
	case "gpu-mcp":
		return gpu.Start(ctx, dcfg.GPU)
	case "doctor":
		fmt.Printf("Duet %s %s/%s\nhome=%s\ndefault_provider=%s\ngpu=%t\nconda=%s\n",
			version, runtime.GOOS, runtime.GOARCH, home, dcfg.DefaultProvider, gpu.Available(dcfg.GPU), dcfg.Conda)
		var firstErr error
		for _, name := range dcfg.sortedProviderNames() {
			p := dcfg.Providers[name]
			bin, err := locateProviderCLI(p)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			fmt.Printf("provider=%s backend=%s cli=%s home=%s model=%s effort=%s max_concurrency=%d\n",
				name, p.Backend, bin, p.Home, p.Model, p.Effort, p.effectiveCapacity())
			for i, ch := range p.Channels {
				model := ch.Model
				if model == "" {
					model = p.Model
				}
				state := "enabled"
				if ch.Disabled {
					state = "disabled"
				}
				proxyNote := ""
				if ch.RequireProxy != "" {
					pstate := "down"
					if probeChannelProxy(ch) {
						pstate = "up"
					}
					proxyNote = fmt.Sprintf(" proxy=%s(%s)", ch.RequireProxy, pstate)
				}
				fmt.Printf("  channel[%d]=%s max_concurrency=%d model=%s endpoint=%s%s cooldown=%ds state=%s\n",
					i+1, ch.Name, ch.MaxConcurrency, model, channelDoctorEndpoint(ch), proxyNote, ch.CooldownSec, state)
			}
		}
		return firstErr
	case "retention":
		backends, err := openBackends(dcfg)
		if err != nil {
			return err
		}
		return runRetentionCLI(ctx, home, dcfg, backends, args[1:])
	case "cc-switch":
		return runCCSwitchCLI(ctx, home, dcfg, args[1:], os.Stdout)
	case "workspace", "scratch", "research":
		return modules.Run(args, home)
	}
	return fmt.Errorf("usage: duet doctor | skill [claude] | serve direct|review | listen TICKET | retention [route] [--apply] | workspace | research envs | scratch | handoff | cc-switch [list|import]")
}

func runService(ctx context.Context, home, route string, dcfg DuetConfig, stdio bool) error {
	cfg, e := config.Load()
	if e != nil {
		return e
	}
	dir := serviceDir(home, route)
	cfg.JobsDir = filepath.Join(dir, "jobs")
	if stdio {
		cfg.JobsDir, e = os.MkdirTemp("", "duet-audit-")
		if e != nil {
			return e
		}
	}
	cfg.MaxConcurrency = dcfg.totalCapacity()
	cfg.Retention = dcfg.CoordinatorKeep
	cfg.AllowFullAccess = false
	if e := cfg.Validate(); e != nil {
		return e
	}
	backends, e := openBackends(dcfg)
	if e != nil {
		return e
	}
	defaultBackend := backends[dcfg.DefaultProvider]
	pol, e := policy.New(cfg.Root, false)
	if e != nil {
		return e
	}
	a := newApp(cfg, nil, pol)
	a.duetCfg = dcfg
	a.backends = backends
	a.backend = defaultBackend
	a.channels = newChannelRouter(home)
	unified := clientRoute(route)
	var runner worker.Runner = readOnlyGuard{priorInjector{defaultBackend}}
	if unified {
		a.hierarchy = &hierarchy{}
		runner = &coordinator{base: runner, a: a}
	}
	var ret *retainer
	var hooks jobs.LifecycleHooks
	if !stdio && route != "audit" {
		ret = newRetainer(home, route, dir, retainTargets(dcfg, backends))
		hooks = jobs.LifecycleHooks{
			OnEvict: func(ev jobs.Evicted) error {
				if ev.Ephemeral || ev.ThreadID == "" {
					return nil
				}
				return ret.recordReleased(ev.ThreadID)
			},
			OnSettled: func() {
				ret.triggerAsync()
			},
		}
	}
	mgr, e := jobs.NewWithHooks(cfg, runner, hooks)
	if e != nil {
		return e
	}
	if ret != nil {
		ret.setManager(mgr)
		ret.triggerAsync()
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		mgr.Shutdown(c)
	}()
	a.mgr = mgr
	a.route = route
	a.home = home
	if stdio {
		return newServer(a).Run(ctx, &mcp.StdioTransport{})
	}
	return session.Serve(ctx, dir, func(c context.Context, conn net.Conn) {
		if err := newServer(a).Run(c, &mcp.IOTransport{Reader: conn, Writer: conn}); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	})
}

func listen(ctx context.Context, home, ticket string) error {
	return connectTicket(ctx, home, ticket, nil)
}

func connectTicket(ctx context.Context, home, ticket string, f *Fallback) error {
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || !validRoute(parts[0]) || len(parts[2]) != 32 {
		return fmt.Errorf("invalid ticket")
	}
	conn, e := session.Dial(serviceDir(home, parts[0]))
	if e != nil {
		return e
	}
	defer conn.Close()
	cl := mcp.NewClient(&mcp.Implementation{Name: "duet-listen", Version: version}, nil)
	cs, e := cl.Connect(ctx, &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if e != nil {
		return e
	}
	defer cs.Close()
	call := func(name string, arg any) (string, error) {
		r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arg})
		if e != nil {
			return "", e
		}
		if len(r.Content) == 0 {
			return "", fmt.Errorf("empty response")
		}
		t, ok := r.Content[0].(*mcp.TextContent)
		if !ok || r.IsError {
			if ok {
				return "", fmt.Errorf("%s", t.Text)
			}
			return "", fmt.Errorf("check job and original service")
		}
		return t.Text, nil
	}
	next, elapsed, first := -1, -1, true
	for {
		if f != nil {
			line, err := call("duet_handoff", f)
			if err != nil {
				return err
			}
			if f.Action != "watch" || line != "watching" {
				fmt.Println(line)
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(4 * time.Second):
			}
			continue
		}
		wait := 30
		if first {
			wait = 0 // learn the run time before choosing how long to wait
		} else if next > 0 {
			wait = max(1, min(wait, next-max(elapsed, 0)))
		}
		first = false
		line, e := call("duet_watch", WatchInput{Jobs: []string{parts[1]}, Wait: wait})
		if e != nil {
			return e
		}
		if !strings.Contains(line, "uid="+parts[2]+" ") {
			return fmt.Errorf("job identity changed")
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return fmt.Errorf("invalid status")
		}
		if jobs.State(fields[1]).Terminal() {
			s, e := call("duet_summary", Key{parts[1], parts[2]})
			if e != nil {
				return e
			}
			fmt.Println(s)
			return nil
		}
		// Patrol: a listener returns at the first checkpoint after the run time
		// it first saw, so each re-listen wakes the dispatcher at the next one.
		elapsed = -1
		for _, f := range fields {
			if v, ok := strings.CutPrefix(f, "elapsed="); ok {
				elapsed, _ = strconv.Atoi(strings.TrimSuffix(v, "s"))
			}
		}
		if next < 0 {
			next = patrolAt(elapsed)
		} else if elapsed >= next {
			s, e := call("duet_summary", Key{parts[1], parts[2]})
			if e != nil {
				return e
			}
			fmt.Printf("PATROL 任务已运行 %ds 仍在进行，本次监听在巡检点提前返回。对照施工单目的核对是否偏离后，对同一票据再 listen（下一巡检点再返回）。\n%s\n", elapsed, s)
			return nil
		}
	}
}

// Patrol checkpoints in seconds of run time: the first at earlyCheck, then
// every patrolEvery until the job ends.
var earlyCheck, patrolEvery = 180, 900

// patrolAt returns the first checkpoint strictly after run time e.
func patrolAt(e int) int {
	if e < earlyCheck {
		return earlyCheck
	}
	return earlyCheck + ((e-earlyCheck)/patrolEvery+1)*patrolEvery
}
