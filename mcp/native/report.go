package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"strings"
)

type Report struct {
	Job      string `json:"job"`
	UID      string `json:"uid,omitempty"`
	Section  string `json:"section,omitempty"`
	Since    int    `json:"since,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

func (a *App) report(ctx context.Context, r *mcp.CallToolRequest, q Report) (*mcp.CallToolResult, any, error) {
	s, ok := a.mgr.Snapshot(q.Job)
	if !ok || q.UID != "" && q.UID != s.UID || q.Since < 0 || (q.Since > 0 || q.Evidence != "") && q.UID == "" {
		return ToolError(fmt.Errorf("check job, uid and cursor"))
	}
	line := statusLine(s) + receipt(s) + " cwd=" + s.Cwd + " evidence=" + s.Paths.Dir
	if s.ThreadID != "" {
		line += " thread_id=" + s.ThreadID
	}
	if q.Section == "" {
		q.Section = "brief"
	}
	switch q.Section {
	case "work":
		if q.UID == "" || q.Evidence != "" {
			return ToolError(fmt.Errorf("work requires uid and log cursor"))
		}
		v, ok := a.trees.Load(s.UID)
		if !ok {
			return ToolError(fmt.Errorf("work log unavailable"))
		}
		return v.(*App).log.read(line, q.Since, "", false)
	case "brief", "tree", "all", "report", "findings", "pending", "errors", "tests", "changes":
	default:
		return ToolError(fmt.Errorf("unknown section"))
	}
	if q.Section == "tree" || q.Section == "all" || q.Section == "brief" {
		if v, ok := a.trees.Load(s.UID); ok {
			rows := v.(*App).mgr.List(200, "")
			line += fmt.Sprintf(" children=%d", len(rows))
			if q.Section != "brief" {
				for _, j := range rows {
					line += "\n" + statusLine(j) + " cwd=" + j.Cwd + " evidence=" + j.Paths.Dir
				}
			}
		}
		if q.Section == "tree" {
			return Text(line)
		}
	}
	var entries []string
	cursor := 0
	if q.Section == "brief" && q.Since == 0 && q.Evidence == "" {
		cursor = s.Events
	} else if f, e := os.Open(s.Paths.Events); e == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 16<<20)
		for sc.Scan() {
			cursor++
			if cursor <= q.Since {
				continue
			}
			id := fmt.Sprintf("E%d", cursor)
			if q.Evidence == id {
				return Text(fmt.Sprintf("%s %s:%d", id, s.Paths.Events, cursor))
			}
			var ev struct {
				Type string
				Item struct {
					Type, Tool, Status string
					Exit               int `json:"exit_code"`
					Changes            []struct{ Kind, Path string }
				}
			}
			if json.Unmarshal(sc.Bytes(), &ev) != nil {
				continue
			}
			add := func(k, msg string) {
				if q.Section == "all" || q.Section == "brief" || q.Section == k {
					entries = append(entries, id+" "+k+" "+msg)
					if len(entries) > 40 {
						entries = entries[1:]
					}
				}
			}
			if ev.Type == "error" || ev.Type == "turn.failed" {
				add("errors", ev.Type)
			}
			if ev.Type != "item.completed" {
				continue
			}
			switch ev.Item.Type {
			case "file_change":
				if ev.Item.Status != "failed" {
					for _, c := range ev.Item.Changes {
						add("changes", c.Kind+" "+shortPath(c.Path, 240))
					}
				}
			case "command_execution":
				if ev.Item.Exit != 0 {
					add("errors", fmt.Sprintf("exit=%d", ev.Item.Exit))
				}
			case "mcp_tool_call":
				if ev.Item.Tool == "gpu_test" {
					add("tests", "gpu_test "+ev.Item.Status+"，需核实实测结果")
				}
			}
		}
		if sc.Err() != nil {
			return ToolError(sc.Err())
		}
	} else if !os.IsNotExist(e) {
		return ToolError(e)
	}
	if q.Since > cursor || q.Evidence != "" {
		return ToolError(fmt.Errorf("unknown event cursor"))
	}
	line += fmt.Sprintf(" cursor=%d", cursor)
	if len(entries) > 0 {
		line += "\n" + strings.Join(entries, "\n")
	}
	if s.Terminal() && q.Since == 0 {
		b, e := a.renderResult(s, 0, 4096)
		if e != nil {
			return ToolError(e)
		}
		tags := map[string]string{"changes": "【变更】【四反自省与防御净增】", "tests": "【验证】【证据】", "findings": "【核心与防线逐条核查】【本步回归】【验收缺口】【防御膨胀核验】【历史缺口】VERDICT:", "pending": "【未完成】【未测】【后续步骤】", "errors": "STATUS:"}
		for _, v := range strings.Split(b, "\n") {
			if tags[q.Section] == "" {
				line += "\n" + v
				continue
			}
			key, _, ok := strings.Cut(v, "】")
			if ok && strings.HasPrefix(key, "【") && strings.Contains(tags[q.Section], key+"】") || q.Section == "findings" && strings.HasPrefix(v, "VERDICT:") || q.Section == "errors" && strings.HasPrefix(v, "STATUS:") {
				line += "\n" + v
			}
		}
	}
	return Text(line)
}
