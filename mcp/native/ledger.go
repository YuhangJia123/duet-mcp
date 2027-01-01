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

// The ledger is the dispatcher's external memory. A main chat that rolls a DAG
// lane by lane forgets across context compaction; the ledger keeps one row per
// lane (latest entry per key) on disk, and its summary lists every finished or
// held job no entry has accounted for yet, so a returned delivery cannot be
// silently dropped. Children keep using work_log; both share notebook.
type ledgerQuery struct {
	logQuery
	Ledger string   `json:"ledger" jsonschema:"账本名（项目或波次，如 wave-A5）；同名即同一本，跨会话与上下文压缩保留"`
	Jobs   []string `json:"jobs,omitempty" jsonschema:"put/resolve：本条结清的任务 ID（记录其 UID），结清后不再出现在待入账"`
}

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
		res, _, _ := n.read(header, 0, "", true)
		var b strings.Builder
		b.WriteString(res.Content[0].(*mcp.TextContent).Text)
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
