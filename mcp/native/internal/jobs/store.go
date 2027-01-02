package jobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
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

// jobDir is one numbered job directory and when it was created.
type jobDir struct {
	id      string
	n       int
	created time.Time
}

// listJobDirs returns the numbered job directories, oldest first. A job's
// creation time comes from known, else from the directory's modification time
// (directories written before job.json existed).
func listJobDirs(dir string, known func(id string) (time.Time, bool)) []jobDir {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []jobDir
	for _, e := range entries {
		n, ok := jobNumber(e.Name())
		if !e.IsDir() || !ok {
			continue
		}
		t, ok := known(e.Name())
		if !ok {
			if info, err := e.Info(); err == nil {
				t = info.ModTime()
			}
		}
		out = append(out, jobDir{e.Name(), n, t})
	}
	sort.Slice(out, func(i, k int) bool {
		if !out[i].created.Equal(out[k].created) {
			return out[i].created.Before(out[k].created)
		}
		return out[i].n < out[k].n
	})
	return out
}

// ringNumber picks the next job number: numbers cycle through 1..ceiling,
// starting at from and skipping numbers any directory still holds. When the
// whole ring is held (a backlog of held jobs), it takes the number after the
// highest in use so dispatch never blocks.
func ringNumber(from, ceiling int, used map[int]bool) int {
	if from < 1 || from > ceiling {
		from = 1
	}
	for k := 0; k < ceiling; k++ {
		n := (from-1+k)%ceiling + 1
		if !used[n] {
			return n
		}
	}
	top := ceiling
	for n := range used {
		top = max(top, n)
	}
	return top + 1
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
