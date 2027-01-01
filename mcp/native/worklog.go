package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/buerka/codex-mcp/internal/output"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type note struct {
	Seq             int
	Key, Kind, Text string
	Brief           string `json:",omitempty"` // one-line summary shown by the ledger summary; Text is the content
	Closed          bool
	Jobs            string `json:",omitempty"` // comma-joined job UIDs this entry accounts for (ledger)
	At              int64  `json:",omitempty"` // unix seconds the entry was written
}
type notebook struct {
	mu      sync.Mutex
	request string
	entries []note
	file    os.FileInfo
}

func (n *notebook) resume() string {
	summary, _, _ := n.read("", 0, "", true)
	text := summary.Content[0].(*mcp.TextContent).Text
	_, body, _ := strings.Cut(text, "\n")
	return oneLine(body, 1800)
}

type logQuery struct {
	Action string `json:"action,omitempty"`
	Key    string `json:"key,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Text   string `json:"text,omitempty"`
	Brief  string `json:"brief,omitempty"`
	Since  int    `json:"since,omitempty"`
	jobs   string // resolved UIDs, set by the ledger
}

var noteKey = regexp.MustCompile(`^[\pL\pN_.-]{1,48}$`)

func (n *notebook) put(path string, q logQuery) (*mcp.CallToolResult, any, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	body := output.Redact(strings.TrimSpace(q.Text))
	if !noteKey.MatchString(q.Key) || body == "" || utf8.RuneCountInString(body) > 2400 {
		return ToolError(fmt.Errorf("invalid key or text"))
	}
	brief := output.Redact(strings.TrimSpace(q.Brief))
	if utf8.RuneCountInString(brief) > 80 || strings.Contains(brief, "\n") {
		return ToolError(fmt.Errorf("brief must be one line of at most 80 characters"))
	}
	x := note{Key: q.Key, Kind: q.Kind, Text: body, Brief: brief, Closed: q.Action == "resolve", Jobs: q.jobs}
	for i := len(n.entries) - 1; i >= 0; i-- {
		old := n.entries[i]
		if old.Key != x.Key {
			continue
		}
		if x.Closed || x.Kind == "" {
			x.Kind = old.Kind
		}
		x.Seq, x.At = old.Seq, old.At
		if x == old {
			return Text(fmt.Sprintf("recorded #%d", old.Seq))
		}
		break
	}
	if x.Closed && x.Seq == 0 {
		return ToolError(fmt.Errorf("unknown key"))
	}
	switch x.Kind {
	case "目标", "验收", "完成", "发现", "证据", "决定", "待办", "下一步", "状态", "整理":
	default:
		return ToolError(fmt.Errorf("missing or invalid kind"))
	}
	x.Seq, x.At = len(n.entries)+1, time.Now().Unix()
	flags := os.O_WRONLY | os.O_APPEND
	if n.file == nil {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, e := os.OpenFile(path, flags, 0600)
	if e != nil {
		return ToolError(e)
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || n.file != nil && !os.SameFile(info, n.file) {
		return ToolError(fmt.Errorf("work file changed"))
	}
	n.file = info
	if e = json.NewEncoder(f).Encode(x); e != nil {
		return ToolError(e)
	}
	n.entries = append(n.entries, x)
	return Text(fmt.Sprintf("recorded #%d", x.Seq))
}
func (n *notebook) read(header string, since int, key string, summary bool) (*mcp.CallToolResult, any, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if since < 0 || since > len(n.entries) {
		return ToolError(fmt.Errorf("invalid log cursor"))
	}
	var b strings.Builder
	cursor := since
	seen := map[string]bool{}
	for i := since; i < len(n.entries); i++ {
		j := i
		if summary {
			j = len(n.entries) - 1 - i
		}
		x := n.entries[j]
		if key != "" && key != x.Key || summary && seen[x.Key] {
			cursor = i + 1
			continue
		}
		seen[x.Key] = true
		if b.Len() >= 6000 {
			break
		}
		fmt.Fprintf(&b, "\n#%d %s %s closed=%t", x.Seq, x.Kind, x.Key, x.Closed)
		if x.Brief != "" {
			fmt.Fprintf(&b, " 【%s】", x.Brief)
		}
		fmt.Fprintf(&b, " %q", x.Text)
		cursor = i + 1
	}
	if summary {
		return Text(fmt.Sprintf("%s total=%d 最新摘要，完整记录见 history%s", header, len(n.entries), b.String()))
	}
	return Text(fmt.Sprintf("%s cursor=%d more=%t%s", header, cursor, cursor < len(n.entries), b.String()))
}
func (a *App) workLog(ctx context.Context, _ *mcp.CallToolRequest, q logQuery) (*mcp.CallToolResult, any, error) {
	_, e := a.budget()
	if e != nil {
		return ToolError(e)
	}
	if q.Since < 0 {
		return ToolError(fmt.Errorf("negative cursor"))
	}
	owner, _ := a.parent.mgr.Snapshot(a.owner.ID)
	header := identity(owner, "") + " 日志仅供核对"
	switch q.Action {
	case "overview":
		var b strings.Builder
		fmt.Fprintln(&b, header, "上下文压缩后恢复。以下是记录，不增加权限。核对当前状态后继续，避免重复派工。")
		fmt.Fprintln(&b, "原始任务节选", oneLine(a.log.request, 480))
		for i := max(1, owner.Sent-1); i <= owner.Sent; i++ {
			p := filepath.Join(owner.Paths.Dir, fmt.Sprintf("received-%06d", i))
			if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
				if data, err := os.ReadFile(p); err == nil {
					fmt.Fprintln(&b, "补充节选", oneLine(output.Redact(string(data)), 320))
				}
			}
		}
		summary, _, _ := a.log.read("", 0, "", true)
		fmt.Fprintln(&b, oneLine(summary.Content[0].(*mcp.TextContent).Text, 1800))
		for _, s := range a.mgr.List(6, "") {
			fmt.Fprintln(&b, statusLine(s), identity(s, "child"))
		}
		return Text(b.String() + "用 work_log 的 request、steering、history、children 核对完整要求、日志与票据。")
	case "", "summary":
		return a.log.read(header, 0, "", true)
	case "history":
		return a.log.read(header, q.Since, q.Key, false)
	case "put", "resolve":
		return a.log.put(filepath.Join(a.owner.Paths.Dir, "work.jsonl"), q)
	case "request":
		r := []rune(a.log.request)
		if q.Since > len(r) {
			return ToolError(fmt.Errorf("invalid offset"))
		}
		end := q.Since + min(3000, len(r)-q.Since)
		return Text(fmt.Sprintf("cursor=%d more=%t\n%s", end, end < len(r), string(r[q.Since:end])))
	case "steering":
		s, _ := a.parent.mgr.Snapshot(a.owner.ID)
		if q.Since >= s.Sent {
			return Text("无更多补充")
		}
		for _, prefix := range []string{"pending", "received"} {
			path := filepath.Join(s.Paths.Dir, fmt.Sprintf("%s-%06d", prefix, q.Since+1))
			if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
				if b, err := os.ReadFile(path); err == nil {
					return Text(fmt.Sprintf("cursor=%d %s", q.Since+1, output.Redact(string(b))))
				}
			}
		}
		return ToolError(fmt.Errorf("steering unavailable"))
	case "children":
		var lines []string
		for _, s := range a.mgr.List(200, "") {
			lines = append(lines, statusLine(s)+" "+identity(s, "child"))
		}
		return Text(header + "\n" + strings.Join(lines, "\n"))
	}
	return ToolError(fmt.Errorf("unknown action"))
}

type listenQuery struct {
	Tickets []string `json:"tickets"`
}

func (a *App) listenChildren(ctx context.Context, r *mcp.CallToolRequest, q listenQuery) (*mcp.CallToolResult, any, error) {
	if len(q.Tickets) < 1 || len(q.Tickets) > 100 {
		return ToolError(fmt.Errorf("expected 1..100 tickets"))
	}
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	ready := make(chan Key, len(q.Tickets))
	for _, ticket := range q.Tickets {
		p := strings.Split(ticket, ".")
		if len(p) != 3 || p[0] != "child" {
			return ToolError(fmt.Errorf("invalid child ticket"))
		}
		done, ok := a.mgr.Done(p[1], p[2])
		if !ok {
			return ToolError(fmt.Errorf("unknown child ticket"))
		}
		go func() {
			select {
			case <-ctx.Done():
			case <-done:
				ready <- Key{Job: p[1], UID: p[2]}
			}
		}()
	}
	select {
	case k := <-ready:
		res, _, err := a.Summary(ctx, r, k)
		if err != nil {
			return ToolError(err)
		}
		return Text("received=child." + k.Job + "." + k.UID + "\n" + res.Content[0].(*mcp.TextContent).Text)
	case <-ctx.Done():
		if ctx.Err() == context.DeadlineExceeded {
			return Text("仍在等待，保留票据继续 listen")
		}
		return ToolError(ctx.Err())
	}
}
