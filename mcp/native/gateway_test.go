package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/backends/codex"
	"github.com/buerka/codex-mcp/internal/config"
	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/policy"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSharedSkill(t *testing.T) {
	var b strings.Builder
	if e := renderSkill(&b, ""); e != nil {
		t.Fatal(e)
	}
	var c strings.Builder
	if e := renderSkill(&c, "claude"); e != nil {
		t.Fatal(e)
	}
	// Only the tool-access paragraph differs by host.
	generic, claude := b.String(), c.String()
	if !strings.Contains(claude, "mcp__duet__duet_run") || strings.Contains(generic, "mcp__duet__") ||
		strings.Split(generic, "## 工具接入")[0] != strings.Split(claude, "## 工具接入")[0] {
		t.Fatal("claude skill must differ from the generic one only in tool access")
	}
	_, body, _ := strings.Cut(b.String(), "## 共同规则")
	common, adapter, ok := strings.Cut(body, "## 工具接入")
	// Worker prompts are injected by the engine; the skill carries only the mode brief.
	if !ok || strings.Count(common, "### ") != 0 || !strings.Contains(common, "audit_base=MISSING") || strings.Contains(common, "codex_run") || strings.Contains(common, "duet_run") || !strings.Contains(adapter, "duet_run") || strings.Contains(adapter, "spawn_agent") {
		t.Fatalf("common=%q adapter=%q", common, adapter)
	}
}

func TestModeTree(t *testing.T) {
	for _, tc := range []struct {
		mode, id, sub string
		ro            bool
	}{
		{"build", "build-1", "build", false},
		{"build", "build-1", "verify", true},
		{"verify", "verify-1", "build", false},
	} {
		t.Run(tc.mode+"_"+tc.sub, func(t *testing.T) {
			home, _ := filepath.EvalSymlinks(t.TempDir())
			cwd, _ := filepath.EvalSymlinks(t.TempDir())
			t.Setenv("FAKE_CODEX_SCENARIO", "sleep")
			t.Setenv("FAKE_CODEX_SLEEP_MS", "5000")
			cfg := config.Default()
			cfg.JobsDir = filepath.Join(home, "jobs")
			cfg.CodexBin = fakeCodex
			cfg.MaxConcurrency = 8
			pol, _ := policy.New("", false)
			a := newApp(cfg, nil, pol)
			a.home = home
			a.route = "antigravity"
			a.duetCfg = DuetConfig{
				Providers: map[string]ProviderConfig{
					"codex-primary": {Backend: "codex", CLI: fakeCodex, MaxConcurrency: 6},
				},
				DefaultProvider: "codex-primary",
				CoordinatorKeep: 200,
			}
			a.hierarchy = &hierarchy{}
			mgr, e := jobs.New(cfg, &coordinator{base: &codex.ExecRunner{Bin: fakeCodex}, a: a})
			if e != nil {
				t.Fatal(e)
			}
			a.mgr = mgr
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			defer mgr.Shutdown(ctx)
			q := Assignment{Mode: tc.mode, Cwd: cwd, Prompt: "test", ReadOnly: tc.ro}
			if tc.mode != "scout" {
				if _, _, e = a.assign(ctx, nil, q); e == nil || !strings.Contains(e.Error(), "scope is required") {
					t.Fatalf("missing scope: err = %v", e)
				}
				q.Scope = "coordinator"
			}
			if _, _, e = a.assign(ctx, nil, q); e != nil {
				t.Fatal(e)
			}
			s, ok := mgr.Snapshot(tc.id)
			if !ok {
				t.Fatal(mgr.List(3, ""))
			}
			if s.Scope != "coordinator" || s.Mode != tc.mode {
				t.Fatalf("unexpected snapshot mode/scope: %+v", s)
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
			if e != nil || len(ts.Tools) != 12 {
				t.Fatal(ts, e)
			}
			v, _ := a.trees.Load(s.UID)
			child := v.(*App)
			// Child gateway must reject scope=coordinator (hard 2-level cap).
			if _, _, e = child.assign(ctx, nil, Assignment{Mode: "build", Scope: "coordinator", Cwd: cwd, Prompt: "test"}); e == nil {
				t.Fatal("recursive coordinator allowed")
			}
			// Read-only parent must reject writable build leaf.
			if tc.ro {
				if _, _, e = child.assign(ctx, nil, Assignment{Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "test"}); e == nil {
					t.Fatal("writable child allowed under read-only parent")
				}
			}
			// Unlimited timeout must be rejected for child leaves.
			zero := int64(0)
			if _, _, e = child.assign(ctx, nil, Assignment{Mode: tc.sub, Scope: "leaf", Cwd: cwd, Prompt: "test", Timeout: &zero}); e == nil {
				t.Fatal("unlimited child allowed")
			}
			callText(t, cs, "duet_run", map[string]any{"mode": tc.sub, "scope": "leaf", "cwd": cwd, "prompt": "test"})
			row := child.mgr.List(1, "")[0]
			if (tc.mode == "verify") != (filepath.Dir(row.Cwd) == s.Paths.Dir) || tc.ro != (row.Sandbox == "read-only") {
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
				if !strings.Contains(child.log.resume(), "已核对") {
					t.Fatal("missing resumption summary")
				}
				if _, _, err := child.listenChildren(ctx, nil, listenQuery{[]string{"child." + row.ID + ".bad"}}); err == nil {
					t.Fatal("wrong uid")
				}
				// Verify the legacy hardcoded cap of 3 per coordinator is gone:
				// 4 concurrent read-only leaves run simultaneously on a 6-slot provider pool.
				childReq := Assignment{Mode: tc.sub, Scope: "leaf", Cwd: cwd, Prompt: "test"}
				var extraIDs []string
				for i := 0; i < 3; i++ {
					if _, _, err := child.assign(ctx, nil, childReq); err != nil {
						t.Fatalf("child %d rejected (hardcoded 3 cap leak?): %v", i+2, err)
					}
					extraIDs = append(extraIDs, child.mgr.List(1, "")[0].ID)
				}
				if got := child.mgr.Activity(); got != 4 {
					t.Fatalf("active children = %d, want 4", got)
				}
				for _, id := range extraIDs {
					if _, err := child.mgr.Cancel(id, time.Second); err != nil {
						t.Fatal(err)
					}
				}
				for i := 0; i < 13; i++ {
					var cur jobs.Snapshot
					found := false
					for _, cand := range child.mgr.List(20, "") {
						if !cand.Terminal() {
							cur = cand
							found = true
							break
						}
					}
					if !found {
						t.Fatalf("no active child at iter %d", i)
					}
					ticket := "child." + cur.ID + "." + cur.UID
					if !strings.Contains(callText(t, cs, "work_log", map[string]any{"action": "children"}), ticket) {
						t.Fatal(ticket)
					}
					if _, err := child.mgr.Cancel(cur.ID, time.Second); err != nil {
						t.Fatal(err)
					}
					msg := callText(t, cs, "listen", map[string]any{"tickets": []string{ticket}})
					if !strings.Contains(msg, "received="+ticket) {
						t.Fatal(msg)
					}
					if _, _, err := child.assign(ctx, nil, childReq); err != nil {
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

func TestDirectLeafDispatchCollapsesToOneLevel(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("FAKE_CODEX_SCENARIO", "success")
	cfg := config.Default()
	cfg.JobsDir = filepath.Join(home, "jobs")
	cfg.MaxConcurrency = 4
	pol, _ := policy.New("", false)
	a := newApp(cfg, nil, pol)
	a.home = home
	a.route = "antigravity"
	a.duetCfg = DuetConfig{
		Providers: map[string]ProviderConfig{
			"codex-primary": {Backend: "codex", CLI: fakeCodex, MaxConcurrency: 4},
		},
		DefaultProvider: "codex-primary",
		CoordinatorKeep: 200,
	}
	a.hierarchy = &hierarchy{}
	mgr, e := jobs.New(cfg, &coordinator{base: &codex.ExecRunner{Bin: fakeCodex}, a: a})
	if e != nil {
		t.Fatal(e)
	}
	a.mgr = mgr
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer mgr.Shutdown(ctx)

	res, _, err := a.assign(ctx, nil, Assignment{
		Mode:   "verify",
		Scope:  "leaf",
		Cwd:    cwd,
		Prompt: "quick check",
	})
	if err != nil {
		t.Fatal(err)
	}
	txt := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(txt, "scope=leaf") {
		t.Fatalf("missing scope=leaf in response: %q", txt)
	}
	s, ok := mgr.Wait(ctx, "verify-1", 5*time.Second)
	// The fake worker's answer carries no verdict, so the gate holds it.
	if !ok || s.State != jobs.Held {
		t.Fatalf("leaf failed: %+v", s)
	}
	if _, hasTree := a.trees.Load(s.UID); hasTree {
		t.Fatal("direct leaf must not start a coordinator child server")
	}
	if _, _, err := a.assign(ctx, nil, Assignment{
		Mode:   "verify",
		Scope:  "leaf",
		Cwd:    cwd,
		Prompt: "resume attempt",
		Thread: "0199f3c2-0000-7000-8000-000000000001",
	}); err == nil {
		t.Fatal("leaf accepted thread resume")
	}
}

func TestContextFromInjectsPriorDelivery(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	other, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("FAKE_CODEX_SCENARIO", "sleep")
	t.Setenv("FAKE_CODEX_SLEEP_MS", "400")
	cfg := config.Default()
	cfg.JobsDir = filepath.Join(home, "jobs")
	cfg.MaxConcurrency = 4
	pol, _ := policy.New("", false)
	a := newApp(cfg, nil, pol)
	a.home = home
	a.route = "antigravity"
	a.duetCfg = DuetConfig{
		Providers:       map[string]ProviderConfig{"codex-primary": {Backend: "codex", CLI: fakeCodex, MaxConcurrency: 4}},
		DefaultProvider: "codex-primary",
		CoordinatorKeep: 200,
	}
	a.hierarchy = &hierarchy{}
	mgr, e := jobs.New(cfg, &coordinator{base: priorInjector{&codex.ExecRunner{Bin: fakeCodex}}, a: a})
	if e != nil {
		t.Fatal(e)
	}
	a.mgr = mgr
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer mgr.Shutdown(ctx)

	if _, _, e = a.assign(ctx, nil, Assignment{Mode: "scout", Scope: "coordinator", Cwd: cwd, Prompt: "x"}); e == nil {
		t.Fatal("scout coordinator accepted")
	}
	if _, _, e = a.assign(ctx, nil, Assignment{Mode: "scout", Cwd: cwd, Prompt: "scout-marker"}); e != nil {
		t.Fatal(e)
	}
	scout, _ := mgr.Snapshot("scout-1")
	if scout.Scope != "leaf" || scout.Sandbox != "read-only" {
		t.Fatalf("scout shape: %+v", scout)
	}
	ref := []Key{{Job: "scout-1", UID: scout.UID}}
	for name, q := range map[string]Assignment{
		"verify consumer":         {Mode: "verify", Scope: "leaf", Cwd: cwd, Prompt: "x", ContextFrom: ref, DependsOn: []string{"scout-1"}},
		"running without depends": {Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "x", ContextFrom: ref},
		"unknown job":             {Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "x", ContextFrom: []Key{{Job: "build-9", UID: scout.UID}}},
		"reused id":               {Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "x", ContextFrom: []Key{{Job: "scout-1", UID: "stale"}}, DependsOn: []string{"scout-1"}},
		"cwd mismatch":            {Mode: "build", Scope: "leaf", Cwd: other, Prompt: "x", ContextFrom: ref, DependsOn: []string{"scout-1"}},
		"writes outside cwd":      {Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "x", Writes: []string{"../elsewhere"}},
		"writes on verify":        {Mode: "verify", Scope: "leaf", Cwd: cwd, Prompt: "x", Writes: []string{"a"}},
		"bad effort":              {Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "x", Effort: "turbo"},
	} {
		if _, _, err := a.assign(ctx, nil, q); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// Dispatched while the scout still runs: the delivery is injected at start.
	// The build echoes its prompt, so switch the fake worker once the scout runs.
	for s, _ := mgr.Snapshot("scout-1"); s.State != jobs.Running; s, _ = mgr.Snapshot("scout-1") {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	t.Setenv("FAKE_CODEX_SCENARIO", "success")
	if _, _, e = a.assign(ctx, nil, Assignment{Mode: "build", Scope: "leaf", Cwd: cwd, Prompt: "build-marker", ContextFrom: ref, DependsOn: []string{"scout-1"}, Writes: []string{"pkg"}}); e != nil {
		t.Fatal(e)
	}
	s, ok := mgr.Wait(ctx, mgr.List(1, "")[0].ID, 5*time.Second)
	if !ok || s.State != jobs.Succeeded || s.Mode != "build" || len(s.Writes) != 1 || s.Writes[0] != "pkg" {
		t.Fatalf("build failed: %+v", s)
	}
	got, _ := os.ReadFile(s.Paths.Final)
	if !strings.Contains(string(got), "=== scout-1 mode=scout") || !strings.Contains(string(got), "slept") {
		t.Fatalf("prior delivery not injected at start: %q", got)
	}
}

func TestReceiptGates(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name  string
		mode  string
		body  string
		want  string
	}{
		{"verify_pass", "coordinator:verify", "【审计基线】abc123 无\n【红线核查】\n#1 不涉及：x\n#2 不涉及：x\n#3 涉及：跑了单测\n#4 不涉及：x\n#5 不涉及：x\n#6 不涉及：x\n#7 不涉及：x\n#8 不涉及：x\nVERDICT: PASS\n", " verdict=PASS"},
		{"verify_fail", "coordinator:verify", "【审计基线】abc123 无\n#1 不涉及：x\n#2 不涉及：x\n#3 涉及：跑了单测\n#4 不涉及：x\n#5 不涉及：x\n#6 不涉及：x\n#7 不涉及：x\n#8 不涉及：x\n【验收缺口】bug\n**VERDICT: FAIL**\n", " verdict=FAIL"},
		{"verify_incomplete", "coordinator:verify", "【审计基线】abc123 无\n#1 不涉及：x\n#2 不涉及：x\n#3 涉及：跑了单测\n#4 不涉及：x\n#5 不涉及：x\n#6 不涉及：x\n#7 不涉及：x\n#8 不涉及：x\n证据不足\nVERDICT: INCOMPLETE", " verdict=INCOMPLETE"},
		{"verify_missing", "coordinator:verify", "【审计基线】abc123 无\n#1 不涉及：x\n#2 不涉及：x\n#3 涉及：跑了单测\n#4 不涉及：x\n#5 不涉及：x\n#6 不涉及：x\n#7 不涉及：x\n#8 不涉及：x\n看起来没问题", " verdict=MISSING_VERDICT"},
		{"verify_skipped_redlines", "coordinator:verify", "【审计基线】abc123 无\n#1 不涉及：x\n- #2 涉及：y\n#4 不涉及：x\n#5 不涉及\n#6 不涉及\n#7 不涉及\n#8 不涉及\nVERDICT: PASS", " verdict=PASS redlines=MISSING#3"},
		{"build_need_approval", "build", "STATUS: NEED_APPROVAL\n需要新增防御检查\n#1 不涉及：x\n#2 不涉及：x\n#3 涉及：跑了单测\n#4 不涉及：x\n#5 不涉及：x\n#6 不涉及：x\n#7 不涉及：x\n#8 不涉及：x\n", " approval=NEED_APPROVAL"},
		{"build_partial_and_approval", "build", "STATUS: PARTIAL\nSTATUS: NEED_APPROVAL\n说明", " status=PARTIAL approval=NEED_APPROVAL"},
		{"build_clean", "build", "【完成】已改完\n【红线核查】\n#1 不涉及：x\n#2 不涉及：x\n#3 涉及：跑了单测\n#4 不涉及：x\n#5 不涉及：x\n#6 不涉及：x\n#7 不涉及：x\n#8 不涉及：x\n", ""},
		{"build_no_redlines", "build", "【完成】已改完", " redlines=MISSING#1,2,3,4,5,6,7,8"},
		{"scout_map", "scout", "【现场地图】a.go:Foo L10-40", ""},
		{"leaf_build_proof", "leaf:build", "【完成】x\n【验证】go test ./... 12 passed 0 failed 0 skipped\n【防御净增】+0/-0", ""},
		{"leaf_build_lazy", "leaf:build", "【完成】x\n【防御净增】+0/-0", " proof=MISSING:验证"},
		{"scout_no_map", "scout", "看了一圈", " map=MISSING"},
		{"leaf_verify_no_redlines", "leaf:verify", "【审计基线】abc123 无\n【发现】无\nVERDICT: PASS", " verdict=PASS"},
		{"verify_no_baseline", "leaf:verify", "【发现】无\nVERDICT: PASS", " verdict=PASS audit_base=MISSING"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".txt")
			if err := os.WriteFile(p, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			scope, mode, ok := strings.Cut(tc.mode, ":")
			if !ok {
				scope, mode = "", tc.mode
			}
			got := receiptFlags(jobs.Snapshot{
				State: jobs.Succeeded,
				Mode:  mode,
				Scope: scope,
				Paths: jobs.Paths{Dir: dir, Final: p},
			})
			if got != tc.want {
				t.Fatalf("receiptFlags = %q, want %q", got, tc.want)
			}
		})
	}
}
