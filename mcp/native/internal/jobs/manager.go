package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/proc"
	"github.com/buerka/codex-mcp/internal/worker"
)

// ErrSlotBusy is returned by Request.AcquireSlot when the target provider pool
// is at capacity and the job should remain queued without blocking other pools.
var ErrSlotBusy = errors.New("slot busy")

// Request is a validated job submission from a tool handler.
type Request struct {
	AcquireSlot      func() (*os.File, error) // called when the job actually starts
	Runner           worker.Runner            // optional per-job runner override
	Mode             string                   // "build" | "verify" | "scout"
	Scope            string                   // "coordinator" | "leaf"
	DependsOn        []string                 // upstream job IDs that must succeed before start
	Hold             bool                     // end in Held even when the report passes, for a dispatcher review
	GPU              []int
	Prompt           string
	Cwd              string
	Sandbox          string
	NoOSSandbox      bool // provider runs without its OS sandbox
	Prior            []worker.PriorDelivery
	MaxTurns         int
	Writes           []string // paths under Cwd a writable job may change; empty means all of Cwd
	Network          bool
	Model            string
	Profile          string
	ThreadID         string
	Ephemeral        bool
	IgnoreUserConfig bool
	SkipGitRepoCheck bool
	AddDirs          []string
	Images           []string
	OutputSchema     []byte
	Timeout          time.Duration
	Unlimited        bool
	Effort           string
	Managed          bool
	Instructions     string
	MCPServers       []worker.MCPServer
	EnableHooks      bool
}

// Evicted describes one terminal job directory selected for retention pruning.
type Evicted struct {
	ID        string
	Dir       string
	ThreadID  string
	Ephemeral bool
}

// LifecycleHooks observes job eviction and idle transitions for external
// retention cleanup without coupling jobs to the Codex CLI.
type LifecycleHooks struct {
	OnEvict   func(Evicted) error
	OnSettled func()
}

// Manager owns the job registry, queue, workers and artifact retention.
type Manager struct {
	mu        sync.Mutex
	cond      *sync.Cond
	cfg       config.Config
	runner    worker.Runner
	hooks     LifecycleHooks
	jobs      map[string]*job
	order     []string
	queue     []*job
	cwdActive map[string]int
	active    int
	next      int
	shutting  bool
	rootCtx   context.Context
	stop      context.CancelFunc
	wg        sync.WaitGroup
}

// New prepares the jobs directory and starts the scheduler.
func New(cfg config.Config, runner worker.Runner) (*Manager, error) {
	return NewWithHooks(cfg, runner, LifecycleHooks{})
}

// NewWithHooks prepares the jobs directory, runs initial retention pruning and
// starts the scheduler with optional retention callbacks.
func NewWithHooks(cfg config.Config, runner worker.Runner, hooks LifecycleHooks) (*Manager, error) {
	if runner == nil {
		return nil, fmt.Errorf("runner is required")
	}
	if cfg.JobsDir == "" {
		return nil, fmt.Errorf("jobs directory is required")
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = config.DefaultWorkers
	}
	if cfg.QueueLimit <= 0 {
		cfg.QueueLimit = config.DefaultQueueLimit
	}
	if cfg.Retention <= 0 {
		cfg.Retention = config.DefaultRetention
	}
	if err := os.MkdirAll(cfg.JobsDir, 0700); err != nil {
		return nil, fmt.Errorf("create jobs directory %s: %w", cfg.JobsDir, err)
	}
	rootCtx, stop := context.WithCancel(context.Background())
	m := &Manager{
		cfg:       cfg,
		runner:    runner,
		hooks:     hooks,
		jobs:      make(map[string]*job),
		cwdActive: make(map[string]int),
		next:      1,
		rootCtx:   rootCtx,
		stop:      stop,
	}
	m.cond = sync.NewCond(&m.mu)

	m.mu.Lock()
	if err := m.loadRecords(); err != nil {
		m.mu.Unlock()
		stop()
		return nil, fmt.Errorf("load job table %s: %w", cfg.JobsDir, err)
	}
	if dirs := m.jobDirsLocked(); len(dirs) > 0 {
		m.next = dirs[len(dirs)-1].n + 1 // resume the ring after the newest job
	}
	remove := m.pruneLocked()
	m.mu.Unlock()
	m.evictDirs(remove)

	go m.schedule()
	return m, nil
}

// Submit validates queue capacity, creates the job directory and enqueues the
// run. It returns immediately with a queued snapshot.
func (m *Manager) Submit(req Request) (Snapshot, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return Snapshot{}, fmt.Errorf("prompt must not be empty")
	}
	if req.Unlimited {
		req.Timeout = 0
	} else if req.Timeout <= 0 {
		req.Timeout = config.DefaultTimeout
	}
	if req.Cwd == "" {
		return Snapshot{}, fmt.Errorf("cwd must not be empty")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shutting {
		return Snapshot{}, fmt.Errorf("server is shutting down")
	}
	if len(m.queue) >= m.cfg.QueueLimit {
		return Snapshot{}, fmt.Errorf("job queue is full (%d); wait for or cancel a job", m.cfg.QueueLimit)
	}

	prefix := "cx"
	if req.Mode != "" {
		switch req.Mode {
		case "build", "verify", "scout":
			prefix = req.Mode
		default:
			return Snapshot{}, fmt.Errorf("invalid mode %q (expected build, verify or scout)", req.Mode)
		}
		if req.Scope != "" && req.Scope != "coordinator" && req.Scope != "leaf" {
			return Snapshot{}, fmt.Errorf("invalid scope %q (expected coordinator or leaf)", req.Scope)
		}
	}
	var deps []string
	if len(req.DependsOn) > 0 {
		seen := make(map[string]struct{}, len(req.DependsOn))
		for _, depID := range req.DependsOn {
			depID = strings.TrimSpace(depID)
			if depID == "" {
				return Snapshot{}, fmt.Errorf("empty dependency id")
			}
			if _, dup := seen[depID]; dup {
				continue
			}
			seen[depID] = struct{}{}
			dep, ok := m.jobs[depID]
			if !ok {
				return Snapshot{}, fmt.Errorf("unknown dependency %s", depID)
			}
			if dep.state == Failed || dep.state == TimedOut || dep.state == Canceled {
				return Snapshot{}, fmt.Errorf("upstream dependency %s already %s", depID, dep.state)
			}
			deps = append(deps, depID)
		}
	}
	used := map[int]bool{}
	for _, d := range m.jobDirsLocked() {
		used[d.n] = true
	}
	n, ok := ringNumber(m.next, 2*m.cfg.Retention, used)
	if !ok {
		return Snapshot{}, fmt.Errorf("all %d job numbers are in use: release or cancel held jobs", 2*m.cfg.Retention)
	}
	m.next = n + 1
	id := fmt.Sprintf("%s-%d", prefix, n)
	paths := jobPaths(m.cfg.JobsDir, id)
	if err := os.MkdirAll(paths.Dir, 0700); err != nil {
		return Snapshot{}, fmt.Errorf("create job directory: %w", err)
	}
	if len(req.OutputSchema) > 0 {
		if err := os.WriteFile(paths.Schema, req.OutputSchema, 0600); err != nil {
			_ = os.RemoveAll(paths.Dir)
			return Snapshot{}, fmt.Errorf("write output schema: %w", err)
		}
	}

	spec := worker.RunSpec{Mode: req.Mode, Scope: req.Scope, GPU: req.GPU,
		Prompt: req.Prompt, Effort: req.Effort,
		Managed:          req.Managed,
		Instructions:     req.Instructions,
		MCPServers:       req.MCPServers,
		EnableHooks:      req.EnableHooks,
		Cwd:              req.Cwd,
		Sandbox:          req.Sandbox,
		NoOSSandbox:      req.NoOSSandbox,
		Prior:            req.Prior,
		MaxTurns:         req.MaxTurns,
		Writes:           req.Writes,
		Network:          req.Network,
		Model:            req.Model,
		Profile:          req.Profile,
		ThreadID:         req.ThreadID,
		Ephemeral:        req.Ephemeral,
		IgnoreUserConfig: req.IgnoreUserConfig,
		SkipGitRepoCheck: req.SkipGitRepoCheck,
		AddDirs:          req.AddDirs,
		Images:           req.Images,
		FinalPath:        paths.Final,
		EventsPath:       paths.Events,
		StderrPath:       paths.Stderr,
	}
	if len(req.OutputSchema) > 0 {
		spec.OutputSchemaPath = paths.Schema
	}

	j := &job{
		acquireSlot: req.AcquireSlot,
		runner:      req.Runner,
		dependsOn:   deps,
		hold:        req.Hold,
		id:          id, uid: fmt.Sprintf("%x", [16]byte(randomUID())),
		state: Queued, threadID: req.ThreadID,
		spec:     spec,
		timeout:  req.Timeout,
		usedJSON: len(req.OutputSchema) > 0,
		paths:    paths,
		created:  time.Now(),
		done:     make(chan struct{}),
	}
	m.jobs[id] = j
	m.order = append(m.order, id)
	m.queue = append(m.queue, j)
	m.saveLocked(j)
	snap := m.snapshotLocked(j)
	m.cond.Signal()
	return snap, nil
}

// Snapshot returns the current state of one job.
func (m *Manager) Snapshot(id string) (Snapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok {
		return Snapshot{}, false
	}
	return m.snapshotLocked(j), true
}

// Wait blocks until the job is terminal or the wait expires.
func (m *Manager) Wait(ctx context.Context, id string, d time.Duration) (Snapshot, bool) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return Snapshot{}, false
	}
	done := j.done
	snap := m.snapshotLocked(j)
	m.mu.Unlock()
	if d <= 0 || snap.Terminal() {
		return snap, true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return m.Snapshot(id)
}

// Release lets a Held job's downstream start: the dispatcher reviewed the
// delivery and accepts it. uid guards against a recycled job id.
func (m *Manager) Release(id, uid string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	if !ok || j.uid != uid {
		return Snapshot{}, fmt.Errorf("no job %s with uid %s", id, uid)
	}
	if j.state != Held {
		return Snapshot{}, fmt.Errorf("job %s is %s, not held", id, j.state)
	}
	j.state, j.failure = Succeeded, ""
	m.saveLocked(j)
	m.cond.Broadcast()
	return m.snapshotLocked(j), nil
}

// Cancel stops a queued or running job, or rejects a Held one (cascading to
// its downstream). Queued jobs stop immediately; running
// jobs get SIGTERM, then SIGKILL after grace.
func (m *Manager) Cancel(id string, grace time.Duration) (Snapshot, error) {
	if grace <= 0 {
		grace = defaultGrace
	}
	if grace > 30*time.Second {
		grace = 30 * time.Second
	}

	m.mu.Lock()
	j, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return Snapshot{}, fmt.Errorf("no job %s", id)
	}
	if j.state == Held {
		j.state = Canceled
		j.failure = "canceled after hold"
		m.saveLocked(j)
		m.cascadeCancelLocked()
		snap := m.snapshotLocked(j)
		m.cond.Broadcast()
		m.mu.Unlock()
		m.prune()
		return snap, nil
	}
	if j.terminal() {
		snap := m.snapshotLocked(j)
		m.mu.Unlock()
		return snap, nil
	}
	j.grace = grace
	if j.state == Queued {
		m.removeQueuedLocked(j)
		j.state = Canceled
		j.finished = time.Now()
		m.saveLocked(j)
		j.complete()
		m.cascadeCancelLocked()
		snap := m.snapshotLocked(j)
		m.cond.Broadcast()
		m.mu.Unlock()
		m.prune()
		return snap, nil
	}
	j.cancelReq = true
	handle := j.handle
	cancelFn := j.cancelFn
	m.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	if handle != nil {
		m.beginTerminate(j, handle, grace)
	}

	timer := time.NewTimer(grace + time.Second)
	defer timer.Stop()
	select {
	case <-j.done:
	case <-timer.C:
	}
	snap, ok := m.Snapshot(id)
	if !ok {
		return Snapshot{}, fmt.Errorf("job %s was removed", id)
	}
	return snap, nil
}

// List returns newest jobs first, optionally filtered by state.
func (m *Manager) List(limit int, state State) []Snapshot {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Snapshot, 0, limit)
	for i := len(m.order) - 1; i >= 0 && len(out) < limit; i-- {
		j, ok := m.jobs[m.order[i]]
		if !ok {
			continue
		}
		if state != "" && j.state != state {
			continue
		}
		out = append(out, m.snapshotLocked(j))
	}
	return out
}

// Shutdown cancels queued and running jobs and waits for workers.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	if m.shutting {
		m.mu.Unlock()
		return
	}
	m.shutting = true
	m.stop()
	now := time.Now()
	for _, j := range m.queue {
		if !j.terminal() {
			j.state = Canceled
			j.finished = now
			m.saveLocked(j)
			j.complete()
		}
	}
	m.queue = nil
	m.cond.Broadcast()
	m.mu.Unlock()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (m *Manager) schedule() {
	var retryTimer *time.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	for {
		m.mu.Lock()
		for !m.shutting {
			j, slot, retry := m.tryStartLocked()
			if j != nil {
				if retryTimer != nil {
					retryTimer.Stop()
				}
				j.slot = slot
				j.state = Starting
				j.started = time.Now()
				j.spec.SharedCwd = j.spec.Sandbox == "read-only" && m.writerActiveLocked(j.spec.Cwd)
				m.active++
				m.cwdActive[j.spec.Cwd]++
				m.wg.Add(1)
				m.mu.Unlock()
				go m.run(j)
				goto next
			}
			if retry {
				if retryTimer == nil {
					retryTimer = time.AfterFunc(100*time.Millisecond, func() {
						m.cond.Broadcast()
					})
				} else {
					retryTimer.Reset(100 * time.Millisecond)
				}
			}
			m.cond.Wait()
		}
		m.mu.Unlock()
		return
	next:
	}
}

func (m *Manager) tryStartLocked() (*job, *os.File, bool) {
	if m.active >= m.cfg.MaxConcurrency {
		return nil, nil, false
	}
	retry := false
	for i := 0; i < len(m.queue); {
		j := m.queue[i]
		if !m.depsSatisfiedLocked(j) {
			i++
			continue
		}
		if m.cwdActive[j.spec.Cwd] != 0 && !(j.spec.Mode != "" && j.spec.Sandbox == "read-only") && m.writeBlockedLocked(j) {
			i++
			continue
		}
		var slot *os.File
		if j.acquireSlot != nil {
			var err error
			slot, err = j.acquireSlot()
			if err != nil {
				if errors.Is(err, ErrSlotBusy) {
					retry = true
					i++
					continue
				}
				m.queue = append(m.queue[:i], m.queue[i+1:]...)
				j.state = Failed
				j.errMsg = err.Error()
				j.finished = time.Now()
				m.saveLocked(j)
				j.complete()
				m.cascadeCancelLocked()
				continue
			}
		}
		m.queue = append(m.queue[:i], m.queue[i+1:]...)
		return j, slot, false
	}
	return nil, nil, retry
}

func (m *Manager) depsSatisfiedLocked(j *job) bool {
	for _, depID := range j.dependsOn {
		dep, ok := m.jobs[depID]
		if !ok || dep.state != Succeeded {
			return false
		}
	}
	return true
}

func (m *Manager) failedDepLocked(j *job) string {
	for _, depID := range j.dependsOn {
		dep, ok := m.jobs[depID]
		if !ok {
			return depID
		}
		if dep.state == Failed || dep.state == TimedOut || dep.state == Canceled {
			return depID
		}
	}
	return ""
}

func (m *Manager) cascadeCancelLocked() {
	for {
		changed := false
		for i := 0; i < len(m.queue); {
			j := m.queue[i]
			failedDep := m.failedDepLocked(j)
			if failedDep == "" {
				i++
				continue
			}
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			j.state = Canceled
			j.failure = fmt.Sprintf("upstream %s failed", failedDep)
			j.finished = time.Now()
			m.saveLocked(j)
			j.complete()
			changed = true
		}
		if !changed {
			return
		}
	}
}

func (m *Manager) run(j *job) {
	defer m.wg.Done()
	ctx, stop := context.WithCancelCause(m.rootCtx)
	cancel := func() { stop(context.Canceled) }

	m.mu.Lock()
	j.cancelFn = cancel
	if m.shutting || j.cancelReq {
		j.cancelReq = true
		j.state = Canceled
		j.finished = time.Now()
		j.releaseSlot()
		m.saveLocked(j)
		j.complete()
		m.active--
		m.cwdActive[j.spec.Cwd]--
		if m.cwdActive[j.spec.Cwd] == 0 {
			delete(m.cwdActive, j.spec.Cwd)
		}
		m.cascadeCancelLocked()
		m.cond.Broadcast()
		m.mu.Unlock()
		cancel()
		m.prune()
		return
	}
	j.state = Running
	if j.timeout > 0 {
		j.timer = time.AfterFunc(time.Until(j.started.Add(j.timeout)), func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !j.terminal() && !j.cancelReq && time.Since(j.started) >= j.timeout {
				// Give coordinators a bounded chance to report partial results.
				// The hook denies new tool calls. Leaf and default runs retain hard timeouts.
				if j.spec.Scope == "coordinator" && !j.wrapping {
					if err := os.WriteFile(filepath.Join(j.paths.Dir, "wrap-up"), nil, 0600); err == nil {
						j.wrapping = true
						j.timer.Reset(30 * time.Second)
						return
					}
				}
				j.timedOut = true
				stop(context.DeadlineExceeded)
			}
		})
		defer func() { j.timer.Stop() }()
	}
	m.mu.Unlock()

	watchDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			m.onContextDone(j, context.Cause(ctx))
		case <-watchDone:
		}
	}()

	runner := j.runner
	if runner == nil {
		runner = m.runner
	}
	res, runErr := runner.Run(ctx, j.spec, worker.Hooks{
		OnStart: func(p *proc.Process) { m.setHandle(j, p) },
	})
	ctxErr := context.Cause(ctx)
	close(watchDone)
	m.finish(j, res, runErr, ctxErr)
	cancel()
}

func (m *Manager) onContextDone(j *job, err error) {
	m.mu.Lock()
	if j.terminal() {
		m.mu.Unlock()
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		j.timedOut = true
	} else {
		j.cancelReq = true
	}
	grace := j.grace
	if grace <= 0 {
		grace = defaultGrace
	}
	handle := j.handle
	m.mu.Unlock()
	if handle != nil {
		m.beginTerminate(j, handle, grace)
	}
}

func (m *Manager) setHandle(j *job, p *proc.Process) {
	m.mu.Lock()
	if j.terminal() {
		m.mu.Unlock()
		_ = p.Kill()
		return
	}
	j.handle = p
	need := j.cancelReq || j.timedOut || m.shutting
	grace := j.grace
	if grace <= 0 {
		grace = defaultGrace
	}
	m.mu.Unlock()
	if need {
		m.beginTerminate(j, p, grace)
	}
}

func (m *Manager) beginTerminate(j *job, p *proc.Process, grace time.Duration) {
	m.mu.Lock()
	if j.terminate || j.terminal() {
		m.mu.Unlock()
		return
	}
	j.terminate = true
	m.mu.Unlock()

	_ = p.Terminate()
	go func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-j.done:
		case <-timer.C:
			_ = p.Kill()
		}
	}()
}

func (m *Manager) finish(j *job, res worker.RunResult, runErr error, ctxErr error) {
	m.mu.Lock()
	if j.terminal() {
		m.mu.Unlock()
		return
	}
	j.exitCode = res.ExitCode
	if res.ThreadID != "" {
		j.threadID = res.ThreadID
	}
	if res.Usage != nil {
		u := *res.Usage
		j.usage = &u
	}
	j.events = res.Events
	j.failure = res.Failure

	timedOut := j.timedOut || j.wrapping && !j.cancelReq && !m.shutting || (errors.Is(ctxErr, context.DeadlineExceeded) && (res.ExitCode != 0 || runErr != nil))
	switch {
	case timedOut:
		j.state = TimedOut
		if j.failure == "" || strings.Contains(strings.ToLower(j.failure), "signal") {
			j.failure = "timed out"
		}
	case j.cancelReq || errors.Is(ctxErr, context.Canceled) || m.shutting:
		j.cancelReq = true
		j.state = Canceled
	case runErr != nil:
		j.state = Failed
		j.errMsg = runErr.Error()
	case res.ExitCode != 0:
		j.state = Failed
		if j.failure == "" {
			j.failure = fmt.Sprintf("codex exited with code %d", res.ExitCode)
		}
	default:
		j.state = Succeeded
		final, _ := os.ReadFile(j.paths.Final)
		if reason := ParseReport(j.spec.Mode, string(final)).HoldReason(j.spec.Mode); reason != "" {
			j.state, j.failure = Held, "held: "+reason
		} else if j.hold {
			j.state, j.failure = Held, "held: review"
		}
	}

	j.finished = time.Now()
	j.handle = nil
	j.releaseSlot()
	m.active--
	m.cwdActive[j.spec.Cwd]--
	if m.cwdActive[j.spec.Cwd] == 0 {
		delete(m.cwdActive, j.spec.Cwd)
	}
	m.saveLocked(j)
	if !j.state.Delivered() {
		m.cascadeCancelLocked()
	}
	m.cond.Broadcast()
	remove := m.pruneLocked()
	idle := m.active == 0 && len(m.queue) == 0
	m.mu.Unlock()

	m.evictDirs(remove)
	// Close done only after retention cleanup so a completed result never
	// races with removal of the artifact it just produced.
	j.complete()
	if idle && m.hooks.OnSettled != nil {
		m.hooks.OnSettled()
	}
}

func (m *Manager) snapshotLocked(j *job) Snapshot {
	var deps []string
	if len(j.dependsOn) > 0 {
		deps = append([]string(nil), j.dependsOn...)
	}
	s := Snapshot{
		ID: j.id, UID: j.uid,
		Mode: j.spec.Mode, Scope: j.spec.Scope,
		DependsOn:       deps,
		Sent:            j.sent,
		State:           j.state,
		Cwd:             j.spec.Cwd,
		Sandbox:         j.spec.Sandbox,
		Writes:          j.spec.Writes,
		Model:           j.spec.Model,
		ThreadID:        j.threadID,
		ExitCode:        j.exitCode,
		Failure:         j.failure,
		Err:             j.errMsg,
		Created:         j.created,
		Started:         j.started,
		Finished:        j.finished,
		Timeout:         j.timeout,
		Events:          j.events,
		CancelRequested: j.cancelReq,
		UsedJSON:        j.usedJSON,
		Paths:           j.paths,
	}
	if j.usage != nil {
		u := *j.usage
		s.Usage = &u
	}
	if s.Created.IsZero() {
		s.Created = time.Now()
	}
	s.FinalBytes = fileSize(j.paths.Final)
	s.EventsBytes = fileSize(j.paths.Events)
	s.StderrBytes = fileSize(j.paths.Stderr)
	return s
}

func (m *Manager) removeQueuedLocked(j *job) {
	for i, q := range m.queue {
		if q == j {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			return
		}
	}
}

func (m *Manager) removeJobLocked(id string) {
	delete(m.jobs, id)
	for i, x := range m.order {
		if x == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			return
		}
	}
}

// Job numbers cycle through 1..2×retention (ringNumber), so a number says
// nothing about age: retention removes the oldest directories by creation time.

// jobDirsLocked lists the job directories oldest first.
func (m *Manager) jobDirsLocked() []jobDir {
	return listJobDirs(m.cfg.JobsDir, func(id string) time.Time {
		if j, ok := m.jobs[id]; ok {
			return j.created
		}
		return time.Time{}
	})
}

// pruneLocked applies the retention limit to the jobs directory. Active jobs
// are never removed, even if that leaves more than the configured count.
func (m *Manager) pruneLocked() []Evicted {
	items := m.jobDirsLocked()
	var remove []Evicted
	for len(items) > m.cfg.Retention {
		it := items[0]
		items = items[1:]
		ev := Evicted{
			ID:  it.id,
			Dir: filepath.Join(m.cfg.JobsDir, it.id),
		}
		j, exists := m.jobs[it.id]
		if exists && (!j.terminal() || j.state == Held) {
			continue
		}
		if exists {
			ev.ThreadID = j.threadID
			if ev.ThreadID == "" {
				ev.ThreadID = j.spec.ThreadID
			}
			ev.Ephemeral = j.spec.Ephemeral
			m.removeJobLocked(it.id)
		}
		remove = append(remove, ev)
	}
	return remove
}

func (m *Manager) evictDirs(evicted []Evicted) {
	for _, ev := range evicted {
		if ev.ThreadID == "" && !ev.Ephemeral {
			ev.ThreadID = ReadThreadID(filepath.Join(ev.Dir, "events.jsonl"))
		}
		if m.hooks.OnEvict != nil {
			if err := m.hooks.OnEvict(ev); err != nil {
				// Fail closed: keep the job directory until its released thread
				// reference is durably registered.
				continue
			}
		}
		_ = os.RemoveAll(ev.Dir)
	}
}

func (m *Manager) prune() {
	m.mu.Lock()
	remove := m.pruneLocked()
	idle := m.active == 0 && len(m.queue) == 0
	m.mu.Unlock()
	m.evictDirs(remove)
	if idle && m.hooks.OnSettled != nil {
		m.hooks.OnSettled()
	}
}

// ReferencedThreads returns all thread IDs currently referenced by in-memory
// jobs, including queued resumptions that have not yet written events.jsonl.
func (m *Manager) ReferencedThreads() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make(map[string]struct{})
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, j := range m.jobs {
		add(j.threadID)
		add(j.spec.ThreadID)
	}
	return out
}

// Activity includes queued work so admission cannot overbook a shared pool.
func (m *Manager) Activity() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, j := range m.jobs {
		if !j.terminal() {
			n++
		}
	}
	return n
}

func (m *Manager) Done(id, uid string) (<-chan struct{}, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if j == nil || j.uid != uid {
		return nil, false
	}
	return j.done, true
}

// writerActiveLocked reports whether a writable job is running in cwd. Read-only
// runs may share a cwd with one by design, so their git check must know it.
func (m *Manager) writerActiveLocked(cwd string) bool {
	for _, o := range m.jobs {
		if o.spec.Cwd == cwd && o.spec.Sandbox != "read-only" && (o.state == Starting || o.state == Running) {
			return true
		}
	}
	return false
}

// writeBlockedLocked reports whether writable job j must wait: an active
// read-only job shares its cwd (so that job's git check stays exact), or an
// active writer's paths overlap j's. A writer without Writes claims all of Cwd.
func (m *Manager) writeBlockedLocked(j *job) bool {
	for _, o := range m.jobs {
		if o == j || o.spec.Cwd != j.spec.Cwd || o.state != Starting && o.state != Running {
			continue
		}
		if o.spec.Mode != "" && o.spec.Sandbox == "read-only" || PathsOverlap(o.spec.Writes, j.spec.Writes) {
			return true
		}
	}
	return false
}

// PathsOverlap reports whether two write sets (cwd-relative, cleaned) share a
// path; an empty set stands for the whole cwd.
func PathsOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, x := range a {
		for _, y := range b {
			if x == y || x == "." || y == "." || strings.HasPrefix(y, x+"/") || strings.HasPrefix(x, y+"/") {
				return true
			}
		}
	}
	return false
}
