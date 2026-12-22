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
		left, err := a.budget()
		s, ok := a.mgr.Snapshot(i.Job)
		if err != nil || !ok || i.Add < 1 || i.Add > left || time.Until(s.Started.Add(s.Timeout)) > time.Duration(left-i.Add)*time.Second {
			return ToolError(fmt.Errorf("extension exceeds parent deadline"))
		}
	}
	s, e := a.mgr.Control(i.Job, i.UID, i.Add, "")
	if e != nil {
		return ToolError(e)
	}
	return Text(statusLine(s))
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
	return fmt.Sprintf(" steer_sent=%d steer_hook=%d", s.Sent, n)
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
