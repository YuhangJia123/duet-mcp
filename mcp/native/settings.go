package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/buerka/codex-mcp/internal/backends/claude"
	"github.com/buerka/codex-mcp/internal/backends/codex"
	"github.com/buerka/codex-mcp/internal/gpu"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
)

// ProviderConfig defines one CLI + isolated CC-Switch API pool in duet.json.
type ProviderConfig struct {
	Backend        string `json:"backend"`
	CLI            string `json:"cli,omitempty"`
	Home           string `json:"home,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	MaxConcurrency int    `json:"max_concurrency,omitempty"`
}

// DuetConfig is the single source of truth loaded from ~/.local/share/duet/duet.json.
type DuetConfig struct {
	Providers       map[string]ProviderConfig `json:"providers"`
	DefaultProvider string                    `json:"default_provider"`
	Overrides       map[string]string         `json:"overrides,omitempty"`
	CoordinatorKeep int                       `json:"coordinator_keep,omitempty"`
	Modules         []string                  `json:"modules,omitempty"`
	Conda           string                    `json:"conda,omitempty"`
	GPU             gpu.Config                `json:"gpu,omitempty"`
}

func defaultDuetConfig() DuetConfig {
	return DuetConfig{
		Providers: map[string]ProviderConfig{
			"default": {
				Backend:        "codex",
				CLI:            os.Getenv("CODEX_BIN"),
				MaxConcurrency: 4,
			},
		},
		DefaultProvider: "default",
		CoordinatorKeep: 200,
	}
}

func loadDuetConfig(home string) (DuetConfig, error) {
	path := filepath.Join(home, "duet.json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return defaultDuetConfig(), nil
	}
	if err != nil {
		return DuetConfig{}, err
	}
	var cfg DuetConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return DuetConfig{}, fmt.Errorf("parse duet.json: %w", err)
	}
	if err := cfg.normalizeAndValidate(); err != nil {
		return DuetConfig{}, err
	}
	return cfg, nil
}

func (c *DuetConfig) normalizeAndValidate() error {
	if len(c.Providers) == 0 {
		return fmt.Errorf("duet.json: providers must not be empty")
	}
	if c.DefaultProvider == "" {
		return fmt.Errorf("duet.json: default_provider is required")
	}
	if _, ok := c.Providers[c.DefaultProvider]; !ok {
		return fmt.Errorf("duet.json: default_provider %q not found in providers", c.DefaultProvider)
	}
	codexEnv := os.Getenv("CODEX_BIN")
	for name, p := range c.Providers {
		if !session.ValidPool(name) {
			return fmt.Errorf("duet.json: invalid provider name %q", name)
		}
		if p.Backend != "codex" && p.Backend != "claude" {
			return fmt.Errorf("duet.json: provider %q uses unsupported backend %q", name, p.Backend)
		}
		switch p.Effort {
		case "", "low", "medium", "high", "xhigh", "max":
		default:
			return fmt.Errorf("duet.json: provider %q has invalid effort %q", name, p.Effort)
		}
		if p.Home != "" {
			if !filepath.IsAbs(p.Home) {
				return fmt.Errorf("duet.json: provider %q home must be absolute", name)
			}
			if st, err := os.Stat(p.Home); err != nil || !st.IsDir() {
				return fmt.Errorf("duet.json: provider %q home unavailable: %s", name, p.Home)
			}
		}
		if p.MaxConcurrency == 0 {
			p.MaxConcurrency = 4
		}
		if p.MaxConcurrency < 1 || p.MaxConcurrency > 256 {
			return fmt.Errorf("duet.json: provider %q max_concurrency must be 1..256", name)
		}
		if p.CLI == "" && p.Backend == "codex" && codexEnv != "" {
			p.CLI = codexEnv
		}
		if p.CLI == "" && p.Backend == "claude" {
			if env := os.Getenv("CLAUDE_BIN"); env != "" {
				p.CLI = env
			}
		}
		c.Providers[name] = p
	}
	for key, target := range c.Overrides {
		if _, ok := c.Providers[target]; !ok {
			return fmt.Errorf("duet.json: override %q targets unknown provider %q", key, target)
		}
	}
	if c.CoordinatorKeep == 0 {
		c.CoordinatorKeep = 200
	}
	if c.CoordinatorKeep < 1 || c.CoordinatorKeep > 10000 {
		return fmt.Errorf("duet.json: coordinator_keep must be 1..10000")
	}
	return nil
}

func (c DuetConfig) resolveProvider(keys ...string) (string, ProviderConfig) {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if name, ok := c.Overrides[k]; ok {
			if p, exists := c.Providers[name]; exists {
				return name, p
			}
		}
	}
	if p, ok := c.Providers[c.DefaultProvider]; ok {
		return c.DefaultProvider, p
	}
	return "", ProviderConfig{}
}

func (c DuetConfig) moduleEnabled(name string) bool {
	if c.Modules == nil {
		return true
	}
	return slices.Contains(c.Modules, name)
}

func (c DuetConfig) totalCapacity() int {
	total := 0
	for _, p := range c.Providers {
		if p.MaxConcurrency > 0 {
			total += p.MaxConcurrency
		}
	}
	if total <= 0 {
		return 4
	}
	if total > 256 {
		return 256
	}
	return total
}

func (c DuetConfig) sortedProviderNames() []string {
	names := make([]string, 0, len(c.Providers))
	for name := range c.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func locateProviderCLI(p ProviderConfig) (string, error) {
	switch p.Backend {
	case "codex":
		return codex.Locate(p.CLI)
	case "claude":
		return claude.Locate(p.CLI)
	default:
		return "", fmt.Errorf("unsupported backend %q", p.Backend)
	}
}

func openBackend(p ProviderConfig) (worker.Backend, error) {
	switch p.Backend {
	case "codex":
		bin, err := codex.Locate(p.CLI)
		if err != nil {
			return nil, err
		}
		return &codex.ExecRunner{Bin: bin, Home: p.Home}, nil
	case "claude":
		bin, err := claude.Locate(p.CLI)
		if err != nil {
			return nil, err
		}
		return &claude.ExecRunner{Bin: bin, Home: p.Home}, nil
	default:
		return nil, fmt.Errorf("unsupported backend %q", p.Backend)
	}
}

func translateBackendHook(backend string, in io.Reader, out io.Writer, eval worker.HookHandler) error {
	if backend == "" {
		backend = "codex"
	}
	switch backend {
	case "codex":
		return codex.TranslateHook(in, out, eval)
	case "claude":
		return claude.TranslateHook(in, out, eval)
	default:
		return fmt.Errorf("unsupported hook backend %q", backend)
	}
}

func openBackends(cfg DuetConfig) (map[string]worker.Backend, error) {
	out := make(map[string]worker.Backend, len(cfg.Providers))
	for _, name := range cfg.sortedProviderNames() {
		b, err := openBackend(cfg.Providers[name])
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", name, err)
		}
		out[name] = b
	}
	return out, nil
}
