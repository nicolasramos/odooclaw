// Package voice implements the real-time voice call channel (NRA-6794 F1):
// an inbound telephone channel driven by Twilio Media Streams over WebSocket.
//
// Call flow (spec F1):
//
//	Twilio webhook (TwiML) -> ephemeral WSS token -> bidirectional media stream
//	-> mu-law 8 kHz <-> PCM 16 kHz codec -> energy VAD (end-of-turn)
//	-> STT at turn end -> same agent bus as chat channels (channel=voice,
//	one session per call: "agent:<agent>:voice:<callID>") -> TTS per sentence
//	-> audio back to the caller.
//
// Security is fail-closed everywhere (spec D6): an empty allowlist denies
// every caller, webhooks without a valid operator signature are rejected and
// logged, and the WebSocket endpoint requires an ephemeral per-call token.
package voice

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/routing"
	pkgvoice "github.com/nicolasramos/odooclaw/pkg/voice"
)

const (
	// ChannelName is the bus channel name and factory registration key.
	ChannelName = "voice"

	// defaultVoiceName is the built-in fallback voice (phonon-40m, es).
	defaultVoiceName = "Alba"

	// streamTokenTTL bounds how long an ephemeral WebSocket token stays valid.
	streamTokenTTL = 5 * time.Minute

	// callerSampleRate is the Twilio Media Streams transport rate (mu-law).
	callerSampleRate = 8000
	// agentSampleRate is the rate STT operates at; caller audio is resampled.
	agentSampleRate = 16000

	// maxTurnSamples caps one buffered caller turn (60 s at 16 kHz).
	maxTurnSamples = agentSampleRate * 60
)

// VoiceChannel answers telephone calls through the configured operator
// (Twilio in F1). It is an http.Handler: the Manager mounts it on the shared
// webhook server under "/voice/".
type VoiceChannel struct {
	*channels.BaseChannel

	cfg      config.VoiceCallConfig // with defaults applied
	bus      *bus.MessageBus
	stt      *pkgvoice.Transcriber
	tts      *pkgvoice.Synthesizer
	metrics  *MetricsStore
	upgrader websocket.Upgrader

	recorderMu sync.RWMutex
	recorder   CallRecorder

	callsMu  sync.Mutex
	calls    map[string]*Call  // by Twilio CallSid
	byCaller map[string]string // normalized caller number -> CallSid
}

// NewVoiceChannel builds the channel from the full gateway config. It fails
// fast when the operator signing secret or either speech endpoint is missing:
// a half-configured call channel would answer calls it cannot complete.
func NewVoiceChannel(cfg *config.Config, b *bus.MessageBus) (*VoiceChannel, error) {
	callCfg := withDefaults(cfg.Voice.Call)
	if strings.TrimSpace(callCfg.AuthToken) == "" {
		return nil, errors.New("voice.call.auth_token is required (operator webhook signing secret)")
	}
	stt := pkgvoice.NewTranscriber(cfg.Voice.STT)
	if stt == nil {
		return nil, errors.New("voice.stt.base_url is required (speech-to-text endpoint)")
	}
	tts := pkgvoice.NewSynthesizer(cfg.Voice.TTS)
	if tts == nil {
		return nil, errors.New("voice.tts.base_url is required (text-to-speech endpoint)")
	}
	return &VoiceChannel{
		BaseChannel: channels.NewBaseChannel(ChannelName, cfg, b, callCfg.AllowList),
		cfg:         callCfg,
		bus:         b,
		stt:         stt,
		tts:         tts,
		metrics:     NewMetricsStore(callCfg.MetricsKeep),
		calls:       map[string]*Call{},
		byCaller:    map[string]string{},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 65536,
			// The stream endpoint is authenticated by the ephemeral per-call
			// token in the query string (issued by the signed webhook), not
			// by browser origin.
			CheckOrigin: func(*http.Request) bool { return true },
		},
	}, nil
}

// SetRecorder installs the durable sink for call records (F1 default:
// LogRecorder; Odoo delivery plugs in through the same interface).
func (c *VoiceChannel) SetRecorder(r CallRecorder) {
	if r == nil {
		return
	}
	c.recorderMu.Lock()
	c.recorder = r
	c.recorderMu.Unlock()
}

func (c *VoiceChannel) getRecorder() CallRecorder {
	c.recorderMu.RLock()
	defer c.recorderMu.RUnlock()
	if c.recorder == nil {
		return LogRecorder{}
	}
	return c.recorder
}

// Start marks the channel running; the HTTP server itself is shared and is
// already up by the time channels start.
func (c *VoiceChannel) Start(_ context.Context) error {
	if c.IsRunning() {
		return nil
	}
	c.SetRunning(true)
	logger.InfoCF(ChannelName, "Voice call channel started", map[string]any{
		"allowlisted_numbers": len(c.cfg.AllowList),
		"max_concurrent":      c.cfg.MaxConcurrentCalls,
	})
	return nil
}

// Stop halts the channel and closes every active call (outcome "shutdown").
func (c *VoiceChannel) Stop(_ context.Context) error {
	c.SetRunning(false)
	c.callsMu.Lock()
	active := make([]*Call, 0, len(c.calls))
	for _, call := range c.calls {
		active = append(active, call)
	}
	c.callsMu.Unlock()
	for _, call := range active {
		call.closeCall(OutcomeShutdown)
	}
	logger.InfoCF(ChannelName, "Voice call channel stopped", map[string]any{"calls_closed": len(active)})
	return nil
}

// IsAllowed overrides the permissive BaseChannel default: voice is public
// ingress, so the allowlist check is fail-closed (empty list denies all).
// The webhook layer enforces the same rule before answering a call.
func (c *VoiceChannel) IsAllowed(senderID string) bool {
	return NumberAllowed(c.cfg.AllowList, senderID)
}

// IsAllowedSender overrides BaseChannel with the fail-closed number match.
func (c *VoiceChannel) IsAllowedSender(sender bus.SenderInfo) bool {
	return NumberAllowed(c.cfg.AllowList, sender.PlatformID)
}

// ---------------------------------------------------------------------------
// HTTP surface: /voice/incoming (webhook), /voice/stream (media WS),
// /voice/metrics (p50/p95 report).
// ---------------------------------------------------------------------------

// WebhookPath mounts the whole "/voice/" subtree on the shared server.
func (c *VoiceChannel) WebhookPath() string { return "/voice/" }

// ServeHTTP dispatches the voice endpoints.
func (c *VoiceChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case "/voice/incoming":
		c.handleIncoming(w, r)
	case "/voice/stream":
		c.handleStream(w, r)
	case "/voice/metrics":
		c.handleMetrics(w, r)
	default:
		http.NotFound(w, r)
	}
}

// requestProto honours the reverse-proxy protocol header.
func (c *VoiceChannel) requestProto(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-Proto"); fwd != "" {
		return strings.TrimSpace(strings.Split(fwd, ",")[0])
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// requestBaseURL is the origin Twilio sees: the configured public base when
// set, otherwise derived from the request (X-Forwarded-Proto + Host).
func (c *VoiceChannel) requestBaseURL(r *http.Request) string {
	if base := strings.TrimSpace(c.cfg.PublicBaseURL); base != "" {
		return strings.TrimRight(base, "/")
	}
	return c.requestProto(r) + "://" + r.Host
}

// wsBase swaps an http(s) origin for its ws(s) equivalent.
func wsBase(base string) string {
	switch {
	case strings.HasPrefix(base, "https://"):
		return "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		return "ws://" + strings.TrimPrefix(base, "http://")
	default:
		return "wss://" + base
	}
}

// handleIncoming answers the operator webhook with TwiML. Every rejection is
// recorded (spec D6: log all rejected attempts, never answer silently).
func (c *VoiceChannel) handleIncoming(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	requestURL := c.requestBaseURL(r) + "/voice/incoming"
	signature := r.Header.Get("X-Twilio-Signature")
	if !VerifyTwilioSignature(c.cfg.AuthToken, signature, requestURL, r.PostForm) {
		logger.WarnCF(ChannelName, "Webhook signature rejected", map[string]any{
			"path": r.URL.Path, "remote": r.RemoteAddr,
		})
		c.recordRejected(r.PostForm.Get("CallSid"), NormalizeNumber(r.PostForm.Get("From")), OutcomeDeniedSignature)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	callSID := strings.TrimSpace(r.PostForm.Get("CallSid"))
	caller := NormalizeNumber(r.PostForm.Get("From"))

	if !NumberAllowed(c.cfg.AllowList, caller) {
		logger.InfoCF(ChannelName, "Call denied: number not allowlisted", map[string]any{"call_id": callSID})
		c.recordRejected(callSID, caller, OutcomeDeniedAllowlist)
		c.writeDenyTwiML(w, c.cfg.NotAllowedPrompt)
		return
	}
	if c.callerBusy(caller) {
		logger.InfoCF(ChannelName, "Call denied: busy", map[string]any{"call_id": callSID, "caller": caller})
		c.recordRejected(callSID, caller, OutcomeDeniedBusy)
		c.writeDenyTwiML(w, c.cfg.BusyPrompt)
		return
	}

	token := IssueStreamToken(c.cfg.AuthToken, callSID, streamTokenTTL, time.Now())
	streamURL := wsBase(c.requestBaseURL(r)) + "/voice/stream?" + url.Values{
		"call_sid": {callSID},
		"token":    {token},
		"caller":   {caller},
	}.Encode()

	twiml := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<Response>\n" +
		"  <Connect>\n" +
		"    <Stream url=\"" + html.EscapeString(streamURL) + "\"/>\n" +
		"  </Connect>\n" +
		"</Response>\n"
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, twiml)
	logger.InfoCF(ChannelName, "Call answered", map[string]any{"call_id": callSID, "caller": caller})
}

// writeDenyTwiML says a short notice and hangs up (no media stream).
func (c *VoiceChannel) writeDenyTwiML(w http.ResponseWriter, prompt string) {
	twiml := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<Response>\n" +
		"  <Say>" + html.EscapeString(prompt) + "</Say>\n" +
		"  <Hangup/>\n" +
		"</Response>\n"
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, twiml)
}

// callerBusy reports whether the concurrency cap is reached or the caller
// already has an active call (one call per caller, spec D4).
func (c *VoiceChannel) callerBusy(caller string) bool {
	c.callsMu.Lock()
	defer c.callsMu.Unlock()
	if len(c.calls) >= c.cfg.MaxConcurrentCalls {
		return true
	}
	if caller != "" {
		if _, ok := c.byCaller[caller]; ok {
			return true
		}
	}
	return false
}

// recordRejected logs one rejected attempt through the recorder (D6).
func (c *VoiceChannel) recordRejected(callSID, caller, outcome string) {
	now := time.Now()
	rec := CallRecord{
		CallID:       strings.TrimSpace(callSID),
		Direction:    "inbound",
		Caller:       caller,
		AgentID:      c.cfg.AgentID,
		OdooUserID:   c.cfg.OdooUserID,
		StartedAt:    now,
		EndedAt:      now,
		Outcome:      outcome,
		Rejected:     true,
		RejectReason: outcome,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.getRecorder().OnCallEnded(ctx, rec)
}

// handleStream upgrades a tokenized WebSocket connection into a live call.
func (c *VoiceChannel) handleStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	callSID := strings.TrimSpace(q.Get("call_sid"))
	caller := NormalizeNumber(q.Get("caller"))

	sid, ok := VerifyStreamToken(c.cfg.AuthToken, q.Get("token"), time.Now())
	if !ok || sid != callSID {
		logger.WarnCF(ChannelName, "Stream connection rejected: bad token", map[string]any{
			"call_id": callSID, "remote": r.RemoteAddr,
		})
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	conn, err := c.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.WarnCF(ChannelName, "Stream upgrade failed", map[string]any{"call_id": callSID, "error": err.Error()})
		return
	}

	call := newCall(c, conn, callSID, caller)
	c.callsMu.Lock()
	dupCaller := caller != "" && func() bool { _, ok := c.byCaller[caller]; return ok }()
	if dupCaller || len(c.calls) >= c.cfg.MaxConcurrentCalls {
		c.callsMu.Unlock()
		logger.WarnCF(ChannelName, "Stream rejected: call busy", map[string]any{"call_id": callSID, "caller": caller})
		_ = conn.Close()
		return
	}
	c.calls[callSID] = call
	if caller != "" {
		c.byCaller[caller] = callSID
	}
	c.callsMu.Unlock()

	go call.run()
}

// handleMetrics serves the p50/p95 report behind a bearer-style query token
// (spec D2). Without a configured token the route is disabled (404).
func (c *VoiceChannel) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(c.cfg.MetricsToken) == "" {
		http.NotFound(w, r)
		return
	}
	token := r.URL.Query().Get("token")
	if subtle.ConstantTimeCompare([]byte(token), []byte(c.cfg.MetricsToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(c.metrics.Report())
}

// Send delivers the agent's answer as spoken audio. Write failures never
// propagate: sendWithRetry would replay the sentence and the caller would
// hear it twice (or more), so audio errors close the call instead.
func (c *VoiceChannel) Send(_ context.Context, msg bus.OutboundMessage) error {
	if !c.IsRunning() {
		return channels.ErrNotRunning
	}
	call := c.getCall(msg.ChatID)
	if call == nil {
		logger.WarnCF(ChannelName, "Outbound for unknown call dropped", map[string]any{"chat_id": msg.ChatID})
		return nil
	}
	call.deliver(msg)
	return nil
}

func (c *VoiceChannel) getCall(callSID string) *Call {
	c.callsMu.Lock()
	defer c.callsMu.Unlock()
	return c.calls[callSID]
}

func (c *VoiceChannel) removeCall(call *Call) {
	c.callsMu.Lock()
	defer c.callsMu.Unlock()
	delete(c.calls, call.id)
	if cur, ok := c.byCaller[call.caller]; ok && cur == call.id {
		delete(c.byCaller, call.caller)
	}
}

// resolveVoice picks the TTS voice for a call (spec D3): per-agent+language
// override, then language, then the channel default, then the built-in "Alba".
func (c *VoiceChannel) resolveVoice(agentID, lang string) string {
	if agentID != "" && lang != "" {
		if v := c.cfg.Voices[agentID+":"+lang]; v != "" {
			return v
		}
	}
	if lang != "" {
		if v := c.cfg.Voices[lang]; v != "" {
			return v
		}
	}
	if v := c.cfg.Voice; v != "" {
		return v
	}
	return defaultVoiceName
}

// sessionKey is the per-call agent session: one conversation per telephone
// call, isolated from chat sessions (spec D2). Empty when no agent is pinned.
func (c *VoiceChannel) sessionKey(callSID string) string {
	agent := strings.TrimSpace(c.cfg.AgentID)
	if agent == "" {
		return ""
	}
	return "agent:" + routing.NormalizeAgentID(agent) + ":voice:" + callSID
}

// withDefaults fills every unset voice-call setting (spec D4 limits, D2 VAD
// tuning, Spanish caller-facing prompts).
func withDefaults(cfg config.VoiceCallConfig) config.VoiceCallConfig {
	if cfg.Language == "" {
		cfg.Language = "es"
	}
	if cfg.MaxDurationSeconds <= 0 {
		cfg.MaxDurationSeconds = 600
	}
	if cfg.MaxToolCalls <= 0 {
		cfg.MaxToolCalls = 20
	}
	if cfg.MaxConcurrentCalls <= 0 {
		cfg.MaxConcurrentCalls = 2
	}
	if cfg.SilenceTimeoutSeconds <= 0 {
		cfg.SilenceTimeoutSeconds = 15
	}
	if cfg.HoldPromptAfterSeconds <= 0 {
		cfg.HoldPromptAfterSeconds = 2
	}
	if cfg.MaxCostUSD < 0 {
		cfg.MaxCostUSD = 0
	}
	if cfg.CostPerMinuteUSD <= 0 {
		cfg.CostPerMinuteUSD = 0.0129 // Twilio inbound + media streams, spec D3
	}
	if cfg.MetricsKeep <= 0 {
		cfg.MetricsKeep = 100
	}
	if cfg.VadThreshold <= 0 {
		cfg.VadThreshold = 500
	}
	if cfg.MinSpeechMS <= 0 {
		cfg.MinSpeechMS = 400
	}
	if cfg.MinSilenceMS <= 0 {
		cfg.MinSilenceMS = 700
	}
	if cfg.Greeting == "" {
		cfg.Greeting = "Hola, has llamado a OdooClaw. ¿En qué puedo ayudarte?"
	}
	if cfg.Farewell == "" {
		cfg.Farewell = "Gracias por llamar a OdooClaw. Que tengas buen día."
	}
	if cfg.HoldPrompt == "" {
		cfg.HoldPrompt = "Un momento, déjame consultarlo."
	}
	if cfg.BusyPrompt == "" {
		cfg.BusyPrompt = "Lo siento, todas las líneas están ocupadas. Inténtalo más tarde."
	}
	if cfg.NotAllowedPrompt == "" {
		cfg.NotAllowedPrompt = "Lo siento, no puedo atender esta llamada."
	}
	if cfg.DurationWarning == "" {
		cfg.DurationWarning = "Te aviso que esta llamada está cerca de su límite de duración."
	}
	if cfg.CostWarning == "" {
		cfg.CostWarning = "Te aviso que hemos alcanzado el límite de esta llamada. Gracias por llamar."
	}
	if cfg.ToolLimitPrompt == "" {
		cfg.ToolLimitPrompt = "No puedo hacer más consultas en esta llamada. Gracias por llamar."
	}
	if cfg.VoiceErrorPrompt == "" {
		cfg.VoiceErrorPrompt = "Lo siento, ha habido un problema con la voz. La llamada va a terminar."
	}
	return cfg
}
