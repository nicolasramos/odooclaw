package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/logger"
)

// voiceMarkerRe matches the addon-injected marker in Odoo chat messages:
//
//	🎤 [Nota de voz: Voice-2026-09-29-3099.mp3 (ID: 48324)]
//
// The mail_bot_odooclaw addon appends this line to the body when a user
// attaches a voice note to a channel message (see
// models/mail_thread.py, "voice_attachments").
var voiceMarkerRe = regexp.MustCompile(`Nota de voz:\s+([^\]]*?)\s*\(ID:\s*(\d+)\)`)

// Runtime-prefixed tool name for the whisper-stt MCP server.
const whisperTranscribeTool = "mcp_whisper-stt_whisper-transcribe"

// findVoiceAttachment scans the user message for the addon voice-note marker.
// Returns (attachmentID, ok).
func findVoiceAttachment(userMessage string) (int, bool) {
	m := voiceMarkerRe.FindStringSubmatch(userMessage)
	if m == nil {
		return 0, false
	}
	id, err := strconv.Atoi(m[2])
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// hasWhisperTools reports whether the whisper-stt MCP server is connected.
func hasWhisperTools(agent *AgentInstance) bool {
	_, ok := agent.Tools.Get(whisperTranscribeTool)
	return ok
}

// handleVoiceAttachment is the deterministic STT path for attached voice notes.
// It bypasses the LLM's tool routing entirely: when the user sends a voice note
// we call whisper-transcribe with the REAL attachment id and return the
// transcript, so the model answers the question the user actually spoke.
//
// This mirrors handleInvoiceAttachment. The routing cannot be left to the model:
// the whisper-* tools are absent from its training set, and with 135 registered
// tools the prompt cap (64) drops them from the list the model ever sees, so it
// falls back to poking at the filesystem with exec until it exhausts
// max_tool_iterations and answers nothing.
func handleVoiceAttachment(
	ctx context.Context,
	agent *AgentInstance,
	attachmentID int,
	opts processOptions,
) (string, error) {
	if _, ok := agent.Tools.Get(whisperTranscribeTool); !ok {
		return "", fmt.Errorf("no whisper tool registered")
	}

	args := map[string]any{"attachment_id": attachmentID}

	logger.InfoCF("agent", "Deterministic STT path for attached voice note",
		map[string]any{
			"tool":          whisperTranscribeTool,
			"attachment_id": attachmentID,
		})

	toolResult := agent.Tools.ExecuteWithContext(
		ctx,
		whisperTranscribeTool,
		args,
		opts.Channel,
		opts.ChatID,
		opts.SenderID,
		opts.Metadata,
		nil, // asyncCallback: the STT tool is synchronous
	)

	if toolResult.IsError {
		errMsg := toolResult.ForLLM
		if toolResult.Err != nil {
			errMsg = toolResult.Err.Error()
		}
		// The server encodes failures as {"success": false, "message": reason}
		// (NRA-6364); unwrap it so the user-facing notice carries the reason,
		// not a JSON blob. Plain-text errors pass through untouched.
		return "", fmt.Errorf("%s failed: %s", whisperTranscribeTool, failureReasonFromToolContent(errMsg))
	}

	transcript, language, failureReason := parseVoiceTranscript(toolResult.ForLLM)
	if transcript == "" {
		if failureReason != "" {
			return "", fmt.Errorf("%s failed: %s", whisperTranscribeTool, failureReason)
		}
		return "", errors.New("whisper-transcribe returned an empty transcript")
	}

	logger.InfoCF("agent", "Voice deterministic path completed",
		map[string]any{
			"attachment_id":  attachmentID,
			"transcript_len": len(transcript),
			"language":       language,
		})

	return formatVoiceTranscript(transcript, language), nil
}

// parseVoiceTranscript extracts the transcript from the whisper-stt MCP payload.
//
// The skill answers with a JSON object encoded as text:
//
//	{"success": true, "text": "Hola...", "language": "es", "method": "whisper_api",
//	 "message": "Transcription complete. Use this text as the user's message."}
//
// A failure answers with:
//
//	{"success": false, "message": "<reason>", "method": "..."}
//
// In that case the transcript is empty and failureReason carries the server's
// message so the caller can tell the user WHY the note could not be transcribed
// (NRA-6364, honest failure). A plain-text answer is accepted too, so a future
// server version that returns the transcript directly keeps working.
func parseVoiceTranscript(raw string) (text, language, failureReason string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", ""
	}

	if strings.HasPrefix(trimmed, "{") {
		var payload struct {
			Text     string `json:"text"`
			Language string `json:"language"`
			Success  *bool  `json:"success"`
			Message  string `json:"message"`
		}
		if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
			if payload.Success != nil && !*payload.Success {
				return "", "", strings.TrimSpace(payload.Message)
			}
			return strings.TrimSpace(payload.Text), payload.Language, ""
		}
	}

	return trimmed, "", ""
}

// failureReasonFromToolContent extracts the human-readable reason from a tool
// error payload. The whisper-stt server encodes failures as JSON
// ({"success": false, "message": reason}); anything else is returned as-is.
func failureReasonFromToolContent(content string) string {
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "{") {
		var payload struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
			if reason := strings.TrimSpace(payload.Message); reason != "" {
				return reason
			}
		}
	}
	return trimmed
}

// formatVoiceFailureNotice renders the honest-failure PROMPT for a voice-note
// turn whose transcription failed (NRA-6364). It replaces the addon marker in
// the message shown to the model, so it must never re-match voiceMarkerRe and
// must carry the raw reason verbatim: the model needs it to explain the failure
// in its own words.
//
// This string is addressed TO THE MODEL, never shown to the user: when the
// model stays silent it must not become the reply (review r1) — that audience
// gets formatVoiceUserNotice instead, and the raw reason only goes to the log.
func formatVoiceFailureNotice(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "unknown error"
	}
	return fmt.Sprintf(
		"🎤 (Nota de voz no transcrita: %s. El usuario ha enviado un audio que no se pudo procesar. "+
			"Respóndele que la nota de voz no se pudo transcribir y pídele que la vuelva a enviar o que la escriba.)",
		reason,
	)
}

// voiceFailureCategory maps a raw failure reason to one short Spanish category
// for the end user (NRA-6364 review r1: the raw technical dump — tool names,
// pip instructions, English errno text — goes to the log only). Order matters:
// availability and emptiness are more specific than connectivity.
func voiceFailureCategory(reason string) string {
	r := strings.ToLower(reason)
	switch {
	case strings.Contains(r, "not registered") ||
		strings.Contains(r, "backend not installed") ||
		strings.Contains(r, "backend_missing"):
		return "la transcripción no está disponible en este servidor"
	case strings.Contains(r, "empty transcript") ||
		strings.Contains(r, "empty text"):
		return "el audio está vacío o no se puede escuchar"
	case strings.Contains(r, "connection refused") ||
		strings.Contains(r, "timeout") ||
		strings.Contains(r, "unreachable") ||
		strings.Contains(r, "no such host") ||
		strings.Contains(r, "api error") ||
		strings.Contains(r, "network"):
		return "el servicio de transcripción no responde"
	default:
		return "no se ha podido procesar el audio"
	}
}

// formatVoiceUserNotice renders the human, audience-correct FALLBACK for a
// failed voice-note turn (NRA-6364 review r1). It is what the user sees when
// the model ends the turn without content, so it must: address the person in
// second person (never "El usuario"), contain no instructions to the model
// ("Respóndele"), no install terms ("pip", "STT_PROVIDER"), no raw English
// technical reason, and never re-match voiceMarkerRe. One short sentence plus
// one Spanish category; the raw reason stays in the gateway log.
func formatVoiceUserNotice(reason string) string {
	return fmt.Sprintf(
		"🎤 No he podido escuchar tu nota de voz (%s). ¿Me la escribes o la vuelves a enviar?",
		voiceFailureCategory(reason),
	)
}

// formatVoiceTranscript renders the transcript as the user's message, so the
// agent answers what was actually said and shows the text it worked from.
func formatVoiceTranscript(transcript, language string) string {
	var b strings.Builder
	b.WriteString("🎤 Transcripción de la nota de voz")
	if language != "" && !strings.EqualFold(language, "auto-detected") {
		b.WriteString(" (" + language + ")")
	}
	b.WriteString(":\n\n")
	b.WriteString(transcript)
	return b.String()
}
