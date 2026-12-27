package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// Voice profile tests (spec D4/D8): a turn arriving on channel "voice" runs
// with the voice profile — short system prompt with the voice instruction,
// capped iterations, capped tool selection, small max_tokens, thinking
// disabled — without mutating the shared agent instance (concurrent calls).

type captureCall struct {
	messages []providers.Message
	tools    []providers.ToolDefinition
	model    string
	opts     map[string]any
}

type voiceCaptureProvider struct {
	mu    sync.Mutex
	calls []captureCall
	resps []*providers.LLMResponse // cycled when exhausted
	err   error
}

func (p *voiceCaptureProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, captureCall{messages, tools, model, opts})
	if p.err != nil {
		return nil, p.err
	}
	if len(p.resps) == 0 {
		return &providers.LLMResponse{Content: "ok", FinishReason: "stop"}, nil
	}
	r := p.resps[0]
	if len(p.resps) > 1 {
		p.resps = p.resps[1:]
	}
	return r, nil
}

func (p *voiceCaptureProvider) GetDefaultModel() string { return "voice-test-model" }

func (p *voiceCaptureProvider) lastCall(t *testing.T) captureCall {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.calls) == 0 {
		t.Fatal("provider was never called")
	}
	return p.calls[len(p.calls)-1]
}

func (p *voiceCaptureProvider) numCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func newVoiceTestLoop(t *testing.T, provider providers.LLMProvider) (*AgentLoop, *config.Config) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "voice-agent-test-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(tmpDir) })
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         tmpDir,
				Model:             "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
	cfg.Voice.Web.Enabled = true
	cfg.Voice.Web.TokenSecret = strings.Repeat("s", 32)
	cfg.Voice.Web.PublicURL = "http://gateway.test:8080"
	cfg.Voice.Web.Model = "voice-model"
	cfg.Voice.Web.VoiceInstruction = "responde en 1 a 3 frases, en español, sin markdown ni listas."
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	return al, cfg
}

func voiceInbound(callID string) bus.InboundMessage {
	return bus.InboundMessage{
		Channel:  "voice",
		SenderID: "42",
		Sender:   bus.SenderInfo{Platform: "web", PlatformID: "42"},
		ChatID:   callID,
		Content:  "hola",
		Metadata: map[string]string{
			"voice_call_id":         callID,
			"session_document":      "call:" + callID,
			"tool_result_max_chars": "1500",
		},
	}
}

func TestVoiceTurnOverridesLLMOptions(t *testing.T) {
	provider := &voiceCaptureProvider{}
	al, _ := newVoiceTestLoop(t, provider)

	msg := voiceInbound("call_1")
	if _, err := al.processMessage(context.Background(), msg); err != nil {
		t.Fatalf("processMessage: %v", err)
	}
	call := provider.lastCall(t)
	if call.model != "voice-model" {
		t.Errorf("model = %q, want voice-model override", call.model)
	}
	if got := call.opts["max_tokens"]; got != 256 {
		t.Errorf("max_tokens = %v, want 256", got)
	}
	if got, ok := call.opts["chat_template_kwargs"].(map[string]any); !ok || got["enable_thinking"] != false {
		t.Errorf("chat_template_kwargs = %v, want {enable_thinking: false}", call.opts["chat_template_kwargs"])
	}
	if temp, ok := call.opts["temperature"].(float64); ok && temp > 0.5 {
		t.Errorf("temperature = %v, want a low voice temperature", temp)
	}
	// The system prompt must carry the voice instruction, not the full chat prompt.
	if len(call.messages) == 0 || call.messages[0].Role != "system" {
		t.Fatal("first message must be the system prompt")
	}
	sys := call.messages[0].Content
	if !strings.Contains(sys, "1 a 3 frases") {
		t.Errorf("system prompt must contain the voice instruction, got %d chars", len(sys))
	}
	if strings.Contains(sys, "AGENTS.md") || len(sys) > 6000 {
		t.Errorf("voice system prompt must stay minimal, got %d chars", len(sys))
	}
}

func TestNonVoiceTurnKeepsNormalProfile(t *testing.T) {
	provider := &voiceCaptureProvider{}
	al, _ := newVoiceTestLoop(t, provider)

	msg := bus.InboundMessage{
		Channel: "telegram", SenderID: "1", ChatID: "2", Content: "hola",
	}
	if _, err := al.processMessage(context.Background(), msg); err != nil {
		t.Fatalf("processMessage: %v", err)
	}
	call := provider.lastCall(t)
	if call.model != "test-model" {
		t.Errorf("model = %q, want the agent's own model", call.model)
	}
	if got := call.opts["max_tokens"]; got != 4096 {
		t.Errorf("max_tokens = %v, want the configured 4096", got)
	}
	if _, ok := call.opts["chat_template_kwargs"]; ok {
		t.Error("chat_template_kwargs must not be sent for non-voice turns")
	}
}

func TestVoiceTurnCapsToolIterations(t *testing.T) {
	// The provider keeps asking for a tool: the voice cap (4) must stop the
	// loop even though the agent allows 10 iterations.
	provider := &voiceCaptureProvider{}
	ghost := providers.ToolCall{Name: "ghost_tool", Arguments: map[string]any{}}
	for i := 0; i < 10; i++ {
		provider.resps = append(provider.resps, &providers.LLMResponse{
			ToolCalls:    []providers.ToolCall{ghost},
			FinishReason: "tool_calls",
		})
	}
	al, _ := newVoiceTestLoop(t, provider)

	msg := voiceInbound("call_2")
	if _, err := al.processMessage(context.Background(), msg); err != nil {
		t.Fatalf("processMessage: %v", err)
	}
	if n := provider.numCalls(); n != 4 {
		t.Errorf("Chat calls = %d, want the voice cap of 4 iterations", n)
	}
}

func TestResolveVoiceSessionKey(t *testing.T) {
	key := resolveVoiceSessionKey("voice", map[string]string{"voice_call_id": "call_9"}, "main")
	if key != "agent:main:voice:call_9" {
		t.Errorf("session key = %q, want agent:main:voice:call_9", key)
	}
	if k := resolveVoiceSessionKey("telegram", nil, "main"); k != "" {
		t.Errorf("non-voice channel must not synthesize a voice key, got %q", k)
	}
	if k := resolveVoiceSessionKey("voice", nil, "main"); k != "" {
		t.Errorf("voice without call id must not synthesize, got %q", k)
	}
}

func TestBuildMessagesHonorsToolResultMaxCharsMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	cb := NewContextBuilder(tmpDir, 100000, 4000)
	history := []providers.Message{
		{Role: "user", Content: "cuéntame las facturas"},
		{Role: "assistant", Content: "", ToolCalls: []providers.ToolCall{{ID: "call_1", Name: "t"}}},
		{Role: "tool", ToolCallID: "call_1", Content: strings.Repeat("x", 500)},
	}
	msgs := cb.BuildMessages(history, "", "hola", nil, "voice", "call_1", "42",
		map[string]string{"tool_result_max_chars": "20"})
	var toolMsg string
	for _, m := range msgs {
		if m.ToolCallID != "" {
			toolMsg = m.Content
		}
	}
	if toolMsg == "" {
		t.Fatal("tool message missing from built messages")
	}
	if len(toolMsg) > 200 {
		t.Errorf("tool result not masked to ~20 chars, got %d chars", len(toolMsg))
	}
	if !strings.Contains(toolMsg, "truncated") {
		t.Errorf("masked tool result must say truncated, got %q", toolMsg)
	}
}

func TestTouchSessionRegistryHonorsDocumentOverride(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	opts := processOptions{
		SessionKey:  "agent:main:voice:call_5",
		Channel:     "voice",
		SenderID:    "42",
		UserMessage: "hola",
		Metadata: map[string]string{
			"voice_call_id":    "call_5",
			"session_document": "call:call_5",
			"session_subject":  "voice:call_5",
		},
	}
	id, document := touchSessionRegistry(agent, opts)
	if id == "" {
		t.Fatal("session id must be returned")
	}
	if document != "call:call_5" {
		t.Errorf("document = %q, want the call document override", document)
	}
	list, err := reg.List("42", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected one session, got %d (err %v)", len(list), err)
	}
	if list[0].Document != "call:call_5" {
		t.Errorf("registry document = %q, want call:call_5", list[0].Document)
	}
}

func TestProcessMessageWithStatsAccumulatesToolCallsAndUsage(t *testing.T) {
	provider := &voiceCaptureProvider{}
	ghost := providers.ToolCall{Name: "ghost_tool", Arguments: map[string]any{}}
	provider.resps = []*providers.LLMResponse{
		{
			ToolCalls:    []providers.ToolCall{ghost},
			FinishReason: "tool_calls",
			Usage:        &providers.UsageInfo{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30},
		},
		{
			Content:      "listo",
			FinishReason: "stop",
			Usage:        &providers.UsageInfo{PromptTokens: 30, CompletionTokens: 40, TotalTokens: 70},
		},
	}
	al, _ := newVoiceTestLoop(t, provider)

	msg := voiceInbound("call_7")
	response, stats, err := al.processMessageWithStats(context.Background(), msg)
	if err != nil {
		t.Fatalf("processMessageWithStats: %v", err)
	}
	if response != "listo" {
		t.Errorf("response = %q, want listo", response)
	}
	if stats.ToolCalls != 1 {
		t.Errorf("ToolCalls = %d, want 1", stats.ToolCalls)
	}
	if stats.PromptTokens != 40 || stats.CompletionTokens != 60 {
		t.Errorf("usage = %d/%d, want 40/60", stats.PromptTokens, stats.CompletionTokens)
	}
}
