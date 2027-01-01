package jobs

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/worker"
)

type fakeRunner struct {
	mu      sync.Mutex
	specs   []worker.RunSpec
	delay   time.Duration
	fail    bool
	final   string // final answer text; default "final answer"
	gate    chan struct{}
	started chan struct{}
}

func (f *fakeRunner) Run(ctx context.Context, spec worker.RunSpec, hooks worker.Hooks) (worker.RunResult, error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return worker.RunResult{}, ctx.Err()
		}
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return worker.RunResult{}, ctx.Err()
		}
	}
	if f.gate != nil || f.delay > 0 {
		select {
		case <-ctx.Done():
			return worker.RunResult{}, ctx.Err()
		default:
		}
	}
	final := f.final
	if final == "" {
		final = "final answer"
	}
	if err := os.WriteFile(spec.FinalPath, []byte(final), 0600); err != nil {
		return worker.RunResult{}, err
	}
	if f.fail {
		return worker.RunResult{ExitCode: 1, Failure: "boom", ThreadID: "thread-x", Events: 2}, nil
	}
	return worker.RunResult{
		ExitCode: 0,
		ThreadID: "thread-x",
		Usage:    &worker.Usage{InputTokens: 10, OutputTokens: 2},
		Events:   2,
	}, nil
}

func testManager(t *testing.T, runner worker.Runner, tweak func(*config.Config)) *Manager {
	t.Helper()
	cfg := config.Default()
	cfg.JobsDir = t.TempDir()
	cfg.MaxConcurrency = 1
	cfg.QueueLimit = 4
	cfg.Retention = 100
	if tweak != nil {
		tweak(&cfg)
	}
	m, err := New(cfg, runner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		m.Shutdown(ctx)
	})
	return m
}

func TestSubmitAndSucceed(t *testing.T) {
	dir := t.TempDir()
	m := testManager(t, &fakeRunner{}, nil)
	snap, err := m.Submit(Request{Prompt: "hello", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if snap.ID != "cx-1" {
		t.Fatalf("first job id = %q, want cx-1", snap.ID)
	}
	if snap.State != Queued {
		t.Fatalf("state = %s", snap.State)
	}
	done, ok := m.Wait(context.Background(), snap.ID, 3*time.Second)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.State != Succeeded || done.ExitCode != 0 {
		t.Fatalf("final snapshot = %+v", done)
	}
	if done.ThreadID != "thread-x" || done.Usage == nil || done.Events != 2 {
		t.Fatalf("metadata missing: %+v", done)
	}
	b, err := os.ReadFile(done.Paths.Final)
	if err != nil || string(b) != "final answer" {
		t.Fatalf("final = %q, %v", b, err)
	}
}

func TestIDsContinueAfterRestart(t *testing.T) {
	cfg := config.Default()
	cfg.JobsDir = t.TempDir()
	cfg.MaxConcurrency = 1
	cfg.QueueLimit = 4
	dir := t.TempDir()

	first, err := New(cfg, &fakeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := first.Submit(Request{Prompt: "one", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first.Wait(context.Background(), snap.ID, 2*time.Second); !ok {
		t.Fatal("first job disappeared")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	first.Shutdown(ctx)
	cancel()

	second, err := New(cfg, &fakeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		second.Shutdown(ctx)
	})
	next, err := second.Submit(Request{Prompt: "two", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if next.ID != "cx-2" {
		t.Fatalf("id after restart = %q, want cx-2", next.ID)
	}
}

func TestCancelQueued(t *testing.T) {
	dir := t.TempDir()
	gate := make(chan struct{})
	started := make(chan struct{}, 4)
	m := testManager(t, &fakeRunner{gate: gate, started: started}, nil)

	first, err := m.Submit(Request{Prompt: "one", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first job did not start")
	}
	second, err := m.Submit(Request{Prompt: "two", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := m.Cancel(second.ID, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.State != Canceled {
		t.Fatalf("canceled state = %s", canceled.State)
	}
	close(gate)
	if done, ok := m.Wait(context.Background(), first.ID, 2*time.Second); !ok || done.State != Succeeded {
		t.Fatalf("first job = %+v, %v", done, ok)
	}
}

func TestQueueLimit(t *testing.T) {
	dir := t.TempDir()
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	m := testManager(t, &fakeRunner{gate: gate, started: started}, func(cfg *config.Config) {
		cfg.QueueLimit = 1
	})
	first, err := m.Submit(Request{Prompt: "one", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first job did not start")
	}
	if _, err := m.Submit(Request{Prompt: "two", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Submit(Request{Prompt: "three", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute}); err == nil {
		t.Fatal("third job accepted past the queue limit")
	}
	close(gate)
	if done, ok := m.Wait(context.Background(), first.ID, 2*time.Second); !ok || !done.Terminal() {
		t.Fatalf("first job = %+v", done)
	}
}

func TestTimeout(t *testing.T) {
	dir := t.TempDir()
	m := testManager(t, &fakeRunner{gate: make(chan struct{})}, nil)
	snap, err := m.Submit(Request{Prompt: "slow", Cwd: dir, Sandbox: "workspace-write", Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	done, ok := m.Wait(context.Background(), snap.ID, 3*time.Second)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.State != TimedOut {
		t.Fatalf("state = %s (%+v)", done.State, done)
	}
}

func TestRetention(t *testing.T) {
	dir := t.TempDir()
	m := testManager(t, &fakeRunner{}, func(cfg *config.Config) { cfg.Retention = 2 })
	var ids []string
	for i := 0; i < 3; i++ {
		snap, err := m.Submit(Request{Prompt: "job", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, snap.ID)
		if done, ok := m.Wait(context.Background(), snap.ID, 2*time.Second); !ok || !done.Terminal() {
			t.Fatalf("job did not finish: %+v", done)
		}
	}
	if _, ok := m.Snapshot(ids[0]); ok {
		t.Fatal("oldest job should be pruned")
	}
	entries, err := os.ReadDir(m.cfg.JobsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("retained %d dirs, want 2", len(entries))
	}
	if _, err := os.Stat(filepath.Join(m.cfg.JobsDir, ids[0])); !os.IsNotExist(err) {
		t.Fatalf("oldest dir still exists: %v", err)
	}
}

func TestShutdownCancelsRunning(t *testing.T) {
	dir := t.TempDir()
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	m := testManager(t, &fakeRunner{gate: gate, started: started}, nil)
	snap, err := m.Submit(Request{Prompt: "long", Cwd: dir, Sandbox: "workspace-write", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.Shutdown(ctx)
	done, ok := m.Snapshot(snap.ID)
	if !ok {
		t.Fatal("job disappeared")
	}
	if done.State != Canceled {
		t.Fatalf("state after shutdown = %s", done.State)
	}
}

func TestCoordinatorWrapUp(t *testing.T) {
	f := &fakeRunner{gate: make(chan struct{})}
	m := testManager(t, f, nil)
	s, e := m.Submit(Request{Mode: "build", Scope: "coordinator", Prompt: "test", Cwd: t.TempDir(), Timeout: 50 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	for until := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, e := os.Stat(filepath.Join(s.Paths.Dir, "wrap-up")); e == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("no wrap-up")
		}
	}
	if _, e = m.Control(s.ID, s.UID, 30, ""); e == nil {
		t.Fatal("extended during wrap-up")
	}
	close(f.gate)
	end, _ := m.Wait(t.Context(), s.ID, time.Second)
	if end.State != TimedOut || end.FinalBytes == 0 {
		t.Fatal(end)
	}
}

func TestSlotAcquiredOnStartNotSubmit(t *testing.T) {
	dir := t.TempDir()
	gate := make(chan struct{})
	started := make(chan struct{}, 2)
	m := testManager(t, &fakeRunner{gate: gate, started: started}, func(cfg *config.Config) {
		cfg.MaxConcurrency = 4
	})

	var mu sync.Mutex
	acquires := 0
	acquire := func() (*os.File, error) {
		mu.Lock()
		acquires++
		mu.Unlock()
		return nil, nil
	}

	// Both jobs write to the same cwd. Job 2 must wait on cwd mutex and NOT
	// call AcquireSlot while queued behind Job 1.
	first, err := m.Submit(Request{
		AcquireSlot: acquire,
		Prompt:      "one",
		Cwd:         dir,
		Sandbox:     "workspace-write",
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	second, err := m.Submit(Request{
		AcquireSlot: acquire,
		Prompt:      "two",
		Cwd:         dir,
		Sandbox:     "workspace-write",
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Submit a third job on an unrelated cwd with its own non-blocking runner.
	// When job 3 finishes, the scheduler has guaranteedly scanned past queued job 2.
	third, err := m.Submit(Request{
		AcquireSlot: acquire,
		Runner:      &fakeRunner{},
		Prompt:      "three",
		Cwd:         t.TempDir(),
		Sandbox:     "workspace-write",
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if end, ok := m.Wait(context.Background(), third.ID, 2*time.Second); !ok || end.State != Succeeded {
		t.Fatalf("third = %+v", end)
	}

	mu.Lock()
	got := acquires
	mu.Unlock()
	if got != 2 {
		t.Fatalf("acquires while job 2 queued on same cwd = %d, want 2 (job 1 + job 3 only)", got)
	}

	close(gate)
	if end, ok := m.Wait(context.Background(), first.ID, 2*time.Second); !ok || end.State != Succeeded {
		t.Fatalf("first = %+v", end)
	}
	if end, ok := m.Wait(context.Background(), second.ID, 2*time.Second); !ok || end.State != Succeeded {
		t.Fatalf("second = %+v", end)
	}
	mu.Lock()
	got = acquires
	mu.Unlock()
	if got != 3 {
		t.Fatalf("total acquires = %d, want 3", got)
	}
}

func TestSlotBusyPoolDoesNotBlockOtherPool(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	m := testManager(t, &fakeRunner{}, func(cfg *config.Config) {
		cfg.MaxConcurrency = 4
	})

	var mu sync.Mutex
	poolABusy := true

	jobA, err := m.Submit(Request{
		AcquireSlot: func() (*os.File, error) {
			mu.Lock()
			busy := poolABusy
			mu.Unlock()
			if busy {
				return nil, ErrSlotBusy
			}
			return nil, nil
		},
		Prompt:  "pool A",
		Cwd:     dirA,
		Sandbox: "workspace-write",
		Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	jobB, err := m.Submit(Request{
		AcquireSlot: func() (*os.File, error) { return nil, nil },
		Prompt:      "pool B",
		Cwd:         dirB,
		Sandbox:     "workspace-write",
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Job B on free pool must finish immediately even while Job A's pool is busy.
	endB, ok := m.Wait(context.Background(), jobB.ID, 2*time.Second)
	if !ok || endB.State != Succeeded {
		t.Fatalf("jobB blocked by jobA's busy pool: %+v", endB)
	}
	snapA, _ := m.Snapshot(jobA.ID)
	if snapA.State != Queued {
		t.Fatalf("jobA state = %s, want queued while pool A busy", snapA.State)
	}

	// Release pool A and verify Job A starts and completes promptly.
	mu.Lock()
	poolABusy = false
	mu.Unlock()
	endA, ok := m.Wait(context.Background(), jobA.ID, 2*time.Second)
	if !ok || endA.State != Succeeded {
		t.Fatalf("jobA did not recover after pool A freed: %+v", endA)
	}
}

func TestDAGDependsOnParallelUnlockAndNoEarlySlot(t *testing.T) {
	upstreamGate := make(chan struct{})
	upstreamStarted := make(chan struct{}, 1)
	downstreamStarted := make(chan string, 2)
	downstreamGate := make(chan struct{})

	m := testManager(t, &fakeRunner{}, func(cfg *config.Config) {
		cfg.MaxConcurrency = 4
		cfg.QueueLimit = 8
	})

	var mu sync.Mutex
	downAcquires := 0
	downAcquire := func() (*os.File, error) {
		mu.Lock()
		downAcquires++
		mu.Unlock()
		return nil, nil
	}

	upstream, err := m.Submit(Request{
		Runner:  &fakeRunner{gate: upstreamGate, started: upstreamStarted},
		Mode:    "build",
		Scope:   "leaf",
		Prompt:  "lock interface",
		Cwd:     t.TempDir(),
		Sandbox: "workspace-write",
		Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-upstreamStarted

	downRunner := func(name string) worker.Runner {
		return runnerFunc(func(ctx context.Context, spec worker.RunSpec, _ worker.Hooks) (worker.RunResult, error) {
			downstreamStarted <- name
			<-downstreamGate
			_ = os.WriteFile(spec.FinalPath, []byte("done "+name), 0600)
			return worker.RunResult{ExitCode: 0}, nil
		})
	}

	d1, err := m.Submit(Request{
		AcquireSlot: downAcquire,
		Runner:      downRunner("d1"),
		Mode:        "build",
		Scope:       "leaf",
		DependsOn:   []string{upstream.ID},
		Prompt:      "module A",
		Cwd:         t.TempDir(),
		Sandbox:     "workspace-write",
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := m.Submit(Request{
		AcquireSlot: downAcquire,
		Runner:      downRunner("d2"),
		Mode:        "build",
		Scope:       "leaf",
		DependsOn:   []string{upstream.ID},
		Prompt:      "module B",
		Cwd:         t.TempDir(),
		Sandbox:     "workspace-write",
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unrelated job runs to prove scheduler scanned queue while d1 & d2 remained blocked.
	probe, err := m.Submit(Request{
		Prompt:  "independent",
		Cwd:     t.TempDir(),
		Sandbox: "read-only",
		Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if end, ok := m.Wait(context.Background(), probe.ID, 2*time.Second); !ok || end.State != Succeeded {
		t.Fatalf("probe = %+v", end)
	}
	mu.Lock()
	early := downAcquires
	mu.Unlock()
	if early != 0 {
		t.Fatalf("blocked downstream acquired %d slots before upstream finished", early)
	}

	// Finish upstream -> both d1 and d2 must start in parallel immediately.
	close(upstreamGate)
	for i := 0; i < 2; i++ {
		select {
		case <-downstreamStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/2 downstream jobs unlocked in parallel", i)
		}
	}
	close(downstreamGate)
	for _, id := range []string{d1.ID, d2.ID} {
		if end, ok := m.Wait(context.Background(), id, 2*time.Second); !ok || end.State != Succeeded {
			t.Fatalf("downstream %s = %+v", id, end)
		}
	}
}

func TestDAGUpstreamFailureCascadesCancel(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	m := testManager(t, &fakeRunner{}, func(cfg *config.Config) {
		cfg.MaxConcurrency = 4
		cfg.QueueLimit = 8
	})

	if _, err := m.Submit(Request{DependsOn: []string{"build-999"}, Prompt: "bad", Cwd: t.TempDir()}); err == nil {
		t.Fatal("unknown dependency accepted")
	}

	up, err := m.Submit(Request{
		Runner:  &fakeRunner{gate: gate, started: started, fail: true},
		Mode:    "build",
		Scope:   "leaf",
		Prompt:  "fail upstream",
		Cwd:     t.TempDir(),
		Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	mid, err := m.Submit(Request{
		DependsOn: []string{up.ID},
		Mode:      "build",
		Scope:     "leaf",
		Prompt:    "middle",
		Cwd:       t.TempDir(),
		Timeout:   time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := m.Submit(Request{
		DependsOn: []string{mid.ID},
		Mode:      "verify",
		Scope:     "leaf",
		Prompt:    "downstream verify",
		Cwd:       t.TempDir(),
		Timeout:   time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	close(gate)
	if end, ok := m.Wait(context.Background(), up.ID, 2*time.Second); !ok || end.State != Failed {
		t.Fatalf("upstream = %+v, want failed", end)
	}
	for _, id := range []string{mid.ID, leaf.ID} {
		end, ok := m.Wait(context.Background(), id, 2*time.Second)
		if !ok || end.State != Canceled || end.Failure == "" {
			t.Fatalf("downstream %s = %+v, want cascade canceled with reason", id, end)
		}
	}
	// Submitting against an already-failed upstream must fail fast at admission.
	if _, err := m.Submit(Request{DependsOn: []string{up.ID}, Prompt: "late", Cwd: t.TempDir()}); err == nil {
		t.Fatal("already-failed dependency accepted")
	}
}

type runnerFunc func(ctx context.Context, spec worker.RunSpec, hooks worker.Hooks) (worker.RunResult, error)

func (f runnerFunc) Run(ctx context.Context, spec worker.RunSpec, hooks worker.Hooks) (worker.RunResult, error) {
	return f(ctx, spec, hooks)
}

func TestReadOnlyRunKnowsSharedCwd(t *testing.T) {
	cwd := t.TempDir()
	writer := &fakeRunner{gate: make(chan struct{}), started: make(chan struct{}, 1)}
	m := testManager(t, &fakeRunner{}, func(c *config.Config) { c.MaxConcurrency = 4 })
	if _, err := m.Submit(Request{Runner: writer, Mode: "build", Prompt: "w", Cwd: cwd, Sandbox: "workspace-write"}); err != nil {
		t.Fatal(err)
	}
	<-writer.started
	shared := &fakeRunner{final: "VERDICT: PASS"}
	s, err := m.Submit(Request{Runner: shared, Mode: "verify", Prompt: "r", Cwd: cwd, Sandbox: "read-only"})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := m.Wait(context.Background(), s.ID, 2*time.Second); !ok || got.State != Succeeded {
		t.Fatalf("read-only run during write: %+v", got)
	}
	close(writer.gate)
	alone := &fakeRunner{}
	s, err = m.Submit(Request{Runner: alone, Mode: "verify", Prompt: "r", Cwd: t.TempDir(), Sandbox: "read-only"})
	if err != nil {
		t.Fatal(err)
	}
	m.Wait(context.Background(), s.ID, 2*time.Second)
	if !shared.specs[0].SharedCwd || alone.specs[0].SharedCwd {
		t.Fatalf("shared=%v alone=%v", shared.specs[0].SharedCwd, alone.specs[0].SharedCwd)
	}
}

func TestPathsOverlap(t *testing.T) {
	for _, tc := range []struct {
		a, b []string
		want bool
	}{
		{nil, []string{"a"}, true},
		{[]string{"src/a"}, []string{"src/b"}, false},
		{[]string{"src"}, []string{"src/b/c.go"}, true},
		{[]string{"src/ab"}, []string{"src/a"}, false},
		{[]string{"."}, []string{"x"}, true},
	} {
		if got := PathsOverlap(tc.a, tc.b); got != tc.want {
			t.Fatalf("PathsOverlap(%v,%v)=%v", tc.a, tc.b, got)
		}
	}
}

func TestDisjointWritersShareCwd(t *testing.T) {
	cwd := t.TempDir()
	m := testManager(t, &fakeRunner{}, func(c *config.Config) { c.MaxConcurrency = 4 })
	submit := func(writes ...string) *fakeRunner {
		r := &fakeRunner{gate: make(chan struct{}), started: make(chan struct{}, 1)}
		if _, err := m.Submit(Request{Runner: r, Mode: "build", Prompt: "w", Cwd: cwd, Sandbox: "workspace-write", Writes: writes}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	started := func(r *fakeRunner) bool {
		select {
		case <-r.started:
			return true
		case <-time.After(500 * time.Millisecond):
			return false
		}
	}
	a, b := submit("pkg/a"), submit("pkg/b")
	if !started(a) || !started(b) {
		t.Fatal("disjoint writers did not run together")
	}
	c := submit("pkg/a/sub")
	if started(c) {
		t.Fatal("overlapping writer started while pkg/a was held")
	}
	close(a.gate)
	if !started(c) {
		t.Fatal("overlapping writer did not start after pkg/a was released")
	}
	close(b.gate)
	close(c.gate)
}
