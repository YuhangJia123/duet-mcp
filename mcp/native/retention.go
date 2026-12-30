package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

const (
	retentionTimeout = 45 * time.Second
	staleLockMaxAge  = time.Hour
)

type retainTarget struct {
	home    string
	backend worker.Backend
}

// retainer orchestrates CLI-agnostic session retention across all configured
// provider homes:
//   - Evicted persistent jobs register their session ID in threads.jsonl BEFORE
//     their job directory is removed.
//   - Once no jobs are active, a serialized background pass delegates actual
//     deletion to worker.Backend.Reclaim, records retention.jsonl, and compacts
//     threads.jsonl.
type retainer struct {
	home       string
	route      string
	serviceDir string
	targets    []retainTarget
	mgr        *jobs.Manager

	mu      sync.Mutex
	running bool
	pending bool
}

func newRetainer(home, route, serviceDir string, targets []retainTarget) *retainer {
	return &retainer{
		home:       home,
		route:      route,
		serviceDir: serviceDir,
		targets:    targets,
	}
}

func defaultCodexHome() string {
	if env := os.Getenv("CODEX_HOME"); env != "" {
		if abs, err := filepath.Abs(env); err == nil {
			return abs
		}
		return env
	}
	uh, err := os.UserHomeDir()
	if err != nil || uh == "" {
		return ""
	}
	return filepath.Join(uh, ".codex")
}

func defaultClaudeHome() string {
	if env := os.Getenv("CLAUDE_CONFIG_DIR"); env != "" {
		if abs, err := filepath.Abs(env); err == nil {
			return abs
		}
		return env
	}
	uh, err := os.UserHomeDir()
	if err != nil || uh == "" {
		return ""
	}
	return filepath.Join(uh, ".claude")
}

func retainTargets(cfg DuetConfig, backends map[string]worker.Backend) []retainTarget {
	seen := make(map[string]struct{})
	var out []retainTarget
	for _, name := range cfg.sortedProviderNames() {
		p := cfg.Providers[name]
		b := backends[name]
		if b == nil {
			continue
		}
		h := p.Home
		if h == "" {
			switch p.Backend {
			case "codex":
				h = defaultCodexHome()
			case "claude":
				h = defaultClaudeHome()
			}
		}
		if h == "" {
			continue
		}
		key := p.Backend + "\x00" + h
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, retainTarget{home: h, backend: b})
	}
	return out
}

func (r *retainer) setManager(m *jobs.Manager) {
	r.mu.Lock()
	r.mgr = m
	r.mu.Unlock()
}

func (r *retainer) manager() *jobs.Manager {
	r.mu.Lock()
	m := r.mgr
	r.mu.Unlock()
	return m
}

func (r *retainer) busy() bool {
	if m := r.manager(); m != nil && m.Activity() > 0 {
		return true
	}
	if r.home != "" && session.SlotsBusy(r.home) {
		return true
	}
	return false
}

// recordReleased appends a released session ID to threads.jsonl under an
// exclusive lock before the job directory is removed.
func (r *retainer) recordReleased(threadID string) error {
	if !uuidPattern.MatchString(threadID) {
		return nil
	}
	if err := os.MkdirAll(r.serviceDir, 0700); err != nil {
		return err
	}
	lockFile, err := os.OpenFile(filepath.Join(r.serviceDir, "threads.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lockFile.Close()
	if err := waitLock(lockFile, 5*time.Second); err != nil {
		return err
	}
	ledger := filepath.Join(r.serviceDir, "threads.jsonl")
	if st, err := os.Lstat(ledger); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refuse symlink ledger %s", ledger)
	}
	f, err := os.OpenFile(ledger, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	line, err := json.Marshal(threadID)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

// triggerAsync coalesces background retention passes so rapid completions never
// stack concurrent backend processes.
func (r *retainer) triggerAsync() {
	r.mu.Lock()
	if r.running {
		r.pending = true
		r.mu.Unlock()
		return
	}
	r.running = true
	r.pending = false
	r.mu.Unlock()

	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), retentionTimeout)
			removed, err := r.prune(ctx, true)
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "history cleanup deferred: %v\n", err)
			} else if len(removed) > 0 {
				raw, _ := json.Marshal(removed)
				fmt.Fprintf(os.Stderr, "retired threads %s\n", raw)
			}
			r.mu.Lock()
			if !r.pending {
				r.running = false
				r.mu.Unlock()
				return
			}
			r.pending = false
			r.mu.Unlock()
		}
	}()
}

// prune collects unreferenced ledger candidates and delegates deletion to each
// configured provider target's worker.Backend.
func (r *retainer) prune(ctx context.Context, apply bool) ([]string, error) {
	if r.route == "audit" || r.route == "child" {
		return []string{}, nil
	}
	if len(r.targets) == 0 {
		return []string{}, nil
	}
	if err := os.MkdirAll(r.serviceDir, 0700); err != nil {
		return nil, err
	}

	if apply {
		lockPath := filepath.Join(r.serviceDir, "retention.lock")
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		defer lf.Close()
		if err := session.TryLock(lf); err != nil {
			return []string{}, nil
		}
		if r.busy() {
			return []string{}, nil
		}
	}

	ledgerIDs, err := r.readLedger()
	if err != nil {
		return nil, err
	}
	if len(ledgerIDs) == 0 {
		if apply {
			session.CleanStaleLocks(staleLockMaxAge)
		}
		return []string{}, nil
	}

	referenced := r.collectReferencedThreads()
	seen := make(map[string]struct{})
	var candidates []string
	for _, tid := range ledgerIDs {
		if !uuidPattern.MatchString(tid) {
			continue
		}
		if _, ref := referenced[tid]; ref {
			continue
		}
		if _, dup := seen[tid]; dup {
			continue
		}
		seen[tid] = struct{}{}
		candidates = append(candidates, tid)
	}
	if len(candidates) == 0 {
		if apply {
			session.CleanStaleLocks(staleLockMaxAge)
		}
		return []string{}, nil
	}

	deleted := make([]string, 0)
	deletedSet := make(map[string]struct{})
	missingCount := make(map[string]int)
	var firstErr error
	for _, target := range r.targets {
		if target.home == "" || target.backend == nil {
			continue
		}
		res, err := target.backend.Reclaim(ctx, target.home, candidates, apply, r.busy)
		for _, tid := range res.Deleted {
			if _, ok := deletedSet[tid]; !ok {
				deletedSet[tid] = struct{}{}
				deleted = append(deleted, tid)
			}
		}
		for _, tid := range res.Missing {
			missingCount[tid]++
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if apply {
		drop := make(map[string]struct{}, len(deleted))
		for _, tid := range deleted {
			if err := appendRetentionLog(filepath.Join(r.serviceDir, "retention.jsonl"), tid); err != nil {
				return deleted, err
			}
			drop[tid] = struct{}{}
		}
		if firstErr == nil {
			for tid, n := range missingCount {
				if n == len(r.targets) {
					drop[tid] = struct{}{}
				}
			}
		}
		if len(drop) > 0 {
			if err := r.compactLedger(drop); err != nil {
				return deleted, err
			}
		}
		session.CleanStaleLocks(staleLockMaxAge)
	}
	return deleted, firstErr
}

func (r *retainer) collectReferencedThreads() map[string]struct{} {
	ref := make(map[string]struct{})
	if m := r.manager(); m != nil {
		for _, id := range m.ReferencedThreads() {
			ref[id] = struct{}{}
		}
	}
	roots := []string{filepath.Join(r.home, "state")}
	if r.serviceDir != "" && !isSubpath(r.serviceDir, roots[0]) {
		roots = append(roots, r.serviceDir)
	}
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "events.jsonl" {
				return nil
			}
			if tid := jobs.ReadThreadID(p); tid != "" {
				ref[tid] = struct{}{}
			}
			return nil
		})
	}
	return ref
}

func (r *retainer) readLedger() ([]string, error) {
	ledger := filepath.Join(r.serviceDir, "threads.jsonl")
	st, err := os.Lstat(ledger)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refuse symlink ledger %s", ledger)
	}
	raw, err := os.ReadFile(ledger)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var tid string
		if json.Unmarshal([]byte(line), &tid) == nil && tid != "" {
			ids = append(ids, tid)
		}
	}
	return ids, nil
}

func (r *retainer) compactLedger(drop map[string]struct{}) error {
	lockFile, err := os.OpenFile(filepath.Join(r.serviceDir, "threads.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lockFile.Close()
	if err := waitLock(lockFile, 5*time.Second); err != nil {
		return err
	}
	ledger := filepath.Join(r.serviceDir, "threads.jsonl")
	ids, err := r.readLedger()
	if err != nil {
		return err
	}
	keepSet := make(map[string]struct{})
	for _, tid := range ids {
		if _, rm := drop[tid]; !rm {
			keepSet[tid] = struct{}{}
		}
	}
	keep := make([]string, 0, len(keepSet))
	for tid := range keepSet {
		keep = append(keep, tid)
	}
	sort.Strings(keep)
	var sb strings.Builder
	for _, tid := range keep {
		b, _ := json.Marshal(tid)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	tmp := ledger + ".tmp"
	if err := os.WriteFile(tmp, []byte(sb.String()), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, ledger)
}

func appendRetentionLog(path, tid string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	rec := struct {
		Thread string  `json:"thread"`
		Action string  `json:"action"`
		At     float64 `json:"at"`
	}{
		Thread: tid,
		Action: "thread/delete",
		At:     float64(time.Now().UnixNano()) / 1e9,
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

func waitLock(f *os.File, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		err := session.TryLock(f)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func isSubpath(child, parent string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func runRetentionCLI(ctx context.Context, home string, dcfg DuetConfig, backends map[string]worker.Backend, args []string) error {
	route := "antigravity"
	apply := false
	for _, arg := range args {
		switch arg {
		case "--apply":
			apply = true
		default:
			if validRoute(arg) {
				route = arg
			} else {
				return fmt.Errorf("usage: duet retention [antigravity|codex|direct|review] [--apply]")
			}
		}
	}
	ret := newRetainer(home, route, serviceDir(home, route), retainTargets(dcfg, backends))
	list, err := ret.prune(ctx, apply)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	fmt.Println(string(raw))
	return nil
}
