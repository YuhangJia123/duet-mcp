package main

import (
	"context"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResidentClock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DUET_HOME", home)
	t.Setenv("CODEX_BIN", fakeCodex)
	t.Setenv("FAKE_CODEX_SCENARIO", "sleep")
	t.Setenv("FAKE_CODEX_SLEEP_MS", "1550")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	dcfg := defaultDuetConfig()
	p := dcfg.Providers["default"]
	p.CLI = fakeCodex
	dcfg.Providers["default"] = p
	go func() { done <- runService(ctx, home, "direct", dcfg, false) }()
	defer func() {
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	connect := func() *mcp.ClientSession {
		for ctx.Err() == nil {
			c, e := session.Dial(filepath.Join(home, "state", "direct"))
			if e != nil {
				time.Sleep(time.Millisecond * 10)
				continue
			}
			cl := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			cs, e := cl.Connect(ctx, &mcp.IOTransport{Reader: c, Writer: c}, nil)
			if e != nil {
				t.Fatal(e)
			}
			return cs
		}
		t.Fatal(ctx.Err())
		return nil
	}
	cs := connect()
	line := callText(t, cs, "duet_run", map[string]any{"prompt": "clock", "cwd": home, "sandbox": "read-only", "timeout_sec": 1})
	_, ticket, ok := strings.Cut(line, "listen=")
	if !ok {
		t.Fatal(line)
	}
	id := strings.Split(ticket, ".")
	cs.Close()
	cs = connect()
	defer cs.Close()
	line = callText(t, cs, "duet_time", map[string]any{"job": id[1], "uid": id[2], "add_sec": 10})
	if !strings.Contains(line, "remaining=") {
		t.Fatal(line)
	}
	if err := listen(ctx, home, ticket); err != nil {
		t.Fatal(err)
	}
	line = callText(t, cs, "duet_summary", map[string]any{"job": id[1], "uid": id[2]})
	if !strings.Contains(line, "succeeded") || !strings.Contains(line, "slept") {
		t.Fatal(line)
	}
}

func TestListenEarlyCheck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DUET_HOME", home)
	t.Setenv("CODEX_BIN", fakeCodex)
	t.Setenv("FAKE_CODEX_SCENARIO", "sleep")
	t.Setenv("FAKE_CODEX_SLEEP_MS", "3500")
	prev := earlyCheck
	earlyCheck = 1
	defer func() { earlyCheck = prev }()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	dcfg := defaultDuetConfig()
	p := dcfg.Providers["default"]
	p.CLI = fakeCodex
	dcfg.Providers["default"] = p
	go func() { done <- runService(ctx, home, "direct", dcfg, false) }()
	defer func() {
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	var cs *mcp.ClientSession
	for cs == nil && ctx.Err() == nil {
		c, e := session.Dial(filepath.Join(home, "state", "direct"))
		if e != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if cs, e = mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: c, Writer: c}, nil); e != nil {
			t.Fatal(e)
		}
	}
	defer cs.Close()
	line := callText(t, cs, "duet_run", map[string]any{"prompt": "early", "cwd": home, "sandbox": "read-only", "timeout_sec": 30})
	_, ticket, ok := strings.Cut(line, "listen=")
	if !ok {
		t.Fatal(line)
	}
	capture := func() string {
		r, w, _ := os.Pipe()
		stdout := os.Stdout
		os.Stdout = w
		err := listen(ctx, home, ticket)
		os.Stdout = stdout
		w.Close()
		out, _ := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if first := capture(); !strings.HasPrefix(first, "EARLY_CHECK") || !strings.Contains(first, " running ") {
		t.Fatalf("first listen: %q", first)
	}
	if second := capture(); strings.Contains(second, "EARLY_CHECK") || !strings.Contains(second, "succeeded") {
		t.Fatalf("second listen: %q", second)
	}
}
