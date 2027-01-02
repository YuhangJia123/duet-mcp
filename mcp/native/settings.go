package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/buerka/codex-mcp/internal/backends/claude"
	"github.com/buerka/codex-mcp/internal/backends/codex"
	"github.com/buerka/codex-mcp/internal/gpu"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
)

// ChannelConfig defines one upstream route/credential channel attached to a
// worker provider. Channels decouple credentials and concurrency limits from
// the worker identity (Home/sessions) and are tried sequentially in array order.
type ChannelConfig struct {
	Name           string            `json:"name"`
	MaxConcurrency int               `json:"max_concurrency,omitempty"`
	Model          string            `json:"model,omitempty"`
	Effort         string            `json:"effort,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	UnsetEnv       []string          `json:"unset_env,omitempty"`
	SettingsFile   string            `json:"settings_file,omitempty"`
	RequireProxy   string            `json:"require_proxy,omitempty"`
	ProxyLeaseFile string            `json:"proxy_lease_file,omitempty"`
	ProxyProbeHost string            `json:"proxy_probe_host,omitempty"`
	CooldownSec    int               `json:"cooldown_sec,omitempty"`
	Disabled       bool              `json:"disabled,omitempty"`
}

// ProviderConfig defines one CLI worker identity and its optional upstream channels in duet.json.
type ProviderConfig struct {
	Backend        string          `json:"backend"`
	CLI            string          `json:"cli,omitempty"`
	Home           string          `json:"home,omitempty"`
	Model          string          `json:"model,omitempty"`
	Effort         string          `json:"effort,omitempty"`
	MaxConcurrency int             `json:"max_concurrency,omitempty"`
	Channels       []ChannelConfig `json:"channels,omitempty"`
	// Sandbox "off" runs the CLI without its OS sandbox (hosts where it cannot
	// start); read-only work is then held by permissions and the git guard.
	Sandbox string `json:"sandbox,omitempty"`
}

// DuetConfig is the single source of truth loaded from ~/.local/share/duet/duet.json.
type DuetConfig struct {
	Providers       map[string]ProviderConfig `json:"providers"`
	DefaultProvider string                    `json:"default_provider"`
	Overrides       map[string]Workers        `json:"overrides,omitempty"`
	CoordinatorKeep int                       `json:"coordinator_keep,omitempty"`
	// Effort sets reasoning effort by role, apart from which worker runs it.
	// Keys: "scope:mode", "scope" or "mode"; the most specific match wins.
	// Absent means defaultEffort; {} leaves effort to providers and CLIs.
	Effort map[string]string `json:"effort,omitempty"`
	// LeafMaxTurns caps tool turns of Claude leaf runs. Absent means 40; 0 means no cap.
	LeafMaxTurns *int       `json:"leaf_max_turns,omitempty"`
	Modules      []string   `json:"modules,omitempty"`
	Conda        string     `json:"conda,omitempty"`
	GPU          gpu.Config `json:"gpu,omitempty"`
}

var defaultEffort = map[string]string{"scout": "medium", "leaf:build": "low", "coordinator:build": "medium", "verify": "high"}

const defaultLeafMaxTurns = 40

func validEffort(v string) bool {
	switch v {
	case "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// effortFor returns the role effort for scope and mode, or "" when unset.
func (c DuetConfig) effortFor(scope, mode string) string {
	table := c.Effort
	if table == nil {
		table = defaultEffort
	}
	for _, k := range []string{scope + ":" + mode, scope, mode} {
		if v, ok := table[k]; ok {
			return v
		}
	}
	return ""
}

func (c DuetConfig) leafMaxTurns() int {
	if c.LeafMaxTurns == nil {
		return defaultLeafMaxTurns
	}
	return *c.LeafMaxTurns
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
		if len(p.Channels) > 0 {
			seenCh := make(map[string]struct{}, len(p.Channels))
			enabled := 0
			for i := range p.Channels {
				ch := &p.Channels[i]
				if !session.ValidPool(ch.Name) {
					return fmt.Errorf("duet.json: provider %q has invalid channel name %q", name, ch.Name)
				}
				if _, dup := seenCh[ch.Name]; dup {
					return fmt.Errorf("duet.json: provider %q has duplicate channel %q", name, ch.Name)
				}
				seenCh[ch.Name] = struct{}{}
				if !session.ValidPool(ch.poolKey(name)) {
					return fmt.Errorf("duet.json: provider %q channel %q combined pool name exceeds 48 chars", name, ch.Name)
				}
				if ch.MaxConcurrency == 0 {
					ch.MaxConcurrency = p.MaxConcurrency
				}
				if ch.MaxConcurrency < 1 || ch.MaxConcurrency > 256 {
					return fmt.Errorf("duet.json: provider %q channel %q max_concurrency must be 1..256", name, ch.Name)
				}
				switch ch.Effort {
				case "", "low", "medium", "high", "xhigh", "max":
				default:
					return fmt.Errorf("duet.json: provider %q channel %q has invalid effort %q", name, ch.Name, ch.Effort)
				}
				if ch.SettingsFile != "" {
					if !filepath.IsAbs(ch.SettingsFile) {
						return fmt.Errorf("duet.json: provider %q channel %q settings_file must be absolute", name, ch.Name)
					}
					if st, err := os.Stat(ch.SettingsFile); err != nil || st.IsDir() {
						return fmt.Errorf("duet.json: provider %q channel %q settings_file unavailable: %s", name, ch.Name, ch.SettingsFile)
					}
				}
				if ch.RequireProxy != "" {
					u, err := url.Parse(ch.RequireProxy)
					if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Port() == "" {
						return fmt.Errorf("duet.json: provider %q channel %q require_proxy must be http(s)://host:port", name, ch.Name)
					}
				}
				if ch.ProxyLeaseFile != "" {
					if ch.RequireProxy == "" {
						return fmt.Errorf("duet.json: provider %q channel %q proxy_lease_file requires require_proxy", name, ch.Name)
					}
					if !filepath.IsAbs(ch.ProxyLeaseFile) {
						return fmt.Errorf("duet.json: provider %q channel %q proxy_lease_file must be absolute", name, ch.Name)
					}
				}
				if ch.ProxyProbeHost != "" {
					if ch.RequireProxy == "" {
						return fmt.Errorf("duet.json: provider %q channel %q proxy_probe_host requires require_proxy", name, ch.Name)
					}
					host, port, err := net.SplitHostPort(strings.TrimSpace(ch.ProxyProbeHost))
					if err != nil || host == "" || port == "" {
						return fmt.Errorf("duet.json: provider %q channel %q proxy_probe_host must be host:port", name, ch.Name)
					}
				}
				if ch.CooldownSec < 0 || ch.CooldownSec > 86400 {
					return fmt.Errorf("duet.json: provider %q channel %q cooldown_sec must be 0..86400", name, ch.Name)
				}
				if ch.CooldownSec == 0 {
					ch.CooldownSec = 300
				}
				if !ch.Disabled {
					enabled++
				}
			}
			if enabled == 0 {
				return fmt.Errorf("duet.json: provider %q must have at least one enabled channel", name)
			}
		}
		if p.CLI == "" && p.Backend == "codex" && codexEnv != "" {
			p.CLI = codexEnv
		}
		if p.CLI == "" && p.Backend == "claude" {
			if env := os.Getenv("CLAUDE_BIN"); env != "" {
				p.CLI = env
			}
		}
		if p.Sandbox != "" && p.Sandbox != "off" {
			return fmt.Errorf("duet.json: provider %q sandbox must be \"off\" or omitted", name)
		}
		c.Providers[name] = p
	}
	for key, workers := range c.Overrides {
		if err := workers.validate(c.Providers); err != nil {
			return fmt.Errorf("duet.json: override %q: %w", key, err)
		}
	}
	for key, v := range c.Effort {
		scope, mode, pair := strings.Cut(key, ":")
		if !pair {
			scope, mode = "", key
			if key == "coordinator" || key == "leaf" {
				scope, mode = key, ""
			}
		}
		if scope != "" && scope != "coordinator" && scope != "leaf" || mode != "" && mode != "build" && mode != "verify" && mode != "scout" || !validEffort(v) {
			return fmt.Errorf("duet.json: effort %q=%q: key is mode, scope or scope:mode; value low|medium|high|xhigh|max", key, v)
		}
	}
	if c.LeafMaxTurns != nil && *c.LeafMaxTurns < 0 {
		return fmt.Errorf("duet.json: leaf_max_turns must be >= 0")
	}
	if c.CoordinatorKeep == 0 {
		c.CoordinatorKeep = 200
	}
	if c.CoordinatorKeep < 1 || c.CoordinatorKeep > 10000 {
		return fmt.Errorf("duet.json: coordinator_keep must be 1..10000")
	}
	return nil
}

// resolveWorkers returns the workers of the first override key present, else the
// default provider's.
func (c DuetConfig) resolveWorkers(keys ...string) []pair {
	for _, k := range keys {
		if workers, ok := c.Overrides[k]; ok && k != "" {
			return workers.expand(c.Providers)
		}
	}
	if p, ok := c.Providers[c.DefaultProvider]; ok {
		return providerWorkers(c.DefaultProvider, p).expand(c.Providers)
	}
	return nil
}

// resolveProvider returns the provider of the first worker, the one whose
// model and effort a job starts from.
func (c DuetConfig) resolveProvider(keys ...string) (string, ProviderConfig) {
	for _, k := range keys {
		if workers, ok := c.Overrides[k]; ok && k != "" {
			return workers[0].Prov, c.Providers[workers[0].Prov]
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

func (ch ChannelConfig) poolKey(provider string) string {
	return provider + "__" + ch.Name
}

func (p ProviderConfig) activeChannels() []ChannelConfig {
	if len(p.Channels) == 0 {
		return nil
	}
	out := make([]ChannelConfig, 0, len(p.Channels))
	for _, ch := range p.Channels {
		if !ch.Disabled {
			out = append(out, ch)
		}
	}
	return out
}

func (p ProviderConfig) effectiveCapacity() int {
	if len(p.Channels) == 0 {
		if p.MaxConcurrency > 0 {
			return p.MaxConcurrency
		}
		return 4
	}
	total := 0
	for _, ch := range p.Channels {
		if !ch.Disabled && ch.MaxConcurrency > 0 {
			total += ch.MaxConcurrency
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

func (c DuetConfig) totalCapacity() int {
	total := 0
	for _, p := range c.Providers {
		total += p.effectiveCapacity()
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
