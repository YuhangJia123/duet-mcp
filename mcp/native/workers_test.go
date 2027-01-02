package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/buerka/codex-mcp/internal/worker"
)

func testProviders() map[string]ProviderConfig {
	return map[string]ProviderConfig{
		"claudeworker": {Backend: "claude", Model: "claude-opus-5-5", Channels: []ChannelConfig{
			{Name: "claude-official", MaxConcurrency: 3, CooldownSec: 300},
			{Name: "relay", MaxConcurrency: 25, CooldownSec: 300, Env: map[string]string{"ANTHROPIC_BASE_URL": "https://relay.example"}},
		}},
		"codexworker": {Backend: "codex", Model: "gpt-6.3-astra", Effort: "high", Channels: []ChannelConfig{
			{Name: "api", MaxConcurrency: 50, CooldownSec: 300, Env: map[string]string{"OPENAI_BASE_URL": "https://codex.example/v1"}},
		}},
		"plain": {Backend: "codex", MaxConcurrency: 7},
	}
}

func TestWorkersJSONAndValidate(t *testing.T) {
	var c struct{ Overrides map[string]Workers }
	if err := json.Unmarshal([]byte(`{"Overrides":{"build":[["claudeworker","claude-official"],["plain"]]}}`), &c); err != nil {
		t.Fatal(err)
	}
	if got := c.Overrides["build"]; len(got) != 2 || got[0] != (WorkerRef{"claudeworker", "claude-official"}) || got[1] != (WorkerRef{Prov: "plain"}) {
		t.Fatalf("workers = %v", got)
	}
	if b, _ := json.Marshal(c.Overrides["build"]); string(b) != `[["claudeworker","claude-official"],["plain"]]` {
		t.Fatalf("workers marshal as %s", b)
	}
	for _, bad := range []string{`"codexworker"`, `["codexworker"]`, `["codexworker/api"]`, `[["a","b","c"]]`} {
		var w Workers
		if err := json.Unmarshal([]byte(bad), &w); err == nil && w.validate(testProviders()) == nil {
			t.Errorf("%s must be rejected", bad)
		}
	}
	for _, tc := range []struct {
		w    WorkerRef
		want string
	}{
		{WorkerRef{Prov: "nope"}, "unknown provider"},
		{WorkerRef{"claudeworker", "nope"}, "no channel"},
		{WorkerRef{Prov: "codexworker"}, "has channels"},
		{WorkerRef{"plain", "x"}, "has no channels"},
	} {
		if err := (Workers{tc.w}).validate(testProviders()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.w, err, tc.want)
		}
	}
}

func TestWorkersExpand(t *testing.T) {
	got := Workers{{"claudeworker", "claude-official"}, {"codexworker", "api"}, {Prov: "plain"}, {"claudeworker", "claude-official"}}.expand(testProviders())
	var keys []string
	for _, l := range got {
		keys = append(keys, l.key())
	}
	want := "claudeworker__claude-official,codexworker__api,plain"
	if strings.Join(keys, ",") != want {
		t.Fatalf("workers = %v, want %s", keys, want)
	}
	if got[2].limit() != 7 {
		t.Fatalf("plain worker limit = %d, want the provider's 7", got[2].limit())
	}
}

// A build worker list of [claude official, codexworker]: a rate-limited Claude
// run moves to the Codex worker with Codex's model, effort and channel.
func TestWorkerFailoverAcrossWorkers(t *testing.T) {
	provs := testProviders()
	workers := Workers{{"claudeworker", "claude-official"}, {"codexworker", "api"}}.expand(provs)
	var calls []string
	var last worker.RunSpec
	base := func(prov string) worker.Runner {
		return runnerFunc(func(spec worker.RunSpec) (worker.RunResult, error) {
			calls = append(calls, prov+":"+spec.Model)
			last = spec
			if prov == "claudeworker" {
				return worker.RunResult{ExitCode: 1, Failure: "HTTP 429: usage limit reached"}, nil
			}
			return worker.RunResult{ExitCode: 0, ThreadID: "t-1"}, nil
		})
	}
	router := newChannelRouter(t.TempDir())
	slot, l, err := router.reserveWorker(workers, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Close()
	choice := &channelChoice{}
	choice.set(l)
	r := &failoverRunner{base: base, router: router, workers: workers, choice: choice}
	if res, err := r.Run(context.Background(), worker.RunSpec{}, worker.Hooks{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if strings.Join(calls, ",") != "claudeworker:claude-opus-5-5,codexworker:gpt-6.3-astra" {
		t.Fatalf("calls = %v", calls)
	}
	if last.Effort != "high" || last.Env["OPENAI_BASE_URL"] != "https://codex.example/v1" {
		t.Fatalf("codex worker spec: effort=%q env=%v", last.Effort, last.Env)
	}
	if s, next, _ := router.reserveWorker(workers, "", nil); next.key() != "codexworker__api" {
		t.Fatalf("cooling Claude pair still first: %s", next.key())
	} else {
		s.Close()
	}
	// A resumed thread stays on the worker that owns it.
	if got := sameProvider(workers, router.stickyChannel("t-1")); len(got) != 1 || got[0].prov != "codexworker" {
		t.Fatalf("resume workers = %v", got)
	}
}

type runnerFunc func(worker.RunSpec) (worker.RunResult, error)

func (f runnerFunc) Run(_ context.Context, spec worker.RunSpec, _ worker.Hooks) (worker.RunResult, error) {
	return f(spec)
}
