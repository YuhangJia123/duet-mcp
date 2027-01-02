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

// listJobDirs returns the numbered job directories, oldest first, by the
// creation time created reports; a directory without a job row (written before
// job.json existed) has none and counts as oldest.
func listJobDirs(dir string, created func(id string) time.Time) []jobDir {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []jobDir
	for _, e := range entries {
		if n, ok := jobNumber(e.Name()); ok && e.IsDir() {
			out = append(out, jobDir{e.Name(), n, created(e.Name())})
		}
	}
	sort.Slice(out, func(i, k int) bool {
		if !out[i].created.Equal(out[k].created) {
			return out[i].created.Before(out[k].created)
		}
		return out[i].n < out[k].n
	})
	return out
}

// ringNumber picks the next free job number at or after from, cycling through
// 1..ceiling; ok is false when every number is held by a directory.
func ringNumber(from, ceiling int, used map[int]bool) (int, bool) {
	for k := 0; k < ceiling; k++ {
		if n := (from-1+k)%ceiling + 1; !used[n] {
			return n, true
		}
	}
	return 0, false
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
