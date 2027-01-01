// Command codex-mcp is a stdio MCP server that runs Codex CLI tasks as
// asynchronous jobs. Tool responses are plain text; final answers are paged
// sequentially and diagnostics are fetched on demand.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/buerka/codex-mcp/internal/backends/codex"
	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version is overridden at build time via -ldflags="-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && len(os.Args[1]) > 0 && os.Args[1][0] != '-' {
		if err := duet(os.Args[1:]); err != nil {
			fatal(err)
		}
		return
	}
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	cfg, err := config.Load()
	if err != nil {
		fatal(err)
	}
	bin, err := codex.Locate(cfg.CodexBin)
	if err != nil {
		fatal(err)
	}
	pol, err := policy.New(cfg.Root, cfg.AllowFullAccess)
	if err != nil {
		fatal(err)
	}
	backend := &codex.ExecRunner{Bin: bin}
	mgr, err := jobs.New(cfg, backend)
	if err != nil {
		fatal(err)
	}

	app := newApp(cfg, mgr, pol)
	app.backend = backend
	server := newServer(app)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Run(ctx, &mcp.StdioTransport{})
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	exitErr := error(nil)
	select {
	case err := <-errCh:
		exitErr = err
	case <-sigCh:
	}
	cancel()

	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	mgr.Shutdown(shutdownCtx)
	stop()

	if exitErr != nil {
		fatal(exitErr)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "codex-mcp:", err)
	os.Exit(1)
}

// newServer registers the MCP tools. Split out of main so tests can drive the
// server over an in-memory transport.
func newServer(app *App) *mcp.Server {
	if app.unified() || app.route == "child" {
		return gateway(app)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "duet", Version: version}, &mcp.ServerOptions{
		Instructions: "Delegate coding and verification tasks with Duet MCP tools instead of shelling out to a worker CLI directly. Typical flow: duet_run starts a job and returns its id immediately, then duet_result(wait_sec) returns the final answer — long answers continue with the offset it prints, never cut mid-reply. Use duet_status for one-line progress, duet_output for raw final/events/stderr pages, duet_cancel to stop a job, duet_list to see recent jobs.",
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "duet_run",
		Description: "start a worker job in the background and return its id immediately",
	}, app.Run)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "duet_status",
		Description: "show one-line status for a job, optionally waiting up to 30s",
	}, app.Status)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "duet_result",
		Description: "return a finished job's final answer; long text is paged with offset",
	}, app.Result)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "duet_output",
		Description: "page raw job output (final, events or stderr) by byte offset",
	}, app.Output)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "duet_cancel",
		Description: "cancel a queued or running job",
	}, app.Cancel)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "duet_list",
		Description: "list recent jobs, one per line",
	}, app.List)

	mcp.AddTool(server, &mcp.Tool{Name: "duet_time", Description: "Extend a running task by add_sec"}, app.Time)
	mcp.AddTool(server, &mcp.Tool{Name: "duet_release", Description: "Release a held job after review so its downstream starts"}, app.Release)
	mcp.AddTool(server, &mcp.Tool{Name: "duet_watch", Description: "Check job identities and remaining time"}, app.Watch)
	mcp.AddTool(server, &mcp.Tool{Name: "duet_summary", Description: "Read status and final report"}, app.Summary)
	mcp.AddTool(server, &mcp.Tool{Name: "duet_steer", Description: "Queue a correction for the next worker hook"}, app.Steer)
	if app.route == "direct" || app.route == "review" {
		mcp.AddTool(server, &mcp.Tool{Name: "duet_handoff", Description: "Manage a confirmed connection failure fallback. Use duet handoff watch from the original directory."}, app.Handoff)
	}
	return server
}
