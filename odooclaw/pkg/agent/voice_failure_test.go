// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools"
)

// NRA-6364: honest failure on voice-note turns.
//
// The production bug: a voice note arrived, the STT path failed (or came back
// empty), the marker-only message reached the model, the model ended the turn
// without content, and the user received defaultResponse — "I've completed
// processing but have no response to give. Increase `max_tool_iterations` in
// config.json." — blaming a parameter that was already at 200 on that client.
// The user must instead receive an explicit notice that the voice note could
// not be transcribed, carrying the reason.
//
// Every failure case below must go RED against the pre-fix code: that is the
// proof these tests protect something (AGENTS.md rule 3).

// voiceNoteMessage carries the production marker shape (copied from real log
// lines, see voice_direct_test.go) with user text around it.
const voiceNoteMessage = "mira esto\n🎤 [Nota de voz: Voice-2026-09-29-3099.mp3 (ID: 48324)]\ny dime"

// The exact marker substring that must never survive into what the model is
// told or into the final answer of a failed voice turn.
const voiceMarkerFragment = "(ID: 48324)"

// recordingProvider replays one scripted reply and records the last user
// message of every call, so a test can assert what the model was actually
// told after the deterministic STT path ran.
type recordingProvider struct {
	reply string
	calls int
	users []string
}

func (p *recordingProvider) Chat(
	_ context.Context,
	messages []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			p.users = append(p.users, messages[i].Content)
			break
		}
	}
	p.calls++
	return &providers.LLMResponse{Content: p.reply}, nil
}

func (p *recordingProvider) GetDefaultModel() string { return "recording-model" }

func newVoiceTestHarness(t *testing.T, provider *recordingProvider) (*AgentLoop, *AgentInstance, string) {
	t.Helper()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				Model:             "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 5,
			},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("no default agent registered")
	}
	sessionKey := "voice-failure-session"
	agent.Sessions.GetOrCreate(sessionKey)
	return al, agent, sessionKey
}

func TestVoiceTurnHonestFailure(t *testing.T) {
	cases := []struct {
		name string
		// whisperTool is the payload the fake mcp_whisper-stt_whisper-transcribe
		// tool returns; nil means the tool is not registered at all.
		whisperTool *tools.ToolResult
		// modelReply is what the LLM answers with an empty reply reproducing
		// the reported bug: the model improvises and ends without content.
		modelReply string
		// wantFinal / notWantFinal: substrings of the user-visible final answer.
		wantFinal    []string
		notWantFinal []string
		// wantSeen / notWantSeen: substrings of the user message the model got.
		wantSeen    []string
		notWantSeen []string
	}{
		// NRA-6364 review r1 (UX): the user-visible fallback must speak TO the
		// person, not to the model. The raw technical reason goes to the log;
		// the user gets a short human Spanish sentence with a category only.
		// notWantFinal carries the reviewer's exact negative list: model
		// instructions ("Respóndele", "El usuario") and install terms
		// ("pip", "STT_PROVIDER") must never reach the user.
		{
			name: "STT tool errors and the model stays silent",
			whisperTool: tools.ErrorResult(
				`{"success": false, "message": "Whisper API error: connection refused"}`),
			modelReply: "",
			wantFinal: []string{
				"No he podido escuchar tu nota de voz",
				"el servicio de transcripción no responde",
			},
			notWantFinal: []string{
				"max_tool_iterations", "I've completed processing", voiceMarkerFragment,
				"Respóndele", "El usuario", "pip", "STT_PROVIDER",
				"connection refused", "Nota de voz no transcrita",
			},
			wantSeen:    []string{"Nota de voz no transcrita", "connection refused"},
			notWantSeen: []string{voiceMarkerFragment},
		},
		{
			name: "STT answers success:false without setting the error flag",
			whisperTool: tools.NewToolResult(
				`{"success": false, "message": "faster-whisper backend not installed", "method": ""}`),
			modelReply: "",
			wantFinal: []string{
				"No he podido escuchar tu nota de voz",
				"la transcripción no está disponible en este servidor",
			},
			notWantFinal: []string{
				"max_tool_iterations", "I've completed processing", voiceMarkerFragment,
				"Respóndele", "El usuario", "pip", "STT_PROVIDER",
				"backend not installed", "Nota de voz no transcrita",
			},
			wantSeen:    []string{"Nota de voz no transcrita", "backend not installed"},
			notWantSeen: []string{voiceMarkerFragment},
		},
		{
			name: "STT answers success:true with an empty transcript",
			whisperTool: tools.NewToolResult(
				`{"success": true, "text": "   ", "language": "es", "method": "whisper_api"}`),
			modelReply: "",
			wantFinal: []string{
				"No he podido escuchar tu nota de voz",
				"el audio está vacío o no se puede escuchar",
			},
			notWantFinal: []string{
				"max_tool_iterations", "I've completed processing", voiceMarkerFragment,
				"Respóndele", "El usuario", "pip", "STT_PROVIDER",
				"empty transcript", "Nota de voz no transcrita",
			},
			wantSeen:    []string{"Nota de voz no transcrita", "empty transcript"},
			notWantSeen: []string{voiceMarkerFragment},
		},
		{
			name:        "no whisper tool registered on this gateway",
			whisperTool: nil,
			modelReply:  "",
			wantFinal:   []string{"No he podido escuchar tu nota de voz", "la transcripción no está disponible en este servidor"},
			notWantFinal: []string{
				"max_tool_iterations", "I've completed processing", voiceMarkerFragment,
				"Respóndele", "El usuario", "pip", "STT_PROVIDER",
				"whisper-stt", "not registered", "Nota de voz no transcrita",
			},
			wantSeen:    []string{"Nota de voz no transcrita", "whisper-stt"},
			notWantSeen: []string{voiceMarkerFragment},
		},
		{
			name: "STT ok — the transcript reaches the model (regression guard)",
			whisperTool: tools.NewToolResult(
				`{"success": true, "text": "Hola, ¿me puedes oír?", "language": "es", "method": "faster_whisper_local"}`),
			modelReply:   "Claro que sí, te oigo.",
			wantFinal:    []string{"Claro que sí, te oigo."},
			notWantFinal: []string{"max_tool_iterations", voiceMarkerFragment},
			wantSeen:     []string{"Transcripción de la nota de voz", "Hola, ¿me puedes oír?"},
			notWantSeen:  []string{voiceMarkerFragment},
		},
		{
			name: "STT errors but the model still answers",
			whisperTool: tools.ErrorResult(
				`{"success": false, "message": "Whisper API error: proxy unreachable"}`),
			modelReply:   "Lo siento, no he podido entender tu nota de voz.",
			wantFinal:    []string{"Lo siento, no he podido entender tu nota de voz."},
			notWantFinal: []string{"max_tool_iterations", voiceMarkerFragment},
			wantSeen:     []string{"Nota de voz no transcrita", "proxy unreachable"},
			notWantSeen:  []string{voiceMarkerFragment},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := &recordingProvider{reply: tc.modelReply}
			al, agent, sessionKey := newVoiceTestHarness(t, provider)
			if tc.whisperTool != nil {
				agent.Tools.Register(&fakeDevTool{
					name:    whisperTranscribeTool,
					payload: tc.whisperTool,
				})
			}

			final, err := al.runAgentLoop(context.Background(), agent, processOptions{
				SessionKey:      sessionKey,
				Channel:         "test",
				ChatID:          "test-chat",
				SenderID:        "jose",
				UserMessage:     voiceNoteMessage,
				DefaultResponse: defaultResponse,
			})
			if err != nil {
				t.Fatalf("runAgentLoop returned an error: %v", err)
			}

			for _, want := range tc.wantFinal {
				if !strings.Contains(final, want) {
					t.Errorf("final answer missing %q:\n%s", want, final)
				}
			}
			for _, absent := range tc.notWantFinal {
				if strings.Contains(final, absent) {
					t.Errorf("final answer must not contain %q:\n%s", absent, final)
				}
			}
			if final == defaultResponse {
				t.Errorf("final answer is the defaultResponse — the voice turn lied to the user")
			}

			if len(provider.users) == 0 {
				t.Fatal("the model was never called")
			}
			seen := provider.users[len(provider.users)-1]
			for _, want := range tc.wantSeen {
				if !strings.Contains(seen, want) {
					t.Errorf("the message shown to the model missing %q:\n%s", want, seen)
				}
			}
			for _, absent := range tc.notWantSeen {
				if strings.Contains(seen, absent) {
					t.Errorf("the message shown to the model must not contain %q:\n%s", absent, seen)
				}
			}
		})
	}
}

// TestVoiceFailureNoticeIsNotAMarker pins the contract the notice must keep:
// it replaces the addon marker, so it must not re-match the voice marker
// regex (otherwise a re-processed history entry would trigger STT again) and
// it must carry the reason verbatim.
func TestVoiceFailureNoticeIsNotAMarker(t *testing.T) {
	notice := formatVoiceFailureNotice("Whisper API error: connection refused")

	if _, ok := findVoiceAttachment(notice); ok {
		t.Errorf("the failure notice re-matches the voice marker regex:\n%s", notice)
	}
	if !strings.Contains(notice, "connection refused") {
		t.Errorf("the notice drops the reason:\n%s", notice)
	}
	if !strings.Contains(notice, "no transcribir") && !strings.Contains(notice, "no se pudo") {
		t.Errorf("the notice does not tell the user the transcription failed:\n%s", notice)
	}

	// An empty reason must not produce a broken sentence.
	empty := formatVoiceFailureNotice("   ")
	if !strings.Contains(empty, "unknown") && !strings.Contains(empty, "desconocido") {
		t.Errorf("empty reason is not handled:\n%s", empty)
	}
}

// TestVoiceUserNoticeIsHuman pins the review-r1 contract for the user-facing
// fallback: a short second-person Spanish sentence with one category, never
// the model prompt, never the raw technical dump (NRA-6390/UX blocker).
func TestVoiceUserNoticeIsHuman(t *testing.T) {
	cases := []struct {
		name     string
		reason   string
		category string
	}{
		{
			name:     "connectivity failure",
			reason:   "mcp_whisper-stt_whisper-transcribe failed: Whisper API error: [Errno 111] Connection refused",
			category: "el servicio de transcripción no responde",
		},
		{
			name:     "backend missing",
			reason:   `mcp_whisper-stt_whisper-transcribe failed: faster-whisper backend not installed. Install it with: pip install faster-whisper 'av<14'`,
			category: "la transcripción no está disponible en este servidor",
		},
		{
			name:     "tool not registered",
			reason:   "the whisper-stt transcription tool is not registered on this gateway",
			category: "la transcripción no está disponible en este servidor",
		},
		{
			name:     "empty transcript",
			reason:   "whisper-transcribe returned an empty transcript",
			category: "el audio está vacío o no se puede escuchar",
		},
		{
			name:     "empty text from the backend",
			reason:   "faster_whisper_local returned empty text (audio may be silent or corrupted)",
			category: "el audio está vacío o no se puede escuchar",
		},
		{
			name:     "unclassified reason falls back to a generic category",
			reason:   "model load failed: out of memory",
			category: "no se ha podido procesar el audio",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			notice := formatVoiceUserNotice(tc.reason)

			if !strings.Contains(notice, "No he podido escuchar tu nota de voz") {
				t.Errorf("user notice does not address the person:\n%s", notice)
			}
			if !strings.Contains(notice, tc.category) {
				t.Errorf("user notice missing category %q:\n%s", tc.category, notice)
			}

			// The reviewer's exact negative list: no instructions to the model,
			// no install terms, no raw technical dump, no third person.
			for _, banned := range []string{
				"Respóndele", "El usuario", "pip", "STT_PROVIDER",
				"mcp_whisper", "Errno", "connection refused", "backend",
				"Nota de voz no transcrita",
			} {
				if strings.Contains(notice, banned) {
					t.Errorf("user notice leaks %q:\n%s", banned, notice)
				}
			}

			// It must not re-match the voice marker regex either (it is stored
			// as an assistant message and could be re-processed).
			if _, ok := findVoiceAttachment(notice); ok {
				t.Errorf("user notice re-matches the voice marker regex:\n%s", notice)
			}
		})
	}

	// An empty reason still produces a valid human sentence.
	empty := formatVoiceUserNotice("   ")
	if !strings.Contains(empty, "No he podido escuchar tu nota de voz") {
		t.Errorf("empty reason breaks the user notice:\n%s", empty)
	}
}
