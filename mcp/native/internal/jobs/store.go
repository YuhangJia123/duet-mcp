package jobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ReadThreadID extracts the thread_id from a job's events.jsonl if present.
func ReadThreadID(eventsPath string) string {
	f, err := os.Open(eventsPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 16*1024)
	for i := 0; i < 64; i++ {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && len(trimmed) <= 1<<20 {
			var ev struct {
				Type     string `json:"type"`
				ThreadID string `json:"thread_id"`
			}
			if json.Unmarshal(trimmed, &ev) == nil && ev.Type == "thread.started" && ev.ThreadID != "" {
				return ev.ThreadID
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// scanNext finds the highest existing cx-N directory so a restart never
// overwrites a previous job.
func scanNext(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	max := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if n, ok := jobNumber(e.Name()); ok && n > max {
			max = n
		}
	}
	return max + 1, nil
}

func jobNumber(name string) (int, bool) {
	prefix, num, ok := strings.Cut(name, "-")
	if !ok || (prefix != "cx" && prefix != "build" && prefix != "verify" && prefix != "scout") {
		return 0, false
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 || strconv.Itoa(n) != num {
		return 0, false
	}
	return n, true
}

func jobPaths(dir, id string) Paths {
	d := filepath.Join(dir, id)
	return Paths{
		Dir:    d,
		Final:  filepath.Join(d, "final.txt"),
		Events: filepath.Join(d, "events.jsonl"),
		Stderr: filepath.Join(d, "stderr.log"),
		Schema: filepath.Join(d, "schema.json"),
	}
}

const defaultGrace = 5 * time.Second
