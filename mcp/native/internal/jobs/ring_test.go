package jobs

import (
	"context"
	"testing"

	"github.com/buerka/codex-mcp/internal/config"
)

func TestRingNumber(t *testing.T) {
	used := map[int]bool{2: true, 3: true}
	for _, c := range []struct{ from, want int }{{1, 1}, {2, 4}, {4, 4}, {0, 1}, {7, 1}} {
		if got := ringNumber(c.from, 6, used); got != c.want {
			t.Errorf("ringNumber(%d) = %d, want %d", c.from, got, c.want)
		}
	}
	full := map[int]bool{1: true, 2: true, 3: true, 9: true}
	if got := ringNumber(2, 3, full); got != 10 {
		t.Errorf("full ring = %d, want 10 (after highest in use)", got)
	}
}

// Numbers wrap at 2×retention, pruning drops the oldest jobs (not the lowest
// numbers), and a restart resumes after the newest job.
func TestJobNumbersCycle(t *testing.T) {
	cfg := config.Default()
	cfg.JobsDir = t.TempDir()
	cfg.Retention = 2 // ring 1..4
	m, err := New(cfg, &fakeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < 6; i++ {
		s, err := m.Submit(Request{Prompt: "p", Cwd: t.TempDir(), Sandbox: "read-only"})
		if err != nil {
			t.Fatal(err)
		}
		waitState(t, m, s.ID, Succeeded)
		ids = append(ids, s.ID)
	}
	want := []string{"cx-1", "cx-2", "cx-3", "cx-4", "cx-1", "cx-2"}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids = %v, want %v", ids, want)
		}
	}
	if _, ok := m.Snapshot("cx-2"); !ok {
		t.Fatal("newest job cx-2 was pruned")
	}
	if _, ok := m.Snapshot("cx-3"); ok {
		t.Fatal("oldest job cx-3 survived pruning")
	}
	m.Shutdown(context.Background())

	m2, err := New(cfg, &fakeRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Shutdown(context.Background())
	s, _ := m2.Submit(Request{Prompt: "p", Cwd: t.TempDir(), Sandbox: "read-only"})
	if s.ID != "cx-3" {
		t.Fatalf("after restart got %s, want cx-3 (resume after newest cx-2)", s.ID)
	}
}
