package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/worker"
)

const appServerMaxScanLine = 8 << 20

// Reclaim deletes eligible unreferenced Codex threads via `codex app-server`
// (`initialize` -> `thread/read` -> `thread/delete`) and verifies the rollout
// file is removed from `<home>/sessions/`.
func (r *ExecRunner) Reclaim(ctx context.Context, home string, candidates []string, apply bool, busy func() bool) (worker.ReclaimResult, error) {
	var out worker.ReclaimResult
	if r.Bin == "" || home == "" || len(candidates) == 0 {
		return out, nil
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return out, fmt.Errorf("resolve codex home: %w", err)
	}
	sessionsDir := filepath.Join(resolvedHome, "sessions")

	client, err := startAppServer(ctx, r.Bin, home)
	if err != nil {
		return out, err
	}
	defer client.close()

	for _, tid := range candidates {
		if ctx.Err() != nil {
			break
		}
		if apply && busy != nil && busy() {
			break
		}
		th, found, err := client.readThread(tid)
		if err != nil {
			return out, err
		}
		if !found {
			out.Missing = append(out.Missing, tid)
			continue
		}
		if !eligibleThread(sessionsDir, tid, th) {
			continue
		}
		if !apply {
			out.Deleted = append(out.Deleted, tid)
			continue
		}
		if busy != nil && busy() {
			break
		}
		if err := client.deleteThread(tid); err != nil {
			return out, err
		}
		if _, err := os.Stat(th.Path); !os.IsNotExist(err) {
			return out, fmt.Errorf("rollout retained %s", tid)
		}
		out.Deleted = append(out.Deleted, tid)
	}
	return out, nil
}

type appThread struct {
	ID                 string          `json:"id"`
	Path               string          `json:"path"`
	Source             json.RawMessage `json:"source"`
	Originator         string          `json:"originator"`
	AttachedToThreadID string          `json:"attachedToThreadId"`
	ParentThreadID     string          `json:"parentThreadId"`
	Name               string          `json:"name"`
	Section            string          `json:"section"`
	Status             struct {
		Type string `json:"type"`
	} `json:"status"`
}

func (t appThread) sourceString() string {
	var s string
	if json.Unmarshal(t.Source, &s) == nil {
		return s
	}
	return ""
}

func eligibleThread(sessionsDir, tid string, th appThread) bool {
	if th.ID != tid {
		return false
	}
	if th.sourceString() != "exec" || th.Originator != "codex_exec" {
		return false
	}
	if th.AttachedToThreadID != "" || th.ParentThreadID != "" {
		return false
	}
	if th.Name != "" || th.Section != "" {
		return false
	}
	if th.Status.Type != "" && th.Status.Type != "notLoaded" {
		return false
	}
	if th.Path == "" {
		return false
	}
	st, err := os.Lstat(th.Path)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	resolved, err := filepath.EvalSymlinks(th.Path)
	if err != nil || filepath.Clean(resolved) != filepath.Clean(th.Path) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(sessionsDir), filepath.Clean(resolved))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return strings.HasSuffix(filepath.Base(resolved), "-"+tid+".jsonl")
}

type appServerClient struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	reader *bufio.Reader
	nextID int
}

func startAppServer(ctx context.Context, bin, codexHome string) (*appServerClient, error) {
	cmd := exec.CommandContext(ctx, bin, "app-server")
	cmd.Dir = codexHome
	cmd.Env = append(os.Environ(), "CODEX_HOME="+codexHome)
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stdin.Close()
		return nil, err
	}
	cl := &appServerClient{
		cmd:    cmd,
		stdin:  stdin,
		reader: bufio.NewReaderSize(stdout, 64*1024),
	}
	raw, err := cl.call("initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "duet", "version": "2"},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	if err != nil {
		cl.close()
		return nil, err
	}
	var info struct {
		CodexHome string `json:"codexHome"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		cl.close()
		return nil, err
	}
	if !sameResolvedPath(info.CodexHome, codexHome) {
		cl.close()
		return nil, fmt.Errorf("unexpected Codex home %q (want %q)", info.CodexHome, codexHome)
	}
	return cl, nil
}

func (c *appServerClient) call(method string, params any) (json.RawMessage, error) {
	c.nextID++
	id := c.nextID
	req, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if _, err := c.stdin.Write(append(req, '\n')); err != nil {
		return nil, err
	}
	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			return nil, fmt.Errorf("app-server stopped")
		}
		if len(line) > appServerMaxScanLine {
			continue
		}
		var msg struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(line, &msg) != nil || msg.ID == nil || *msg.ID != id {
			if err != nil {
				return nil, fmt.Errorf("app-server stopped")
			}
			continue
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" {
			return nil, &rpcError{raw: string(msg.Error)}
		}
		return msg.Result, nil
	}
}

type rpcError struct{ raw string }

func (e *rpcError) Error() string { return e.raw }

func (c *appServerClient) readThread(tid string) (appThread, bool, error) {
	raw, err := c.call("thread/read", map[string]any{"threadId": tid, "includeTurns": false})
	if err != nil {
		var re *rpcError
		if errors.As(err, &re) {
			low := strings.ToLower(re.raw)
			if strings.Contains(low, "not found") || strings.Contains(low, "no thread") || strings.Contains(low, "does not exist") {
				return appThread{}, false, nil
			}
		}
		return appThread{}, false, err
	}
	var resp struct {
		Thread appThread `json:"thread"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return appThread{}, false, err
	}
	if resp.Thread.ID == "" {
		return appThread{}, false, nil
	}
	return resp.Thread, true, nil
}

func (c *appServerClient) deleteThread(tid string) error {
	_, err := c.call("thread/delete", map[string]any{"threadId": tid})
	return err
}

func (c *appServerClient) close() {
	_ = c.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = c.cmd.Process.Kill()
		<-done
	}
}

func sameResolvedPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 == nil && err2 == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
