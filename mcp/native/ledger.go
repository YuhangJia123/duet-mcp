package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The ledger is the dispatcher's external memory, in two layers. Each entry has
// a one-line brief and a content body. summary shows only the brief layer: the
// goal row pinned first, one row per open lane (latest entry per key), the ended
// or held jobs no entry has settled, and how many entries were written since
// the last 整理 entry, so the dispatcher re-reads the whole picture on time
// instead of sinking into one lane. history shows the content layer. Children
// keep using work_log; both share notebook.
type ledgerQuery struct {
	logQuery
	Ledger string   `json:"ledger" jsonschema:"账本名（项目或波次，如 wave-A5）；同名即同一本，跨会话与上下文压缩保留"`
	Jobs   []string `json:"jobs,omitempty" jsonschema:"put/resolve：本条结清的任务 ID（记录其 UID），结清后不再出现在待入账"`
	Every  int      `json:"review_every,omitempty" jsonschema:"summary：距上次「整理」记录满多少条提示该整理了（默认 8）"`
}

const goalKey = "goal"

var ledgerName = regexp.MustCompile(`^[\pL\pN_.-]{1,64}$`)

func (a *App) ledger(name string) (*notebook, string, error) {
	if !ledgerName.MatchString(name) {
		return nil, "", fmt.Errorf("invalid ledger name")
	}
	path := filepath.Join(filepath.Dir(a.cfg.JobsDir), "ledgers", name+".jsonl")
	if n, ok := a.ledgers.Load(name); ok {
		return n.(*notebook), path, nil
	}
	n := &notebook{}
	if f, err := os.Open(path); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			var x note
			if err := json.Unmarshal(sc.Bytes(), &x); err != nil {
				return nil, "", fmt.Errorf("ledger %s line %d: %w", name, len(n.entries)+1, err)
			}
			n.entries = append(n.entries, x)
		}
		if err := sc.Err(); err != nil {
			return nil, "", err
		}
		if n.file, err = f.Stat(); err != nil {
			return nil, "", err
		}
	} else if !os.IsNotExist(err) {
		return nil, "", err
	} else if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, "", err
	}
	got, _ := a.ledgers.LoadOrStore(name, n)
	return got.(*notebook), path, nil
}

// pending lists jobs the ledger has not accounted for: every held job, and any
// other ended job created after the ledger's first entry.
func (n *notebook) pending(all []jobs.Snapshot) []jobs.Snapshot {
	n.mu.Lock()
	defer n.mu.Unlock()
	seen := map[string]bool{}
	var since int64
	for i, x := range n.entries {
		if i == 0 {
			since = x.At
		}
		for _, uid := range strings.Split(x.Jobs, ",") {
			seen[uid] = true
		}
	}
	var out []jobs.Snapshot
	for _, s := range all {
		if s.Mode == "" || !s.Terminal() || seen[s.UID] {
			continue
		}
		if s.State == jobs.Held || len(n.entries) > 0 && s.Created.Unix() >= since {
			out = append(out, s)
		}
	}
	return out
}

func (a *App) ledgerTool(_ context.Context, _ *mcp.CallToolRequest, q ledgerQuery) (*mcp.CallToolResult, any, error) {
	n, path, err := a.ledger(q.Ledger)
	if err != nil {
		return ToolError(err)
	}
	header := "ledger=" + q.Ledger
	switch q.Action {
	case "", "summary":
		every := q.Every
		if every <= 0 {
			every = 8
		}
		var b strings.Builder
		b.WriteString(n.brief(header, every))
		if todo := n.pending(a.mgr.List(200, "")); len(todo) > 0 {
			fmt.Fprintf(&b, "\n待入账 %d（复核后 put 并在 jobs 里结清）：", len(todo))
			for _, s := range todo {
				b.WriteString("\n" + statusLine(s) + receiptFlags(s))
			}
		}
		return Text(b.String())
	case "history":
		return n.read(header, q.Since, q.Key, false)
	case "put", "resolve":
		if q.Action == "put" && strings.TrimSpace(q.Brief) == "" {
			return ToolError(fmt.Errorf("ledger put needs brief: one line the summary shows"))
		}
		var uids []string
		for _, id := range q.Jobs {
			s, ok := a.mgr.Snapshot(id)
			if !ok || !s.Terminal() {
				return ToolError(fmt.Errorf("job %s is not an ended job", id))
			}
			uids = append(uids, s.UID)
		}
		q.logQuery.jobs = strings.Join(uids, ",")
		return n.put(path, q.logQuery)
	}
	return ToolError(fmt.Errorf("unknown action"))
}

// brief renders the summary layer: goal first, then the latest entry of every
// open lane by its brief, closed lanes counted, and the review reminder.
func (n *notebook) brief(header string, every int) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	latest := map[string]note{}
	var order []string
	since := 0
	for _, x := range n.entries {
		if _, ok := latest[x.Key]; !ok {
			order = append(order, x.Key)
		}
		latest[x.Key] = x
		since++
		if x.Kind == "整理" {
			since = 0
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s total=%d since_review=%d", header, len(n.entries), since)
	if since >= every {
		fmt.Fprintf(&b, " ⚠ 距上次整理已 %d 条：读全貌、对照 goal 与计划文档做全量整理，记一条 kind=整理", since)
	}
	if g, ok := latest[goalKey]; ok {
		fmt.Fprintf(&b, "\n目标 【%s】 %s", g.Brief, oneLine(g.Text, 300))
	} else {
		b.WriteString("\n目标 未记录：先定计划文档，再 put key=goal（目标一句 + 文档路径）")
	}
	closed := 0
	for _, k := range order {
		x := latest[k]
		if k == goalKey {
			continue
		}
		if x.Closed {
			closed++
			continue
		}
		fmt.Fprintf(&b, "\n#%d %s %s 【%s】", x.Seq, x.Kind, x.Key, x.Brief)
	}
	if closed > 0 {
		fmt.Fprintf(&b, "\n已结清 %d 条线（history 查）", closed)
	}
	b.WriteString("\n内容层：history（可加 key）")
	return b.String()
}
