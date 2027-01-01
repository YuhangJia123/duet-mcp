package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/modules"
	"github.com/buerka/codex-mcp/internal/session"
)

type ccSwitchRow struct {
	ID              string `json:"id"`
	AppType         string `json:"app_type"`
	Name            string `json:"name"`
	IsCurrent       int    `json:"is_current"`
	InFailoverQueue int    `json:"in_failover_queue"`
	SortIndex       *int   `json:"sort_index"`
	SettingsConfig  string `json:"settings_config"`
}

func runCCSwitchCLI(ctx context.Context, home string, dcfg DuetConfig, args []string, out io.Writer) error {
	if !dcfg.moduleEnabled("cc-switch") {
		return fmt.Errorf("optional module disabled: cc-switch")
	}
	if len(args) == 0 {
		return modules.CCSwitch(out)
	}
	switch args[0] {
	case "list":
		return runCCSwitchList(ctx, args[1:], out)
	case "import":
		return runCCSwitchImport(ctx, home, dcfg, args[1:], out)
	default:
		return fmt.Errorf("usage: duet cc-switch [list [--app claude|codex] [--db PATH] | import <provider> [--app claude|codex] [--db PATH] [--only NAME,...] [--apply]]")
	}
}

func defaultCCSwitchDB() (string, error) {
	u, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(u, ".cc-switch", "cc-switch.db"), nil
}

func readCCSwitchRows(ctx context.Context, dbPath, appType string) ([]ccSwitchRow, error) {
	if dbPath == "" {
		var err error
		dbPath, err = defaultCCSwitchDB()
		if err != nil {
			return nil, err
		}
	}
	if st, err := os.Stat(dbPath); err != nil || st.IsDir() {
		return nil, fmt.Errorf("cc-switch database not found: %s", dbPath)
	}
	if appType != "" && appType != "claude" && appType != "codex" {
		return nil, fmt.Errorf("unsupported cc-switch app %q (expected claude or codex)", appType)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Prefer python3 stdlib sqlite3 (universal across macOS & Linux, read-only URI mode, zero CGO).
	if py, err := exec.LookPath("python3"); err == nil {
		script := `import json, pathlib, sqlite3, sys
db = pathlib.Path(sys.argv[1]).resolve()
app = sys.argv[2]
con = sqlite3.connect(db.as_uri() + "?mode=ro", uri=True, timeout=2.0)
con.row_factory = sqlite3.Row
if app:
    rows = con.execute("SELECT id, app_type, name, is_current, in_failover_queue, sort_index, settings_config FROM providers WHERE app_type=? ORDER BY is_current DESC, COALESCE(sort_index, 999999) ASC, id ASC", (app,)).fetchall()
else:
    rows = con.execute("SELECT id, app_type, name, is_current, in_failover_queue, sort_index, settings_config FROM providers WHERE app_type IN ('claude','codex') ORDER BY app_type ASC, is_current DESC, COALESCE(sort_index, 999999) ASC, id ASC").fetchall()
print(json.dumps([dict(r) for r in rows]))
`
		raw, err := exec.CommandContext(cctx, py, "-c", script, dbPath, appType).Output()
		if err != nil {
			return nil, fmt.Errorf("read cc-switch.db via python3: %w", err)
		}
		var rows []ccSwitchRow
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, fmt.Errorf("decode cc-switch rows: %w", err)
		}
		return rows, nil
	}

	// Fallback to sqlite3 CLI with -readonly -json.
	sqlBin, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, fmt.Errorf("neither python3 nor sqlite3 found to read %s", dbPath)
	}
	query := "SELECT id, app_type, name, is_current, in_failover_queue, sort_index, settings_config FROM providers WHERE app_type IN ('claude','codex') ORDER BY app_type ASC, is_current DESC, COALESCE(sort_index, 999999) ASC, id ASC;"
	if appType != "" {
		query = fmt.Sprintf("SELECT id, app_type, name, is_current, in_failover_queue, sort_index, settings_config FROM providers WHERE app_type='%s' ORDER BY is_current DESC, COALESCE(sort_index, 999999) ASC, id ASC;", appType)
	}
	raw, err := exec.CommandContext(cctx, sqlBin, "-readonly", "-json", dbPath, query).Output()
	if err != nil {
		return nil, fmt.Errorf("read cc-switch.db via sqlite3: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var rows []ccSwitchRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("decode cc-switch sqlite3 json: %w", err)
	}
	return rows, nil
}

func runCCSwitchList(ctx context.Context, args []string, out io.Writer) error {
	var appType, dbPath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--app":
			if i+1 >= len(args) {
				return fmt.Errorf("--app requires a value")
			}
			i++
			appType = args[i]
		case "--db":
			if i+1 >= len(args) {
				return fmt.Errorf("--db requires a value")
			}
			i++
			dbPath = args[i]
		default:
			return fmt.Errorf("unknown flag %q", args[i])
		}
	}
	rows, err := readCCSwitchRows(ctx, dbPath, appType)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		_, err = fmt.Fprintln(out, "(no cc-switch providers found)")
		return err
	}
	for _, r := range rows {
		ch, ok := ccSwitchRowToChannel(r, 50)
		endpoint := "unparsed"
		if ok {
			endpoint = channelDoctorEndpoint(ch)
		}
		cur := ""
		if r.IsCurrent != 0 {
			cur = " [current]"
		}
		_, _ = fmt.Fprintf(out, "app=%s id=%s name=%q endpoint=%s%s\n", r.AppType, r.ID, r.Name, endpoint, cur)
	}
	return nil
}

func runCCSwitchImport(ctx context.Context, home string, dcfg DuetConfig, args []string, out io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("usage: duet cc-switch import <provider> [--app claude|codex] [--db PATH] [--only NAME,...] [--apply]")
	}
	provName := args[0]
	prov, exists := dcfg.Providers[provName]
	if !exists {
		return fmt.Errorf("provider %q not found in duet.json", provName)
	}
	appType := prov.Backend
	var dbPath string
	var only []string
	var apply bool
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--only":
			if i+1 >= len(args) {
				return fmt.Errorf("--only requires cc-switch provider names")
			}
			i++
			only = strings.Split(args[i], ",")
		case "--app":
			if i+1 >= len(args) {
				return fmt.Errorf("--app requires a value")
			}
			i++
			appType = args[i]
		case "--db":
			if i+1 >= len(args) {
				return fmt.Errorf("--db requires a value")
			}
			i++
			dbPath = args[i]
		case "--apply":
			apply = true
		default:
			return fmt.Errorf("unknown flag %q", args[i])
		}
	}
	rows, err := readCCSwitchRows(ctx, dbPath, appType)
	if err != nil {
		return err
	}
	if only != nil {
		if rows, err = selectCCSwitchRows(rows, only); err != nil {
			return err
		}
	}
	channels := buildChannelsFromCCSwitch(provName, prov, rows)
	if len(channels) == 0 {
		return fmt.Errorf("no importable %s channels found in cc-switch", appType)
	}

	prov.Channels = channels
	dcfg.Providers[provName] = prov
	if err := dcfg.normalizeAndValidate(); err != nil {
		return err
	}

	mode := "DRY-RUN (pass --apply to write duet.json)"
	if apply {
		if err := saveDuetConfig(home, dcfg); err != nil {
			return err
		}
		mode = "APPLIED to " + filepath.Join(home, "duet.json")
	}
	_, _ = fmt.Fprintf(out, "cc-switch import -> provider=%s (%s): %s\n", provName, appType, mode)
	for i, ch := range dcfg.Providers[provName].Channels {
		_, _ = fmt.Fprintf(out, "  channel[%d]=%s max_concurrency=%d endpoint=%s cooldown=%ds\n",
			i+1, ch.Name, ch.MaxConcurrency, channelDoctorEndpoint(ch), ch.CooldownSec)
	}
	return nil
}

func saveDuetConfig(home string, cfg DuetConfig) error {
	path := filepath.Join(home, "duet.json")
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(home, "duet.json.*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

var nonPoolChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeChannelName(provName, raw string, used map[string]bool) string {
	maxLen := 48 - len(provName) - 2
	if maxLen < 4 {
		maxLen = 4
	}
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonPoolChars.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if s == "" || !session.ValidPool(s) {
		s = "ch"
	}
	if len(s) > maxLen {
		s = strings.TrimRight(s[:maxLen], "-._")
		if s == "" {
			s = "ch"
		}
	}
	candidate := s
	for idx := 2; used[candidate] || !session.ValidPool(provName+"__"+candidate); idx++ {
		suffix := fmt.Sprintf("-%d", idx)
		prefix := s
		if len(prefix)+len(suffix) > maxLen {
			prefix = strings.TrimRight(prefix[:maxLen-len(suffix)], "-._")
		}
		candidate = prefix + suffix
	}
	used[candidate] = true
	return candidate
}

var tomlBaseURLRe = regexp.MustCompile(`(?m)^\s*base_url\s*=\s*"([^"]+)"`)

func ccSwitchRowToChannel(r ccSwitchRow, apiConcurrency int) (ChannelConfig, bool) {
	if apiConcurrency <= 0 {
		apiConcurrency = 50
	}
	switch r.AppType {
	case "claude":
		var parsed struct {
			Env map[string]any `json:"env"`
		}
		if strings.TrimSpace(r.SettingsConfig) != "" {
			if err := json.Unmarshal([]byte(r.SettingsConfig), &parsed); err != nil {
				return ChannelConfig{}, false
			}
		}
		env := make(map[string]string)
		for k, v := range parsed.Env {
			if s, ok := v.(string); ok && s != "" {
				env[k] = s
			}
		}
		hasCustomCred := env["ANTHROPIC_BASE_URL"] != "" || env["ANTHROPIC_AUTH_TOKEN"] != "" || env["ANTHROPIC_API_KEY"] != ""
		if r.ID == "claude-official" || !hasCustomCred {
			return ChannelConfig{
				MaxConcurrency: 2,
				UnsetEnv:       []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"},
				CooldownSec:    300,
			}, true
		}
		return ChannelConfig{
			MaxConcurrency: apiConcurrency,
			Env:            env,
			CooldownSec:    300,
		}, true

	case "codex":
		var parsed struct {
			Auth   map[string]any `json:"auth"`
			Config string         `json:"config"`
		}
		if strings.TrimSpace(r.SettingsConfig) != "" {
			if err := json.Unmarshal([]byte(r.SettingsConfig), &parsed); err != nil {
				return ChannelConfig{}, false
			}
		}
		env := make(map[string]string)
		if key, ok := parsed.Auth["OPENAI_API_KEY"].(string); ok && key != "" {
			env["OPENAI_API_KEY"] = key
		}
		if m := tomlBaseURLRe.FindStringSubmatch(parsed.Config); len(m) == 2 && m[1] != "" {
			env["OPENAI_BASE_URL"] = m[1]
		}
		if r.ID == "codex-official" || len(env) == 0 {
			return ChannelConfig{
				MaxConcurrency: 4,
				UnsetEnv:       []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"},
				CooldownSec:    300,
			}, true
		}
		return ChannelConfig{
			MaxConcurrency: apiConcurrency,
			Env:            env,
			CooldownSec:    300,
		}, true
	default:
		return ChannelConfig{}, false
	}
}

func buildChannelsFromCCSwitch(provName string, prov ProviderConfig, rows []ccSwitchRow) []ChannelConfig {
	apiCap := prov.MaxConcurrency
	if apiCap <= 2 {
		apiCap = 50
	}
	used := make(map[string]bool)
	out := make([]ChannelConfig, 0, len(rows))
	for _, r := range rows {
		ch, ok := ccSwitchRowToChannel(r, apiCap)
		if !ok {
			continue
		}
		label := r.Name
		if label == "" {
			label = r.ID
		}
		if r.ID == "claude-official" || r.ID == "codex-official" {
			label = r.ID
		} else if strings.EqualFold(label, provName) {
			label = provName + "-api"
		}
		ch.Name = sanitizeChannelName(provName, label, used)
		out = append(out, ch)
	}
	return out
}

// selectCCSwitchRows keeps the named cc-switch providers in the given order, so
// channel priority follows the user's list. An unknown name is an error.
func selectCCSwitchRows(rows []ccSwitchRow, names []string) ([]ccSwitchRow, error) {
	out := make([]ccSwitchRow, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		found := false
		for _, r := range rows {
			if r.Name == name {
				out = append(out, r)
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("cc-switch provider %q not found", name)
		}
	}
	return out, nil
}
