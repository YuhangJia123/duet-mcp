package jobs

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func randomUID() (v [16]byte) { rand.Read(v[:]); return }

func (m *Manager) Control(id, uid string, add int64, message string) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if j == nil || uid != j.uid || j.state != Running || j.cancelReq || j.timedOut || (j.timeout > 0 && time.Since(j.started) >= j.timeout) {
		return Snapshot{}, fmt.Errorf("verify running job and uid with codex_watch")
	}
	if message != "" {
		dir := j.paths.Dir
		next := filepath.Join(dir, fmt.Sprintf("pending-%06d", j.sent+1))
		if err := os.WriteFile(next+".tmp", []byte(message), 0600); err != nil {
			return Snapshot{}, err
		}
		if err := os.Rename(next+".tmp", next); err != nil {
			return Snapshot{}, err
		}
		j.sent++
	} else {
		if j.timeout == 0 || add <= 0 || add > 2147483647-int64(j.timeout/time.Second) {
			return Snapshot{}, fmt.Errorf("expected positive add_sec and finite running task")
		}
		j.timeout += time.Duration(add) * time.Second
		j.timer.Reset(time.Until(j.started.Add(j.timeout)))
	}
	return m.snapshotLocked(j), nil
}
