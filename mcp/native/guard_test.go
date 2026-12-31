package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/worker"
)

type fileRunner struct{ write string }

func (f fileRunner) Run(_ context.Context, s worker.RunSpec, _ worker.Hooks) (worker.RunResult, error) {
	if f.write != "" {
		if err := os.WriteFile(filepath.Join(s.Cwd, f.write), []byte("x"), 0600); err != nil {
			return worker.RunResult{}, err
		}
	}
	return worker.RunResult{}, os.WriteFile(s.FinalPath, []byte("【现场地图】a"), 0600)
}

func TestReadOnlyGuard(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("pre-existing"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, cwd, write, flag, path string
		shared                       bool
	}{
		{"clean", repo, "", "", "", false},
		{"violated", repo, "sneaky.go", " readonly=VIOLATED", "sneaky.go", false},
		{"shared cwd", repo, "builder.go", " readonly=UNCHECKED", "builder.go", true},
		{"no git", t.TempDir(), "", " readonly=UNCHECKED", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			final := filepath.Join(dir, "final.txt")
			spec := worker.RunSpec{Mode: "scout", Sandbox: "read-only", Cwd: tc.cwd, FinalPath: final, SharedCwd: tc.shared}
			if _, err := (readOnlyGuard{fileRunner{tc.write}}).Run(context.Background(), spec, worker.Hooks{}); err != nil {
				t.Fatal(err)
			}
			note, _ := os.ReadFile(filepath.Join(dir, "readonly.txt"))
			got := receiptFlags(jobs.Snapshot{State: jobs.Succeeded, Mode: "scout", Paths: jobs.Paths{Dir: dir, Final: final}})
			if got != tc.flag || !strings.Contains(string(note), tc.path) {
				t.Fatalf("flags=%q note=%q", got, note)
			}
		})
	}
}
