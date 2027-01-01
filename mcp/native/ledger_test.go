package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/worker"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type finalRunner string

func (f finalRunner) Run(_ context.Context, spec worker.RunSpec, _ worker.Hooks) (worker.RunResult, error) {
	return worker.RunResult{ThreadID: "t"}, os.WriteFile(spec.FinalPath, []byte(f), 0600)
}

func ledgerText(t *testing.T, a *App, q ledgerQuery) string {
	t.Helper()
	res, _, err := a.ledgerTool(context.Background(), nil, q)
	if err != nil {
		t.Fatalf("%+v: %v", q, err)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

// The ledger survives a restart, keeps the latest row per lane, and lists every
// ended job it has not accounted for until an entry settles it.
func TestLedgerIsExternalMemory(t *testing.T) {
	cfg := config.Default()
	cfg.JobsDir = filepath.Join(t.TempDir(), "jobs")
	cfg.MaxConcurrency = 2
	mgr, err := jobs.New(cfg, finalRunner("STATUS: PARTIAL\nleft"))
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())
	a := &App{cfg: cfg, mgr: mgr, hierarchy: &hierarchy{}}

	put := func(key, kind, brief, text string, ids ...string) {
		q := ledgerQuery{Ledger: "wave-1", Jobs: ids}
		q.Action, q.Key, q.Kind, q.Brief, q.Text = "put", key, kind, brief, text
		ledgerText(t, a, q)
	}
	if sum := ledgerText(t, a, ledgerQuery{Ledger: "wave-1"}); !strings.Contains(sum, "目标 未记录") {
		t.Fatalf("empty ledger must ask for the goal: %s", sum)
	}
	nobrief := ledgerQuery{Ledger: "wave-1"}
	nobrief.Action, nobrief.Key, nobrief.Kind, nobrief.Text = "put", "lane-a", "待办", "x"
	if _, _, err := a.ledgerTool(context.Background(), nil, nobrief); err == nil {
		t.Fatal("ledger put without brief accepted")
	}
	put("goal", "目标", "total wall clock 3h -> 1h", "metric: end-to-end seconds; baseline 10659")
	put("lane-a", "目标", "checkpoint save 72s -> 30s", "speed up checkpoint")
	s, err := mgr.Submit(jobs.Request{Mode: "build", Prompt: "b", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := mgr.Wait(context.Background(), s.ID, 2*time.Second); got.State != jobs.Held {
		t.Fatalf("want held, got %s", got.State)
	}
	if sum := ledgerText(t, a, ledgerQuery{Ledger: "wave-1"}); !strings.Contains(sum, "待入账 1") || !strings.Contains(sum, s.ID) {
		t.Fatalf("held job missing from pending: %s", sum)
	}
	put("lane-a", "待办", "build PARTIAL, continue", "build PARTIAL: continue with context_from", s.ID)

	// A fresh App (restart / compaction) reads the same rows from disk.
	b := &App{cfg: cfg, mgr: mgr, hierarchy: &hierarchy{}}
	sum := ledgerText(t, b, ledgerQuery{Ledger: "wave-1"})
	// Summary is the brief layer: goal pinned, one brief per lane, no content.
	if strings.Contains(sum, "待入账") || !strings.Contains(sum, "目标 【total wall clock 3h -> 1h】") ||
		!strings.Contains(sum, "【build PARTIAL, continue】") || strings.Contains(sum, "continue with context_from") || strings.Contains(sum, "72s -> 30s") {
		t.Fatalf("summary after reload: %s", sum)
	}
	if strings.Contains(sum, "⚠") {
		t.Fatalf("review reminder too early: %s", sum)
	}
	if sum := ledgerText(t, b, ledgerQuery{Ledger: "wave-1", Every: 3}); !strings.Contains(sum, "⚠ 距上次整理已 3 条") {
		t.Fatalf("review reminder missing: %s", sum)
	}
	review := ledgerQuery{Ledger: "wave-1"}
	review.Action, review.Key, review.Kind, review.Brief, review.Text = "put", "review-1", "整理", "lane-a continues", "full review against goal"
	ledgerText(t, b, review)
	if sum := ledgerText(t, b, ledgerQuery{Ledger: "wave-1", Every: 3}); strings.Contains(sum, "⚠") || !strings.Contains(sum, "since_review=0") {
		t.Fatalf("review entry must reset the reminder: %s", sum)
	}
	if hist := ledgerText(t, b, ledgerQuery{Ledger: "wave-1", logQuery: logQuery{Action: "history"}}); !strings.Contains(hist, "speed up checkpoint") {
		t.Fatalf("history lost the first row: %s", hist)
	}
	if _, _, err := b.ledgerTool(context.Background(), nil, ledgerQuery{Ledger: "../x"}); err == nil {
		t.Fatal("ledger name escaped its directory")
	}
}
