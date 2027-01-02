package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/buerka/codex-mcp/internal/worker"
)

func laneProviders() map[string]ProviderConfig {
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

func TestLanesJSONAndValidate(t *testing.T) {
	var c struct{ Overrides map[string]Lanes }
	if err := json.Unmarshal([]byte(`{"Overrides":{"verify":["codexworker"],"build":["claudeworker/claude-official","codexworker"]}}`), &c); err != nil {
		t.Fatal(err)
	}
	if got := c.Overrides["build"]; len(got) != 2 || got[0] != "claudeworker/claude-official" {
		t.Fatalf("lanes = %v", got)
	}
	if b, _ := json.Marshal(c.Overrides["verify"]); string(b) != `["codexworker"]` {
		t.Fatalf("lanes marshal as %s", b)
	}
	if err := json.Unmarshal([]byte(`{"Overrides":{"verify":"codexworker"}}`), &c); err == nil {
		t.Fatal("a bare string override must be rejected")
	}
	for spec, want := range map[string]string{"nope": "unknown provider", "claudeworker/nope": "no channel"} {
		if err := (Lanes{spec}).validate(laneProviders()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", spec, err, want)
		}
	}
}

func TestLanesExpand(t *testing.T) {
	got := Lanes{"claudeworker/claude-official", "codexworker", "plain", "claudeworker/claude-official"}.expand(laneProviders())
	var keys []string
	for _, l := range got {
		keys = append(keys, l.key())
	}
	want := "claudeworker__claude-official,codexworker__api,plain"
	if strings.Join(keys, ",") != want {
		t.Fatalf("lanes = %v, want %s", keys, want)
	}
	if got[2].limit() != 7 {
		t.Fatalf("plain lane limit = %d, want the provider's 7", got[2].limit())
	}
}

// A build lane list of [claude official, codexworker]: a rate-limited Claude
// run moves to the Codex worker with Codex's model, effort and channel.
func TestLaneFailoverAcrossWorkers(t *testing.T) {
	provs := laneProviders()
	lanes := Lanes{"claudeworker/claude-official", "codexworker"}.expand(provs)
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
	slot, l, err := router.reserveLane(lanes, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Close()
	choice := &channelChoice{}
	choice.set(l)
	r := &laneRunner{base: base, router: router, lanes: lanes, choice: choice}
	if res, err := r.Run(context.Background(), worker.RunSpec{}, worker.Hooks{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if strings.Join(calls, ",") != "claudeworker:claude-opus-5-5,codexworker:gpt-6.3-astra" {
		t.Fatalf("calls = %v", calls)
	}
	if last.Effort != "high" || last.Env["OPENAI_BASE_URL"] != "https://codex.example/v1" {
		t.Fatalf("codex lane spec: effort=%q env=%v", last.Effort, last.Env)
	}
	if s, next, _ := router.reserveLane(lanes, "", nil); next.key() != "codexworker__api" {
		t.Fatalf("cooling Claude lane still first: %s", next.key())
	} else {
		s.Close()
	}
	// A resumed thread stays on the worker that owns it.
	if got := sameWorker(lanes, router.stickyChannel("t-1")); len(got) != 1 || got[0].prov != "codexworker" {
		t.Fatalf("resume lanes = %v", got)
	}
}

type runnerFunc func(worker.RunSpec) (worker.RunResult, error)

func (f runnerFunc) Run(_ context.Context, spec worker.RunSpec, _ worker.Hooks) (worker.RunResult, error) {
	return f(spec)
}
