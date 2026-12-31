package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/buerka/codex-mcp/internal/worker"
)

// readOnlyGuard checks with git that a read-only run left its cwd untouched.
// Backends without an OS sandbox (or with a shell still allowed) cannot stop a
// write, so the guard makes one visible instead: it snapshots the worktree
// before and after the run and records the result in the job's readonly.txt.
type readOnlyGuard struct{ base worker.Runner }

func (g readOnlyGuard) Run(ctx context.Context, s worker.RunSpec, h worker.Hooks) (worker.RunResult, error) {
	if s.Mode != "" && s.FinalPath != "" && s.Sandbox != "read-only" && len(s.Writes) > 0 {
		return g.runWriter(ctx, s, h)
	}
	if s.Sandbox != "read-only" || s.Mode == "" || s.FinalPath == "" {
		return g.base.Run(ctx, s, h)
	}
	dir := filepath.Dir(s.FinalPath)
	before, err := worktreeTree(s.Cwd, dir)
	res, runErr := g.base.Run(ctx, s, h)
	note := "CLEAN"
	if err == nil {
		var after string
		if after, err = worktreeTree(s.Cwd, dir); err == nil && after != before {
			changed, e := gitOut(s.Cwd, nil, "diff-tree", "-r", "--name-status", "--relative", before, after)
			if e != nil {
				err = e
			} else if changed != "" && s.SharedCwd {
				note = "UNCHECKED 同目录有可写任务同时在跑，改动来源无法区分\n" + changed
			} else if changed != "" {
				note = "VIOLATED 只读任务运行期间项目文件被改动\n" + changed
			}
		}
	}
	if err != nil {
		note = "UNCHECKED " + err.Error()
	}
	if e := os.WriteFile(filepath.Join(dir, "readonly.txt"), []byte(note+"\n"), 0600); e != nil && runErr == nil {
		runErr = e
	}
	return res, runErr
}

// worktreeTree returns the git tree of cwd's whole worktree, untracked files
// included, built in a private copy of the index so the project index stays as is.
func worktreeTree(cwd, scratch string) (string, error) {
	gitDir, err := gitOut(cwd, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", fmt.Errorf("git unavailable or not a repository: %w", err)
	}
	index := filepath.Join(scratch, "readonly.index")
	if data, e := os.ReadFile(filepath.Join(gitDir, "index")); e == nil {
		err = os.WriteFile(index, data, 0600)
	} else if !os.IsNotExist(e) {
		err = e
	}
	if err != nil {
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err = gitOut(cwd, env, "add", "-A"); err != nil {
		return "", err
	}
	return gitOut(cwd, env, "write-tree")
}

func gitOut(cwd string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// writeSpan records which paths a writable run held and when. Parallel writers
// share one worktree, so a writer's before/after diff also shows their edits.
type writeSpan struct {
	cwd        string
	writes     []string
	start, end time.Time // end is zero while running
}

var writeLedger struct {
	mu    sync.Mutex
	spans []*writeSpan
}

// runWriter checks with git that a writable run changed only its declared
// paths; edits inside paths that an overlapping writer held are not counted.
func (g readOnlyGuard) runWriter(ctx context.Context, s worker.RunSpec, h worker.Hooks) (worker.RunResult, error) {
	dir := filepath.Dir(s.FinalPath)
	span := &writeSpan{cwd: s.Cwd, writes: s.Writes, start: time.Now()}
	writeLedger.mu.Lock()
	writeLedger.spans = append(writeLedger.spans, span)
	writeLedger.mu.Unlock()
	before, err := worktreeTree(s.Cwd, dir)
	res, runErr := g.base.Run(ctx, s, h)
	note := "CLEAN"
	var changed string
	if err == nil {
		var after string
		if after, err = worktreeTree(s.Cwd, dir); err == nil && after != before {
			changed, err = gitOut(s.Cwd, nil, "diff-tree", "-r", "--name-only", "--relative", before, after)
		}
	}
	writeLedger.mu.Lock()
	span.end = time.Now()
	var outside []string
	for _, p := range strings.Split(changed, "\n") {
		if p != "" && !within([]string{p}, s.Writes) && !heldByOther(span, p) {
			outside = append(outside, p)
		}
	}
	kept := writeLedger.spans[:0]
	for _, o := range writeLedger.spans {
		if o.end.IsZero() || time.Since(o.end) < 6*time.Hour {
			kept = append(kept, o)
		}
	}
	writeLedger.spans = kept
	writeLedger.mu.Unlock()
	switch {
	case err != nil:
		note = "UNCHECKED " + err.Error()
	case len(outside) > 0:
		note = "VIOLATED 改动超出本单 writes 范围\n" + strings.Join(outside, "\n")
	}
	if e := os.WriteFile(filepath.Join(dir, "writes.txt"), []byte(note+"\n"), 0600); e != nil && runErr == nil {
		runErr = e
	}
	return res, runErr
}

// heldByOther reports whether path p was held by another writer in the same cwd
// during span's run. Caller holds writeLedger.mu.
func heldByOther(span *writeSpan, p string) bool {
	for _, o := range writeLedger.spans {
		if o == span || o.cwd != span.cwd || !o.start.Before(span.end) || !o.end.IsZero() && o.end.Before(span.start) {
			continue
		}
		if len(o.writes) == 0 || within([]string{p}, o.writes) {
			return true
		}
	}
	return false
}
