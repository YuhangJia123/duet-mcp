// Package claude implements worker.Backend for the standard Claude Code CLI.
package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/modules"
	"github.com/buerka/codex-mcp/internal/proc"
	"github.com/buerka/codex-mcp/internal/worker"
)

// ExecRunner runs the Claude Code CLI for one configured provider (binary + isolated config dir).
type ExecRunner struct {
	Bin  string
	Home string
}

// Locate resolves the Claude Code CLI binary from explicit config, CLAUDE_BIN, or PATH.
func Locate(override string) (string, error) {
	if override == "" {
		override = os.Getenv("CLAUDE_BIN")
	}
	if override != "" {
		p, err := exec.LookPath(override)
		if err != nil {
			return "", fmt.Errorf("claude binary %q is not executable: %w", override, err)
		}
		return filepath.Abs(p)
	}
	p, err := exec.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("claude binary not found in PATH (install Claude Code CLI or set cli in duet.json): %w", err)
	}
	return filepath.Abs(p)
}

// BuildArgs translates a structured worker.RunSpec into Claude Code CLI flags.
func BuildArgs(spec worker.RunSpec, hookBin string) ([]string, error) {
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--disable-slash-commands",
		"--no-chrome",
		"--strict-mcp-config",
		"--permission-prompts", "none",
	}
	if spec.Ephemeral {
		args = append(args, "--no-session-persistence")
	}
	if spec.ThreadID != "" {
		args = append(args, "--resume", spec.ThreadID)
	}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if spec.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(spec.MaxTurns))
	}
	if spec.Effort != "" {
		args = append(args, "--effort", spec.Effort)
	}

	var disallowed []string
	switch spec.Sandbox {
	case "read-only":
		args = append(args, "--permission-mode", "dontAsk")
		disallowed = append(disallowed, "Edit", "Write", "NotebookEdit")
	case "workspace-write", "danger-full-access", "":
		args = append(args, "--permission-mode", "bypassPermissions")
	default:
		return nil, fmt.Errorf("unsupported sandbox %q", spec.Sandbox)
	}
	if !spec.Network {
		disallowed = append(disallowed, "WebFetch", "WebSearch")
	}
	if len(disallowed) > 0 {
		args = append(args, "--disallowedTools", strings.Join(disallowed, ","))
	}

	if spec.Instructions != "" {
		args = append(args, "--append-system-prompt", spec.Instructions)
	}
	for _, dir := range spec.AddDirs {
		args = append(args, "--add-dir", dir)
	}
	if spec.OutputSchemaPath != "" {
		b, err := os.ReadFile(spec.OutputSchemaPath)
		if err != nil {
			return nil, fmt.Errorf("read output schema: %w", err)
		}
		args = append(args, "--json-schema", strings.TrimSpace(string(b)))
	}
	if len(spec.MCPServers) > 0 {
		cfg := make(map[string]any, len(spec.MCPServers))
		for _, srv := range spec.MCPServers {
			entry := map[string]any{"command": srv.Command}
			if len(srv.Args) > 0 {
				entry["args"] = srv.Args
			}
			if len(srv.Env) > 0 {
				entry["env"] = srv.Env
			}
			cfg[srv.Name] = entry
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": cfg})
		if err != nil {
			return nil, err
		}
		args = append(args, "--mcp-config", string(raw))
	}
	if spec.EnableHooks && hookBin != "" {
		cmdStr := shellQuote(hookBin) + " hook"
		hookEntry := []map[string]any{{"hooks": []map[string]any{{"type": "command", "command": cmdStr}}}}
		raw, err := json.Marshal(map[string]any{
			"hooks": map[string]any{
				"PreToolUse":  hookEntry,
				"PostToolUse": hookEntry,
				"Stop":        hookEntry,
			},
		})
		if err != nil {
			return nil, err
		}
		args = append(args, "--settings", string(raw))
	}
	return args, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Run executes Claude Code non-interactively with prompt on stdin and parses
// stream-json events into worker.RunResult.
func (r *ExecRunner) Run(ctx context.Context, spec worker.RunSpec, hooks worker.Hooks) (worker.RunResult, error) {
	var res worker.RunResult
	if r.Bin == "" {
		return res, fmt.Errorf("claude binary is not configured")
	}
	if spec.FinalPath == "" || spec.EventsPath == "" || spec.StderrPath == "" {
		return res, fmt.Errorf("claude output paths are not configured")
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if spec.Managed {
		lease, err := modules.Lease(spec.Cwd, false)
		if err != nil {
			return res, err
		}
		if lease != nil {
			defer lease.Close()
		}
	}

	var hookBin string
	if spec.EnableHooks {
		hookBin, _ = os.Executable()
	}
	args, err := BuildArgs(spec, hookBin)
	if err != nil {
		return res, err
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

	cmd := exec.Command(r.Bin, args...)
	cmd.Dir = spec.Cwd
	overrides := make(map[string]string, len(spec.Env)+4)
	for k, v := range spec.Env {
		overrides[k] = v
	}
	if r.Home != "" {
		if _, set := overrides["CLAUDE_CONFIG_DIR"]; !set {
			overrides["CLAUDE_CONFIG_DIR"] = r.Home
		}
	}
	overrides["DUET_BACKEND"] = "claude"
	if spec.Managed {
		dir := filepath.Dir(spec.FinalPath)
		scratch := filepath.Join(dir, "scratch")
		if err := os.MkdirAll(scratch, 0700); err != nil {
			stdoutR.Close()
			stdoutW.Close()
			stderrFile.Close()
			eventsFile.Close()
			return res, err
		}
		overrides["DUET_JOB_DIR"] = dir
		overrides["DUET_TEST_DIR"] = scratch
	}
	cmd.Env = worker.MergeEnv(os.Environ(), spec.UnsetEnv, overrides)
	cmd.Stdin = strings.NewReader(spec.Prompt)
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrFile

	p, err := proc.Start(cmd)
	stdoutW.Close()
	if err != nil {
		stdoutR.Close()
		stderrFile.Close()
		eventsFile.Close()
		return res, fmt.Errorf("start claude (bin: %s): %w", r.Bin, err)
	}
	if hooks.OnStart != nil {
		hooks.OnStart(p)
	}

	eventsBuf := bufio.NewWriterSize(eventsFile, 64*1024)
	parseCh := make(chan parsedStream, 1)
	go func() {
		ps := parseStream(stdoutR, eventsBuf, hooks.OnEvent)
		stdoutR.Close()
		parseCh <- ps
	}()

	waitErr := cmd.Wait()
	var ps parsedStream
	select {
	case ps = <-parseCh:
	case <-time.After(2 * time.Second):
		stdoutR.Close()
		ps = <-parseCh
	}
	_ = eventsBuf.Flush()
	stderrFile.Close()
	eventsFile.Close()

	res.ThreadID = ps.threadID
	res.Usage = ps.usage
	res.Failure = ps.failure
	res.Events = ps.events
	res.BadLines = ps.badLines
	res.LastMessage = ps.finalText

	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			res.ExitCode = ee.ExitCode()
			if res.ExitCode < 0 {
				res.ExitCode = 1
				if res.Failure == "" {
					res.Failure = "claude terminated by signal"
				}
			}
		} else {
			return res, fmt.Errorf("wait for claude: %w", waitErr)
		}
	}
	if ps.isError && res.ExitCode == 0 {
		res.ExitCode = 1
		if res.Failure == "" {
			res.Failure = "claude reported turn error"
		}
	}
	if ps.finalText != "" {
		if err := os.WriteFile(spec.FinalPath, []byte(ps.finalText), 0600); err != nil {
			return res, fmt.Errorf("write final message: %w", err)
		}
	}
	if res.ExitCode == 0 && ps.finalText == "" {
		return res, fmt.Errorf("claude exited 0 without a final message")
	}
	return res, nil
}

type parsedStream struct {
	threadID  string
	usage     *worker.Usage
	failure   string
	isError   bool
	lastStop  string // stop_reason of the last assistant message
	events    int
	badLines  int
	finalText string
}

func parseStream(r io.Reader, log io.Writer, onEvent func(kind, thread string)) parsedStream {
	var out parsedStream
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if log != nil {
			_, _ = log.Write(line)
			_, _ = log.Write([]byte("\n"))
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var ev struct {
			Type      string `json:"type"`
			Subtype   string `json:"subtype"`
			SessionID string `json:"session_id"`
			Result    string `json:"result"`
			IsError   bool   `json:"is_error"`
			Usage     *struct {
				InputTokens          int64 `json:"input_tokens"`
				CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
				OutputTokens         int64 `json:"output_tokens"`
			} `json:"usage"`
			Message *struct {
				StopReason string `json:"stop_reason"`
				Content    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(trimmed), &ev) != nil {
			out.badLines++
			continue
		}
		out.events++
		if ev.SessionID != "" && out.threadID == "" {
			out.threadID = ev.SessionID
			if onEvent != nil {
				onEvent("thread.started", ev.SessionID)
			}
		}
		switch ev.Type {
		case "system":
			if ev.Subtype == "compact_boundary" && onEvent != nil {
				onEvent("context_compacted", out.threadID)
			}
		case "assistant":
			if ev.Message != nil && ev.Message.StopReason != "" {
				out.lastStop = ev.Message.StopReason
			}
			if ev.Message != nil {
				var parts []string
				for _, c := range ev.Message.Content {
					if c.Type == "text" && c.Text != "" {
						parts = append(parts, c.Text)
					}
				}
				if len(parts) > 0 {
					out.finalText = strings.Join(parts, "\n")
				}
			}
		case "result":
			if ev.Result != "" {
				out.finalText = ev.Result
			}
			if ev.IsError {
				out.isError = true
				if ev.Result != "" {
					out.failure = ev.Result
				}
			}
			if ev.Usage != nil {
				out.usage = &worker.Usage{
					InputTokens:       ev.Usage.InputTokens,
					CachedInputTokens: ev.Usage.CacheReadInputTokens,
					OutputTokens:      ev.Usage.OutputTokens,
				}
			}
		}
	}
	if out.lastStop == "max_tokens" && !out.isError {
		// Claude exits 0 when a turn is cut at the output limit, often mid-thinking
		// before any edit: report it as unfinished instead of a success.
		out.isError = true
		out.failure = "output limit reached (stop_reason=max_tokens) before finishing"
	}
	return out
}

// Probe verifies that the configured Claude CLI and model can complete a minimal
// read-only turn. No project data or user prompt is sent.
func (r *ExecRunner) Probe(ctx context.Context, spec worker.ProbeSpec) bool {
	if r.Bin == "" {
		return false
	}
	dir, err := os.MkdirTemp("", "duet-claude-probe-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--no-session-persistence",
		"--disable-slash-commands",
		"--no-chrome",
		"--strict-mcp-config",
		"--permission-mode", "dontAsk",
		"--permission-prompts", "none",
		"--disallowedTools", "Bash,Edit,Write,NotebookEdit,WebFetch,WebSearch",
	}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = dir
	if r.Home != "" {
		cmd.Env = append(os.Environ(), "CLAUDE_CONFIG_DIR="+r.Home)
	}
	cmd.Stdin = strings.NewReader("Reply only OK. Do not use tools.")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	ps := parseStream(strings.NewReader(string(out)), nil, nil)
	return !ps.isError && strings.TrimSpace(ps.finalText) == "OK"
}

// Reclaim removes evicted Claude Code session files (<session_id>.jsonl) inside
// an isolated CLAUDE_CONFIG_DIR/projects tree.
func (r *ExecRunner) Reclaim(ctx context.Context, home string, candidates []string, apply bool, busy func() bool) (worker.ReclaimResult, error) {
	var res worker.ReclaimResult
	if home == "" || len(candidates) == 0 {
		return res, nil
	}
	projectsDir := filepath.Join(home, "projects")
	if st, err := os.Stat(projectsDir); err != nil || !st.IsDir() {
		res.Missing = append(res.Missing, candidates...)
		return res, nil
	}
	want := make(map[string]struct{}, len(candidates))
	for _, tid := range candidates {
		want[tid] = struct{}{}
	}
	found := make(map[string]string)
	_ = filepath.WalkDir(projectsDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		id := strings.TrimSuffix(d.Name(), ".jsonl")
		if _, ok := want[id]; ok {
			found[id] = p
		}
		return nil
	})
	for _, tid := range candidates {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if apply && busy != nil && busy() {
			return res, nil
		}
		path, ok := found[tid]
		if !ok {
			res.Missing = append(res.Missing, tid)
			continue
		}
		if !apply {
			res.Deleted = append(res.Deleted, tid)
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return res, err
		}
		res.Deleted = append(res.Deleted, tid)
	}
	return res, nil
}

// HandleHook implements worker.Backend by translating Claude Code's hook JSON protocol.
func (r *ExecRunner) HandleHook(in io.Reader, out io.Writer, eval worker.HookHandler) error {
	return TranslateHook(in, out, eval)
}

// TranslateHook decodes one Claude Code hook event JSON payload, invokes eval,
// and encodes the control decision back in Claude Code's expected JSON format.
func TranslateHook(in io.Reader, out io.Writer, eval worker.HookHandler) error {
	var raw struct {
		Name       string `json:"hook_event_name"`
		Session    string `json:"session_id"`
		Transcript string `json:"transcript_path"`
	}
	if err := json.NewDecoder(in).Decode(&raw); err != nil {
		return err
	}
	dec, err := eval(worker.HookEvent{
		Kind:           raw.Name,
		SessionID:      raw.Session,
		TranscriptPath: raw.Transcript,
	})
	if err != nil {
		return err
	}
	if dec.BlockStop {
		return json.NewEncoder(out).Encode(map[string]any{
			"decision": "block",
			"reason":   dec.Reason,
		})
	}
	if dec.DenyTool {
		return json.NewEncoder(out).Encode(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":            raw.Name,
				"permissionDecision":       "deny",
				"permissionDecisionReason": dec.Reason,
			},
		})
	}
	if dec.AdditionalContext != "" {
		return json.NewEncoder(out).Encode(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":     raw.Name,
				"additionalContext": dec.AdditionalContext,
			},
		})
	}
	return nil
}
