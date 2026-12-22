package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/session"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type compactSignal struct {
	UID, Thread string
	Started     time.Time
	Count       int
}
type compactCursor struct {
	// Pair delayed reports of the same compaction from different sources.
	Await  string
	Until  time.Time
	Count  int
	Offset int64
}

var sessionID = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func saveRecovery(dir, name string, v any) error {
	f, e := os.CreateTemp(dir, ".compact-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = json.NewEncoder(f).Encode(v)
	if err := f.Close(); err != nil {
		return err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// Inspect complete records from this rollout only. Never persist transcript text.
func compactOffset(path, id string, started time.Time) int64 {
	if !filepath.IsAbs(path) || !sessionID.MatchString(id) || !strings.HasSuffix(filepath.Base(path), "-"+id+".jsonl") {
		return 0
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return 0
		}
		home = filepath.Join(h, ".codex")
	}
	root, e := filepath.EvalSymlinks(filepath.Join(home, "sessions"))
	if e != nil {
		return 0
	}
	real, e := filepath.EvalSymlinks(path)
	if e != nil {
		return 0
	}
	rel, e := filepath.Rel(root, real)
	if e != nil || !filepath.IsLocal(rel) || filepath.Base(real) != filepath.Base(path) {
		return 0
	}
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() {
		return 0
	}
	f, e := os.Open(real)
	if e != nil {
		return 0
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !os.SameFile(info, st) {
		return 0
	}
	pos := max(int64(0), info.Size()-(256<<10))
	buf := make([]byte, info.Size()-pos)
	n, _ := f.ReadAt(buf, pos)
	buf = buf[:n]
	var last int64
	for len(buf) > 0 {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			break
		}
		line := buf[:i]
		buf = buf[i+1:]
		pos += int64(i + 1)
		if !bytes.Contains(line, []byte("compact")) {
			continue
		}
		var rec struct {
			Type      string
			Timestamp time.Time
			Payload   struct{ Type string }
		}
		if json.Unmarshal(line, &rec) != nil || (!rec.Timestamp.IsZero() && rec.Timestamp.Before(started.Truncate(time.Millisecond))) {
			continue
		}
		if rec.Type == "compacted" || rec.Type == "event_msg" && rec.Payload.Type == "context_compacted" {
			last = pos
		}
	}
	return last
}

func recoverContext(dir, event, id, path string, w io.Writer) error {
	data, e := os.ReadFile(filepath.Join(dir, "compact.json"))
	var sig compactSignal
	if e != nil || json.Unmarshal(data, &sig) != nil || !sessionID.MatchString(id) || sig.Thread != id || !filepath.IsLocal(sig.UID) || filepath.Base(sig.UID) != sig.UID || sig.UID == "." {
		return nil
	}
	lock, e := os.OpenFile(filepath.Join(dir, "compact.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil
	}
	defer lock.Close()
	if session.TryLock(lock) != nil {
		return nil
	}
	var cur compactCursor
	if prev, e := os.ReadFile(filepath.Join(dir, "recovered.json")); e == nil {
		if json.Unmarshal(prev, &cur) != nil {
			return nil
		}
	} else if !os.IsNotExist(e) {
		return nil
	}
	offset := compactOffset(path, id, sig.Started)
	fromEvent, fromRollout := sig.Count > cur.Count, offset > cur.Offset
	if !fromEvent && !fromRollout {
		return nil
	}
	next := compactCursor{Count: max(cur.Count, sig.Count), Offset: max(cur.Offset, offset)}
	if fromEvent != fromRollout {
		source, other := "event", "rollout"
		if fromRollout {
			source, other = other, source
		}
		if cur.Await == source && time.Now().Before(cur.Until) {
			_ = saveRecovery(dir, "recovered.json", next)
			return nil
		}
		next.Await = other
		next.Until = time.Now().Add(5 * time.Second)
	}
	// Fail open on temporary transport errors. Retry on the next tool call.
	conn, e := session.Dial(filepath.Join(dir, sig.UID))
	if e != nil {
		return nil
	}
	defer conn.Close()
	deadline := time.Now().Add(time.Second)
	_ = conn.SetDeadline(deadline)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "recovery", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if e != nil {
		return nil
	}
	defer cs.Close()
	res, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "work_log", Arguments: map[string]any{"action": "overview"}})
	if e != nil || res.IsError || len(res.Content) == 0 {
		return nil
	}
	hint, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.HasPrefix(hint.Text, "uid="+sig.UID+" ") {
		return nil
	}
	if e = json.NewEncoder(w).Encode(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": hint.Text}}); e != nil {
		return e
	}
	_ = saveRecovery(dir, "recovered.json", next)
	return nil
}
