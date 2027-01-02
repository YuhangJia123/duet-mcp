package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDuetConfigDefaultWhenMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_BIN", "/custom/codex")
	cfg, err := loadDuetConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultProvider != "default" {
		t.Fatalf("default_provider = %q", cfg.DefaultProvider)
	}
	p := cfg.Providers["default"]
	if p.Backend != "codex" || p.CLI != "/custom/codex" || p.MaxConcurrency != 4 {
		t.Fatalf("unexpected default provider: %+v", p)
	}
	if cfg.CoordinatorKeep != 200 || !cfg.moduleEnabled("handoff") {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadDuetConfigMultiProviderAndRouting(t *testing.T) {
	home := t.TempDir()
	poolA := filepath.Join(home, "pool-a")
	poolB := filepath.Join(home, "pool-b")
	if err := os.MkdirAll(poolA, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(poolB, 0700); err != nil {
		t.Fatal(err)
	}
	raw := `{
  "providers": {
    "codex-primary": {
      "backend": "codex",
      "cli": "/opt/codex",
      "home": ` + quoted(poolA) + `,
      "model": "gpt-primary",
      "max_concurrency": 50
    },
    "codex-audit": {
      "backend": "codex",
      "cli": "/opt/codex",
      "home": ` + quoted(poolB) + `,
      "model": "gpt-audit",
      "effort": "high",
      "max_concurrency": 16
    },
    "claude-coder": {
      "backend": "claude",
      "cli": "/opt/claude",
      "home": ` + quoted(poolA) + `,
      "model": "claude-opus",
      "effort": "high",
      "max_concurrency": 50
    }
  },
  "default_provider": "codex-primary",
  "overrides": {
    "build": [["claude-coder"]],
    "coordinator:verify": [["codex-audit"]],
    "coordinator": [["codex-primary"]]
  },
  "coordinator_keep": 120,
  "modules": ["workspace", "research"]
}`
	if err := os.WriteFile(filepath.Join(home, "duet.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadDuetConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.totalCapacity() != 116 {
		t.Fatalf("totalCapacity = %d, want 116", cfg.totalCapacity())
	}
	if cfg.CoordinatorKeep != 120 {
		t.Fatalf("coordinator_keep = %d", cfg.CoordinatorKeep)
	}
	if !cfg.moduleEnabled("workspace") || cfg.moduleEnabled("handoff") {
		t.Fatalf("module filter broken: %+v", cfg.Modules)
	}
	name, prov := cfg.resolveProvider("coordinator:verify", "coordinator")
	if name != "codex-audit" || prov.Home != poolB || prov.MaxConcurrency != 16 {
		t.Fatalf("resolved verify = %s %+v", name, prov)
	}
	name, prov = cfg.resolveProvider("leaf:build", "leaf", "build")
	if name != "claude-coder" || prov.Backend != "claude" || prov.Effort != "high" || prov.MaxConcurrency != 50 {
		t.Fatalf("resolved build leaf = %s %+v", name, prov)
	}
}

func TestLoadDuetConfigRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string
	}{
		{"empty_providers", `{"providers":{},"default_provider":"x"}`, "empty"},
		{"missing_default", `{"providers":{"a":{"backend":"codex"}}}`, "default_provider"},
		{"unknown_default", `{"providers":{"a":{"backend":"codex"}},"default_provider":"b"}`, "not found"},
		{"bad_pool_name", `{"providers":{"../x":{"backend":"codex"}},"default_provider":"../x"}`, "invalid provider name"},
		{"bad_backend", `{"providers":{"a":{"backend":"unknown"}},"default_provider":"a"}`, "unsupported backend"},
		{"bad_effort", `{"providers":{"a":{"backend":"claude","effort":"turbo"}},"default_provider":"a"}`, "invalid effort"},
		{"rel_home", `{"providers":{"a":{"backend":"codex","home":"rel/dir"}},"default_provider":"a"}`, "absolute"},
		{"missing_home", `{"providers":{"a":{"backend":"codex","home":"/nonexistent-duet-pool-xyz"}},"default_provider":"a"}`, "unavailable"},
		{"bad_concurrency", `{"providers":{"a":{"backend":"codex","max_concurrency":300}},"default_provider":"a"}`, "1..256"},
		{"bad_effort_key", `{"providers":{"a":{"backend":"codex"}},"default_provider":"a","effort":{"leaf:deploy":"low"}}`, "effort"},
		{"bad_effort_value", `{"providers":{"a":{"backend":"codex"}},"default_provider":"a","effort":{"scout":"turbo"}}`, "effort"},
		{"bad_max_turns", `{"providers":{"a":{"backend":"codex"}},"default_provider":"a","leaf_max_turns":-1}`, "leaf_max_turns"},
		{"bad_sandbox", `{"providers":{"a":{"backend":"codex","sandbox":"none"}},"default_provider":"a"}`, "sandbox must be"},
		{"bad_override", `{"providers":{"a":{"backend":"codex"}},"default_provider":"a","overrides":{"leaf":[["missing"]]}}`, "unknown provider"},
		{"string_override", `{"providers":{"a":{"backend":"codex"}},"default_provider":"a","overrides":{"leaf":["a"]}}`, "a worker is"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "duet.json"), []byte(tc.json), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := loadDuetConfig(home)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestEffortTable(t *testing.T) {
	var c DuetConfig
	for _, tc := range [][3]string{{"leaf", "scout", "medium"}, {"leaf", "build", "low"}, {"coordinator", "build", "medium"}, {"coordinator", "verify", "high"}, {"leaf", "verify", "high"}} {
		if got := c.effortFor(tc[0], tc[1]); got != tc[2] {
			t.Fatalf("default %s:%s = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
	c.Effort = map[string]string{"build": "high", "leaf:build": "low"}
	if c.effortFor("leaf", "build") != "low" || c.effortFor("coordinator", "build") != "high" || c.effortFor("leaf", "scout") != "" {
		t.Fatal("most specific key must win and missing roles stay unset")
	}
	if c.leafMaxTurns() != 40 {
		t.Fatal("default leaf_max_turns")
	}
	zero := 0
	if c.LeafMaxTurns = &zero; c.leafMaxTurns() != 0 {
		t.Fatal("leaf_max_turns 0 must disable the cap")
	}
}
