package voice

import (
	"context"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
)

// Fail-closed configuration semantics (spec A35/D6): the web voice channel
// must refuse to mount unless it can authenticate calls and complete them.

func baseWebCfg() *config.Config {
	cfg := &config.Config{}
	cfg.Voice.Web.Enabled = true
	cfg.Voice.Web.TokenSecret = testSecret
	cfg.Voice.Web.PublicURL = "http://gateway.test:8080"
	cfg.Voice.STT.BaseURL = "http://stt.test/v1"
	cfg.Voice.TTS.BaseURL = "http://tts.test/v1"
	return cfg
}

func TestFactoryFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*config.Config)
	}{
		{"disabled", func(c *config.Config) { c.Voice.Web.Enabled = false }},
		{"short secret", func(c *config.Config) { c.Voice.Web.TokenSecret = strings.Repeat("x", 31) }},
		{"empty secret", func(c *config.Config) { c.Voice.Web.TokenSecret = "" }},
		{"empty public url", func(c *config.Config) { c.Voice.Web.PublicURL = "" }},
		{"no stt endpoint", func(c *config.Config) { c.Voice.STT.BaseURL = "" }},
		{"no tts endpoint", func(c *config.Config) { c.Voice.TTS.BaseURL = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseWebCfg()
			tc.mutate(cfg)
			ch, err := NewVoiceWebChannel(cfg, bus.NewMessageBus())
			if err == nil {
				ch.Stop(context.Background())
				t.Fatalf("NewVoiceWebChannel must fail for %s", tc.name)
			}
			if ch != nil {
				t.Errorf("must return a nil channel on failure")
			}
		})
	}
}

func TestFactorySucceedsWithValidConfig(t *testing.T) {
	ch, err := NewVoiceWebChannel(baseWebCfg(), bus.NewMessageBus())
	if err != nil {
		t.Fatalf("NewVoiceWebChannel: %v", err)
	}
	defer ch.Stop(context.Background())
	if ch.Name() != "voice" {
		t.Errorf("Name = %q, want voice", ch.Name())
	}
	if p := ch.WebhookPath(); p != "/voice/web/ws" {
		t.Errorf("WebhookPath = %q, want /voice/web/ws", p)
	}
	extras := ch.WebhookExtraPaths()
	found := false
	for _, p := range extras {
		if p == "/voice/metrics" {
			found = true
		}
	}
	if !found {
		t.Errorf("WebhookExtraPaths = %v, want /voice/metrics", extras)
	}
}

// The channel is never reachable through the generic bus allowlist path:
// calls are authenticated by the WebSocket token, not by channel config.
func TestIsAllowedDeniesEverything(t *testing.T) {
	ch, err := NewVoiceWebChannel(baseWebCfg(), bus.NewMessageBus())
	if err != nil {
		t.Fatalf("NewVoiceWebChannel: %v", err)
	}
	defer ch.Stop(context.Background())
	if ch.IsAllowed("42") {
		t.Error("IsAllowed must be false: the web channel is token-authenticated only")
	}
	if ch.IsAllowedSender(bus.SenderInfo{Platform: "web", PlatformID: "42"}) {
		t.Error("IsAllowedSender must be false")
	}
}

func TestWithDefaultsAppliesSpecValues(t *testing.T) {
	cfg := baseWebCfg()
	w := withDefaults(cfg.Voice.Web)
	checks := []struct {
		name string
		got  int
		want int
	}{
		{"sample rate", w.SampleRate, 24000},
		{"capture rate", w.CaptureRate, 16000},
		{"max tokens", w.MaxTokens, 256},
		{"max tools", w.MaxTools, 8},
		{"max tool iterations", w.MaxToolIterations, 4},
		{"max tool calls", w.MaxToolCalls, 20},
		{"tool result max chars", w.ToolResultMaxChars, 1500},
		{"max concurrent calls", w.MaxConcurrentCalls, 2},
		{"max calls per user", w.MaxCallsPerUser, 1},
		{"max duration seconds", w.MaxDurationSeconds, 600},
		{"silence timeout seconds", w.SilenceTimeoutSeconds, 30},
		{"hold prompt after seconds", w.HoldPromptAfterSeconds, 2},
		{"auth timeout seconds", w.AuthTimeoutSeconds, 5},
		{"metrics keep", w.MetricsKeep, 100},
		{"vad threshold", w.VadThreshold, 500},
		{"min speech ms", w.MinSpeechMS, 400},
		{"min silence ms", w.MinSilenceMS, 700},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
	if w.Voice == "" {
		t.Error("voice must default to a concrete voice name")
	}
	if w.Language != "es" {
		t.Errorf("language = %q, want es", w.Language)
	}
	if !strings.Contains(w.VoiceInstruction, "1 a 3 frases") {
		t.Errorf("voice instruction = %q, want it to mandate 1-3 sentence answers", w.VoiceInstruction)
	}
}

func TestWithDefaultsClampsHardCaps(t *testing.T) {
	cfg := baseWebCfg()
	cfg.Voice.Web.MaxTokens = 4096
	cfg.Voice.Web.MaxTools = 64
	cfg.Voice.Web.SampleRate = 48000
	w := withDefaults(cfg.Voice.Web)
	if w.MaxTokens > 256 {
		t.Errorf("MaxTokens = %d, must be clamped to <= 256 (spec D4)", w.MaxTokens)
	}
	if w.MaxTools > 8 {
		t.Errorf("MaxTools = %d, must be clamped to <= 8 (spec D4)", w.MaxTools)
	}
	if w.SampleRate <= 0 {
		t.Errorf("SampleRate = %d, must stay positive", w.SampleRate)
	}
}

// The Manager must mount the channel when voice.web.enabled and skip it
// otherwise (spec A35: default-deny).
func TestManagerMountsVoiceWhenEnabled(t *testing.T) {
	m, err := channels.NewManager(baseWebCfg(), bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.StopAll(context.Background())
	found := false
	for _, name := range m.GetEnabledChannels() {
		if name == "voice" {
			found = true
		}
	}
	if !found {
		t.Errorf("GetEnabledChannels = %v, want voice mounted", m.GetEnabledChannels())
	}
}

func TestManagerSkipsVoiceWhenDisabled(t *testing.T) {
	cfg := baseWebCfg()
	cfg.Voice.Web.Enabled = false
	m, err := channels.NewManager(cfg, bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.StopAll(context.Background())
	for _, name := range m.GetEnabledChannels() {
		if name == "voice" {
			t.Error("voice must not mount when voice.web.enabled is false")
		}
	}
}
