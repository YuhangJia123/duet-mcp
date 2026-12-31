package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buerka/codex-mcp/internal/worker"
)

func TestBuildArgsManagedReadOnlyAndWrite(t *testing.T) {
	spec := worker.RunSpec{
		Managed:      true,
		Model:        "claude-opus-5-5",
		Effort:       "high",
		Sandbox:      "read-only",
		Network:      false,
		Ephemeral:    true,
		Instructions: "stay read only",
		MCPServers: []worker.MCPServer{{
			Name:    "duet_tasks",
			Command: "/usr/local/bin/duet",
			Args:    []string{"child", "/tmp/sock"},
		}},
		EnableHooks: true,
	}
	args, err := BuildArgs(spec, "/usr/local/bin/duet")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-p",
		"--output-format stream-json",
		"--no-session-persistence",
		"--model claude-opus-5-5",
		"--effort high",
		"--permission-mode dontAsk",
		"--disallowedTools Edit,Write,NotebookEdit,WebFetch,WebSearch",
		"--append-system-prompt stay read only",
		"--mcp-config",
		`"duet_tasks"`,
		"--settings",
		`"PreToolUse"`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in args: %s", want, joined)
		}
	}

	writeSpec := worker.RunSpec{
		Sandbox:  "workspace-write",
		Network:  true,
		ThreadID: "sess-123",
	}
	wargs, err := BuildArgs(writeSpec, "")
	if err != nil {
		t.Fatal(err)
	}
	wjoined := strings.Join(wargs, " ")
	if !strings.Contains(wjoined, "--permission-mode bypassPermissions") || !strings.Contains(wjoined, "--resume sess-123") {
		t.Fatalf("unexpected write args: %s", wjoined)
	}
	if strings.Contains(wjoined, "--disallowedTools") {
		t.Fatalf("write+network spec should not disallow tools: %s", wjoined)
	}
}

func TestParseStream(t *testing.T) {
	raw := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"01a2c000-0000-7000-8000-000000000099"}`,
		`{"type":"system","subtype":"compact_boundary","session_id":"01a2c000-0000-7000-8000-000000000099"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"draft"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"final ok","usage":{"input_tokens":120,"cache_read_input_tokens":80,"output_tokens":45}}`,
	}, "\n")
	var events []string
	var log bytes.Buffer
	ps := parseStream(strings.NewReader(raw), &log, func(kind, thread string) {
		events = append(events, kind+":"+thread)
	})
	if ps.threadID != "01a2c000-0000-7000-8000-000000000099" || ps.finalText != "final ok" || ps.isError {
		t.Fatalf("unexpected parse: %+v", ps)
	}
	if ps.usage == nil || ps.usage.InputTokens != 120 || ps.usage.CachedInputTokens != 80 || ps.usage.OutputTokens != 45 {
		t.Fatalf("unexpected usage: %+v", ps.usage)
	}
	if len(events) != 2 || events[0] != "thread.started:01a2c000-0000-7000-8000-000000000099" || events[1] != "context_compacted:01a2c000-0000-7000-8000-000000000099" {
		t.Fatalf("unexpected hook events: %v", events)
	}
}

func TestTranslateHook(t *testing.T) {
	var out bytes.Buffer
	in := `{"hook_event_name":"PreToolUse","session_id":"s1","transcript_path":"/tmp/t.jsonl"}`
	err := TranslateHook(strings.NewReader(in), &out, func(ev worker.HookEvent) (worker.HookDecision, error) {
		if ev.Kind != "PreToolUse" || ev.SessionID != "s1" {
			t.Fatalf("unexpected event: %+v", ev)
		}
		return worker.HookDecision{DenyTool: true, Reason: "wrap up"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	hso := payload["hookSpecificOutput"].(map[string]any)
	if hso["permissionDecision"] != "deny" || hso["permissionDecisionReason"] != "wrap up" {
		t.Fatalf("unexpected hook output: %v", payload)
	}
}

func TestReclaimIsolatedProjectsDir(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "projects", "-tmp-repo")
	if err := os.MkdirAll(proj, 0700); err != nil {
		t.Fatal(err)
	}
	t1 := "01a2c000-0000-7000-8000-000000000011"
	tMissing := "01a2c000-0000-7000-8000-000000000099"
	f1 := filepath.Join(proj, t1+".jsonl")
	if err := os.WriteFile(f1, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	r := &ExecRunner{Home: home}
	dry, err := r.Reclaim(context.Background(), home, []string{t1, tMissing}, false, nil)
	if err != nil || len(dry.Deleted) != 1 || dry.Deleted[0] != t1 || len(dry.Missing) != 1 || dry.Missing[0] != tMissing {
		t.Fatalf("dry = %+v, err = %v", dry, err)
	}
	if _, err := os.Stat(f1); err != nil {
		t.Fatalf("dry-run removed file: %v", err)
	}

	applied, err := r.Reclaim(context.Background(), home, []string{t1, tMissing}, true, nil)
	if err != nil || len(applied.Deleted) != 1 || applied.Deleted[0] != t1 {
		t.Fatalf("apply = %+v, err = %v", applied, err)
	}
	if _, err := os.Stat(f1); !os.IsNotExist(err) {
		t.Fatalf("apply did not delete file: %v", err)
	}
}

func TestParseStreamTruncatedTurn(t *testing.T) {
	raw := `{"type":"assistant","message":{"stop_reason":"max_tokens","content":[{"type":"text","text":"half"}]}}` + "\n" +
		`{"type":"result","subtype":"success","is_error":false,"result":"half"}`
	ps := parseStream(strings.NewReader(raw), &bytes.Buffer{}, nil)
	if !ps.isError || !strings.Contains(ps.failure, "max_tokens") {
		t.Fatalf("truncated turn not reported: %+v", ps)
	}
}

func TestBuildArgsMaxTurns(t *testing.T) {
	args, err := BuildArgs(worker.RunSpec{Sandbox: "read-only", MaxTurns: 40}, "")
	if err != nil || !strings.Contains(strings.Join(args, " "), "--max-turns 40") {
		t.Fatalf("args=%v err=%v", args, err)
	}
	args, _ = BuildArgs(worker.RunSpec{Sandbox: "read-only"}, "")
	if strings.Contains(strings.Join(args, " "), "--max-turns") {
		t.Fatalf("uncapped run got --max-turns: %v", args)
	}
}
