package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buerka/codex-mcp/internal/output"
	"github.com/buerka/codex-mcp/internal/worker"
)

func TestChannelConfigValidationAndOrdering(t *testing.T) {
	home := t.TempDir()
	workerHome := filepath.Join(home, "claudeworker")
	if err := os.MkdirAll(workerHome, 0700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(home, "api-channel.json")
	if err := os.WriteFile(settingsPath, []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://api.example.com","ANTHROPIC_AUTH_TOKEN":"sk-test-1234567890abcdef"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	raw := `{
  "providers": {
    "claudeworker": {
      "backend": "claude",
      "cli": "/opt/claude",
      "home": ` + quoted(workerHome) + `,
      "model": "claude-opus-5-5",
      "effort": "high",
      "channels": [
        {"name": "official-pro", "max_concurrency": 2, "unset_env": ["ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"]},
        {"name": "paused", "max_concurrency": 10, "disabled": true},
        {"name": "backup-api", "max_concurrency": 50, "settings_file": ` + quoted(settingsPath) + `}
      ]
    }
  },
  "default_provider": "claudeworker"
}`
	if err := os.WriteFile(filepath.Join(home, "duet.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadDuetConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Providers["claudeworker"]
	if p.effectiveCapacity() != 52 {
		t.Fatalf("effectiveCapacity = %d, want 52", p.effectiveCapacity())
	}
	if cfg.totalCapacity() != 52 {
		t.Fatalf("totalCapacity = %d, want 52", cfg.totalCapacity())
	}
	active := p.activeChannels()
	if len(active) != 2 || active[0].Name != "official-pro" || active[1].Name != "backup-api" {
		t.Fatalf("activeChannels = %+v", active)
	}
	if active[0].CooldownSec != 300 || active[1].CooldownSec != 300 {
		t.Fatalf("default cooldown not applied: %+v", active)
	}
	if got := channelDoctorEndpoint(active[0]); got != "direct" {
		t.Fatalf("official endpoint = %q, want direct", got)
	}
	if got := channelDoctorEndpoint(active[1]); got != "api.example.com" {
		t.Fatalf("api endpoint = %q, want api.example.com", got)
	}

	invalidCases := []struct {
		name string
		json string
		want string
	}{
		{"bad_name", `{"providers":{"a":{"backend":"claude","channels":[{"name":"../bad"}]}},"default_provider":"a"}`, "invalid channel name"},
		{"dup_name", `{"providers":{"a":{"backend":"claude","channels":[{"name":"x"},{"name":"x"}]}},"default_provider":"a"}`, "duplicate channel"},
		{"all_disabled", `{"providers":{"a":{"backend":"claude","channels":[{"name":"x","disabled":true}]}},"default_provider":"a"}`, "at least one enabled"},
		{"bad_settings", `{"providers":{"a":{"backend":"claude","channels":[{"name":"x","settings_file":"rel.json"}]}},"default_provider":"a"}`, "absolute"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "duet.json"), []byte(tc.json), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := loadDuetConfig(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestChannelOverflowSpillsToLowerWeightChannel(t *testing.T) {
	home := t.TempDir()
	router := newChannelRouter(home)
	prov := ProviderConfig{
		Backend: "claude",
		Channels: []ChannelConfig{
			{Name: "official-pro", MaxConcurrency: 1, CooldownSec: 300},
			{Name: "omni-api", MaxConcurrency: 2, CooldownSec: 300},
		},
	}

	s1, ch1, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	if ch1.Name != "official-pro" {
		t.Fatalf("first slot = %q, want official-pro", ch1.Name)
	}

	s2, ch2, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if ch2.Name != "omni-api" {
		t.Fatalf("overflow slot = %q, want omni-api", ch2.Name)
	}

	s3, ch3, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if ch3.Name != "omni-api" {
		t.Fatalf("second overflow slot = %q, want omni-api", ch3.Name)
	}

	// All 1 + 2 = 3 slots held -> next reserve must report ErrSlotBusy.
	if _, _, err := reserveCh(router, "claudeworker", prov, ""); err == nil {
		t.Fatal("expected ErrSlotBusy when all channel slots full")
	}

	// Releasing official-pro slot returns priority to official-pro.
	s1.Close()
	s4, ch4, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s4.Close()
	if ch4.Name != "official-pro" {
		t.Fatalf("after release = %q, want official-pro", ch4.Name)
	}
}

type fakeChannelBackend struct {
	mu    sync.Mutex
	calls []worker.RunSpec
	fn    func(spec worker.RunSpec) (worker.RunResult, error)
}

func (f *fakeChannelBackend) Run(ctx context.Context, spec worker.RunSpec, hooks worker.Hooks) (worker.RunResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, spec)
	f.mu.Unlock()
	return f.fn(spec)
}

func TestChannelRateLimitCooldownAndAutomaticFailover(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	router := newChannelRouter(home)
	router.now = func() time.Time { return now }

	prov := ProviderConfig{
		Backend: "claude",
		Model:   "claude-opus-5-5",
		Channels: []ChannelConfig{
			{
				Name:           "official-pro",
				MaxConcurrency: 2,
				UnsetEnv:       []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"},
				CooldownSec:    300,
			},
			{
				Name:           "omni-api",
				MaxConcurrency: 50,
				Env:            map[string]string{"ANTHROPIC_BASE_URL": "https://api.example.com", "ANTHROPIC_AUTH_TOKEN": "sk-secret-token-1234567890"},
				CooldownSec:    300,
			},
		},
	}

	fake := &fakeChannelBackend{
		fn: func(spec worker.RunSpec) (worker.RunResult, error) {
			if spec.Env["ANTHROPIC_BASE_URL"] == "" {
				return worker.RunResult{ExitCode: 1, Failure: "HTTP 429: usage limit reached"}, nil
			}
			return worker.RunResult{ExitCode: 0, ThreadID: "sess-1", LastMessage: "ok"}, nil
		},
	}

	slot, ch, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Close()
	if ch.Name != "official-pro" {
		t.Fatalf("initial channel = %q, want official-pro", ch.Name)
	}

	choice := &channelChoice{}
	choice.set(pair{prov: "claudeworker", cfg: prov, ch: ch})
	runner := &failoverRunner{base: fixedBase(fake), router: router, workers: provWorkers("claudeworker", prov), choice: choice}

	res, err := runner.Run(context.Background(), worker.RunSpec{Model: "claude-opus-5-5"}, worker.Hooks{})
	if err != nil || res.ExitCode != 0 || res.ThreadID != "sess-1" {
		t.Fatalf("failover result = %+v, err = %v", res, err)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("calls = %d, want 2 (primary + backup)", len(fake.calls))
	}
	if fake.calls[0].Env["ANTHROPIC_BASE_URL"] != "" {
		t.Fatalf("first call should be direct, got env=%v", fake.calls[0].Env)
	}
	if fake.calls[1].Env["ANTHROPIC_BASE_URL"] != "https://api.example.com" {
		t.Fatalf("second call should use backup env, got env=%v", fake.calls[1].Env)
	}

	// Next reservation during cooldown must skip official-pro and go straight to omni-api.
	slot2, ch2, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	slot2.Close()
	if ch2.Name != "omni-api" {
		t.Fatalf("during cooldown got %q, want omni-api", ch2.Name)
	}

	// Cross-process router reading the same home must also observe the persisted cooldown.
	router2 := newChannelRouter(home)
	router2.now = func() time.Time { return now.Add(60 * time.Second) }
	slot3, ch3, err := reserveCh(router2, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	slot3.Close()
	if ch3.Name != "omni-api" {
		t.Fatalf("cross-process during cooldown got %q, want omni-api", ch3.Name)
	}

	// After cooldown expires, official-pro is primary again.
	now = now.Add(301 * time.Second)
	slot4, ch4, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	slot4.Close()
	if ch4.Name != "official-pro" {
		t.Fatalf("after cooldown expired got %q, want official-pro", ch4.Name)
	}
}

func TestChannelNonRateLimitErrorDoesNotFailover(t *testing.T) {
	home := t.TempDir()
	router := newChannelRouter(home)
	prov := ProviderConfig{
		Backend: "claude",
		Channels: []ChannelConfig{
			{Name: "official-pro", MaxConcurrency: 2, CooldownSec: 300},
			{Name: "omni-api", MaxConcurrency: 50, CooldownSec: 300},
		},
	}
	fake := &fakeChannelBackend{
		fn: func(spec worker.RunSpec) (worker.RunResult, error) {
			return worker.RunResult{ExitCode: 1, Failure: "unit tests failed"}, nil
		},
	}
	choice := &channelChoice{}
	choice.set(pair{prov: "claudeworker", cfg: prov, ch: prov.Channels[0]})
	runner := &failoverRunner{base: fixedBase(fake), router: router, workers: provWorkers("claudeworker", prov), choice: choice}

	res, err := runner.Run(context.Background(), worker.RunSpec{}, worker.Hooks{})
	if err != nil || res.ExitCode != 1 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("non-rate-limit error retried unexpectedly: %d calls", len(fake.calls))
	}
	// Primary must NOT be in cooldown.
	s, ch, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if ch.Name != "official-pro" {
		t.Fatalf("channel %q wrongly cooled down", ch.Name)
	}
}

func TestChannelStickyResume(t *testing.T) {
	home := t.TempDir()
	router := newChannelRouter(home)
	prov := ProviderConfig{
		Backend: "claude",
		Channels: []ChannelConfig{
			{Name: "official-pro", MaxConcurrency: 2, CooldownSec: 300},
			{Name: "omni-api", MaxConcurrency: 50, CooldownSec: 300},
		},
	}
	router.rememberSticky("thread-abc", "claudeworker__omni-api")

	s, ch, err := reserveCh(router, "claudeworker", prov, router.stickyChannel("thread-abc"))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if ch.Name != "omni-api" {
		t.Fatalf("sticky resume chose %q, want omni-api", ch.Name)
	}

	// If sticky channel enters cooldown, resume falls back to healthy official-pro.
	router.markCooldown(pair{prov: "claudeworker", cfg: prov, ch: prov.Channels[1]})
	s2, ch2, err := reserveCh(router, "claudeworker", prov, router.stickyChannel("thread-abc"))
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
	if ch2.Name != "official-pro" {
		t.Fatalf("cooling sticky channel did not fail over: got %q", ch2.Name)
	}
}

func TestMergeEnvAndRedactAnthropicToken(t *testing.T) {
	merged := worker.MergeEnv(
		[]string{"PATH=/usr/bin", "ANTHROPIC_BASE_URL=https://old.example", "ANTHROPIC_AUTH_TOKEN=sk-old"},
		[]string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"},
		map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/cw"},
	)
	joined := strings.Join(merged, "\n")
	if strings.Contains(joined, "ANTHROPIC_BASE_URL") || strings.Contains(joined, "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("unset_env failed to strip keys: %s", joined)
	}
	if !strings.Contains(joined, "CLAUDE_CONFIG_DIR=/tmp/cw") || !strings.Contains(joined, "PATH=/usr/bin") {
		t.Fatalf("unexpected merged env: %s", joined)
	}
	redacted := output.Redact("ANTHROPIC_AUTH_TOKEN=my-secret-token-value")
	if strings.Contains(redacted, "my-secret-token-value") {
		t.Fatalf("ANTHROPIC_AUTH_TOKEN not redacted: %s", redacted)
	}
}

func TestCCSwitchListAndImport(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required to seed test sqlite db")
	}
	home := t.TempDir()
	workerHome := filepath.Join(home, "claudeworker")
	if err := os.MkdirAll(workerHome, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(home, "cc-switch.db")
	seed := `import json, sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("CREATE TABLE providers (id TEXT, app_type TEXT, name TEXT, is_current INT, in_failover_queue INT, sort_index INT, settings_config TEXT)")
con.execute("INSERT INTO providers VALUES (?,?,?,?,?,?,?)", ("claude-official", "claude", "Claude Official", 1, 0, 0, json.dumps({"env": {}})))
con.execute("INSERT INTO providers VALUES (?,?,?,?,?,?,?)", ("default", "claude", "claudeworker", 0, 0, None, json.dumps({"env": {"ANTHROPIC_BASE_URL": "https://relay.example.com", "ANTHROPIC_AUTH_TOKEN": "sk-super-secret-value-1234567890"}})))
con.commit()
con.close()
`
	if out, err := exec.Command("python3", "-c", seed, dbPath).CombinedOutput(); err != nil {
		t.Fatalf("seed db: %v: %s", err, out)
	}

	rawCfg := `{
  "providers": {
    "claudeworker": {
      "backend": "claude",
      "cli": "/opt/claude",
      "home": ` + quoted(workerHome) + `,
      "model": "claude-opus-5-5",
      "effort": "high",
      "max_concurrency": 50
    }
  },
  "default_provider": "claudeworker",
  "modules": ["cc-switch"]
}`
	if err := os.WriteFile(filepath.Join(home, "duet.json"), []byte(rawCfg), 0600); err != nil {
		t.Fatal(err)
	}
	dcfg, err := loadDuetConfig(home)
	if err != nil {
		t.Fatal(err)
	}

	var listOut bytes.Buffer
	if err := runCCSwitchCLI(context.Background(), home, dcfg, []string{"list", "--app", "claude", "--db", dbPath}, &listOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listOut.String(), "claude-official") || !strings.Contains(listOut.String(), "relay.example.com") {
		t.Fatalf("unexpected list output: %s", listOut.String())
	}
	if strings.Contains(listOut.String(), "sk-super-secret") {
		t.Fatalf("list output leaked secret: %s", listOut.String())
	}

	// Dry-run must not modify duet.json.
	var dryOut bytes.Buffer
	if err := runCCSwitchCLI(context.Background(), home, dcfg, []string{"import", "claudeworker", "--db", dbPath}, &dryOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dryOut.String(), "DRY-RUN") || strings.Contains(dryOut.String(), "sk-super-secret") {
		t.Fatalf("unexpected dry-run output: %s", dryOut.String())
	}
	reloaded, err := loadDuetConfig(home)
	if err != nil || len(reloaded.Providers["claudeworker"].Channels) != 0 {
		t.Fatalf("dry-run modified duet.json: %+v, err=%v", reloaded.Providers["claudeworker"].Channels, err)
	}

	// --apply writes validated channels with descending weights and redacted stdout.
	var applyOut bytes.Buffer
	if err := runCCSwitchCLI(context.Background(), home, dcfg, []string{"import", "claudeworker", "--db", dbPath, "--apply"}, &applyOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(applyOut.String(), "APPLIED") || strings.Contains(applyOut.String(), "sk-super-secret") {
		t.Fatalf("unexpected apply output: %s", applyOut.String())
	}
	applied, err := loadDuetConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	chs := applied.Providers["claudeworker"].Channels
	if len(chs) != 2 {
		t.Fatalf("channels len = %d, want 2: %+v", len(chs), chs)
	}
	if chs[0].Name != "claude-official" || chs[0].MaxConcurrency != 2 || len(chs[0].UnsetEnv) == 0 {
		t.Fatalf("unexpected primary channel: %+v", chs[0])
	}
	if chs[1].Name != "claudeworker-api" || chs[1].MaxConcurrency != 50 || chs[1].Env["ANTHROPIC_BASE_URL"] != "https://relay.example.com" {
		t.Fatalf("unexpected backup channel: %+v", chs[1])
	}
	// Verify JSON on disk is valid and 0600.
	info, err := os.Stat(filepath.Join(home, "duet.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("duet.json mode = %v, err = %v", info.Mode(), err)
	}
	var raw map[string]any
	b, _ := os.ReadFile(filepath.Join(home, "duet.json"))
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
}

func startFakeConnectProxy(t *testing.T, statusLine string) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				_, _ = bufio.NewReader(conn).ReadString('\n')
				_, _ = conn.Write([]byte(statusLine + "\r\n\r\n"))
			}(c)
		}
	}()
	return "http://" + ln.Addr().String(), func() {
		_ = ln.Close()
		<-done
	}
}

func TestChannelFailClosedProxyGateAndLease(t *testing.T) {
	home := t.TempDir()
	leasePath := filepath.Join(home, "lease.json")
	proxyURL, stopProxy := startFakeConnectProxy(t, "HTTP/1.1 200 Connection established")
	defer stopProxy()

	prov := ProviderConfig{
		Backend: "claude",
		Model:   "claude-opus-5-5",
		Channels: []ChannelConfig{
			{
				Name:           "claude-official",
				MaxConcurrency: 3,
				RequireProxy:   proxyURL,
				ProxyLeaseFile: leasePath,
				ProxyProbeHost: "example.com:443",
				UnsetEnv:       []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"},
				CooldownSec:    300,
			},
			{
				Name:           "claude-trial-worker",
				MaxConcurrency: 25,
				Env:            map[string]string{"ANTHROPIC_BASE_URL": "https://relay.example.com"},
				CooldownSec:    300,
			},
		},
	}

	router := newChannelRouter(home)

	// 1. Proxy is listening, but lease.json is missing -> MUST fail closed and skip official!
	s1, ch1, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()
	if ch1.Name != "claude-trial-worker" {
		t.Fatalf("missing lease chose %q, want claude-trial-worker", ch1.Name)
	}

	// 2. Write valid lease with current live PID -> official becomes healthy and selected.
	leaseJSON := fmt.Sprintf(`{"pid": %d, "sshd_pid": %d}`, os.Getpid(), os.Getpid())
	if err := os.WriteFile(leasePath, []byte(leaseJSON), 0600); err != nil {
		t.Fatal(err)
	}
	s2, ch2, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
	if ch2.Name != "claude-official" {
		t.Fatalf("healthy tunnel+lease chose %q, want claude-official", ch2.Name)
	}

	// Verify applyChannelToSpec locks all proxy env vars & disables nonessential traffic.
	spec, err := applyChannelToSpec(worker.RunSpec{}, ch2)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		if spec.Env[k] != proxyURL {
			t.Fatalf("spec.Env[%s] = %q, want %q", k, spec.Env[k], proxyURL)
		}
	}
	if spec.Env["NO_PROXY"] != "127.0.0.1,localhost,::1" || spec.Env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" {
		t.Fatalf("unexpected proxy safety env: %+v", spec.Env)
	}

	// 3. Stop the proxy listener -> MUST fail closed and skip official immediately!
	stopProxy()
	s3, ch3, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	s3.Close()
	if ch3.Name != "claude-trial-worker" {
		t.Fatalf("closed tunnel chose %q, want claude-trial-worker", ch3.Name)
	}

	// 4. Proxy accepts TCP but returns HTTP 502 (SSH up, Mac Clash down) -> MUST fail closed!
	badProxy, stopBad := startFakeConnectProxy(t, "HTTP/1.1 502 Bad Gateway")
	defer stopBad()
	prov.Channels[0].RequireProxy = badProxy
	s4, ch4, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	s4.Close()
	if ch4.Name != "claude-trial-worker" {
		t.Fatalf("502 proxy chose %q, want claude-trial-worker", ch4.Name)
	}
}

func TestChannelMidRunProxyDropFailsOverToRelay(t *testing.T) {
	home := t.TempDir()
	router := newChannelRouter(home)
	tunnelUp := true
	router.probeFn = func(ch ChannelConfig) bool {
		if ch.RequireProxy == "" {
			return true
		}
		return tunnelUp
	}
	prov := ProviderConfig{
		Backend: "claude",
		Channels: []ChannelConfig{
			{Name: "claude-official", MaxConcurrency: 3, RequireProxy: "http://127.0.0.1:17891", CooldownSec: 300},
			{Name: "claude-trial-worker", MaxConcurrency: 25, Env: map[string]string{"ANTHROPIC_BASE_URL": "https://relay.example.com"}, CooldownSec: 300},
		},
	}
	fake := &fakeChannelBackend{
		fn: func(spec worker.RunSpec) (worker.RunResult, error) {
			if spec.Env["HTTPS_PROXY"] != "" {
				tunnelUp = false
				return worker.RunResult{ExitCode: 1, Failure: "connect ECONNREFUSED 127.0.0.1:17891"}, nil
			}
			return worker.RunResult{ExitCode: 0, ThreadID: "sess-relay", LastMessage: "ok"}, nil
		},
	}
	slot, ch, err := reserveCh(router, "claudeworker", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Close()
	choice := &channelChoice{}
	choice.set(pair{prov: "claudeworker", cfg: prov, ch: ch})
	runner := &failoverRunner{base: fixedBase(fake), router: router, workers: provWorkers("claudeworker", prov), choice: choice}

	res, err := runner.Run(context.Background(), worker.RunSpec{}, worker.Hooks{})
	if err != nil || res.ExitCode != 0 || res.ThreadID != "sess-relay" {
		t.Fatalf("mid-run proxy drop failover failed: res=%+v err=%v", res, err)
	}
	if len(fake.calls) != 2 || fake.calls[1].Env["HTTPS_PROXY"] != "" || fake.calls[1].Env["ANTHROPIC_BASE_URL"] != "https://relay.example.com" {
		t.Fatalf("unexpected failover calls: %+v", fake.calls)
	}
}

func TestChannelProxyConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string
	}{
		{"bad_proxy_scheme", `{"providers":{"a":{"backend":"claude","channels":[{"name":"p","require_proxy":"socks5://127.0.0.1:17891"}]}},"default_provider":"a"}`, "http(s)://host:port"},
		{"lease_without_proxy", `{"providers":{"a":{"backend":"claude","channels":[{"name":"p","proxy_lease_file":"/tmp/lease.json"}]}},"default_provider":"a"}`, "requires require_proxy"},
		{"rel_lease", `{"providers":{"a":{"backend":"claude","channels":[{"name":"p","require_proxy":"http://127.0.0.1:17891","proxy_lease_file":"lease.json"}]}},"default_provider":"a"}`, "must be absolute"},
		{"bad_probe_host", `{"providers":{"a":{"backend":"claude","channels":[{"name":"p","require_proxy":"http://127.0.0.1:17891","proxy_probe_host":"no-port"}]}},"default_provider":"a"}`, "host:port"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "duet.json"), []byte(tc.json), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := loadDuetConfig(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestChannelUpstreamUnavailableFailsOver(t *testing.T) {
	for _, failure := range []string{
		"unexpected status 503 Service Unavailable: Service temporarily unavailable, url: https://a.example/v1/responses",
		`HTTP 502 {"error":{"message":"Upstream service temporarily unavailable","type":"upstream_error"}}`,
	} {
		router := newChannelRouter(t.TempDir())
		prov := ProviderConfig{
			Backend: "codex",
			Channels: []ChannelConfig{
				{Name: "down", MaxConcurrency: 50, CooldownSec: 300, Env: map[string]string{"OPENAI_BASE_URL": "https://a.example/v1"}},
				{Name: "up", MaxConcurrency: 50, CooldownSec: 300, Env: map[string]string{"OPENAI_BASE_URL": "https://b.example/v1"}},
			},
		}
		fake := &fakeChannelBackend{fn: func(spec worker.RunSpec) (worker.RunResult, error) {
			if spec.Env["OPENAI_BASE_URL"] == "https://a.example/v1" {
				return worker.RunResult{ExitCode: 1, Failure: failure}, nil
			}
			return worker.RunResult{ExitCode: 0, LastMessage: "ok"}, nil
		}}
		choice := &channelChoice{}
		choice.set(pair{prov: "codexworker", cfg: prov, ch: prov.Channels[0]})
		runner := &failoverRunner{base: fixedBase(fake), router: router, workers: provWorkers("codexworker", prov), choice: choice}
		res, err := runner.Run(context.Background(), worker.RunSpec{}, worker.Hooks{})
		if err != nil || res.ExitCode != 0 || len(fake.calls) != 2 {
			t.Fatalf("%q: res=%+v err=%v calls=%d, want failover to the second pool", failure, res, err, len(fake.calls))
		}
		s, ch, err := reserveCh(router, "codexworker", prov, "")
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		if ch.Name != "up" {
			t.Fatalf("%q: next reservation = %q, want the down pool cooling", failure, ch.Name)
		}
	}
}

func provWorkers(name string, p ProviderConfig) []pair {
	return providerWorkers(name, p).expand(map[string]ProviderConfig{name: p})
}

func reserveCh(r *channelRouter, name string, p ProviderConfig, sticky string) (*os.File, ChannelConfig, error) {
	f, l, err := r.reserveWorker(provWorkers(name, p), sticky, nil)
	return f, l.ch, err
}

func fixedBase(r worker.Runner) func(string) worker.Runner {
	return func(string) worker.Runner { return r }
}
