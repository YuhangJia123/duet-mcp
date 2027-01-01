package jobs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/buerka/codex-mcp/internal/worker"
)

// record is the on-disk job table row (job.json in the job directory). It is
// written at submission and at every state change the scheduler cannot redo,
// so a restarted resident lists the same jobs, keeps held jobs releasable and
// reports interrupted runs instead of forgetting them.
type record struct {
	ID, UID     string
	Mode, Scope string
	DependsOn   []string `json:",omitempty"`
	Hold        bool     `json:",omitempty"`
	State       State
	Cwd         string
	Sandbox     string        `json:",omitempty"`
	Writes      []string      `json:",omitempty"`
	Model       string        `json:",omitempty"`
	ThreadID    string        `json:",omitempty"`
	ExitCode    int           `json:",omitempty"`
	Failure     string        `json:",omitempty"`
	Err         string        `json:",omitempty"`
	Sent        int           `json:",omitempty"`
	Events      int           `json:",omitempty"`
	UsedJSON    bool          `json:",omitempty"`
	Usage       *worker.Usage `json:",omitempty"`
	Timeout     time.Duration `json:",omitempty"`
	Created     time.Time
	Started     time.Time `json:",omitempty"`
	Finished    time.Time `json:",omitempty"`
}

const recordName = "job.json"

// saveLocked writes j's row atomically. Callers hold m.mu.
func (m *Manager) saveLocked(j *job) {
	r := record{ID: j.id, UID: j.uid, Mode: j.spec.Mode, Scope: j.spec.Scope,
		DependsOn: j.dependsOn, Hold: j.hold, State: j.state, Cwd: j.spec.Cwd,
		Sandbox: j.spec.Sandbox, Writes: j.spec.Writes, Model: j.spec.Model,
		ThreadID: j.threadID, ExitCode: j.exitCode, Failure: j.failure, Err: j.errMsg,
		Sent: j.sent, Events: j.events, UsedJSON: j.usedJSON, Usage: j.usage,
		Timeout: j.timeout, Created: j.created, Started: j.started, Finished: j.finished}
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	path := filepath.Join(j.paths.Dir, recordName)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, b, 0600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// loadRecords restores the job table from job.json rows. A row that was not
// terminal when the previous resident stopped is reported as failed: its
// worker died with that process and the scheduler cannot resume it.
func (m *Manager) loadRecords() error {
	entries, err := os.ReadDir(m.cfg.JobsDir)
	if err != nil {
		return err
	}
	type row struct {
		n int
		j *job
	}
	var loaded []row
	for _, e := range entries {
		n, ok := jobNumber(e.Name())
		if !e.IsDir() || !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.cfg.JobsDir, e.Name(), recordName))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		var r record
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		paths := jobPaths(m.cfg.JobsDir, e.Name())
		j := &job{id: e.Name(), uid: r.UID, dependsOn: r.DependsOn, hold: r.Hold,
			state: r.State, threadID: r.ThreadID, exitCode: r.ExitCode,
			failure: r.Failure, errMsg: r.Err, sent: r.Sent, events: r.Events,
			usedJSON: r.UsedJSON, usage: r.Usage, timeout: r.Timeout,
			created: r.Created, started: r.Started, finished: r.Finished,
			paths: paths, done: make(chan struct{}),
			spec: worker.RunSpec{Mode: r.Mode, Scope: r.Scope, Cwd: r.Cwd,
				Sandbox: r.Sandbox, Writes: r.Writes, Model: r.Model, ThreadID: r.ThreadID,
				FinalPath: paths.Final, EventsPath: paths.Events, StderrPath: paths.Stderr}}
		if !j.state.Terminal() {
			j.state, j.failure = Failed, "interrupted: resident restarted before the run finished"
			if j.finished.IsZero() {
				j.finished = time.Now()
			}
			m.saveLocked(j)
		}
		close(j.done)
		loaded = append(loaded, row{n, j})
	}
	sort.Slice(loaded, func(a, b int) bool { return loaded[a].n < loaded[b].n })
	for _, r := range loaded {
		m.jobs[r.j.id] = r.j
		m.order = append(m.order, r.j.id)
	}
	return nil
}
