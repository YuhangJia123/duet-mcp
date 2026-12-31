package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/worker"
)

// readOnlyGuard checks with git that a read-only run left its cwd untouched.
// Backends without an OS sandbox (or with a shell still allowed) cannot stop a
// write, so the guard makes one visible instead: it snapshots the worktree
// before and after the run and records the result in the job's readonly.txt.
type readOnlyGuard struct{ base worker.Runner }

func (g readOnlyGuard) Run(ctx context.Context, s worker.RunSpec, h worker.Hooks) (worker.RunResult, error) {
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
