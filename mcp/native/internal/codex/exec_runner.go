package codex

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/buerka/codex-mcp/internal/modules"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/proc"
)

// ExecRunner runs the real Codex CLI.
type ExecRunner struct {
	Bin string
}

// Run executes Codex with the prompt on stdin, copying JSONL events and stderr
// to the job directory while keeping only metadata in memory.
func (r *ExecRunner) Run(ctx context.Context, spec RunSpec, hooks Hooks) (RunResult, error) {
	var res RunResult
	if r.Bin == "" {
		return res, fmt.Errorf("codex binary is not configured")
	}
	if spec.FinalPath == "" || spec.EventsPath == "" || spec.StderrPath == "" {
		return res, fmt.Errorf("codex output paths are not configured")
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}

	if len(spec.Extra) > 0 {
		lease, err := modules.Lease(spec.Cwd, false)
		if err != nil {
			return res, err
		}
		if lease != nil {
			defer lease.Close()
		}
	}
	stderrFile, err := os.OpenFile(spec.StderrPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return res, fmt.Errorf("open stderr log: %w", err)
	}
	eventsFile, err := os.OpenFile(spec.EventsPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		stderrFile.Close()
		return res, fmt.Errorf("open event log: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stderrFile.Close()
		eventsFile.Close()
		return res, fmt.Errorf("create stdout pipe: %w", err)
	}

	args := append([]string{}, spec.Extra...)
	if spec.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(spec.Effort))
	}
	cmd := exec.Command(r.Bin, append(args, BuildArgs(spec)...)...)
	cmd.Dir = spec.Cwd
	if len(spec.Extra) > 0 {
		dir := filepath.Dir(spec.FinalPath)
		scratch := filepath.Join(dir, "scratch")
		if err := os.MkdirAll(scratch, 0700); err != nil {
			stdoutR.Close()
			stdoutW.Close()
			stderrFile.Close()
			eventsFile.Close()
			return res, err
		}
		cmd.Env = append(os.Environ(), "DUET_JOB_DIR="+dir, "DUET_TEST_DIR="+scratch)
	}
	cmd.Stdin = strings.NewReader(spec.Prompt)
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrFile

	p, err := proc.Start(cmd)
	stdoutW.Close()
	if err != nil {
		stdoutR.Close()
		stderrFile.Close()
		eventsFile.Close()
		return res, fmt.Errorf("start codex (bin: %s): %w", r.Bin, err)
	}
	if hooks.OnStart != nil {
		hooks.OnStart(p)
	}

	eventsBuf := bufio.NewWriterSize(eventsFile, 64*1024)
	parseCh := make(chan ParseResult, 1)
	go func() {
		pr := parseEvents(stdoutR, eventsBuf, hooks.OnEvent)
		stdoutR.Close()
		parseCh <- pr
	}()

	waitErr := cmd.Wait()
	var pr ParseResult
	select {
	case pr = <-parseCh:
	case <-time.After(2 * time.Second):
		// A lingering grandchild can keep the pipe open after Codex exits.
		// Stop waiting and keep whatever metadata was already parsed.
		stdoutR.Close()
		pr = <-parseCh
	}
	_ = eventsBuf.Flush()
	stderrFile.Close()
	eventsFile.Close()

	res.ThreadID = pr.ThreadID
	res.Usage = pr.Usage
	res.Failure = pr.Failure
	res.Events = pr.Events
	res.BadLines = pr.BadLines
	res.LastMessage = pr.LastMessage

	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			res.ExitCode = ee.ExitCode()
			if res.ExitCode < 0 {
				res.ExitCode = 1
				if res.Failure == "" {
					res.Failure = "codex terminated by signal"
				}
			}
		} else {
			return res, fmt.Errorf("wait for codex: %w", waitErr)
		}
	}

	// The final-message file is authoritative, but fall back to the last
	// agent_message event if an older CLI did not write it.
	if fileSize(spec.FinalPath) == 0 && pr.LastMessage != "" {
		if err := os.WriteFile(spec.FinalPath, []byte(pr.LastMessage), 0600); err != nil {
			return res, fmt.Errorf("write fallback final message: %w", err)
		}
	}
	// Codex creates the -o file with the process umask, so enforce the job
	// directory's 0600 contract after every run.
	if fileSize(spec.FinalPath) > 0 {
		_ = os.Chmod(spec.FinalPath, 0600)
	}
	if res.ExitCode == 0 && fileSize(spec.FinalPath) == 0 {
		return res, fmt.Errorf("codex exited 0 without a final message")
	}
	return res, nil
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
