package main

import "testing"

// A client route override picks the provider for its whole job tree, above
// mode overrides; other clients keep the mode overrides.
func TestClientRouteOverrideOutranksMode(t *testing.T) {
	cfg := DuetConfig{
		DefaultProvider: "codex",
		Providers:       map[string]ProviderConfig{"codex": {}, "claude": {}},
		Overrides:       map[string]Workers{"build": {{Prov: "claude"}}, "claude": {{Prov: "codex"}}},
	}
	root := &App{route: "claude", duetCfg: cfg}
	child := &App{route: "child", duetCfg: cfg, hierarchy: &hierarchy{parent: root}}
	other := &App{route: "antigravity", duetCfg: cfg}
	for _, c := range []struct {
		a    *App
		want string
	}{{root, "codex"}, {child, "codex"}, {other, "claude"}} {
		if got, _, _ := c.a.providerFor("leaf", "build"); got != c.want {
			t.Errorf("route %s: provider %s, want %s", c.a.route, got, c.want)
		}
	}
	if !validRoute("claude") || !clientRoute("claude") {
		t.Fatal("claude must be a client route")
	}
}
