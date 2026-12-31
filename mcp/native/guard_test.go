package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	return worker.RunResult{}, os.WriteFile(s.FinalPath, []byte("【现场地图】a\n【验证】go test\n【防御净增】+0/-0"), 0600)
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

func TestWriterGuard(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.MkdirAll(filepath.Join(repo, "a"), 0700)
	os.MkdirAll(filepath.Join(repo, "b"), 0700)
	run := func(write string, writes []string) string {
		dir := t.TempDir()
		spec := worker.RunSpec{Mode: "build", Scope: "leaf", Sandbox: "workspace-write", Cwd: repo, FinalPath: filepath.Join(dir, "final.txt"), Writes: writes}
		if _, err := (readOnlyGuard{fileRunner{write}}).Run(context.Background(), spec, worker.Hooks{}); err != nil {
			t.Fatal(err)
		}
		return receiptFlags(jobs.Snapshot{State: jobs.Succeeded, Mode: "build", Scope: "leaf", Paths: jobs.Paths{Dir: dir, Final: spec.FinalPath}})
	}
	if got := run("a/inside.go", []string{"a"}); strings.Contains(got, "writes=") {
		t.Fatalf("in-scope edit flagged: %q", got)
	}
	if got := run("b/outside.go", []string{"a"}); !strings.Contains(got, " writes=VIOLATED") {
		t.Fatalf("out-of-scope edit not flagged: %q", got)
	}
	// Another writer holding b/ during this run excuses the edit there.
	other := &writeSpan{cwd: repo, writes: []string{"b"}, start: time.Now()}
	writeLedger.mu.Lock()
	writeLedger.spans = append(writeLedger.spans, other)
	writeLedger.mu.Unlock()
	if got := run("b/peer.go", []string{"a"}); strings.Contains(got, "writes=") {
		t.Fatalf("peer writer's edit blamed: %q", got)
	}
}
