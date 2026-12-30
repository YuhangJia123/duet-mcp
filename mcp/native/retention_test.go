package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/backends/codex"
	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
)

func setupFakeCodexHome(t *testing.T, threads map[string]map[string]any) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(home, "sessions", "2026", "12", "30")
	archDir := filepath.Join(home, "archived_sessions")
	if err := os.MkdirAll(sessDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(archDir, 0700); err != nil {
		t.Fatal(err)
	}
	for tid, th := range threads {
		th["id"] = tid
		if _, hasPath := th["path"]; !hasPath {
			dir := sessDir
			if arch, _ := th["_archived"].(bool); arch {
				dir = archDir
			}
			p := filepath.Join(dir, "rollout-2026-12-30T00-00-00-"+tid+".jsonl")
			if err := os.WriteFile(p, []byte("{}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			th["path"] = p
		}
		delete(th, "_archived")
		if _, ok := th["status"]; !ok {
			th["status"] = map[string]any{"type": "notLoaded"}
		}
	}
	raw, err := json.Marshal(threads)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "fake-threads.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestRetentionReclaimsEvictedAndProtectsReferencedAndDesktop(t *testing.T) {
	tEvict := "01a2c000-0000-7000-8000-000000000001"
	tRef := "01a2c000-0000-7000-8000-000000000002"
	tDesktop := "01a2c000-0000-7000-8000-000000000003"
	tArchived := "01a2c000-0000-7000-8000-000000000004"
	tLoaded := "01a2c000-0000-7000-8000-000000000005"
	tNamed := "01a2c000-0000-7000-8000-000000000006"

	codexHome := setupFakeCodexHome(t, map[string]map[string]any{
		tEvict:    {"source": "exec", "originator": "codex_exec"},
		tRef:      {"source": "exec", "originator": "codex_exec"},
		tDesktop:  {"source": "vscode", "originator": "Codex Desktop"},
		tArchived: {"source": "exec", "originator": "codex_exec", "_archived": true},
		tLoaded:   {"source": "exec", "originator": "codex_exec", "status": map[string]any{"type": "idle"}},
		tNamed:    {"source": "exec", "originator": "codex_exec", "name": "important"},
	})

	duetHome, _ := filepath.EvalSymlinks(t.TempDir())
	svcDir := filepath.Join(duetHome, "state", "antigravity")
	jobsDir := filepath.Join(svcDir, "jobs")
	refJobDir := filepath.Join(jobsDir, "dev-2")
	if err := os.MkdirAll(refJobDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refJobDir, "events.jsonl"),
		[]byte(`{"type":"thread.started","thread_id":"`+tRef+`"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	backend := &codex.ExecRunner{Bin: fakeCodex, Home: codexHome}
	ret := newRetainer(duetHome, "antigravity", svcDir, []retainTarget{{home: codexHome, backend: backend}})
	for _, id := range []string{tEvict, tRef, tDesktop, tArchived, tLoaded, tNamed} {
		if err := ret.recordReleased(id); err != nil {
			t.Fatal(err)
		}
	}

	dry, err := ret.prune(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry) != 1 || dry[0] != tEvict {
		t.Fatalf("dry-run = %v, want [%s]", dry, tEvict)
	}
	evictRollout := filepath.Join(codexHome, "sessions", "2026", "12", "30", "rollout-2026-12-30T00-00-00-"+tEvict+".jsonl")
	if _, err := os.Stat(evictRollout); err != nil {
		t.Fatalf("dry-run deleted rollout: %v", err)
	}

	slot, err := session.Reserve(duetHome, "codex-primary", 4)
	if err != nil {
		t.Fatal(err)
	}
	deferred, err := ret.prune(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(deferred) != 0 {
		t.Fatalf("expected deferral while slot busy, got %v", deferred)
	}
	slot.Close()

	removed, err := ret.prune(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != tEvict {
		t.Fatalf("removed = %v, want [%s]", removed, tEvict)
	}
	if _, err := os.Stat(evictRollout); !os.IsNotExist(err) {
		t.Fatalf("evicted rollout still exists: %v", err)
	}
	for _, kept := range []string{tRef, tDesktop, tLoaded, tNamed} {
		p := filepath.Join(codexHome, "sessions", "2026", "12", "30", "rollout-2026-12-30T00-00-00-"+kept+".jsonl")
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("protected thread %s was removed: %v", kept, err)
		}
	}
	archPath := filepath.Join(codexHome, "archived_sessions", "rollout-2026-12-30T00-00-00-"+tArchived+".jsonl")
	if _, err := os.Stat(archPath); err != nil {
		t.Fatalf("archived thread was removed: %v", err)
	}
	logRaw, err := os.ReadFile(filepath.Join(svcDir, "retention.jsonl"))
	if err != nil || !strings.Contains(string(logRaw), tEvict) || !strings.Contains(string(logRaw), `"thread/delete"`) {
		t.Fatalf("unexpected retention.jsonl: %q (%v)", logRaw, err)
	}
	ledgerRaw, err := os.ReadFile(filepath.Join(svcDir, "threads.jsonl"))
	if err != nil || strings.Contains(string(ledgerRaw), tEvict) {
		t.Fatalf("evicted thread remained in threads.jsonl: %q (%v)", ledgerRaw, err)
	}
}

func TestManagerEvictionTriggersAutomaticThreadReclaim(t *testing.T) {
	t1 := "01a2c000-0000-7000-8000-000000000021"
	t2 := "01a2c000-0000-7000-8000-000000000022"
	codexHome := setupFakeCodexHome(t, map[string]map[string]any{
		t1: {"source": "exec", "originator": "codex_exec"},
		t2: {"source": "exec", "originator": "codex_exec"},
	})
	duetHome, _ := filepath.EvalSymlinks(t.TempDir())
	svcDir := filepath.Join(duetHome, "state", "antigravity")
	cfg := config.Default()
	cfg.JobsDir = filepath.Join(svcDir, "jobs")
	cfg.Retention = 1
	cfg.MaxConcurrency = 1

	backend := &codex.ExecRunner{Bin: fakeCodex, Home: codexHome}
	ret := newRetainer(duetHome, "antigravity", svcDir, []retainTarget{{home: codexHome, backend: backend}})
	seq := []string{t1, t2}
	idx := 0
	runner := &scriptedThreadRunner{next: func() string {
		id := seq[idx]
		idx++
		return id
	}}
	mgr, err := jobs.NewWithHooks(cfg, runner, jobs.LifecycleHooks{
		OnEvict: func(ev jobs.Evicted) error {
			if ev.Ephemeral || ev.ThreadID == "" {
				return nil
			}
			return ret.recordReleased(ev.ThreadID)
		},
		OnSettled: func() { ret.triggerAsync() },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())
	ret.setManager(mgr)

	work := t.TempDir()
	for i := 0; i < 2; i++ {
		s, err := mgr.Submit(jobs.Request{Mode: "build", Scope: "coordinator", Prompt: "go", Cwd: work, Sandbox: "read-only", Timeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if end, ok := mgr.Wait(t.Context(), s.ID, 3*time.Second); !ok || end.State != jobs.Succeeded {
			t.Fatalf("job %d failed: %+v", i, end)
		}
	}

	evictRollout := filepath.Join(codexHome, "sessions", "2026", "12", "30", "rollout-2026-12-30T00-00-00-"+t1+".jsonl")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(evictRollout); os.IsNotExist(err) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Stat(evictRollout); !os.IsNotExist(err) {
		t.Fatalf("expected evicted thread %s rollout to be automatically deleted", t1)
	}
	keptRollout := filepath.Join(codexHome, "sessions", "2026", "12", "30", "rollout-2026-12-30T00-00-00-"+t2+".jsonl")
	if _, err := os.Stat(keptRollout); err != nil {
		t.Fatalf("retained thread %s rollout should remain: %v", t2, err)
	}
}

type scriptedThreadRunner struct {
	next func() string
}

func (s *scriptedThreadRunner) Run(_ context.Context, spec worker.RunSpec, _ worker.Hooks) (worker.RunResult, error) {
	tid := s.next()
	_ = os.WriteFile(spec.EventsPath, []byte(`{"type":"thread.started","thread_id":"`+tid+`"}`+"\n"), 0600)
	_ = os.WriteFile(spec.FinalPath, []byte("ok"), 0600)
	return worker.RunResult{ExitCode: 0, ThreadID: tid, Events: 1}, nil
}

func TestServeEphemeralRemovesLockFile(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- session.ServeEphemeral(ctx, dir, func(_ context.Context, c net.Conn) { c.Close() })
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := session.Dial(dir); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := session.Dial(dir); err == nil {
		t.Fatal("ephemeral socket still open")
	}
}
