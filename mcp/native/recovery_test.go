package main

import (
	"context"
	"github.com/buerka/codex-mcp/internal/backends/codex"
	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/modules"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecovery(t *testing.T) {
	for _, kind := range []string{"direct", "review", "complete", "wrong", "active", "change", "manual", "limited", "offline", "expired", "unlimited"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			home := t.TempDir()
			dir := t.TempDir()
			for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@localhost", "-c", "core.hooksPath=" + os.DevNull, "commit", "--allow-empty", "-qm", "base"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				if b, e := cmd.CombinedOutput(); e != nil {
					t.Fatal(e, string(b))
				}
			}
			marker := filepath.Join(home, "marker")
			t.Setenv("FAKE_BRIDGE", marker)
			t.Setenv("FAKE_STOP", kind)
			t.Setenv("CODEX_BIN", fakeCodex)
			t.Setenv("FAKE_CODEX_SCENARIO", "recover")
			if kind == "offline" {
				t.Setenv("FAKE_CODEX_SCENARIO", "fail")
			}
			key := "adapters"
			if kind == "limited" {
				key = "stop_only"
			}
			if e := os.WriteFile(filepath.Join(home, "handoff.json"), []byte(`{"`+key+`":{"antigravity":`+quoted(fakeCodex)+`}}`), 0600); e != nil {
				t.Fatal(e)
			}
			os.WriteFile(filepath.Join(dir, "new"), []byte("before"), 0600)
			cfg := config.Default()
			cfg.JobsDir = filepath.Join(home, "jobs")
			backend := &codex.ExecRunner{Bin: fakeCodex}
			mgr, e := jobs.New(cfg, backend)
			if e != nil {
				t.Fatal(e)
			}
			defer mgr.Shutdown(ctx)
			pol, _ := policy.New("", false)
			a := newApp(cfg, mgr, pol)
			a.backend = backend
			a.home = home
			a.route = "direct"
			if kind == "review" {
				a.route = "review"
			}
			n := int64(120)
			if kind == "unlimited" {
				n = 0
			}
			if kind == "expired" {
				n = 1
			}
			res, _, e := a.Run(ctx, nil, RunIn{Prompt: "original", Sandbox: "read-only", Cwd: dir, TimeoutSec: &n})
			if e != nil {
				t.Fatal(e)
			}
			_, ticket, _ := strings.Cut(res.Content[0].(*mcp.TextContent).Text, "listen=")
			orig, ok := mgr.Wait(ctx, "cx-1", 5*time.Second)
			if !ok || orig.State != jobs.Failed {
				t.Fatal(orig)
			}
			q := Fallback{"watch", ticket, "duet_test", "antigravity", dir}
			if kind == "manual" {
				q.Host = "codex"
			}
			line, e := a.advance(ctx, q)
			switch kind {
			case "manual", "limited":
				if e != nil || line != "ready_request_checkpoint" {
					t.Fatal(line, e)
				}
				if _, e = modules.Checkpoint(home, orig.Cwd, ticket, q.Child, []byte(`{"done":[],"remaining":["next"],"updates":["change"],"checks":[],"files":[]}`)); e != nil {
					t.Fatal(e)
				}
				q.Action = "stopped"
				q.Host = "--quiescent"
				if kind == "limited" {
					q.Action = "resume"
					q.Host = "antigravity"
				}
				line, e = a.advance(ctx, q)
			case "wrong", "active", "change":
				if e == nil || len(mgr.List(10, "")) != 1 {
					t.Fatal("unsafe dispatch", line, e)
				}
				return
			case "offline", "expired", "complete":
				want := map[string]string{"offline": "watching", "expired": "budget_exhausted", "complete": "check_delivery"}[kind]
				if e != nil || line != want || len(mgr.List(10, "")) != 1 {
					t.Fatal(line, e)
				}
				return
			}
			if e != nil || !strings.Contains(line, "submitted job=cx-2") || !strings.Contains(line, "listen="+a.route+".") {
				t.Fatal(line, e)
			}
			q.Action = "watch"
			if kind == "manual" {
				q.Host = "codex"
			}
			if again, e := a.advance(ctx, q); e != nil || again != line || len(mgr.List(10, "")) != 2 {
				t.Fatal("replay", again, e)
			}
			next, ok := mgr.Wait(ctx, "cx-2", 5*time.Second)
			if !ok || next.State != jobs.Succeeded || next.Sandbox != "read-only" || next.Timeout > orig.Timeout || (n == 0) != (next.Timeout == 0) {
				t.Fatal(next)
			}
			b, e := os.ReadFile(next.Paths.Final)
			if e != nil || !strings.Contains(string(b), "original") || !strings.Contains(string(b), "next") || !strings.Contains(string(b), "change") {
				t.Fatal(string(b), e)
			}
		})
	}
}
