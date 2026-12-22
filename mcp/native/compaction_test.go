package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testThread = "0199f3c2-0000-7000-8000-000000000001"

func testRecovery(t *testing.T, home, dir, child, uid string) {
	t.Helper()
	t.Setenv("CODEX_HOME", home)
	sessions := filepath.Join(home, "sessions")
	if e := os.MkdirAll(sessions, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(sessions, "rollout-"+testThread+".jsonl")
	var signal compactSignal
	for i := 0; i < 150; i++ {
		b, e := os.ReadFile(filepath.Join(dir, "compact.json"))
		if e == nil && json.Unmarshal(b, &signal) == nil && signal.Thread == testThread {
			break
		}
		time.Sleep(time.Millisecond * 10)
	}
	if signal.Thread != testThread {
		t.Fatal("missing thread event", signal)
	}
	invoke := func(event, id string) string {
		b, _ := json.Marshal(map[string]string{"hook_event_name": event, "session_id": id, "transcript_path": path})
		var w strings.Builder
		if e := runHook(strings.NewReader(string(b)), &w, dir); e != nil {
			t.Error(e)
		}
		return w.String()
	}
	write := func(name, text string) {
		if e := os.WriteFile(name, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	line := "{\"type\":\"compacted\"}\n"
	write(path, line)
	if invoke("Stop", testThread) != "" || invoke("PreToolUse", testThread[:35]+"2") != "" {
		t.Fatal("wrong scope")
	}
	results := make(chan string, 8)
	for i := 0; i < 8; i++ {
		go func() { results <- invoke("PreToolUse", testThread) }()
	}
	hits := 0
	for i := 0; i < 8; i++ {
		if s := <-results; s != "" {
			hits++
			if !strings.Contains(s, "已核对") || !strings.Contains(s, "child."+child+"."+uid) || strings.Contains(s, "permissionDecision") || strings.Contains(s, "abcdefghijk") {
				t.Fatal(s)
			}
		}
	}
	if hits != 1 || invoke("PostToolUse", testThread) != "" {
		t.Fatal("duplicate or missing", hits)
	}
	signal.Count++
	if e := saveRecovery(dir, "compact.json", signal); e != nil {
		t.Fatal(e)
	}
	write(path, line+"{\"type\":\"event_msg\",\"payload\":{\"type\":\"context_compacted\"}}\n")
	write(filepath.Join(dir, "pending-000001"), "补充")
	if !strings.Contains(invoke("PreToolUse", testThread), "deny") {
		t.Fatal("steering")
	}
	if !strings.Contains(invoke("PostToolUse", testThread), "已核对") || invoke("PreToolUse", testThread) != "" {
		t.Fatal("combined signals")
	}
	signal.Count++
	if e := saveRecovery(dir, "compact.json", signal); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(invoke("PostToolUse", testThread), "已核对") {
		t.Fatal("event only")
	}
	write(path, strings.Repeat(line, 10))
	if invoke("PreToolUse", testThread) != "" {
		t.Fatal("late duplicate")
	}
	write(path, strings.Repeat(line, 11))
	if !strings.Contains(invoke("PostToolUse", testThread), "已核对") {
		t.Fatal("new compaction")
	}
	signal.Count++
	if e := saveRecovery(dir, "compact.json", signal); e != nil {
		t.Fatal(e)
	}
	if invoke("PreToolUse", testThread) != "" {
		t.Fatal("late event")
	}
}
func TestRolloutScope(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	d := filepath.Join(home, "sessions")
	if err := os.Mkdir(d, 0700); err != nil {
		t.Fatal(err)
	}
	name := "rollout-" + testThread + ".jsonl"
	for _, tc := range []struct{ dir, text string }{
		{home, "{\"type\":\"compacted\"}\n"},
		{d, "{\"type\":\"compacted\"}"},
		{d, "{\"type\":\"compacted\",\"timestamp\":\"2020-01-01T00:00:00Z\"}\n"},
		{d, "{\"type\":\"compacted\"}\n" + strings.Repeat(" ", 300000)},
	} {
		p := filepath.Join(tc.dir, name)
		if err := os.WriteFile(p, []byte(tc.text), 0600); err != nil {
			t.Fatal(err)
		}
		if compactOffset(p, testThread, time.Now()) != 0 {
			t.Fatal("accepted invalid marker")
		}
	}
}
