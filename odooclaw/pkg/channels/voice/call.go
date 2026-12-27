package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/identity"
	"github.com/nicolasramos/odooclaw/pkg/logger"
)

// errCallClosed marks writes attempted after the call is gone. Audio errors
// are never retried by the manager (a replayed sentence would be heard
// twice), they end the call instead.
var errCallClosed = errors.New("voice: call closed")

// mediaEvent is one Twilio Media Streams frame (start / media / stop).
type mediaEvent struct {
	Event string `json:"event"`
	Media struct {
		Payload string `json:"payload"` // base64 mu-law, 8 kHz
	} `json:"media"`
	Start struct {
		StreamSID string `json:"streamSid"`
		CallSID   string `json:"callSid"`
	} `json:"start"`
}

// Call is one live telephone call: a WebSocket to the operator plus the
// per-call state (buffered turn audio, VAD, timers, counters).
type Call struct {
	ch         *VoiceChannel
	conn       *websocket.Conn
	id         string // Twilio CallSid; doubles as the bus ChatID
	caller     string // normalized caller number (E.164-ish)
	startedAt  time.Time
	sessionKey string

	writeMu sync.Mutex // gorilla/websocket: exactly one writer at a time
	stateMu sync.Mutex // turns / transcript / buffer / streamSID / latencies

	turns         int
	transcript    []string
	turnBuf       []int16 // caller audio since the last turn end, 16 kHz
	streamSID     string
	greetingMS    float64
	turnLatencies []float64

	detector *TurnDetector

	toolCalls       atomic.Int64
	playing         atomic.Bool // agent audio on the wire: half-duplex discard
	closed          atomic.Bool
	firstAudio      atomic.Bool // greeting latency recorded once
	processingTurn  atomic.Bool // one STT turn at a time per call
	responded       atomic.Bool // agent answer started for this turn
	holdPlayed      atomic.Bool // hold notice spoken at most once per turn
	answerPhase     atomic.Bool // a turn is awaiting its response audio
	latencyRecorded atomic.Bool
	pendingAudioEnd atomic.Int64 // unix nano: caller speech end awaiting answer

	timersMu                                      sync.Mutex
	warnTimer, killTimer, silenceTimer, holdTimer *time.Timer

	closeOnce sync.Once
}

func newCall(ch *VoiceChannel, conn *websocket.Conn, callSID, caller string) *Call {
	return &Call{
		ch:         ch,
		conn:       conn,
		id:         callSID,
		caller:     caller,
		startedAt:  time.Now(),
		sessionKey: ch.sessionKey(callSID),
		detector:   NewTurnDetector(agentSampleRate, ch.cfg.VadThreshold, ch.cfg.MinSpeechMS, ch.cfg.MinSilenceMS),
	}
}

// run drives the call: greeting, then the media read loop until hangup.
// Every exit path funnels through closeCall exactly once (deferred default:
// the caller hung up after a normal exchange).
func (c *Call) run() {
	defer c.closeCall(OutcomeCompleted)

	c.startTimers()
	// Twilio Media Streams only exists after its `start` frame: media written
	// before it carries an empty streamSid and the operator drops it. Record
	// the stream id first, then greet the caller.
	if !c.waitForStart() {
		return
	}
	if err := c.speak(c.ch.cfg.Greeting); err != nil {
		logger.WarnCF(ChannelName, "Greeting synthesis failed", map[string]any{
			"call_id": c.id, "error": err.Error(),
		})
		c.closeCall(OutcomeTTSError)
		return
	}

	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return // caller hangup or transport loss
		}
		var ev mediaEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			logger.DebugCF(ChannelName, "Unparseable stream frame dropped", map[string]any{
				"call_id": c.id, "error": err.Error(),
			})
			continue
		}
		switch ev.Event {
		case "start":
			c.stateMu.Lock()
			c.streamSID = ev.Start.StreamSID
			c.stateMu.Unlock()
		case "media":
			c.handleMedia(ev.Media.Payload)
		case "stop":
			return
		}
	}
}

// waitForStart blocks until the operator's `start` frame arrives and records
// its streamSid. Returns false when the connection ends or `stop` comes first.
// Frames before `start` (media without a stream id) are ignored: the operator
// discards media for an unknown stream.
func (c *Call) waitForStart() bool {
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return false
		}
		var ev mediaEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			logger.DebugCF(ChannelName, "Unparseable stream frame dropped", map[string]any{
				"call_id": c.id, "error": err.Error(),
			})
			continue
		}
		switch ev.Event {
		case "start":
			c.stateMu.Lock()
			c.streamSID = ev.Start.StreamSID
			c.stateMu.Unlock()
			return true
		case "stop":
			return false
		}
	}
}

// handleMedia buffers one caller frame and feeds the end-of-turn detector.
func (c *Call) handleMedia(payload string) {
	if c.playing.Load() {
		// Half-duplex (spec F1): caller audio while the agent speaks is
		// discarded and the turn detector restarts. Barge-in is F2. Agent
		// audio is activity, so the silence timeout is re-armed.
		c.resetSilenceTimer()
		c.detector.Reset()
		return
	}

	ulaw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return
	}
	pcm := Resample(ULawToPCM(ulaw), callerSampleRate, agentSampleRate)
	if frameRMS(pcm) >= c.detector.rmsThreshold {
		// Only actual caller voice re-arms the silence timeout: on a quiet
		// line the operator keeps sending 20 ms silence frames, so resetting
		// on every media frame would never let the timeout fire.
		c.resetSilenceTimer()
	}

	c.stateMu.Lock()
	if len(c.turnBuf) < maxTurnSamples {
		c.turnBuf = append(c.turnBuf, pcm...)
	}
	turnDone := c.detector.Feed(pcm)
	var buffered []int16
	if turnDone {
		buffered = c.turnBuf
		c.turnBuf = nil
	}
	c.stateMu.Unlock()

	if turnDone && len(buffered) > 0 {
		go c.processTurn(buffered)
	}
}

// processTurn transcribes one completed caller turn and publishes it on the
// agent bus exactly like a chat message would be (channel=voice, per-call
// session, dedicated Odoo user as sender — spec D4/D16).
func (c *Call) processTurn(buffered []int16) {
	if !c.processingTurn.CompareAndSwap(false, true) {
		return // a turn is already in flight; the next one follows
	}
	defer c.processingTurn.Store(false)

	cfg := c.ch.cfg
	c.pendingAudioEnd.Store(time.Now().UnixNano())
	c.answerPhase.Store(false)
	c.latencyRecorded.Store(false)
	c.responded.Store(false)
	c.holdPlayed.Store(false)
	if cfg.HoldPromptAfterSeconds > 0 {
		c.setHoldTimer(time.Duration(cfg.HoldPromptAfterSeconds) * time.Second)
	}

	// STT consumes a file: stage the turn as 16 kHz PCM WAV.
	f, err := os.CreateTemp("", "odooclaw-voice-turn-*.wav")
	if err != nil {
		logger.WarnCF(ChannelName, "Turn temp file failed", map[string]any{"call_id": c.id, "error": err.Error()})
		return
	}
	path := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(path) }()

	if err := WriteWAV(path, buffered, agentSampleRate); err != nil {
		logger.WarnCF(ChannelName, "Turn WAV write failed", map[string]any{"call_id": c.id, "error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	resp, err := c.ch.stt.Transcribe(ctx, path)
	if err != nil {
		// Criterion C14: a spoken notice, never silence, never a technical error.
		logger.WarnCF(ChannelName, "Transcription failed; closing call", map[string]any{
			"call_id": c.id, "error": err.Error(),
		})
		c.speakBestEffort(cfg.VoiceErrorPrompt)
		c.closeCall(OutcomeSTTError)
		return
	}

	text := strings.TrimSpace(resp.Text)
	if text == "" {
		return // nothing recognized; stay on the line
	}

	c.stateMu.Lock()
	c.turns++
	c.transcript = append(c.transcript, text)
	turnNum := c.turns
	c.stateMu.Unlock()

	senderID := strings.TrimSpace(cfg.OdooUserID)
	if senderID == "" {
		senderID = "voice:" + c.id
	}
	msg := bus.InboundMessage{
		Channel:  ChannelName,
		SenderID: senderID,
		Sender: bus.SenderInfo{
			Platform:    ChannelName,
			PlatformID:  c.caller,
			CanonicalID: identity.BuildCanonicalID(ChannelName, c.caller),
		},
		ChatID:     c.id,
		Content:    text,
		Peer:       bus.Peer{Kind: "direct", ID: "voice:" + c.id},
		SessionKey: c.sessionKey,
		Metadata: map[string]string{
			"call_id":       c.id,
			"caller_number": c.caller,
		},
	}
	if err := c.ch.bus.PublishInbound(ctx, msg); err != nil {
		logger.WarnCF(ChannelName, "Publish failed; closing call", map[string]any{
			"call_id": c.id, "error": err.Error(),
		})
		c.speakBestEffort(cfg.VoiceErrorPrompt)
		c.closeCall(OutcomeError)
		return
	}
	logger.InfoCF(ChannelName, "Caller turn published", map[string]any{
		"call_id": c.id, "chars": len(text), "turn": turnNum,
	})
}

// deliver speaks one agent response (from the bus outbound side).
func (c *Call) deliver(msg bus.OutboundMessage) {
	cfg := c.ch.cfg

	// Per-call tool budget (spec D4/D18): the agent loop reports how many
	// tool calls this response consumed via message metadata.
	if v := msg.Metadata["tool_calls"]; v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			c.toolCalls.Add(int64(n))
		}
	}

	c.markResponded()

	if cfg.MaxToolCalls > 0 && int(c.toolCalls.Load()) >= cfg.MaxToolCalls {
		c.speakBestEffort(cfg.ToolLimitPrompt)
		c.closeCall(OutcomeLimitTools)
		return
	}
	if cfg.MaxCostUSD > 0 && c.estimateCost() >= cfg.MaxCostUSD {
		c.speakBestEffort(cfg.CostWarning)
		c.closeCall(OutcomeLimitCost)
		return
	}

	for _, sentence := range SplitSentences(msg.Content) {
		if err := c.speak(sentence); err != nil {
			logger.WarnCF(ChannelName, "Response synthesis failed; closing call", map[string]any{
				"call_id": c.id, "error": err.Error(),
			})
			c.speakBestEffort(cfg.VoiceErrorPrompt)
			c.closeCall(OutcomeTTSError)
			return
		}
	}
}

// markResponded records that the agent started answering this turn: the hold
// timer dies and response audio starts being measured.
func (c *Call) markResponded() {
	c.responded.Store(true)
	c.answerPhase.Store(true)
	c.timersMu.Lock()
	if c.holdTimer != nil {
		c.holdTimer.Stop()
		c.holdTimer = nil
	}
	c.timersMu.Unlock()
}

// speak synthesizes one text and writes it to the caller as mu-law 8 kHz.
// An unknown voice falls back to the built-in default (criterion C12).
func (c *Call) speak(text string) error {
	text = strings.TrimSpace(text)
	if text == "" || c.closed.Load() {
		return nil
	}
	cfg := c.ch.cfg

	c.playing.Store(true)
	defer c.playing.Store(false)

	voice := c.ch.resolveVoice(cfg.AgentID, cfg.Language)
	data, err := c.ch.tts.SynthesizeWithVoice(context.Background(), text, voice)
	if err != nil && voice != defaultVoiceName {
		logger.WarnCF(ChannelName, "Voice rejected by engine; falling back", map[string]any{
			"call_id": c.id, "voice": voice, "error": err.Error(),
		})
		data, err = c.ch.tts.SynthesizeWithVoice(context.Background(), text, defaultVoiceName)
	}
	if err != nil {
		return err
	}

	pcm, rate, err := ParseWAV(data)
	if err != nil {
		return fmt.Errorf("parse tts wav: %w", err)
	}
	out := Resample(pcm, rate, callerSampleRate)
	return c.writeAudio(PCMToULaw(out))
}

// speakBestEffort speaks a caller-facing notice; failures are logged only.
func (c *Call) speakBestEffort(text string) {
	if err := c.speak(text); err != nil {
		logger.WarnCF(ChannelName, "Spoken notice failed", map[string]any{
			"call_id": c.id, "error": err.Error(),
		})
	}
}

// writeAudio pushes one mu-law payload to the caller over the stream.
func (c *Call) writeAudio(ulaw []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if c.closed.Load() {
		return errCallClosed
	}
	c.stateMu.Lock()
	sid := c.streamSID
	c.stateMu.Unlock()

	frame := map[string]any{
		"event":     "media",
		"media":     map[string]any{"payload": base64.StdEncoding.EncodeToString(ulaw)},
		"streamSid": sid,
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	err := c.conn.WriteJSON(frame)

	if c.firstAudio.CompareAndSwap(false, true) {
		c.stateMu.Lock()
		c.greetingMS = float64(time.Since(c.startedAt).Microseconds()) / 1000.0
		c.stateMu.Unlock()
	}
	c.noteAnswerAudio()
	return err
}

// noteAnswerAudio records the caller-perceived latency of one answered turn:
// speech end -> first response audio (spec D2 metrics).
func (c *Call) noteAnswerAudio() {
	if !c.answerPhase.Load() {
		return
	}
	if !c.latencyRecorded.CompareAndSwap(false, true) {
		return
	}
	end := c.pendingAudioEnd.Load()
	if end == 0 {
		return
	}
	latencyMS := float64(time.Since(time.Unix(0, end)).Microseconds()) / 1000.0
	c.stateMu.Lock()
	c.turnLatencies = append(c.turnLatencies, latencyMS)
	c.stateMu.Unlock()
}

// estimateCost is the running operator-cost estimate (spec D3/D4).
func (c *Call) estimateCost() float64 {
	rate := c.ch.cfg.CostPerMinuteUSD
	if rate <= 0 {
		return 0
	}
	return time.Since(c.startedAt).Seconds() / 60.0 * rate
}

// ---------------------------------------------------------------------------
// Timers: duration warning/kill, caller silence, per-turn hold notice.
// ---------------------------------------------------------------------------

func (c *Call) startTimers() {
	cfg := c.ch.cfg
	if cfg.MaxDurationSeconds > 0 {
		maxDur := time.Duration(cfg.MaxDurationSeconds) * time.Second
		// Criterion D19: warn at 80% of the budget, farewell + hangup at 100%.
		c.warnTimer = time.AfterFunc(maxDur*8/10, func() {
			if c.closed.Load() {
				return
			}
			c.speakBestEffort(cfg.DurationWarning)
		})
		c.killTimer = time.AfterFunc(maxDur, func() {
			if c.closed.Load() {
				return
			}
			c.speakBestEffort(cfg.Farewell)
			c.closeCall(OutcomeLimitDuration)
		})
	}
	c.resetSilenceTimer()
}

// resetSilenceTimer (re)arms the no-caller-audio timeout.
func (c *Call) resetSilenceTimer() {
	cfg := c.ch.cfg
	if cfg.SilenceTimeoutSeconds <= 0 {
		return
	}
	c.timersMu.Lock()
	if c.silenceTimer != nil {
		c.silenceTimer.Stop()
	}
	c.silenceTimer = time.AfterFunc(time.Duration(cfg.SilenceTimeoutSeconds)*time.Second, func() {
		if c.closed.Load() {
			return
		}
		logger.InfoCF(ChannelName, "Silence timeout; closing call", map[string]any{"call_id": c.id})
		c.speakBestEffort(cfg.Farewell)
		c.closeCall(OutcomeSilenceTimeout)
	})
	c.timersMu.Unlock()
}

// setHoldTimer arms the brief "one moment" notice for a slow agent answer
// (criterion B8): spoken once, only if the agent has not responded yet.
func (c *Call) setHoldTimer(d time.Duration) {
	if d <= 0 {
		return
	}
	c.timersMu.Lock()
	if c.holdTimer != nil {
		c.holdTimer.Stop()
	}
	c.holdTimer = time.AfterFunc(d, func() {
		if c.closed.Load() || c.responded.Load() {
			return
		}
		if c.holdPlayed.CompareAndSwap(false, true) {
			c.speakBestEffort(c.ch.cfg.HoldPrompt)
		}
	})
	c.timersMu.Unlock()
}

func (c *Call) stopTimers() {
	c.timersMu.Lock()
	for _, tm := range []*time.Timer{c.warnTimer, c.killTimer, c.silenceTimer, c.holdTimer} {
		if tm != nil {
			tm.Stop()
		}
	}
	c.warnTimer, c.killTimer, c.silenceTimer, c.holdTimer = nil, nil, nil, nil
	c.timersMu.Unlock()
}

// ---------------------------------------------------------------------------
// Close: exactly once per call — registry cleanup, metrics, durable record.
// ---------------------------------------------------------------------------

func (c *Call) closeCall(outcome string) {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.stopTimers()

		_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_ = c.conn.Close()
		c.ch.removeCall(c)

		ended := time.Now()
		durS := ended.Sub(c.startedAt).Seconds()
		cost := durS / 60.0 * c.ch.cfg.CostPerMinuteUSD

		c.stateMu.Lock()
		turns := c.turns
		transcript := strings.Join(c.transcript, " ")
		greetingMS := c.greetingMS
		latencies := append([]float64(nil), c.turnLatencies...)
		c.stateMu.Unlock()
		tools := int(c.toolCalls.Load())

		rec := CallRecord{
			CallID:     c.id,
			Direction:  "inbound",
			Caller:     c.caller,
			SessionKey: c.sessionKey,
			AgentID:    c.ch.cfg.AgentID,
			OdooUserID: c.ch.cfg.OdooUserID,
			StartedAt:  c.startedAt,
			EndedAt:    ended,
			DurationS:  durS,
			Turns:      turns,
			ToolCalls:  tools,
			Outcome:    outcome,
			Transcript: transcript,
			EstCostUSD: cost,
		}
		c.ch.metrics.Add(CallMetrics{
			CallID:      c.id,
			Caller:      c.caller,
			Outcome:     outcome,
			Turns:       turns,
			ToolCalls:   tools,
			CostUSD:     cost,
			GreetingMS:  greetingMS,
			TurnLatency: latencies,
			DurationS:   durS,
		})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.ch.getRecorder().OnCallEnded(ctx, rec)

		logger.InfoCF(ChannelName, "Call ended", map[string]any{
			"call_id": c.id, "caller": c.caller, "outcome": outcome,
			"duration_s": durS, "turns": turns, "tool_calls": tools,
		})
	})
}
