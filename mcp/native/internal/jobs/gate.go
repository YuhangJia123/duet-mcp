package jobs

import "strings"

// Report is what a final answer declares about itself. It is the single
// parser used both by the scheduler (to decide Held) and by receipts.
type Report struct {
	Status   string // PARTIAL | FAILED | "" (build, from the first non-empty line)
	Approval string // NEED_APPROVAL | ""  (build, any line)
	Verdict  string // PASS | FAIL | INCOMPLETE | "" (verify, last verdict line)
}

// ParseReport reads the workflow markers of a final answer for mode.
func ParseReport(mode, final string) Report {
	var r Report
	lines := strings.Split(strings.TrimSpace(final), "\n")
	switch mode {
	case "verify":
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.Trim(strings.TrimSpace(lines[i]), "*` ")
			if v, ok := strings.CutPrefix(line, "VERDICT: "); ok {
				switch v {
				case "PASS", "FAIL", "INCOMPLETE":
					r.Verdict = v
					return r
				}
			}
		}
	case "build":
		first := true
		for _, raw := range lines {
			line := strings.Trim(strings.TrimSpace(raw), "*` ")
			if line == "" {
				continue
			}
			if first {
				first = false
				switch {
				case strings.HasPrefix(line, "STATUS: PARTIAL"):
					r.Status = "PARTIAL"
				case strings.HasPrefix(line, "STATUS: FAILED"):
					r.Status = "FAILED"
				}
			}
			if strings.HasPrefix(line, "STATUS: NEED_APPROVAL") {
				r.Approval = "NEED_APPROVAL"
				break
			}
		}
	}
	return r
}

// HoldReason names why a cleanly exited job must wait for the dispatcher, or
// "" when its delivery lets downstream start. Scouts and untyped jobs have no
// report gate.
func (r Report) HoldReason(mode string) string {
	switch {
	case r.Status != "":
		return "status=" + r.Status
	case r.Approval != "":
		return "approval=" + r.Approval
	case mode == "verify" && r.Verdict == "":
		return "verdict=MISSING_VERDICT"
	case mode == "verify" && r.Verdict != "PASS":
		return "verdict=" + r.Verdict
	}
	return ""
}
