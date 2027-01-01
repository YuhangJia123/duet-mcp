// Package jobs schedules Codex runs and stores their state and output files.
package jobs

import "fmt"

// State is the lifecycle state of a Codex job.
type State string

const (
	Queued    State = "queued"
	Starting  State = "starting"
	Running   State = "running"
	Succeeded State = "succeeded"
	// Held means the run ended but its delivery has not passed the report gate
	// (or the dispatcher asked to review it). Downstream jobs stay queued until
	// Release turns it into Succeeded; Cancel turns it into Canceled and cascades.
	Held     State = "held"
	Failed   State = "failed"
	TimedOut State = "timed_out"
	Canceled State = "canceled"
)

// Terminal reports whether the run has ended. Only Held still moves (Release
// or Cancel); it never runs again.
func (s State) Terminal() bool {
	switch s {
	case Succeeded, Held, Failed, TimedOut, Canceled:
		return true
	}
	return false
}

// Delivered reports whether the run produced a final report that downstream
// readers should inspect (passed the gate or waiting for release).
func (s State) Delivered() bool { return s == Succeeded || s == Held }

// ParseState validates a state filter from a tool argument.
func ParseState(s string) (State, error) {
	switch State(s) {
	case "", Queued, Starting, Running, Succeeded, Held, Failed, TimedOut, Canceled:
		return State(s), nil
	}
	return "", fmt.Errorf("unknown state %q", s)
}
