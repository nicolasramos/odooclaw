package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
)

// ---------------------------------------------------------------------------
// Test infrastructure: fake STT/TTS servers, a fake recorder and a simulated
// Twilio caller speaking the same WebSocket protocol the operator uses (spec
// D7: deterministic E2E without spending real minutes).
// ---------------------------------------------------------------------------

type fakeRecorder struct {
	mu   sync.Mutex
	recs []CallRecord
	seen chan CallRecord
}

func newFakeRecorder() *fakeRecorder {
	return &fakeRecorder{seen: make(chan CallRecord, 16)}
}

func (f *fakeRecorder) OnCallEnded(_ context.Context, rec CallRecord) {
	f.mu.Lock()
	f.recs = append(f.recs, rec)
	f.mu.Unlock()
	select {
	case f.seen <- rec:
	default:
	}
}

func (f *fakeRecorder) last(t *testing.T, timeout time.Duration) CallRecord {
	t.Helper()
	select {
	case rec := <-f.seen:
		return rec
	case <-time.After(timeout):
		t.Fatal("timed out waiting for a call record")
		return CallRecord{}
	}
}

func (f *fakeRecorder) all() []CallRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]CallRecord, len(f.recs))
	copy(out, f.recs)
	return out
}

type testEnv struct {
	ch       *VoiceChannel
	bus      *bus.MessageBus
	recorder *fakeRecorder
	srv      *httptest.Server
	sttSrv   *httptest.Server
	ttsSrv   *httptest.Server
	sttText  atomic.Value // string
	sttCode  atomic.Value // int
	ttsRej   atomic.Value // string (voice the fake TTS rejects)
	ctx      context.Context
}

func newTestEnv(t *testing.T, mutate func(cfg *config.VoiceCallConfig)) *testEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())

	// Reset the fake-server state: tests run sequentially, and leftover values
	// from a previous test would leak into this one.
	sttTextVal.Store("hola")
	sttCodeVal.Store(200)
	ttsRejVal.Store("")

	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code, ok := sttCodeLoad().(int); ok && code != 200 {
			http.Error(w, "stt down", code)
			return
		}
		text := "hola"
		if v, ok := sttTextLoad().(string); ok {
			text = v
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": text, "language": "es"})
	}))

	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if rej, _ := ttsRejLoad().(string); rej != "" && body["voice"] == rej {
			http.Error(w, "voice not found", http.StatusBadRequest)
			return
		}
		pcm := sineSamples(24000, 100, 8000) // 100 ms at 24 kHz exercises resampling
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(buildWAV(24000, pcm))
	}))

	cfg := &config.Config{}
	cfg.Voice.STT = config.STTConfig{BaseURL: sttSrv.URL + "/v1", Model: "parakeet-tdt", Language: "es"}
	cfg.Voice.TTS = config.TTSConfig{BaseURL: ttsSrv.URL + "/v1", Model: "phonon-40m", Voice: "Alba", Format: "wav"}
	cfg.Voice.Call = config.VoiceCallConfig{
		Enabled:               true,
		AuthToken:             "testSecretToken",
		AllowList:             []string{"+34600111222"},
		AgentID:               "ocl",
		OdooUserID:            "42",
		MaxDurationSeconds:    600,
		SilenceTimeoutSeconds: 15,
	}
	if mutate != nil {
		mutate(&cfg.Voice.Call)
	}

	b := bus.NewMessageBus()
	ch, err := NewVoiceChannel(cfg, b)
	if err != nil {
		t.Fatalf("NewVoiceChannel: %v", err)
	}
	rec := newFakeRecorder()
	ch.SetRecorder(rec)
	if err := ch.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	srv := httptest.NewServer(ch)

	env := &testEnv{ch: ch, bus: b, recorder: rec, srv: srv, sttSrv: sttSrv, ttsSrv: ttsSrv, ctx: ctx}
	t.Cleanup(func() {
		cancel()
		srv.Close()
		sttSrv.Close()
		ttsSrv.Close()
		_ = ch.Stop(context.Background())
	})
	return env
}

// atomic value helpers (typed loads keep the fake servers race-free)
var (
	sttTextVal atomic.Value
	sttCodeVal atomic.Value
	ttsRejVal  atomic.Value
)

func (e *testEnv) setSTTText(s string)   { e.sttText.Store(s); sttTextVal.Store(s) }
func (e *testEnv) setSTTCode(c int)      { e.sttCode.Store(c); sttCodeVal.Store(c) }
func (e *testEnv) setTTSReject(v string) { e.ttsRej.Store(v); ttsRejVal.Store(v) }

func sttTextLoad() any { return sttTextVal.Load() }
func sttCodeLoad() any { return sttCodeVal.Load() }
func ttsRejLoad() any  { return ttsRejVal.Load() }

func sineSamples(rate, ms int, amp int16) []int16 {
	n := rate * ms / 1000
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(float64(amp) * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
	}
	return out
}

// postIncoming performs a signed Twilio-style webhook POST.
func (e *testEnv) postIncoming(t *testing.T, callSID, from string, signAgainst string) (*http.Response, string) {
	t.Helper()
	params := url.Values{}
	params.Set("CallSid", callSID)
	params.Set("From", from)
	params.Set("To", "+34900111111")
	params.Set("Direction", "inbound")
	params.Set("ConversationRelayVersion", "2024-08")

	target := signAgainst
	if target == "" {
		target = e.srv.URL + "/voice/incoming"
	}
	sig := twilioSign("testSecretToken", target, params)

	form := url.Values{}
	for k, v := range params {
		form[k] = v
	}
	req, err := http.NewRequestWithContext(e.ctx, http.MethodPost, e.srv.URL+"/voice/incoming", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build webhook request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("webhook POST: %v", err)
	}
	defer resp.Body.Close()
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	return resp, string(body[:n])
}

var streamURLRe = regexp.MustCompile(`url="([^"]+)"`)

func (e *testEnv) dialStream(t *testing.T, twiml string) *websocket.Conn {
	t.Helper()
	m := streamURLRe.FindStringSubmatch(twiml)
	if m == nil {
		t.Fatalf("TwiML has no <Stream url>: %s", twiml)
	}
	// TwiML escapes & as &amp;; a real client (Twilio) unescapes before dialing.
	streamURL := html.UnescapeString(m[1])
	conn, resp, err := websocket.DefaultDialer.DialContext(e.ctx, streamURL, nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial stream %s: %v (status %d)", m[1], err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

type wsEvent struct {
	Event string `json:"event"`
	Media struct {
		Payload string `json:"payload"`
	} `json:"media"`
	Start struct {
		StreamSid string `json:"streamSid"`
		CallSid   string `json:"callSid"`
	} `json:"start"`
}

// readAudio reads WS messages until one media event arrives; returns decoded
// mu-law payload bytes.
func readAudio(t *testing.T, conn *websocket.Conn, timeout time.Duration) []byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("read audio: %v", err)
		}
		if ev.Event == "media" {
			raw, err := base64.StdEncoding.DecodeString(ev.Media.Payload)
			if err != nil {
				t.Fatalf("decode media payload: %v", err)
			}
			return raw
		}
	}
}

func b64Encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// pushMedia sends one 20 ms frame (160 samples @ 8 kHz) of the given PCM.
func pushMedia(t *testing.T, conn *websocket.Conn, pcm []int16) {
	t.Helper()
	msg := map[string]any{
		"event": "media",
		"media": map[string]any{"payload": b64Encode(PCMToULaw(pcm))},
	}
	if err := conn.WriteJSON(msg); err != nil {
		t.Fatalf("push media: %v", err)
	}
}

func pushSpeech(t *testing.T, conn *websocket.Conn, frames int) {
	t.Helper()
	// 160 samples @ 8 kHz = 20 ms per frame; square wave amplitude 8000 is
	// far above the VAD threshold.
	frame := make([]int16, 160)
	for i := range frame {
		if i%2 == 0 {
			frame[i] = 8000
		} else {
			frame[i] = -8000
		}
	}
	for i := 0; i < frames; i++ {
		pushMedia(t, conn, frame)
	}
}

func pushSilence(t *testing.T, conn *websocket.Conn, frames int) {
	t.Helper()
	sil := make([]int16, 160) // encodes to 0xFF bytes = mu-law zero
	for i := 0; i < frames; i++ {
		pushMedia(t, conn, sil)
	}
}

func (e *testEnv) sendEvent(t *testing.T, conn *websocket.Conn, ev map[string]any) {
	t.Helper()
	if err := conn.WriteJSON(ev); err != nil {
		t.Fatalf("send event: %v", err)
	}
}

// runOneTurn drives a full caller turn: speech + silence, then waits for the
// inbound message on the bus and returns it.
func (e *testEnv) runOneTurn(t *testing.T, conn *websocket.Conn) bus.InboundMessage {
	t.Helper()
	inboundCh := make(chan bus.InboundMessage, 1)
	go func() {
		msg, ok := e.bus.ConsumeInbound(e.ctx)
		if ok {
			inboundCh <- msg
		} else {
			inboundCh <- bus.InboundMessage{}
		}
	}()

	pushSpeech(t, conn, 30)  // 600 ms >= 400 ms minimum speech
	pushSilence(t, conn, 50) // 1000 ms >= 700 ms minimum silence

	select {
	case msg := <-inboundCh:
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the transcribed turn on the bus")
		return bus.InboundMessage{}
	}
}

// ---------------------------------------------------------------------------
// Webhook security (acceptance criteria F27, F28, F29)
// ---------------------------------------------------------------------------

func TestWebhookRejectsMissingSignature(t *testing.T) {
	env := newTestEnv(t, nil)
	params := url.Values{"CallSid": []string{"CS_x"}, "From": []string{"+34600111222"}}
	req, _ := http.NewRequestWithContext(env.ctx, http.MethodPost, env.srv.URL+"/voice/incoming", strings.NewReader(params.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// No X-Twilio-Signature header.
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
	rec := env.recorder.last(t, 2*time.Second)
	if !rec.Rejected || rec.Outcome != OutcomeDeniedSignature {
		t.Errorf("record = %+v, want rejected denied_signature", rec)
	}
}

func TestWebhookRejectsWrongSigningToken(t *testing.T) {
	env := newTestEnv(t, nil)
	params := url.Values{}
	params.Set("CallSid", "CS_x")
	params.Set("From", "+34600111222")
	// Signed with the WRONG token.
	sig := twilioSign("attackerToken", env.srv.URL+"/voice/incoming", params)
	form := url.Values{}
	for k, v := range params {
		form[k] = v
	}
	req, _ := http.NewRequestWithContext(env.ctx, http.MethodPost, env.srv.URL+"/voice/incoming", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestWebhookSignatureUsesPublicBaseURL(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.PublicBaseURL = "https://public.example.test"
	})
	params := url.Values{}
	params.Set("CallSid", "CS_pub")
	params.Set("From", "+34600111222")

	// Signature over the PUBLIC url: accepted.
	form := url.Values{}
	for k, v := range params {
		form[k] = v
	}
	req, _ := http.NewRequestWithContext(env.ctx, http.MethodPost, env.srv.URL+"/voice/incoming", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", twilioSign("testSecretToken", "https://public.example.test/voice/incoming", params))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body[:n]), "<Stream") {
		t.Fatalf("public-URL signature rejected: status %d body %s", resp.StatusCode, body[:n])
	}
	if !strings.Contains(string(body[:n]), "wss://public.example.test/voice/stream") {
		t.Errorf("stream URL should use the public base: %s", body[:n])
	}

	// Signature over the internal derived URL: rejected.
	req2, _ := http.NewRequestWithContext(env.ctx, http.MethodPost, env.srv.URL+"/voice/incoming", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("X-Twilio-Signature", twilioSign("testSecretToken", env.srv.URL+"/voice/incoming", params))
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("POST2: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("internal-URL signature accepted: status %d", resp2.StatusCode)
	}
}

func TestWebhookEmptyAllowlistDeniesAll(t *testing.T) {
	// Acceptance criterion 28: empty allowlist => no call is answered.
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.AllowList = nil
	})
	resp, body := env.postIncoming(t, "CS_deny", "+34600111222", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (TwiML deny)", resp.StatusCode)
	}
	if strings.Contains(body, "<Stream") {
		t.Errorf("call was answered with empty allowlist: %s", body)
	}
	if !strings.Contains(body, "<Say") || !strings.Contains(body, "<Hangup") {
		t.Errorf("deny TwiML should say a brief message and hang up: %s", body)
	}
	rec := env.recorder.last(t, 2*time.Second)
	if !rec.Rejected || rec.Outcome != OutcomeDeniedAllowlist {
		t.Errorf("record = %+v, want rejected denied_allowlist", rec)
	}
}

func TestWebhookDeniesNumberNotInAllowlist(t *testing.T) {
	env := newTestEnv(t, nil) // allowlist: +34600111222 only
	resp, body := env.postIncoming(t, "CS_other", "+34699887766", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if strings.Contains(body, "<Stream") {
		t.Errorf("unlisted number answered: %s", body)
	}
	rec := env.recorder.last(t, 2*time.Second)
	if !rec.Rejected || rec.Outcome != OutcomeDeniedAllowlist {
		t.Errorf("record = %+v, want denied_allowlist", rec)
	}
}

func TestStreamRejectsMissingToken(t *testing.T) {
	// Acceptance criterion 29: the WSS endpoint rejects connections without
	// the ephemeral token.
	env := newTestEnv(t, nil)
	resp, err := http.Get(env.srv.URL + "/voice/stream?call_sid=CS_x")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 without token", resp.StatusCode)
	}

	// With an expired/forged token: also rejected.
	badToken := IssueStreamToken("wrongSecret", "CS_x", time.Minute, time.Now())
	resp2, err := http.Get(env.srv.URL + "/voice/stream?call_sid=CS_x&token=" + url.QueryEscape(badToken))
	if err != nil {
		t.Fatalf("GET stream2: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 with wrong-secret token", resp2.StatusCode)
	}
}

// ---------------------------------------------------------------------------
// Voice selection (acceptance criteria C11, C12) and defaults
// ---------------------------------------------------------------------------

func TestResolveVoicePerBotAndLanguage(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.Voice = "X"
		cfg.Voices = map[string]string{"ocl:es": "Aldo", "es": "Alicia"}
	})
	if got := env.ch.resolveVoice("ocl", "es"); got != "Aldo" {
		t.Errorf("resolveVoice(ocl, es) = %q, want Aldo", got)
	}
	if got := env.ch.resolveVoice("other", "es"); got != "Alicia" {
		t.Errorf("resolveVoice(other, es) = %q, want Alicia", got)
	}
	if got := env.ch.resolveVoice("ocl", "fr"); got != "X" {
		t.Errorf("resolveVoice(ocl, fr) = %q, want channel default X", got)
	}

	env2 := newTestEnv(t, nil) // no Voices, Voice "" -> built-in default
	if got := env2.ch.resolveVoice("ocl", "es"); got != "Alba" {
		t.Errorf("resolveVoice default = %q, want Alba", got)
	}
}

func TestVoiceCallDefaults(t *testing.T) {
	d := withDefaults(config.VoiceCallConfig{})
	if d.Language != "es" {
		t.Errorf("Language = %q, want es", d.Language)
	}
	if d.MaxDurationSeconds != 600 || d.MaxToolCalls != 20 || d.MaxConcurrentCalls != 2 {
		t.Errorf("limits = %d/%d/%d, want 600/20/2", d.MaxDurationSeconds, d.MaxToolCalls, d.MaxConcurrentCalls)
	}
	if d.SilenceTimeoutSeconds != 15 || d.HoldPromptAfterSeconds != 2 {
		t.Errorf("timers = %d/%d, want 15/2", d.SilenceTimeoutSeconds, d.HoldPromptAfterSeconds)
	}
	if d.VadThreshold != 500 || d.MinSpeechMS != 400 || d.MinSilenceMS != 700 {
		t.Errorf("VAD = %d/%d/%d, want 500/400/700", d.VadThreshold, d.MinSpeechMS, d.MinSilenceMS)
	}
	if d.Greeting == "" || d.Farewell == "" || d.HoldPrompt == "" || d.BusyPrompt == "" ||
		d.NotAllowedPrompt == "" || d.DurationWarning == "" || d.CostWarning == "" ||
		d.ToolLimitPrompt == "" || d.VoiceErrorPrompt == "" {
		t.Error("caller-facing prompts must have Spanish defaults")
	}
	if d.CostPerMinuteUSD <= 0 || d.MetricsKeep != 100 {
		t.Errorf("cost/keep = %v/%d", d.CostPerMinuteUSD, d.MetricsKeep)
	}
}

func TestNewVoiceChannelValidatesConfig(t *testing.T) {
	base := func() *config.Config {
		cfg := &config.Config{}
		cfg.Voice.STT = config.STTConfig{BaseURL: "http://127.0.0.1:9/v1"}
		cfg.Voice.TTS = config.TTSConfig{BaseURL: "http://127.0.0.1:9/v1"}
		cfg.Voice.Call = config.VoiceCallConfig{Enabled: true, AuthToken: "tok"}
		return cfg
	}
	b := bus.NewMessageBus()

	cfg := base()
	cfg.Voice.Call.AuthToken = ""
	if _, err := NewVoiceChannel(cfg, b); err == nil {
		t.Error("missing auth_token should fail construction")
	}

	cfg = base()
	cfg.Voice.STT.BaseURL = ""
	if _, err := NewVoiceChannel(cfg, b); err == nil {
		t.Error("missing STT endpoint should fail construction")
	}

	cfg = base()
	cfg.Voice.TTS.BaseURL = ""
	if _, err := NewVoiceChannel(cfg, b); err == nil {
		t.Error("missing TTS endpoint should fail construction")
	}

	if _, err := NewVoiceChannel(base(), b); err != nil {
		t.Errorf("valid config failed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Metrics endpoint (acceptance criterion B9)
// ---------------------------------------------------------------------------

func TestMetricsEndpointTokenGated(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.MetricsToken = "mtok"
	})
	// With token: 200 + JSON report.
	resp, err := http.Get(env.srv.URL + "/voice/metrics?token=mtok")
	if err != nil {
		t.Fatalf("GET metrics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var rep MetricsReport
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}

	// Without token / wrong token: 401.
	for _, tok := range []string{"", "wrong"} {
		u := env.srv.URL + "/voice/metrics"
		if tok != "" {
			u += "?token=" + tok
		}
		r2, err := http.Get(u)
		if err != nil {
			t.Fatalf("GET metrics %q: %v", tok, err)
		}
		r2.Body.Close()
		if r2.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: status = %d, want 401", tok, r2.StatusCode)
		}
	}
}

func TestMetricsEndpointDisabledWithoutToken(t *testing.T) {
	env := newTestEnv(t, nil) // MetricsToken empty
	resp, err := http.Get(env.srv.URL + "/voice/metrics")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404 when metrics disabled", resp.StatusCode)
	}
}

// ---------------------------------------------------------------------------
// Concurrency limits (acceptance criterion D21)
// ---------------------------------------------------------------------------

func TestBusyWhenConcurrencyFull(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.MaxConcurrentCalls = 1
		// Both callers allowed: the second must be denied by the concurrency
		// cap, not by the allowlist (checked first, spec D6).
		cfg.AllowList = []string{"+34600111222", "+34600111223"}
	})
	// First call: webhook + WebSocket (kept open).
	_, body := env.postIncoming(t, "CS_one", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_one"}})
	// Wait until the call is registered (greeting audio proves it is live).
	readAudio(t, conn, 5*time.Second)

	// Second webhook while the first call is active: busy.
	resp, body2 := env.postIncoming(t, "CS_two", "+34600111223", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if strings.Contains(body2, "<Stream") {
		t.Errorf("second call answered while at concurrency limit: %s", body2)
	}
	if !strings.Contains(body2, "<Hangup") {
		t.Errorf("busy response should hang up: %s", body2)
	}
	rec := env.recorder.last(t, 2*time.Second)
	if !rec.Rejected || rec.Outcome != OutcomeDeniedBusy {
		t.Errorf("record = %+v, want denied_busy", rec)
	}
	_ = conn.Close()
}

func TestBusyWhenCallerAlreadyActive(t *testing.T) {
	env := newTestEnv(t, nil) // default concurrency 2, but 1 per caller
	_, body := env.postIncoming(t, "CS_one", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_one"}})
	readAudio(t, conn, 5*time.Second)

	// Same caller, different call SID: rejected (one call per caller).
	resp, body2 := env.postIncoming(t, "CS_two", "+34 600 111 222", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if strings.Contains(body2, "<Stream") {
		t.Errorf("second call from the same caller answered: %s", body2)
	}
	rec := env.recorder.last(t, 2*time.Second)
	if !rec.Rejected || rec.Outcome != OutcomeDeniedBusy {
		t.Errorf("record = %+v, want denied_busy", rec)
	}
	_ = conn.Close()
}

func TestChannelStopClosesActiveCall(t *testing.T) {
	env := newTestEnv(t, nil)
	_, body := env.postIncoming(t, "CS_stop", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_one"}})
	readAudio(t, conn, 5*time.Second)

	if err := env.ch.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeShutdown {
		t.Errorf("outcome = %q, want shutdown", rec.Outcome)
	}
}
