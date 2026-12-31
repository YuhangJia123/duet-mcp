package main

import (
	"context"
	"fmt"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func remaining(s jobs.Snapshot) string {
	if s.Terminal() {
		return "remaining=0s"
	}
	if s.Timeout == 0 {
		return "remaining=unlimited"
	}
	d := s.Timeout
	if !s.Started.IsZero() {
		d -= time.Since(s.Started)
	}
	if d <= 0 && s.State == jobs.Running && s.Scope == "coordinator" {
		return "remaining=0s WRAP_UP"
	}
	return fmt.Sprintf("remaining=%ds", max(0, (d+time.Second-1)/time.Second))
}
func identity(s jobs.Snapshot, route string) string {
	line := "uid=" + s.UID + " " + remaining(s)
	if route != "" {
		line += " listen=" + route + "." + s.ID + "." + s.UID
	}
	return line
}

type TimeInput struct {
	Job string `json:"job"`
	UID string `json:"uid"`
	Add int64  `json:"add_sec"`
}
type WatchInput struct {
	Jobs []string `json:"jobs"`
	Wait int      `json:"wait_sec,omitempty"`
}
type Key struct {
	Job string `json:"job"`
	UID string `json:"uid"`
}
type SteerInput struct {
	Job     string `json:"job"`
	UID     string `json:"uid"`
	Message string `json:"message"`
}

func (a *App) Time(_ context.Context, _ *mcp.CallToolRequest, i TimeInput) (*mcp.CallToolResult, any, error) {
	if a.route == "audit" {
		return ToolError(fmt.Errorf("nested audit cannot be extended"))
	}
	if a.route == "child" {
		_, err := a.budget()
		s, ok := a.mgr.Snapshot(i.Job)
		if err != nil || !ok || i.Add < 1 || i.Add > 2147483647 {
			return ToolError(fmt.Errorf("invalid child extension"))
		}
		parent, _ := a.parent.mgr.Snapshot(a.owner.ID)
		if parent.Timeout > 0 {
			left := int64(parent.Started.Add(parent.Timeout).Sub(s.Started.Add(s.Timeout)) / time.Second)
			i.Add = min(i.Add, left)
		}
		if i.Add < 1 {
			return ToolError(fmt.Errorf("extension exceeds parent deadline"))
		}
	}
	s, e := a.mgr.Control(i.Job, i.UID, i.Add, "")
	if e != nil {
		return ToolError(e)
	}
	return Text(fmt.Sprintf("%s added_sec=%d", statusLine(s), i.Add))
}
func (a *App) Steer(_ context.Context, _ *mcp.CallToolRequest, i SteerInput) (*mcp.CallToolResult, any, error) {
	if a.route == "" || strings.TrimSpace(i.Message) == "" || len([]rune(i.Message)) > 2000 {
		return ToolError(fmt.Errorf("requires managed worker and 1..2000 characters"))
	}
	s, e := a.mgr.Control(i.Job, i.UID, 0, i.Message)
	if e != nil {
		return ToolError(e)
	}
	a.recovery.note(s, i.Message)
	return Text(fmt.Sprintf("queued steer_sent=%d", s.Sent))
}
func receipt(s jobs.Snapshot) string {
	n := 0
	for n < s.Sent {
		if _, err := os.Stat(filepath.Join(s.Paths.Dir, fmt.Sprintf("received-%06d", n+1))); err != nil {
			break
		}
		n++
	}
	return fmt.Sprintf(" steer_sent=%d steer_hook=%d", s.Sent, n) + receiptFlags(s)
}

// receiptFlags inspects a terminal job's final report against hard workflow
// gates: verify runs must close with VERDICT: PASS|FAIL|INCOMPLETE, build runs
// requesting unapproved defensive code surface approval=NEED_APPROVAL, finished
// verify and coordinator build reports must carry one #1–#8 red-line line each,
// build leaves must show 【验证】 and 【防御净增】, and scout reports a 现场地图. Read-only runs also surface the git
// worktree check from readOnlyGuard (readonly=VIOLATED|UNCHECKED).
func receiptFlags(s jobs.Snapshot) string {
	flags := receiptStatus(s)
	if s.Terminal() {
		for _, check := range []string{"readonly", "writes"} {
			if b, err := os.ReadFile(filepath.Join(s.Paths.Dir, check+".txt")); err == nil {
				if word, _, _ := strings.Cut(string(b), " "); word == "VIOLATED" || word == "UNCHECKED" {
					flags += " " + check + "=" + word
				}
			}
		}
	}
	if s.State != jobs.Succeeded {
		return flags
	}
	b, _ := os.ReadFile(s.Paths.Final)
	report := string(b)
	switch {
	case s.Mode == "scout" && !strings.Contains(report, "【现场地图"):
		flags += " map=MISSING"
	case s.Mode == "build" && s.Scope == "leaf" && !strings.Contains(flags, "status="):
		// Leaves carry no constitution: check the two proofs against laziness and
		// defensive code instead of the red-line list.
		var miss []string
		for _, f := range []string{"【验证】", "【防御净增】"} {
			if !strings.Contains(report, f) {
				miss = append(miss, strings.Trim(f, "【】"))
			}
		}
		if len(miss) > 0 {
			flags += " proof=MISSING:" + strings.Join(miss, ",")
		}
	case s.Mode == "verify" || s.Mode == "build" && !strings.Contains(flags, "status="):
		flags += redlineGaps(report)
	}
	return flags
}

// redlineGaps names the red lines a report skipped. Each must open its own line
// as "#n 涉及…" or "#n 不涉及…", so a skipped item is visible to the dispatcher.
func redlineGaps(report string) string {
	var miss []string
	for n := 1; n <= 8; n++ {
		found := false
		for _, raw := range strings.Split(report, "\n") {
			line := strings.Trim(strings.TrimSpace(raw), "*`-| ")
			if strings.HasPrefix(line, fmt.Sprintf("#%d 涉及", n)) || strings.HasPrefix(line, fmt.Sprintf("#%d 不涉及", n)) {
				found = true
				break
			}
		}
		if !found {
			miss = append(miss, fmt.Sprint(n))
		}
	}
	if len(miss) == 0 {
		return ""
	}
	return " redlines=MISSING#" + strings.Join(miss, ",")
}

func receiptStatus(s jobs.Snapshot) string {
	if !s.Terminal() || s.Mode == "" {
		return ""
	}
	b, err := os.ReadFile(s.Paths.Final)
	if err != nil {
		if s.Mode == "verify" && s.State == jobs.Succeeded {
			return " verdict=MISSING_VERDICT"
		}
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if s.Mode == "verify" {
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.Trim(strings.TrimSpace(lines[i]), "*` ")
			if line == "" {
				continue
			}
			switch line {
			case "VERDICT: PASS":
				return " verdict=PASS"
			case "VERDICT: FAIL":
				return " verdict=FAIL"
			case "VERDICT: INCOMPLETE":
				return " verdict=INCOMPLETE"
			}
			break
		}
		if s.State == jobs.Succeeded {
			return " verdict=MISSING_VERDICT"
		}
		return ""
	}
	if s.Mode == "build" {
		var out strings.Builder
		firstChecked := false
		for _, raw := range lines {
			line := strings.Trim(strings.TrimSpace(raw), "*` ")
			if line == "" {
				continue
			}
			if !firstChecked {
				firstChecked = true
				if strings.HasPrefix(line, "STATUS: PARTIAL") {
					out.WriteString(" status=PARTIAL")
				} else if strings.HasPrefix(line, "STATUS: FAILED") {
					out.WriteString(" status=FAILED")
				}
			}
			if strings.HasPrefix(line, "STATUS: NEED_APPROVAL") {
				out.WriteString(" approval=NEED_APPROVAL")
				break
			}
		}
		return out.String()
	}
	return ""
}
func (a *App) Watch(ctx context.Context, _ *mcp.CallToolRequest, i WatchInput) (*mcp.CallToolResult, any, error) {
	if len(i.Jobs) == 0 || len(i.Jobs) > 100 {
		return ToolError(fmt.Errorf("expected 1..100 jobs"))
	}
	end := time.Now().Add(time.Duration(clamp(i.Wait, 0, 120)) * time.Second)
	for {
		var lines []string
		done := false
		for _, id := range i.Jobs {
			s, ok := a.mgr.Snapshot(id)
			if !ok {
				return ToolError(fmt.Errorf("no job %s", id))
			}
			lines = append(lines, statusLine(s)+receipt(s)+" cwd="+s.Cwd)
			done = done || s.Terminal()
		}
		if done || !time.Now().Before(end) {
			return Text(strings.Join(lines, "\n"))
		}
		select {
		case <-ctx.Done():
			return ToolError(ctx.Err())
		case <-time.After(min(time.Second, time.Until(end))):
		}
	}
}
func (a *App) Summary(ctx context.Context, r *mcp.CallToolRequest, i Key) (*mcp.CallToolResult, any, error) {
	s, ok := a.mgr.Snapshot(i.Job)
	if !ok || s.UID != i.UID {
		return ToolError(fmt.Errorf("job identity mismatch"))
	}
	line := statusLine(s) + receipt(s) + " cwd=" + s.Cwd + " evidence=" + s.Paths.Dir
	if s.Terminal() {
		b, e := a.renderResult(s, 0, 4096)
		if e != nil {
			return ToolError(e)
		}
		line += "\n" + b
	}
	return Text(line)
}
