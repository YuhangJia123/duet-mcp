package codex

import (
	"encoding/json"
	"io"

	"github.com/buerka/codex-mcp/internal/worker"
)

// HandleHook translates Codex CLI's JSON hook stdin/stdout protocol into the
// CLI-agnostic worker.HookEvent / worker.HookDecision contract.
func (r *ExecRunner) HandleHook(in io.Reader, out io.Writer, eval worker.HookHandler) error {
	return TranslateHook(in, out, eval)
}

// TranslateHook decodes a Codex hook payload, invokes eval, and encodes the
// Codex-specific JSON response when a control action is needed.
func TranslateHook(in io.Reader, out io.Writer, eval worker.HookHandler) error {
	var msg struct {
		Event      string `json:"hook_event_name"`
		Session    string `json:"session_id"`
		Transcript string `json:"transcript_path"`
	}
	if err := json.NewDecoder(io.LimitReader(in, 16<<20)).Decode(&msg); err != nil {
		return err
	}
	dec, err := eval(worker.HookEvent{
		Kind:           msg.Event,
		SessionID:      msg.Session,
		TranscriptPath: msg.Transcript,
	})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	if dec.BlockStop {
		return enc.Encode(map[string]string{
			"decision": "block",
			"reason":   dec.Reason,
		})
	}
	if dec.DenyTool {
		return enc.Encode(map[string]any{
			"hookSpecificOutput": map[string]string{
				"hookEventName":            msg.Event,
				"permissionDecision":       "deny",
				"permissionDecisionReason": dec.Reason,
			},
		})
	}
	if dec.AdditionalContext != "" {
		return enc.Encode(map[string]any{
			"hookSpecificOutput": map[string]string{
				"hookEventName":     msg.Event,
				"additionalContext": dec.AdditionalContext,
			},
		})
	}
	return nil
}
