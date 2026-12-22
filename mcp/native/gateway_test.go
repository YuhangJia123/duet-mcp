package main

import (
	"context"
	"github.com/buerka/codex-mcp/internal/codex"
	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSharedSkill(t *testing.T) {
	var prev string
	for _, host := range []string{"codex", "antigravity"} {
		var b strings.Builder
		if e := renderSkill(host, &b); e != nil {
			t.Fatal(e)
		}
		_, body, _ := strings.Cut(b.String(), "## 共同规则")
		common, adapter, ok := strings.Cut(body, "## 工具接入")
		if !ok || strings.Count(common, "### ") != 4 || prev != "" && prev != common || strings.Contains(common, "codex_run") || strings.Contains(adapter, "spawn_agent") != (host == "codex") {
			t.Fatal(host)
		}
		prev = common
	}
}
func TestModeTree(t *testing.T) {
	for _, tc := range []struct {
		mode, id, sub string
		ro            bool
	}{{"开发", "dev-1", "实现", false}, {"开发", "dev-1", "调研", true}, {"审计", "audit-1", "实现", false}} {
		t.Run(tc.mode+tc.sub, func(t *testing.T) {
			home, _ := filepath.EvalSymlinks(t.TempDir())
			cwd, _ := filepath.EvalSymlinks(t.TempDir())
			t.Setenv("FAKE_CODEX_SCENARIO", "sleep")
			t.Setenv("FAKE_CODEX_SLEEP_MS", "5000")
			cfg := config.Default()
			cfg.JobsDir = filepath.Join(home, "jobs")
			cfg.CodexBin = fakeCodex
			pol, _ := policy.New("", false)
			a := newApp(cfg, nil, pol)
			a.home = home
			a.route = "antigravity"
			a.hierarchy = &hierarchy{capacity: 1}
			mgr, e := jobs.New(cfg, &coordinator{&codex.ExecRunner{Bin: fakeCodex}, a})
			if e != nil {
				t.Fatal(e)
			}
			a.mgr = mgr
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			defer mgr.Shutdown(ctx)
			q := Assignment{Mode: tc.mode, Cwd: cwd, Prompt: "test", ReadOnly: tc.ro}
			if _, _, e = a.assign(ctx, nil, q); e != nil {
				t.Fatal(e)
			}
			s, ok := mgr.Snapshot(tc.id)
			if !ok {
				t.Fatal(mgr.List(3, ""))
			}
			var cs *mcp.ClientSession
			for i := 0; i < 200; i++ {
				conn, err := session.Dial(filepath.Join(s.Paths.Dir, s.UID))
				if err != nil {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				cs, e = mcp.NewClient(&mcp.Implementation{Name: "check", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
				if e != nil {
					t.Fatal(e)
				}
				break
			}
			if cs == nil {
				t.Fatal(mgr.List(1, ""))
			}
			defer cs.Close()
			ts, e := cs.ListTools(ctx, nil)
			if e != nil || len(ts.Tools) != 11 {
				t.Fatal(ts, e)
			}
			v, _ := a.trees.Load(s.UID)
			child := v.(*App)
			if _, _, e = child.assign(ctx, nil, q); e == nil {
				t.Fatal("recursive")
			}
			q.Mode = "实现"
			q.ReadOnly = false
			if tc.ro {
				if _, _, e = child.assign(ctx, nil, q); e == nil {
					t.Fatal("write")
				}
			}
			zero := int64(0)
			q.Mode = tc.sub
			q.Timeout = &zero
			if _, _, e = child.assign(ctx, nil, q); e == nil {
				t.Fatal("unlimited child")
			}
			callText(t, cs, "codex_run", map[string]any{"mode": tc.sub, "cwd": cwd, "prompt": "test"})
			row := child.mgr.List(1, "")[0]
			if (tc.mode == "审计") != (filepath.Dir(row.Cwd) == s.Paths.Dir) || tc.ro != (row.Sandbox == "read-only") {
				t.Fatal(row)
			}
			r, _, e := a.report(ctx, nil, Report{Job: s.ID, Section: "tree"})
			if e != nil || !strings.Contains(r.Content[0].(*mcp.TextContent).Text, row.ID) {
				t.Fatal(r, e)
			}
			if tc.ro {
				put := map[string]any{"action": "put", "key": "接口", "kind": "待办", "text": "检查 Bearer abcdefghijk"}
				for i := 0; i < 2; i++ {
					if callText(t, cs, "work_log", put) != "recorded #1" {
						t.Fatal("duplicate")
					}
				}
				callText(t, cs, "work_log", map[string]any{"action": "resolve", "key": "接口", "text": "已核对"})
				testRecovery(t, home, s.Paths.Dir, row.ID, row.UID)
				hist := callText(t, cs, "work_log", map[string]any{"action": "history"})
				if strings.Contains(hist, "abcdefghijk") || !strings.Contains(hist, "closed=true") || !strings.Contains(hist, "closed=false") {
					t.Fatal(hist)
				}
				out, _, err := a.report(ctx, nil, Report{Job: s.ID, UID: s.UID, Section: "work", Since: 1})
				if err != nil || strings.Contains(out.Content[0].(*mcp.TextContent).Text, "#1 ") || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, "#2 ") {
					t.Fatal(out, err)
				}
				q.Timeout = nil
				if _, _, err := child.assign(ctx, nil, q); err == nil || !strings.Contains(err.Error(), "BUSY") {
					t.Fatal(err)
				}
				if _, _, err := child.listenChildren(ctx, nil, listenQuery{[]string{"child." + row.ID + ".bad"}}); err == nil {
					t.Fatal("wrong uid")
				}
				for i := 0; i < 13; i++ {
					j := child.mgr.List(1, "")[0]
					ticket := "child." + j.ID + "." + j.UID
					if !strings.Contains(callText(t, cs, "work_log", map[string]any{"action": "children"}), ticket) {
						t.Fatal(ticket)
					}
					if _, err := child.mgr.Cancel(j.ID, time.Second); err != nil {
						t.Fatal(err)
					}
					msg := callText(t, cs, "listen", map[string]any{"tickets": []string{ticket}})
					if !strings.Contains(msg, "received="+ticket) {
						t.Fatal(msg)
					}
					if _, _, err := child.assign(ctx, nil, q); err != nil {
						t.Fatal(i, err)
					}
				}
			}
			time.Sleep(80 * time.Millisecond)
			if _, e = mgr.Cancel(s.ID, time.Second); e != nil {
				t.Fatal(e)
			}
			end, _ := mgr.Wait(ctx, s.ID, 6*time.Second)
			if !end.Terminal() || !child.mgr.List(1, "")[0].Terminal() {
				t.Fatal(end)
			}
		})
	}
}
