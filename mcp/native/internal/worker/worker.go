// Package worker defines the CLI-agnostic execution, health-probe, hook and
// session-reclamation contract shared by upper mode and core layers.
package worker

import (
	"context"
	"io"
	"sort"
	"strings"

	"github.com/buerka/codex-mcp/internal/proc"
)

// Usage is the token usage reported by a worker backend at the end of a turn.
type Usage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

// PriorDelivery names an upstream job whose final report is handed to a run.
type PriorDelivery struct {
	Job, Mode, Path string
}

// MCPServer describes one MCP tool server mounted into a managed worker session.
type MCPServer struct {
	Name           string
	Command        string
	Args           []string
	Env            map[string]string
	ToolTimeoutSec int
	Enabled        bool
}

// RunSpec describes one non-interactive worker invocation using pure semantic
// fields (zero CLI-specific argv flags).
type RunSpec struct {
	Mode             string // "build" | "verify" | "scout" (empty for unmanaged standalone)
	Scope            string // "coordinator" | "leaf" (empty for unmanaged standalone)
	GPU              []int
	Prompt, Effort   string
	Managed          bool
	Instructions     string
	MCPServers       []MCPServer
	EnableHooks      bool
	Cwd              string
	Sandbox          string
	NoOSSandbox      bool            // backend must not start its OS sandbox; permissions still apply
	SharedCwd        bool            // a writable job was running in Cwd when this read-only run started
	Prior            []PriorDelivery // upstream deliveries appended to Prompt when the run starts
	MaxTurns         int             // tool-turn cap for backends that support one; 0 means none
	Writes           []string        // cwd-relative paths a writable run may change; empty means all
	Network          bool
	Model            string
	Profile          string
	ThreadID         string
	Ephemeral        bool
	IgnoreUserConfig bool
	SkipGitRepoCheck bool
	AddDirs          []string
	Images           []string
	OutputSchemaPath string
	FinalPath        string
	EventsPath       string
	StderrPath       string
	Env              map[string]string
	UnsetEnv         []string
}

// MergeEnv builds a deduplicated process environment by starting from base,
// removing any keys in unset, and applying overrides on top.
func MergeEnv(base []string, unset []string, overrides map[string]string) []string {
	drop := make(map[string]struct{}, len(unset))
	for _, k := range unset {
		if k != "" {
			drop[k] = struct{}{}
		}
	}
	order := make([]string, 0, len(base)+len(overrides))
	vals := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		if _, skip := drop[k]; skip {
			continue
		}
		if _, seen := vals[k]; !seen {
			order = append(order, k)
		}
		vals[k] = v
	}
	if len(overrides) > 0 {
		keys := make([]string, 0, len(overrides))
		for k := range overrides {
			if k != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, seen := vals[k]; !seen {
				order = append(order, k)
			}
			vals[k] = overrides[k]
		}
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+vals[k])
	}
	return out
}

// RunResult describes a finished (or failed to start) worker process.
type RunResult struct {
	ExitCode    int
	ThreadID    string
	Usage       *Usage
	Failure     string
	Events      int
	BadLines    int
	LastMessage string
}

// Hooks lets the job manager observe stream events and control the process group.
type Hooks struct {
	OnEvent func(kind, thread string)
	OnStart func(*proc.Process)
}

// ProbeSpec describes a minimal liveness check for a backend model.
type ProbeSpec struct {
	Model            string
	IgnoreUserConfig bool
}

// ReclaimResult reports which candidate session IDs were deleted or already absent.
type ReclaimResult struct {
	Deleted []string
	Missing []string
}

// HookEvent is a normalized worker lifecycle hook event.
type HookEvent struct {
	Kind           string // "PreToolUse", "PostToolUse", "Stop"
	SessionID      string
	TranscriptPath string
}

// HookDecision is the CLI-agnostic control decision returned to a running worker.
type HookDecision struct {
	BlockStop         bool
	DenyTool          bool
	AdditionalContext string
	Reason            string
}

// HookHandler evaluates a normalized hook event and returns a control decision.
type HookHandler func(HookEvent) (HookDecision, error)

// Runner executes one worker job.
type Runner interface {
	Run(ctx context.Context, spec RunSpec, hooks Hooks) (RunResult, error)
}

// Backend is the full contract implemented by each CLI backend adapter.
type Backend interface {
	Runner
	Probe(ctx context.Context, spec ProbeSpec) bool
	Reclaim(ctx context.Context, home string, candidates []string, apply bool, busy func() bool) (ReclaimResult, error)
	HandleHook(in io.Reader, out io.Writer, eval HookHandler) error
}
