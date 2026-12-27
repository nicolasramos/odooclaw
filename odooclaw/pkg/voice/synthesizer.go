package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/logger"
)

// Synthesizer turns text into audio through any OpenAI-compatible
// /v1/audio/speech endpoint (Phonon, Qwen3-TTS, Piper server, ElevenLabs,
// OpenAI). Like the Transcriber, the endpoint is configuration, not code.
// An empty BaseURL means synthesis is disabled (NewSynthesizer returns nil).
type Synthesizer struct {
	baseURL string
	model   string
	voice   string
	apiKey  string
	format  string
	client  *http.Client
}

// NewSynthesizer builds a synthesizer from the voice.tts config block. It
// returns nil when no endpoint is configured.
func NewSynthesizer(cfg config.TTSConfig) *Synthesizer {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = "tts-1"
	}
	format := strings.TrimSpace(cfg.Format)
	if format == "" {
		format = "wav"
	}
	return &Synthesizer{
		baseURL: base,
		model:   model,
		voice:   strings.TrimSpace(cfg.Voice),
		apiKey:  cfg.APIKey,
		format:  format,
		client:  &http.Client{Timeout: 60 * time.Second},
	}
}

// IsAvailable reports whether a usable endpoint is configured.
func (s *Synthesizer) IsAvailable() bool {
	return s != nil && s.baseURL != ""
}

// Synthesize renders text with the configured voice and returns the raw audio
// bytes in the configured response format (wav by default).
func (s *Synthesizer) Synthesize(ctx context.Context, text string) ([]byte, error) {
	return s.SynthesizeWithVoice(ctx, text, s.voice)
}

// SynthesizeWithVoice renders text with an explicit voice override (used by
// the voice-call channel to apply the per-bot/per-language voice choice).
func (s *Synthesizer) SynthesizeWithVoice(ctx context.Context, text, voice string) ([]byte, error) {
	if !s.IsAvailable() {
		return nil, fmt.Errorf("no speech synthesis endpoint configured")
	}
	payload := map[string]any{
		"model":           s.model,
		"input":           text,
		"response_format": s.format,
	}
	if voice != "" {
		payload["voice"] = voice
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal speech request: %w", err)
	}

	url := s.baseURL + "/audio/speech"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build speech request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if s.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.apiKey)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("speech request: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read speech response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		logger.ErrorCF("voice", "Speech API error", map[string]any{
			"url":         url,
			"status_code": resp.StatusCode,
			"response":    string(data[:min(len(data), 512)]),
		})
		return nil, fmt.Errorf("speech API returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data[:min(len(data), 256)])))
	}
	return data, nil
}
