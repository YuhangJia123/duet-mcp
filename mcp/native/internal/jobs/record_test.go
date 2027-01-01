package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/config"
)

// A restarted manager lists the same jobs, keeps a held job releasable and
// reports a run that the previous process never finished as interrupted.
func TestJobTableSurvivesRestart(t *testing.T) {
	cfg := config.Default()
	cfg.JobsDir = t.TempDir()
	cfg.MaxConcurrency = 2
	cfg.Retention = 100
	m1, err := New(cfg, &fakeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	done, _ := m1.Submit(Request{Runner: &fakeRunner{final: "VERDICT: PASS"}, Mode: "verify", Prompt: "v", Cwd: t.TempDir(), Sandbox: "read-only"})
	held, _ := m1.Submit(Request{Runner: &fakeRunner{final: "STATUS: PARTIAL"}, Mode: "build", Prompt: "b", Cwd: t.TempDir()})
	waitState(t, m1, done.ID, Succeeded)
	waitState(t, m1, held.ID, Held)
	gate := make(chan struct{})
	running, _ := m1.Submit(Request{Runner: &fakeRunner{gate: gate}, Mode: "build", Prompt: "r", Cwd: t.TempDir()})
	waitState(t, m1, running.ID, Running)
	// Simulate the resident dying mid-run: the row on disk still says queued.
	m2, err := New(cfg, &fakeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Shutdown(context.Background())
	if got := len(m2.List(10, "")); got != 3 {
		t.Fatalf("restored %d jobs, want 3", got)
	}
	if s, _ := m2.Snapshot(done.ID); s.State != Succeeded || s.UID != done.UID || s.Mode != "verify" {
		t.Fatalf("succeeded row: %+v", s)
	}
	if s, _ := m2.Snapshot(running.ID); s.State != Failed || s.Failure == "" {
		t.Fatalf("interrupted row: %+v", s)
	}
	if _, err := m2.Release(held.ID, held.UID); err != nil {
		t.Fatalf("held job not releasable after restart: %v", err)
	}
	next, _ := m2.Submit(Request{Prompt: "n", Cwd: t.TempDir()})
	if next.ID == running.ID || next.ID == done.ID {
		t.Fatalf("restart reused id %s", next.ID)
	}
	close(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m1.Shutdown(ctx)
}
