package voice

import (
	"context"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/utils"
)

// Call outcomes recorded per call (spec D5: resultado).
const (
	OutcomeCompleted       = "completed"        // caller hung up after a normal exchange
	OutcomeLimitDuration   = "limit_duration"   // max call duration reached
	OutcomeLimitCost       = "limit_cost"       // max estimated cost reached
	OutcomeLimitTools      = "limit_tools"      // max tool calls reached
	OutcomeSilenceTimeout  = "silence_timeout"  // no audio for the configured window
	OutcomeSTTError        = "stt_error"        // transcription failed mid-call
	OutcomeTTSError        = "tts_error"        // synthesis failed mid-call
	OutcomeDeniedAllowlist = "denied_allowlist" // caller not in the allowlist
	OutcomeDeniedBusy      = "denied_busy"      // concurrency limit reached
	OutcomeDeniedSignature = "denied_signature" // webhook signature invalid
	OutcomeDeniedToken     = "denied_token"     // web call token invalid or expired
	OutcomeError           = "error"            // unexpected mid-call failure
	OutcomeShutdown        = "shutdown"         // gateway stopped with the call live
)

// CallRecord is the durable record of one call attempt (spec D5). The F1
// default sink logs it; delivery to Odoo (odooclaw.call in
// mail_bot_odooclaw) is wired by the odoo-addons integration task.
type CallRecord struct {
	CallID     string
	Direction  string // "inbound" (F1) or "outbound" (F3)
	Caller     string // normalized E.164-ish caller number
	SessionKey string
	AgentID    string
	OdooUserID string // dedicated low-privilege user tools ran as
	StartedAt  time.Time
	EndedAt    time.Time
	DurationS  float64
	Turns      int
	ToolCalls  int
	Outcome    string
	Transcript string // concatenated caller turns (personal data — retention applies)
	EstCostUSD float64

	// Rejected marks attempts that never became a call (bad signature,
	// allowlist, busy). D6 requires logging every rejected attempt.
	Rejected     bool
	RejectReason string
}

// CallRecorder receives one record per call attempt, finished or rejected.
type CallRecorder interface {
	OnCallEnded(ctx context.Context, rec CallRecord)
}

// LogRecorder is the F1 default sink: structured logs only. The Odoo
// delivery (webhook/RPC into mail_bot_odooclaw) plugs in later through the
// same interface; nothing else in the channel changes.
type LogRecorder struct{}

// OnCallEnded implements CallRecorder. The full transcript is logged at debug
// level only (it is personal data); the info line carries the summary fields.
func (LogRecorder) OnCallEnded(_ context.Context, rec CallRecord) {
	fields := map[string]any{
		"call_id":     rec.CallID,
		"direction":   rec.Direction,
		"caller":      rec.Caller,
		"outcome":     rec.Outcome,
		"duration_s":  rec.DurationS,
		"turns":       rec.Turns,
		"tool_calls":  rec.ToolCalls,
		"cost_usd":    rec.EstCostUSD,
		"session_key": rec.SessionKey,
		"rejected":    rec.Rejected,
	}
	if rec.Rejected {
		fields["reject_reason"] = rec.RejectReason
		logger.InfoCF("voice.call", "Call attempt rejected", fields)
		return
	}
	fields["transcript_chars"] = len(rec.Transcript)
	logger.InfoCF("voice.call", "Call finished", fields)
	logger.DebugCF("voice.call", "Call transcript", map[string]any{
		"call_id":    rec.CallID,
		"transcript": utils.Truncate(rec.Transcript, 2000),
	})
}
