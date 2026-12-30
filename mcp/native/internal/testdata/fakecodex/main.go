// Command fakecodex is a deterministic stand-in for `codex exec --json` in tests.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "app-server" {
		runFakeAppServer()
		return
	}
	if len(os.Args) == 1 && os.Getenv("FAKE_BRIDGE") != "" {
		var q map[string]any
		if json.NewDecoder(os.Stdin).Decode(&q) != nil {
			os.Exit(1)
		}
		marker := os.Getenv("FAKE_BRIDGE")
		q["quiescent"] = true
		switch q["action"] {
		case "status":
			q["state"] = "running"
			if os.Getenv("FAKE_STOP") == "limited" {
				q["state"] = "paused"
			}
			if _, e := os.Stat(marker); e == nil {
				q["state"] = "stopped"
			}
		case "pause":
			q["state"] = "paused"
			q["progress"] = map[string][]string{"done": {"start"}, "remaining": {"next"}, "checks": {}, "updates": {"change"}, "files": {}}
		case "stop":
			q["state"] = "stopped"
			if os.Getenv("FAKE_STOP") == "complete" {
				q["state"] = "completed"
			}
			if os.Getenv("FAKE_STOP") == "wrong" {
				q["child"] = "other"
			}
			if os.Getenv("FAKE_STOP") == "active" {
				q["quiescent"] = false
			}
			if os.Getenv("FAKE_STOP") == "change" {
				os.WriteFile(q["cwd"].(string)+"/new", []byte("changed"), 0600)
			}
			os.WriteFile(marker, []byte("stop"), 0600)
		}
		json.NewEncoder(os.Stdout).Encode(q)
		return
	}
	scenario := os.Getenv("FAKE_CODEX_SCENARIO")
	if scenario == "" {
		scenario = "success"
	}
	promptBytes, _ := io.ReadAll(os.Stdin)
	prompt := strings.TrimSpace(string(promptBytes))
	if prompt == "" {
		fmt.Fprintln(os.Stderr, "No prompt provided via stdin.")
		os.Exit(2)
	}

	finalPath := findArg(os.Args, "-o", "--output-last-message")
	threadID := os.Getenv("FAKE_CODEX_THREAD_ID")
	if threadID == "" {
		threadID = "0199f3c2-0000-7000-8000-000000000001"
	}

	writeEvent(map[string]any{"type": "thread.started", "thread_id": threadID})
	writeEvent(map[string]any{"type": "turn.started"})

	final := "echo: " + prompt + "\nsecond line"
	switch scenario {
	case "recover":
		if prompt == "original" {
			os.Exit(1)
		}
		if strings.HasPrefix(prompt, "Reply only OK") {
			final = "OK"
		}
	case "sleep":
		ms := 60000
		if v := os.Getenv("FAKE_CODEX_SLEEP_MS"); v != "" {
			if n, err := time.ParseDuration(v + "ms"); err == nil {
				ms = int(n / time.Millisecond)
			}
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		final = "slept"
	case "fail":
		fmt.Fprintln(os.Stderr, "fake stderr: something went wrong")
		final = "partial answer"
		writeEvent(map[string]any{"type": "turn.failed", "error": map[string]string{"message": "fake turn failure"}})
		writeFinal(finalPath, final)
		os.Exit(1)
	case "big":
		final = strings.Repeat("0123456789", 10*1024) + "\nTHE-END\n"
	case "bigjson":
		final = `{"blob":"` + strings.Repeat("x", 70*1024) + `"}`
	case "json":
		final = `{"ok":true,"message":"fits"}`
	case "badjson":
		fmt.Println("this is not json")
		final = "badjson-ok"
	case "none":
		writeEvent(map[string]any{"type": "turn.completed", "usage": usage()})
		os.Exit(0)
	}

	writeEvent(map[string]any{
		"type": "item.completed",
		"item": map[string]any{"id": "item_1", "type": "agent_message", "text": "event-visible"},
	})
	writeEvent(map[string]any{"type": "turn.completed", "usage": usage()})
	writeFinal(finalPath, final)
}

func writeEvent(v any) {
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(v)
}

func writeFinal(path, text string) {
	if path == "" {
		return
	}
	// Match Codex's behavior: the -o file is created with the process umask,
	// not 0600. ExecRunner is responsible for tightening the mode.
	if err := os.WriteFile(path, []byte(text), 0666); err != nil {
		fmt.Fprintln(os.Stderr, "fakecodex: write final:", err)
		os.Exit(1)
	}
}

func usage() map[string]int64 {
	return map[string]int64{
		"input_tokens":            1234,
		"cached_input_tokens":     1000,
		"output_tokens":           567,
		"reasoning_output_tokens": 12,
	}
}

func findArg(args []string, names ...string) string {
	for i, arg := range args {
		for _, name := range names {
			if arg == name && i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	return ""
}

func runFakeAppServer() {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home, _ = os.Getwd()
	}
	metaPath := filepath.Join(home, "fake-threads.json")
	loadThreads := func() map[string]map[string]any {
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			return map[string]map[string]any{}
		}
		var out map[string]map[string]any
		if json.Unmarshal(raw, &out) != nil || out == nil {
			return map[string]map[string]any{}
		}
		return out
	}
	saveThreads := func(m map[string]map[string]any) {
		raw, _ := json.Marshal(m)
		_ = os.WriteFile(metaPath, raw, 0600)
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"codexHome": home},
			})
		case "thread/read":
			tid, _ := req.Params["threadId"].(string)
			threads := loadThreads()
			th, ok := threads[tid]
			if !ok {
				_ = enc.Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": "thread not found"}})
				continue
			}
			_ = enc.Encode(map[string]any{"id": req.ID, "result": map[string]any{"thread": th}})
		case "thread/list":
			threads := loadThreads()
			var data []map[string]any
			for _, th := range threads {
				data = append(data, th)
			}
			_ = enc.Encode(map[string]any{"id": req.ID, "result": map[string]any{"data": data, "nextCursor": ""}})
		case "thread/delete":
			tid, _ := req.Params["threadId"].(string)
			threads := loadThreads()
			if th, ok := threads[tid]; ok {
				if p, _ := th["path"].(string); p != "" {
					_ = os.Remove(p)
				}
				delete(threads, tid)
				saveThreads(threads)
			}
			_ = enc.Encode(map[string]any{"id": req.ID, "result": map[string]any{}})
		default:
			_ = enc.Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
		}
	}
}
