package agent

import (
	"strconv"
	"strings"

	voicepkg "github.com/nicolasramos/odooclaw/pkg/channels/voice"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// Voice-call turn profile (NRA-6794 F1, spec D4/D5). A turn arriving on the
// "voice" channel runs with its own small budget: model override, tiny
// max_tokens, thinking disabled, capped tool iterations, capped tool
// selection without skill pinning, a minimal system prompt with the voice
// instruction, and one session per call.
//
// The profile is derived per turn from the config and carried on
// processOptions — the shared AgentInstance is never mutated, so concurrent
// voice calls (and chat traffic) cannot see each other's settings.

const voiceChannelName = "voice"

type voiceTurnProfile struct {
	model             string
	maxTokens         int
	temperature       float64
	instruction       string
	maxTools          int
	maxToolIterations int
	disableThinking   bool
}

// voiceProfileFor returns the voice profile for the turn's channel, or nil
// for every non-voice channel.
func (al *AgentLoop) voiceProfileFor(channel string) *voiceTurnProfile {
	if channel != voiceChannelName {
		return nil
	}
	w := voicepkg.ResolveWebSettings(al.cfg.Voice.Web)
	return &voiceTurnProfile{
		model:             w.Model,
		maxTokens:         w.MaxTokens,
		temperature:       w.Temperature,
		instruction:       w.VoiceInstruction,
		maxTools:          w.MaxTools,
		maxToolIterations: w.MaxToolIterations,
		disableThinking:   true,
	}
}

// resolveVoiceSessionKey builds the per-call session key
// "agent:<agent>:voice:<callID>" (spec D5). The channel does not know which
// agent the router picked, so the key is synthesized here from the resolved
// agent and the voice_call_id metadata the voice channel publishes. It
// returns "" for non-voice channels or when the call id is missing.
func resolveVoiceSessionKey(channel string, metadata map[string]string, agentID string) string {
	if channel != voiceChannelName {
		return ""
	}
	if metadata == nil {
		return ""
	}
	callID := strings.TrimSpace(metadata["voice_call_id"])
	if callID == "" || strings.TrimSpace(agentID) == "" {
		return ""
	}
	return "agent:" + agentID + ":voice:" + callID
}

// applyVoiceSystemPrompt replaces the built system message with the minimal
// voice prompt. The full chat prompt (identity, skills, memory) is useless —
// and harmful — inside a phone-style voice turn.
func applyVoiceSystemPrompt(messages []providers.Message, voice *voiceTurnProfile) []providers.Message {
	if voice == nil || len(messages) == 0 || messages[0].Role != "system" {
		return messages
	}
	out := make([]providers.Message, len(messages))
	copy(out, messages)
	out[0] = providers.Message{
		Role:    "system",
		Content: buildVoiceSystemPrompt(voice.instruction),
	}
	return out
}

// turnStats accumulates what one agent turn cost, so the bus worker can
// publish it back to the requesting channel (NRA-6794: the voice channel
// enforces the per-call tool-call limit and the cost estimate from these).
type turnStats struct {
	ToolCalls        int
	PromptTokens     int
	CompletionTokens int
}

func (s turnStats) empty() bool {
	return s.ToolCalls <= 0 && s.PromptTokens <= 0 && s.CompletionTokens <= 0
}

// outboundMetadata renders the stats as OutboundMessage metadata; nil when
// there is nothing to report so chat traffic stays byte-identical.
func (s turnStats) outboundMetadata() map[string]string {
	if s.empty() {
		return nil
	}
	m := make(map[string]string, 3)
	if s.ToolCalls > 0 {
		m["tool_calls"] = strconv.Itoa(s.ToolCalls)
	}
	if s.PromptTokens > 0 {
		m["usage_prompt_tokens"] = strconv.Itoa(s.PromptTokens)
	}
	if s.CompletionTokens > 0 {
		m["usage_completion_tokens"] = strconv.Itoa(s.CompletionTokens)
	}
	return m
}

// CallSessionSink returns the closure the voice channel calls when a call
// ends (NRA-6794 A30): it touches the session registry with a one-line
// summary so the call leaves a trace in the inspectable session list. The
// channel never opens the SQLite registry itself (NRA-6602: one handle only);
// the gateway wires this closure instead. Returns nil when no registry is
// wired, and the channel then simply skips the summary.
func (al *AgentLoop) CallSessionSink() func(voicepkg.CallSessionSummary) {
	agent := al.registry.GetDefaultAgent()
	if agent == nil || agent.Registry == nil {
		return nil
	}
	return func(s voicepkg.CallSessionSummary) {
		rec, err := agent.Registry.ResolveOrCreate(
			s.UserID, agent.Workspace, voiceChannelName, s.Document, s.Subject)
		if err != nil {
			logger.WarnCF("agent", "voice session registry resolve failed", map[string]any{
				"user": s.UserID, "document": s.Document, "error": err.Error(),
			})
			return
		}
		if err := agent.Registry.Touch(rec.ID, session.TouchUpdate{
			Channel:     voiceChannelName,
			LastMessage: s.Summary,
			Document:    s.Document,
			Subject:     s.Subject,
		}); err != nil {
			logger.WarnCF("agent", "voice session registry touch failed", map[string]any{
				"session": rec.ID, "error": err.Error(),
			})
		}
	}
}
