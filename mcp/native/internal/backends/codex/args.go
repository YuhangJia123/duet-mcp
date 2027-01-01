package codex

import (
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/buerka/codex-mcp/internal/worker"
)

func quoteJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// BuildManagedFlags translates CLI-agnostic RunSpec policy fields (isolation,
// instructions, mounted MCP servers, lifecycle hooks and reasoning effort)
// into deterministic Codex `-c` overrides.
func BuildManagedFlags(spec worker.RunSpec, hookBin string) []string {
	var flags []string
	if spec.Managed {
		flags = append(flags,
			"-c", "features.multi_agent=false",
			"-c", "features.plugins=false",
			"-c", "mcp_servers={}",
		)
	}
	for _, srv := range spec.MCPServers {
		prefix := "mcp_servers." + srv.Name + "."
		flags = append(flags, "-c", prefix+"command="+quoteJSON(srv.Command))
		if len(srv.Args) > 0 {
			flags = append(flags, "-c", prefix+"args="+quoteJSON(srv.Args))
		}
		if srv.Enabled {
			flags = append(flags, "-c", prefix+"enabled=true")
		}
		if srv.ToolTimeoutSec > 0 {
			flags = append(flags, "-c", fmt.Sprintf("%stool_timeout_sec=%d", prefix, srv.ToolTimeoutSec))
		}
		if len(srv.Env) > 0 {
			keys := make([]string, 0, len(srv.Env))
			for k := range srv.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				flags = append(flags, "-c", prefix+"env."+k+"="+quoteJSON(srv.Env[k]))
			}
		}
	}
	if spec.Instructions != "" {
		flags = append(flags, "-c", "developer_instructions="+quoteJSON(spec.Instructions))
	}
	if spec.EnableHooks && hookBin != "" {
		command := "'" + strings.ReplaceAll(hookBin, "'", "'\\''") + "' hook"
		if runtime.GOOS == "windows" {
			command = `"` + hookBin + `" hook`
		}
		for _, name := range []string{"PreToolUse", "PostToolUse", "Stop"} {
			flags = append(flags, "-c", "hooks."+name+"=[{hooks=[{type=\"command\",command="+quoteJSON(command)+",timeout=3}]}]")
		}
	}
	if spec.Effort != "" {
		flags = append(flags, "-c", "model_reasoning_effort="+strconv.Quote(spec.Effort))
	}
	return append(flags, channelProviderFlags(spec.Env)...)
}

// channelProviderName is the model provider a channel installs for one run.
const channelProviderName = "duet-channel"

// channelAttempts is how many times Codex tries one channel before it exits and
// duet moves to the next pool. Codex nests request retries inside stream
// retries (attempts multiply), so only the stream layer retries.
const channelAttempts = 5

// channelProviderFlags makes a channel's endpoint authoritative. Codex reads
// OPENAI_BASE_URL only for its built-in provider, so a home config that selects
// its own provider would silently win; defining and selecting a run-scoped
// provider keeps the channel (url + OPENAI_API_KEY) the single source of truth.
func channelProviderFlags(env map[string]string) []string {
	url := env["OPENAI_BASE_URL"]
	if url == "" {
		return nil
	}
	prefix := "model_providers." + channelProviderName + "."
	flags := []string{
		"-c", "model_provider=" + strconv.Quote(channelProviderName),
		"-c", prefix + "name=" + strconv.Quote(channelProviderName),
		"-c", prefix + "base_url=" + strconv.Quote(url),
		"-c", prefix + "wire_api=" + strconv.Quote("responses"),
		"-c", prefix + "request_max_retries=0",
		"-c", fmt.Sprintf("%sstream_max_retries=%d", prefix, channelAttempts-1),
	}
	if env["OPENAI_API_KEY"] != "" {
		flags = append(flags, "-c", prefix+"env_key="+strconv.Quote("OPENAI_API_KEY"))
	}
	return flags
}

// BuildArgs adapts a worker.RunSpec to `codex exec` arguments. New sessions and
// resumptions accept different flag sets, so they are constructed separately.
func BuildArgs(spec worker.RunSpec) []string {
	if spec.ThreadID != "" {
		return resumeArgs(spec)
	}
	args := []string{"exec", "--json", "--color", "never"}
	args = append(args, "-C", spec.Cwd)
	args = append(args, "-o", spec.FinalPath)
	if spec.IgnoreUserConfig {
		args = append(args, "--ignore-user-config")
	}
	if spec.SkipGitRepoCheck {
		args = append(args, "--skip-git-repo-check")
	}
	if spec.Ephemeral {
		args = append(args, "--ephemeral")
	}
	if spec.Model != "" {
		args = append(args, "-m", spec.Model)
	}
	if spec.Profile != "" {
		args = append(args, "-p", spec.Profile)
	}
	for _, img := range spec.Images {
		args = append(args, "-i", img)
	}
	if spec.OutputSchemaPath != "" {
		args = append(args, "--output-schema", spec.OutputSchemaPath)
	}
	for _, dir := range spec.AddDirs {
		args = append(args, "--add-dir", dir)
	}

	switch {
	case spec.NoOSSandbox && spec.Sandbox != "":
		// The host cannot start Codex's sandbox (e.g. bwrap namespaces disabled):
		// run unsandboxed and leave read-only to the git guard.
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	case spec.Sandbox == "workspace-write":
		// --approve-for-me implies workspace-write and conflicts with -s.
		args = append(args, "--approve-for-me",
			"-c", fmt.Sprintf("sandbox_workspace_write.network_access=%t", spec.Network))
	case spec.Sandbox == "danger-full-access":
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	case spec.Sandbox == "read-only":
		args = append(args, "-s", "read-only")
	}

	return append(args, "-")
}

func resumeArgs(spec worker.RunSpec) []string {
	args := []string{"exec", "--json", "--color", "never", "-o", spec.FinalPath}
	if spec.IgnoreUserConfig {
		args = append(args, "--ignore-user-config")
	}
	if spec.SkipGitRepoCheck {
		args = append(args, "--skip-git-repo-check")
	}
	if spec.Ephemeral {
		args = append(args, "--ephemeral")
	}
	if spec.Model != "" {
		args = append(args, "-m", spec.Model)
	}
	if spec.NoOSSandbox && spec.Sandbox != "" || spec.Sandbox == "danger-full-access" {
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	} else if spec.Sandbox == "workspace-write" {
		args = append(args, "--approve-for-me")
	}

	args = append(args, "resume", "--all")
	for _, img := range spec.Images {
		args = append(args, "-i", img)
	}
	if spec.OutputSchemaPath != "" {
		args = append(args, "--output-schema", spec.OutputSchemaPath)
	}
	switch {
	case spec.NoOSSandbox:
	case spec.Sandbox == "workspace-write":
		args = append(args,
			"-c", `sandbox_mode="workspace-write"`,
			"-c", fmt.Sprintf("sandbox_workspace_write.network_access=%t", spec.Network))
		if len(spec.AddDirs) > 0 {
			// resume does not accept --add-dir; writable_roots is the config equivalent.
			if b, err := json.Marshal(spec.AddDirs); err == nil {
				args = append(args, "-c", "sandbox_workspace_write.writable_roots="+string(b))
			}
		}
	case spec.Sandbox == "read-only":
		args = append(args, "-c", `sandbox_mode="read-only"`)
	}

	return append(args, spec.ThreadID, "-")
}
