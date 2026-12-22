package jobs

import (
	"context"
	"testing"
	"time"
)

func TestManagedClockControl(t *testing.T) {
	for _, unlimited := range []bool{false, true} {
		f := &fakeRunner{gate: make(chan struct{}), started: make(chan struct{}, 1)}
		m := testManager(t, f, nil)
		s, e := m.Submit(Request{Prompt: "clock", Cwd: t.TempDir(), Unlimited: unlimited, Timeout: 200 * time.Millisecond})
		if e != nil {
			t.Fatal(e)
		}
		select {
		case <-f.started:
		case <-time.After(3 * time.Second):
			t.Fatal("not started")
		}
		if _, e = m.Control(s.ID, "wrong", 1, ""); e == nil {
			t.Fatal("accepted stale uid")
		}
		got, e := m.Control(s.ID, s.UID, 1, "")
		if unlimited && e == nil || !unlimited && (e != nil || got.Timeout != 1200*time.Millisecond) {
			t.Fatal(got, e)
		}
		got, _ = m.Wait(context.Background(), s.ID, 350*time.Millisecond)
		if got.State != Running {
			t.Fatal(got)
		}
		if unlimited {
			close(f.gate)
		}
		got, _ = m.Wait(context.Background(), s.ID, 2*time.Second)
		if unlimited && got.State != Succeeded || !unlimited && got.State != TimedOut {
			t.Fatal(got)
		}
		if _, e = m.Control(s.ID, s.UID, 1, ""); e == nil {
			t.Fatal("extended terminal job")
		}
	}
}
