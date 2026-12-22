package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/buerka/codex-mcp/internal/codex"
	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/gpu"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/modules"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type hostConfig struct {
	CLI, Sol, Astra, Conda string
	GPU                    gpu.Config
}

func readJSON(path string, v any) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func readHost(home string) (h hostConfig, e error) {
	e = readJSON(filepath.Join(home, "host.json"), &h)
	if os.IsNotExist(e) {
		e = nil
	}
	if bin := os.Getenv("CODEX_BIN"); bin != "" {
		h.CLI = bin
	}
	return
}
func homeDir() (string, error) {
	if h := os.Getenv("DUET_HOME"); h != "" {
		return filepath.Abs(h)
	}
	h, e := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "duet"), e
}
func validRoute(s string) bool {
	return s == "antigravity" || s == "codex" || s == "direct" || s == "review" || s == "audit"
}
func duet(args []string) error {
	if args[0] == "skill" && len(args) == 2 {
		return renderSkill(args[1], os.Stdout)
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
	h, e := readHost(home)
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
			return runService(ctx, home, route, h, false)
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
		return runService(ctx, home, "audit", h, true)
	case "gpu-mcp":
		return gpu.Start(ctx, h.GPU)
	case "doctor":
		bin, err := codex.Locate(h.CLI)
		fmt.Printf("Duet %s %s/%s\nhome=%s\ncli=%s\ngpu=%t\nconda=%s\n", version, runtime.GOOS, runtime.GOARCH, home, bin, gpu.Available(h.GPU), h.Conda)
		return err
	case "workspace", "scratch", "research", "cc-switch":
		return modules.Run(args, home)
	}
	return fmt.Errorf("usage: duet doctor | serve direct|review | listen TICKET | workspace | research envs | scratch | handoff | cc-switch")
}
func serviceDir(home, route string) string {
	d := filepath.Join(home, "state-go", route)
	if route == "antigravity" || route == "codex" {
		return filepath.Join(d, version)
	}
	return d
}
func runService(ctx context.Context, home, route string, h hostConfig, stdio bool) error {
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
	var policies map[string]struct{ Limit, Keep int }
	if e := readJSON(filepath.Join(home, "policies.json"), &policies); e != nil && !os.IsNotExist(e) {
		return e
	}
	p := policies[route]
	unified := route == "antigravity" || route == "codex"
	if unified {
		p = policies["review"]
		p.Keep = 200
		if p.Limit == 0 {
			p.Limit = 3
		}
	}
	if p.Limit > 0 {
		cfg.MaxConcurrency = p.Limit
	}
	if p.Keep > 0 {
		cfg.Retention = p.Keep
	}
	cfg.AllowFullAccess = false
	if e := cfg.Validate(); e != nil {
		return e
	}
	bin, e := codex.Locate(h.CLI)
	if e != nil {
		return e
	}
	pol, e := policy.New(cfg.Root, false)
	if e != nil {
		return e
	}
	a := newApp(cfg, nil, pol)
	var runner codex.Runner = &codex.ExecRunner{Bin: bin}
	if unified {
		a.hierarchy = &hierarchy{capacity: policies["direct"].Limit}
		runner = &coordinator{runner, a}
	}
	mgr, e := jobs.New(cfg, runner)
	if e != nil {
		return e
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
	for {
		if f != nil {
			line, err := call("codex_handoff", f)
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
		line, e := call("codex_watch", WatchInput{Jobs: []string{parts[1]}, Wait: 30})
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
			s, e := call("codex_summary", Key{parts[1], parts[2]})
			if e != nil {
				return e
			}
			fmt.Println(s)
			return nil
		}
	}
}
