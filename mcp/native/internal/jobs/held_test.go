package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/config"
)

func waitState(t *testing.T, m *Manager, id string, want State) Snapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok := m.Snapshot(id); ok && s.State == want {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	s, _ := m.Snapshot(id)
	t.Fatalf("%s: want %s, got %+v", id, want, s)
	return s
}

func TestParseReportIsTheOnlyGate(t *testing.T) {
	for _, c := range []struct{ mode, final, hold string }{
		{"build", "STATUS: PARTIAL\nrest", "status=PARTIAL"},
		{"build", "**STATUS: FAILED**", "status=FAILED"},
		{"build", "done\nSTATUS: NEED_APPROVAL", "approval=NEED_APPROVAL"},
		{"build", "【完成】all green", ""},
		{"verify", "findings\nVERDICT: FAIL", "verdict=FAIL"},
		{"verify", "VERDICT: INCOMPLETE", "verdict=INCOMPLETE"},
		{"verify", "no verdict line", "verdict=MISSING_VERDICT"},
		{"verify", "VERDICT: FAIL\nrecheck\n`VERDICT: PASS`", ""},
		{"scout", "STATUS: PARTIAL", ""},
	} {
		if got := ParseReport(c.mode, c.final).HoldReason(c.mode); got != c.hold {
			t.Errorf("%s %q: hold %q, want %q", c.mode, c.final, got, c.hold)
		}
	}
}

// A PARTIAL build must not start its audit; release starts it, cancel cascades.
func TestHeldUpstreamBlocksUntilReleaseOrCancel(t *testing.T) {
	m := testManager(t, &fakeRunner{}, func(c *config.Config) { c.MaxConcurrency = 2 })
	for _, reject := range []bool{false, true} {
		up, err := m.Submit(Request{Runner: &fakeRunner{final: "STATUS: PARTIAL\nleft"}, Mode: "build", Prompt: "b", Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		down, err := m.Submit(Request{Runner: &fakeRunner{final: "VERDICT: PASS"}, Mode: "verify", Prompt: "v", Cwd: t.TempDir(), Sandbox: "read-only", DependsOn: []string{up.ID}})
		if err != nil {
			t.Fatal(err)
		}
		held := waitState(t, m, up.ID, Held)
		if held.Failure != "held: status=PARTIAL" {
			t.Fatalf("hold reason %q", held.Failure)
		}
		time.Sleep(50 * time.Millisecond)
		if s, _ := m.Snapshot(down.ID); s.State != Queued {
			t.Fatalf("downstream left queue while upstream held: %s", s.State)
		}
		if _, err := m.Release(up.ID, "wrong-uid"); err == nil {
			t.Fatal("release accepted a recycled id")
		}
		if reject {
			if _, err := m.Cancel(up.ID, 0); err != nil {
				t.Fatal(err)
			}
			waitState(t, m, up.ID, Canceled)
			waitState(t, m, down.ID, Canceled)
			continue
		}
		if _, err := m.Release(up.ID, up.UID); err != nil {
			t.Fatal(err)
		}
		waitState(t, m, down.ID, Succeeded)
		if _, err := m.Release(up.ID, up.UID); err == nil {
			t.Fatal("released a job that is no longer held")
		}
	}
}

// hold=true makes a passing delivery wait for the dispatcher's review.
func TestHoldFlagIsAReviewGate(t *testing.T) {
	m := testManager(t, &fakeRunner{}, nil)
	s, err := m.Submit(Request{Runner: &fakeRunner{final: "【完成】ok"}, Mode: "build", Prompt: "b", Cwd: t.TempDir(), Hold: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, m, s.ID, Held); got.Failure != "held: review" {
		t.Fatalf("hold reason %q", got.Failure)
	}
	if got, ok := m.Wait(context.Background(), s.ID, time.Second); !ok || !got.Terminal() {
		t.Fatal("held run must count as ended for listeners")
	}
}

// Retention never evicts a held job: its downstream still waits on it.
func TestRetentionKeepsHeldJobs(t *testing.T) {
	m := testManager(t, &fakeRunner{}, func(c *config.Config) { c.Retention = 2 })
	held, _ := m.Submit(Request{Runner: &fakeRunner{final: "STATUS: PARTIAL"}, Mode: "build", Prompt: "b", Cwd: t.TempDir()})
	waitState(t, m, held.ID, Held)
	for i := 0; i < 5; i++ { // more runs than the ring (1..4) has numbers
		s, err := m.Submit(Request{Prompt: "x", Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		waitState(t, m, s.ID, Succeeded)
	}
	if _, ok := m.Snapshot(held.ID); !ok {
		t.Fatal("held job evicted")
	}
}
