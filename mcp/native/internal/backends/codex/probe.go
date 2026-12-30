package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/buerka/codex-mcp/internal/worker"
)

// Probe verifies that the configured Codex CLI and model can complete a
// minimal read-only turn. No project data or user prompt is sent.
func (r *ExecRunner) Probe(ctx context.Context, spec worker.ProbeSpec) bool {
	if r.Bin == "" {
		return false
	}
	dir, err := os.MkdirTemp("", "duet-probe-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "final")
	args := []string{
		"-c", "mcp_servers={}",
		"-c", "features.multi_agent=false",
		"-c", "features.plugins=false",
		"exec", "--ephemeral", "--skip-git-repo-check", "-s", "read-only", "-o", out,
	}
	if spec.IgnoreUserConfig {
		args = append(args, "--ignore-user-config")
	}
	if spec.Model != "" {
		args = append(args, "-m", spec.Model)
	}
	cmd := exec.CommandContext(ctx, r.Bin, append(args, "-")...)
	cmd.Dir = dir
	if r.Home != "" {
		cmd.Env = append(os.Environ(), "CODEX_HOME="+r.Home)
	}
	cmd.Stdin = strings.NewReader("Reply only OK. Do not use tools.")
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil {
		return false
	}
	b, err := os.ReadFile(out)
	return err == nil && strings.TrimSpace(string(b)) == "OK"
}
