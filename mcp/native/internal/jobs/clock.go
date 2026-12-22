//go:build !windows

package jobs

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Only the host relay opts in. Consult its journal at the hard deadline,
// without a periodic poll or a second mutable copy of the work budget.
func jobClock(parent context.Context, dir string, initial time.Duration) (context.Context, context.CancelFunc) {
	if os.Getenv("DUET_MANAGED_CLOCK") != "1" {
		return context.WithTimeout(parent, initial)
	}
	ctx, stop := context.WithCancelCause(parent)
	started := time.Now()
	go func() {
		timer := time.NewTimer(initial)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				seconds := hardSeconds(dir)
				if seconds == 0 {
					return
				}
				left := time.Duration(seconds)*time.Second - time.Since(started)
				if seconds < 0 || left <= 0 {
					stop(context.DeadlineExceeded)
					return
				}
				timer.Reset(left)
			}
		}
	}()
	return ctx, func() { stop(context.Canceled) }
}

func hardSeconds(dir string) int64 {
	gate, err := os.Open(dir)
	if err != nil {
		return -1
	}
	defer gate.Close()
	if syscall.Flock(int(gate.Fd()), syscall.LOCK_SH) != nil {
		return -1
	}
	f, err := os.Open(filepath.Join(dir, "task.jsonl"))
	if err != nil {
		return -1
	}
	defer f.Close()
	seconds := int64(-1)
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1024*1024)
	for lines.Scan() {
		var row struct {
			Hard *int64 `json:"hard_budget_sec"`
		}
		if json.Unmarshal(lines.Bytes(), &row) == nil && row.Hard != nil {
			seconds = *row.Hard
		}
	}
	if lines.Err() != nil || seconds > 1<<32 {
		return -1
	}
	return seconds
}
