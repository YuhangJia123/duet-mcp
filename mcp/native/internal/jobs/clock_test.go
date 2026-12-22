//go:build !windows

package jobs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDuetClock(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		hard     int
		survives bool
	}{{"1", 0, true}, {"1", 1, true}, {"1", -1, false}, {"", 0, false}} {
		t.Setenv("DUET_MANAGED_CLOCK", tc.mode)
		dir := t.TempDir()
		ctx, cancel := jobClock(context.Background(), dir, 100*time.Millisecond)
		if tc.hard >= 0 {
			if err := os.WriteFile(filepath.Join(dir, "task.jsonl"), []byte(fmt.Sprintf("{\"hard_budget_sec\":%d}\n{}\n", tc.hard)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-ctx.Done():
			if tc.survives || context.Cause(ctx) != context.DeadlineExceeded {
				t.Fatal(tc, context.Cause(ctx))
			}
		case <-time.After(230 * time.Millisecond):
			if !tc.survives {
				t.Fatal(tc)
			}
		}
		cancel()
		if tc.survives && context.Cause(ctx) != context.Canceled {
			t.Fatal("cancel ignored")
		}
	}
}
