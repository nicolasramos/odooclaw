package voice

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/config"
)

func TestSynthesizerUnavailableWithoutBaseURL(t *testing.T) {
	s := NewSynthesizer(config.TTSConfig{})
	if s != nil {
		t.Fatal("NewSynthesizer with empty config should be nil")
	}
	var nilSyn *Synthesizer
	if nilSyn.IsAvailable() {
		t.Fatal("nil synthesizer should not be available")
	}
}

func TestSynthesizerPostsOpenAICompatibleRequest(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotBody   map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFFfakeaudiodata"))
	}))
	defer srv.Close()

	s := NewSynthesizer(config.TTSConfig{
		BaseURL: srv.URL + "/v1",
		Model:   "phonon-40m",
		Voice:   "Alba",
		Format:  "wav",
	})
	if !s.IsAvailable() {
		t.Fatal("synthesizer with BaseURL should be available")
	}

	audio, err := s.Synthesize(context.Background(), "Hola, ¿en qué puedo ayudarte?")
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if string(audio) != "RIFFfakeaudiodata" {
		t.Errorf("audio = %q, want the server payload", audio)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/v1/audio/speech" {
		t.Errorf("path = %q, want /v1/audio/speech", gotPath)
	}
	if gotBody["input"] != "Hola, ¿en qué puedo ayudarte?" {
		t.Errorf("input = %v", gotBody["input"])
	}
	if gotBody["model"] != "phonon-40m" {
		t.Errorf("model = %v", gotBody["model"])
	}
	if gotBody["voice"] != "Alba" {
		t.Errorf("voice = %v, want configured voice Alba", gotBody["voice"])
	}
	if gotBody["response_format"] != "wav" {
		t.Errorf("response_format = %v", gotBody["response_format"])
	}
}

func TestSynthesizerVoiceOverride(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		_, _ = w.Write([]byte("x"))
	}))
	defer srv.Close()

	s := NewSynthesizer(config.TTSConfig{BaseURL: srv.URL + "/v1", Voice: "Alba"})
	if _, err := s.SynthesizeWithVoice(context.Background(), "hola", "Aldo"); err != nil {
		t.Fatalf("SynthesizeWithVoice: %v", err)
	}
	if gotBody["voice"] != "Aldo" {
		t.Errorf("voice = %v, want override Aldo", gotBody["voice"])
	}
}

func TestSynthesizerErrorOnNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "voice not found", http.StatusInternalServerError)
	}))
	defer srv.Close()

	s := NewSynthesizer(config.TTSConfig{BaseURL: srv.URL + "/v1"})
	_, err := s.Synthesize(context.Background(), "hola")
	if err == nil {
		t.Fatal("expected error on 500")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error %q should mention the status code", err.Error())
	}
}

func TestSynthesizerSendsAPIKey(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("x"))
	}))
	defer srv.Close()

	s := NewSynthesizer(config.TTSConfig{BaseURL: srv.URL + "/v1", APIKey: "sk-test"})
	if _, err := s.Synthesize(context.Background(), "hola"); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if gotAuth != "Bearer sk-test" {
		t.Errorf("Authorization = %q", gotAuth)
	}
}
