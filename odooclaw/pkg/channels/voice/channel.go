// Package voice implements the web voice-call channel (NRA-6794 F1): the user
// starts a call from the Odoo Discuss UI, the browser streams PCM16 audio over
// a WebSocket authenticated with a short-lived HMAC token issued by Odoo, and
// the agent answers with TTS audio, line-by-line transcript and barge-in.
//
// Call flow (spec F1):
//
//	auth (first control message, token) -> ready -> greeting
//	-> PCM frames (16 kHz in) -> energy VAD -> turn end -> STT
//	-> same agent bus as chat channels (channel=voice, one session per call:
//	"agent:<agent>:voice:<callID>") -> TTS per sentence (24 kHz out)
//	-> interrupt/end control messages.
//
// Security is fail-closed everywhere (spec D6/A35): the channel does not mount
// without voice.web.enabled, a >= 32-byte shared token secret and the gateway
// public URL; every WebSocket must authenticate with a valid v1 token within
// the auth window or is closed with 1008; the token never appears in a URL.
package voice

import (
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	pkgvoice "github.com/nicolasramos/odooclaw/pkg/voice"
)

// ChannelName is the bus channel name and factory registration key.
const ChannelName = "voice"

// maxWSFrameBytes caps one inbound frame: 1 MiB is far beyond 40 ms of
// PCM16 mono audio, so anything larger is malformed or hostile.
const maxWSFrameBytes = 1 << 20

// WebhookWSPath is where the Manager mounts the call WebSocket endpoint.
const WebhookWSPath = "/voice/web/ws"

// MetricsPath serves the p50/p95 report, gated by voice.web.metrics_token.
const MetricsPath = "/voice/metrics"

// speechToText is the STT seam (pkgvoice.Transcriber satisfies it); tests
// inject fakes.
type speechToText interface {
	IsAvailable() bool
	Transcribe(ctx context.Context, audioFilePath string) (*pkgvoice.TranscriptionResponse, error)
}

// textToSpeech is the TTS seam (pkgvoice.Synthesizer satisfies it).
type textToSpeech interface {
	IsAvailable() bool
	Synthesize(ctx context.Context, text string) ([]byte, error)
	SynthesizeWithVoice(ctx context.Context, text, voice string) ([]byte, error)
}

// CallSessionSummary is handed to the injected session sink when a call ends,
// so the session registry can carry a one-line summary (spec D5/A30).
type CallSessionSummary struct {
	UserID   string // Odoo res.users.id from the token
	Document string // "call:<callID>"
	Subject  string // "voice:<callID>"
	Summary  string // first line of the last exchange
	Turns    int
}

// VoiceWebChannel serves browser voice calls over WebSocket. It is an
// http.Handler: the Manager mounts it on the shared webhook server under
// WebhookWSPath (and MetricsPath as an extra path).
type VoiceWebChannel struct {
	*channels.BaseChannel

	cfg WebSettings
	b   *bus.MessageBus
	stt speechToText
	tts textToSpeech

	metrics *MetricsStore

	recorderMu sync.RWMutex
	recorder   CallRecorder

	sinkMu sync.RWMutex
	sink   func(CallSessionSummary)

	upgrader websocket.Upgrader

	callsMu sync.Mutex
	calls   map[string]*Call
}

// NewVoiceWebChannel builds the web voice channel from the full gateway
// config. Fail-closed (A35): it errors when the channel is disabled, when the
// shared token secret is shorter than 32 bytes, when the public URL (token
// audience) is missing, or when either speech endpoint is not configured.
func NewVoiceWebChannel(cfg *config.Config, b *bus.MessageBus) (*VoiceWebChannel, error) {
	if !cfg.Voice.Web.Enabled {
		return nil, errors.New("voice.web.enabled is false")
	}
	w := withDefaults(cfg.Voice.Web)
	if len(w.TokenSecret) < minSecretBytes {
		return nil, fmt.Errorf("voice.web.token_secret must be at least %d bytes", minSecretBytes)
	}
	if w.PublicURL == "" {
		return nil, errors.New("voice.web.public_url is required (token audience)")
	}
	stt := pkgvoice.NewTranscriber(cfg.Voice.STT)
	if stt == nil || !stt.IsAvailable() {
		return nil, errors.New("voice.stt.base_url is required (speech-to-text endpoint)")
	}
	tts := pkgvoice.NewSynthesizer(cfg.Voice.TTS)
	if tts == nil || !tts.IsAvailable() {
		return nil, errors.New("voice.tts.base_url is required (text-to-speech endpoint)")
	}
	ch := &VoiceWebChannel{
		BaseChannel: channels.NewBaseChannel(ChannelName, cfg, b, nil),
		cfg:         w,
		b:           b,
		stt:         stt,
		tts:         tts,
		metrics:     NewMetricsStore(w.MetricsKeep),
		recorder:    LogRecorder{},
		calls:       make(map[string]*Call),
	}
	ch.upgrader = websocket.Upgrader{
		HandshakeTimeout: 10 * time.Second,
		// The browser origin is the Odoo host; authentication happens at the
		// first control message (token), not at the handshake, so any origin
		// may upgrade and will be rejected without a valid token.
		CheckOrigin: func(*http.Request) bool { return true },
	}
	return ch, nil
}

func init() {
	channels.RegisterFactory(ChannelName, func(cfg *config.Config, b *bus.MessageBus) (channels.Channel, error) {
		return NewVoiceWebChannel(cfg, b)
	})
}

// Start marks the channel running. The HTTP server (Manager) drives the
// endpoint; there is nothing to poll.
func (ch *VoiceWebChannel) Start(ctx context.Context) error {
	ch.SetRunning(true)
	logger.InfoCF("channels", "Voice web channel started", map[string]any{
		"path":       WebhookWSPath,
		"concurrent": ch.cfg.MaxConcurrentCalls,
	})
	return nil
}

// Stop ends every live call and marks the channel stopped.
func (ch *VoiceWebChannel) Stop(ctx context.Context) error {
	ch.callsMu.Lock()
	live := make([]*Call, 0, len(ch.calls))
	for _, c := range ch.calls {
		live = append(live, c)
	}
	ch.callsMu.Unlock()
	for _, c := range live {
		c.closeCall(OutcomeShutdown)
	}
	ch.SetRunning(false)
	return nil
}

// IsAllowed is always false: calls are authenticated by the WebSocket token,
// never by the generic channel allowlist (fail-closed, D6).
func (ch *VoiceWebChannel) IsAllowed(senderID string) bool { return false }

// IsAllowedSender is always false, like IsAllowed.
func (ch *VoiceWebChannel) IsAllowedSender(sender bus.SenderInfo) bool { return false }

// ReasoningChannelID is empty: voice calls do not forward reasoning.
func (ch *VoiceWebChannel) ReasoningChannelID() string { return "" }

// WebhookPath mounts the call WebSocket on the shared HTTP server.
func (ch *VoiceWebChannel) WebhookPath() string { return WebhookWSPath }

// WebhookExtraPaths also serves the metrics report endpoint.
func (ch *VoiceWebChannel) WebhookExtraPaths() []string { return []string{MetricsPath} }

// ServeHTTP dispatches the two mounted paths.
func (ch *VoiceWebChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case WebhookWSPath:
		ch.handleWS(w, r)
	case MetricsPath:
		ch.handleMetrics(w, r)
	default:
		http.NotFound(w, r)
	}
}

// Send delivers an agent response to the live call identified by ChatID.
// Unknown ChatIDs (call already ended) are dropped silently: outbound
// delivery for a finished call is not an error.
func (ch *VoiceWebChannel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	ch.callsMu.Lock()
	call, ok := ch.calls[msg.ChatID]
	ch.callsMu.Unlock()
	if !ok {
		logger.DebugCF("channels", "Voice Send for unknown call dropped", map[string]any{
			"chat_id": msg.ChatID,
		})
		return nil
	}
	return call.deliver(ctx, msg)
}

// SetCallRecorder swaps the durable per-call record sink (tests, future
// Odoo delivery).
func (ch *VoiceWebChannel) SetCallRecorder(r CallRecorder) {
	if r == nil {
		return
	}
	ch.recorderMu.Lock()
	ch.recorder = r
	ch.recorderMu.Unlock()
}

// SetCallSessionSink installs the closure that touches the session registry
// with a one-line summary when a call ends (spec A30). The gateway wires it
// to the agent registry; the channel never opens the SQLite registry itself
// (NRA-6602: one handle only).
func (ch *VoiceWebChannel) SetCallSessionSink(sink func(CallSessionSummary)) {
	ch.sinkMu.Lock()
	ch.sink = sink
	ch.sinkMu.Unlock()
}

func (ch *VoiceWebChannel) record(rec CallRecord) {
	ch.recorderMu.RLock()
	r := ch.recorder
	ch.recorderMu.RUnlock()
	if r != nil {
		r.OnCallEnded(context.Background(), rec)
	}
}

func (ch *VoiceWebChannel) summarize(s CallSessionSummary) {
	ch.sinkMu.RLock()
	sink := ch.sink
	ch.sinkMu.RUnlock()
	if sink != nil {
		sink(s)
	}
}

// acquire admits a new call for the token subject, enforcing the global and
// per-user concurrency limits. It returns the denial code ("busy",
// "per_user_limit") or "" when admitted.
func (ch *VoiceWebChannel) acquire(sub string) (*Call, string) {
	ch.callsMu.Lock()
	defer ch.callsMu.Unlock()
	if len(ch.calls) >= ch.cfg.MaxConcurrentCalls {
		return nil, "busy"
	}
	perUser := 0
	for _, c := range ch.calls {
		if c.userID == sub {
			perUser++
		}
	}
	if perUser >= ch.cfg.MaxCallsPerUser {
		return nil, "per_user_limit"
	}
	call := newCall(ch, sub)
	ch.calls[call.callID] = call
	return call, ""
}

func (ch *VoiceWebChannel) release(callID string) {
	ch.callsMu.Lock()
	delete(ch.calls, callID)
	ch.callsMu.Unlock()
}

// handleWS runs the WebSocket lifecycle: auth window -> admit -> call.run.
func (ch *VoiceWebChannel) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := ch.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.WarnCF("channels", "voice ws upgrade failed", map[string]any{"error": err.Error()})
		return
	}
	conn.SetReadLimit(maxWSFrameBytes)

	// The auth message must be the FIRST message and arrive inside the auth
	// window (D3). Anything else closes with 1008 and no audio processing.
	conn.SetReadDeadline(time.Now().Add(time.Duration(ch.cfg.AuthTimeoutSeconds) * time.Second))
	mt, data, err := conn.ReadMessage()
	if err != nil || mt != websocket.TextMessage {
		ch.rejectWS(conn, "auth_timeout")
		return
	}
	var ctl wsControl
	if err := json.Unmarshal(data, &ctl); err != nil || ctl.Type != "auth" {
		ch.rejectWS(conn, "auth_required")
		return
	}
	claims, verr := VerifyToken(ctl.Token, ch.cfg.TokenSecret, ch.cfg.PublicURL, time.Now())
	if verr != nil {
		ch.record(CallRecord{
			CallID: "", Caller: "", SessionKey: "", Direction: "inbound",
			StartedAt: time.Now(), EndedAt: time.Now(),
			Rejected: true, RejectReason: verr.Code, Outcome: OutcomeDeniedToken,
		})
		ch.rejectWS(conn, verr.Code)
		return
	}
	conn.SetReadDeadline(time.Time{}) // authenticated: no more deadline

	call, denial := ch.acquire(claims.Sub)
	if denial != "" {
		code := denial
		if denial == "per_user_limit" {
			code = "per_user_limit"
		}
		ch.record(CallRecord{
			Direction: "inbound", Caller: claims.Sub,
			StartedAt: time.Now(), EndedAt: time.Now(),
			Rejected: true, RejectReason: code, Outcome: OutcomeDeniedBusy,
		})
		ch.rejectWS(conn, code)
		return
	}
	call.conn = conn
	go call.run()
}

// rejectWS sends one error event (best effort) and closes with policy 1008.
func (ch *VoiceWebChannel) rejectWS(conn *websocket.Conn, code string) {
	_ = conn.WriteJSON(wsEvent{Type: "error", Code: code})
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, code),
		time.Now().Add(time.Second),
	)
	_ = conn.Close()
	logger.InfoCF("channels", "Voice ws rejected", map[string]any{"code": code})
}

// handleMetrics serves the p50/p95 report behind the metrics token.
func (ch *VoiceWebChannel) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if ch.cfg.MetricsToken == "" {
		http.Error(w, "metrics endpoint disabled", http.StatusForbidden)
		return
	}
	provided := r.Header.Get("X-OdooClaw-Voice-Token")
	if provided == "" {
		provided = r.URL.Query().Get("token")
	}
	if subtle.ConstantTimeCompare([]byte(provided), []byte(ch.cfg.MetricsToken)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	report := ch.metrics.Report()
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	if err := enc.Encode(report); err != nil {
		logger.WarnCF("channels", "voice metrics encode failed", map[string]any{"error": err.Error()})
	}
}

// voiceCallID mints the per-call identifier (spec D5: document call:<id>).
func voiceCallID() string {
	b := make([]byte, 8)
	if _, err := crand.Read(b); err != nil {
		return "call_" + strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return "call_" + fmt.Sprintf("%x", b)
}
