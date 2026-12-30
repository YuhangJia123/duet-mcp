package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type Fallback struct {
	Action string `json:"action"`
	Ticket string `json:"ticket"`
	Child  string `json:"child"`
	Host   string `json:"host"`
	Cwd    string `json:"cwd"`
}
type reply struct {
	Fallback
	State    string          `json:"state"`
	Idle     bool            `json:"quiescent"`
	Steps    int             `json:"steps"`
	Progress json.RawMessage `json:"progress"`
}
type hostBridge interface {
	exchange(context.Context, Fallback) (reply, error)
}
type stopOnly struct{ hostBridge }
type executable string

func (bin executable) exchange(ctx context.Context, q Fallback) (reply, error) {
	var r reply
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, _ := json.Marshal(q)
	cmd := exec.CommandContext(ctx, string(bin))
	cmd.Stdin = bytes.NewReader(b)
	cmd.WaitDelay = time.Second
	data, e := cmd.Output()
	if e != nil || len(data) > 32768 || json.Unmarshal(data, &r) != nil || r.Fallback != q {
		return reply{}, fmt.Errorf("host %s failed or identity mismatch, check child before proceeding", q.Action)
	}
	return r, nil
}

func adapter(home, host string) (hostBridge, error) {
	var c struct {
		Stops    map[string]string `json:"stop_only"`
		Adapters map[string]string `json:"adapters"`
	}
	b, e := os.ReadFile(filepath.Join(home, "handoff.json"))
	if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	if e == nil {
		if e = json.Unmarshal(b, &c); e != nil {
			return nil, e
		}
	}
	path, ok := c.Adapters[host]
	stop, limited := c.Stops[host]
	if limited {
		if ok {
			return nil, fmt.Errorf("choose either stop_only or adapters for this host")
		}
		path = stop
		ok = true
	}
	if !ok && (host == "antigravity" || host == "codex") {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("configure absolute adapter path for %s", host)
	}
	info, e := os.Stat(path)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, fmt.Errorf("adapter unavailable")
	}
	if limited {
		return stopOnly{executable(path)}, nil
	}
	return executable(path), nil
}
