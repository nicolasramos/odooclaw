package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/logger"
)

// wsWriteTimeout bounds every server write: a peer that stopped reading must
// surface as a write error, never block the call goroutines or leak the call
// slot (NRA-6813 B1).
const wsWriteTimeout = 10 * time.Second

// wsConn is the slice of *websocket.Conn that a Call uses. Keeping it an
// interface lets the lifecycle tests substitute a stalled or fake peer.
type wsConn interface {
	ReadMessage() (messageType int, p []byte, err error)
	WriteJSON(v any) error
	WriteMessage(messageType int, data []byte) error
	WriteControl(messageType int, data []byte, deadline time.Time) error
	SetWriteDeadline(t time.Time) error
	Close() error
}

// Call is one live web voice call: a WebSocket connection, the turn VAD and
// the per-call limits. One call = one session in the registry (spec D5):
// document "call:<id>", session key "agent:<agent>:voice:<id>" composed by
// the agent loop from the voice_call_id metadata.
type Call struct {
	ch     *VoiceWebChannel
	callID string
	userID string // Odoo res.users.id from the token sub claim

	// conn is typed as the wsConn interface (not *websocket.Conn) so tests can
	// substitute a stalled peer (NRA-6813 B1).
	conn    wsConn
	writeMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc

	closedMu sync.Mutex
	closed   bool
	outcome  string

	startedAt      time.Time
	lastAudioNanos atomic.Int64

	stateMu sync.Mutex
	state   string

	// gen is the barge-in generation: every interrupt bumps it, and any speak
	// loop that captured an older generation stops at its next checkpoint.
	// The agent turn itself is NOT canceled (spec A20): the response still
	// lands in the session, it just stops being spoken.
	gen atomic.Int64
	// turnGenAtPublish records the generation when the current turn was
	// published; a response whose generation differs was interrupted while
	// thinking and is not spoken.
	turnGenAtPublish atomic.Int64

	bufMu    sync.Mutex
	turnBuf  []int16
	maxTurn  int
	turnBusy atomic.Bool
	turns    atomic.Int32
	vad      *TurnDetector

	toolCalls atomic.Int32
	costNanos atomic.Int64 // estimated cost in micro-USD (x1e6) to stay atomic
	bargeIns  atomic.Int32

	muMu           sync.Mutex
	transcript     []string
	lastAssistant  string
	turnAudioSent  bool
	speechEndAt    time.Time
	sttDoneAt      time.Time
	publishAt      time.Time
	firstAudioAt   time.Time
	turnStages     []TurnStages
	greetingMS     float64
	warnedDuration bool
	arrivalAt      time.Time

	holdMu    sync.Mutex
	holdTimer *time.Timer
}

func newCall(ch *VoiceWebChannel, userID string) *Call {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Call{
		ch:        ch,
		callID:    voiceCallID(),
		userID:    userID,
		ctx:       ctx,
		cancel:    cancel,
		startedAt: time.Now(),
		maxTurn:   ch.cfg.CaptureRate * 60,
		vad: NewTurnDetector(
			ch.cfg.CaptureRate,
			ch.cfg.VadThreshold,
			ch.cfg.MinSpeechMS,
			ch.cfg.MinSilenceMS,
		),
		state: StateListening,
	}
	c.lastAudioNanos.Store(time.Now().UnixNano())
	return c
}

func (c *Call) isClosed() bool {
	c.closedMu.Lock()
	defer c.closedMu.Unlock()
	return c.closed
}

func (c *Call) setState(s string) {
	c.stateMu.Lock()
	c.state = s
	c.stateMu.Unlock()
	c.sendEvent(wsEvent{Type: "state", State: s})
}

func (c *Call) currentState() string {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.state
}

func (c *Call) sendEvent(ev wsEvent) {
	if c.isClosed() && ev.Type != "closed" {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.conn == nil {
		return
	}
	// Bound the write: a stalled peer must not block the call forever (B1).
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	_ = c.conn.WriteJSON(ev)
}

// run drives the call: ready event, greeting, timers and the read loop.
func (c *Call) run() {
	c.sendEvent(wsEvent{
		Type:        "ready",
		CallID:      c.callID,
		SampleRate:  c.ch.cfg.SampleRate,
		CaptureRate: c.ch.cfg.CaptureRate,
		Voice:       c.ch.cfg.Voice,
		Language:    c.ch.cfg.Language,
	})
	go c.tickLoop()

	if strings.TrimSpace(c.ch.cfg.Greeting) != "" {
		c.setState(StateSpeaking)
		if err := c.speak(c.ctx, c.ch.cfg.Greeting, true); err != nil {
			return
		}
		c.recordGreetingLatency()
	}
	c.setState(StateListening)

	for {
		mt, data, err := c.conn.ReadMessage()
		if err != nil {
			// A closed call already recorded its outcome; a read error here
			// means the peer dropped (or the close frame completed).
			if !c.isClosed() {
				c.closeCall(OutcomeError)
			}
			return
		}
		switch mt {
		case websocket.BinaryMessage:
			c.handleAudio(data)
		case websocket.TextMessage:
			var ctl wsControl
			if err := c.parseControl(data, &ctl); err == nil {
				c.handleControl(ctl)
			}
		}
		if c.isClosed() {
			return
		}
	}
}

func (c *Call) parseControl(data []byte, ctl *wsControl) error {
	return json.Unmarshal(data, ctl)
}

func (c *Call) handleControl(ctl wsControl) {
	switch ctl.Type {
	case "start":
		logger.DebugCF("channels", "voice call capture started", map[string]any{"call": c.callID})
	case "interrupt":
		c.bargeIn()
	case "end":
		c.closeCall(OutcomeCompleted)
	default:
		logger.DebugCF("channels", "voice unknown control ignored", map[string]any{
			"call": c.callID, "type": ctl.Type,
		})
	}
}

func (c *Call) handleAudio(data []byte) {
	pcm := parsePCM16LE(data)
	if len(pcm) == 0 {
		return
	}
	c.lastAudioNanos.Store(time.Now().UnixNano())

	c.bufMu.Lock()
	if len(c.turnBuf) < c.maxTurn {
		c.turnBuf = append(c.turnBuf, pcm...)
	}
	ended := c.vad.Feed(pcm)
	var snapshot []int16
	if ended {
		// Copy: the buffer keeps its backing array for the next turn while
		// processTurn reads the snapshot in its own goroutine.
		snapshot = append([]int16(nil), c.turnBuf...)
		c.turnBuf = c.turnBuf[:0]
	}
	c.bufMu.Unlock()

	if ended && len(snapshot) > 0 {
		if c.turnBusy.Swap(true) {
			// A turn is still being processed; dropping this one keeps the
			// call responsive (F1 processes one turn at a time).
			logger.DebugCF("channels", "voice turn dropped: previous still processing", map[string]any{
				"call": c.callID,
			})
			return
		}
		go func() {
			defer c.turnBusy.Store(false)
			c.processTurn(snapshot)
		}()
	}
}

// bargeIn implements the server half of the interrupt (spec A20): stop
// speaking the current response, discard buffered audio, stay in listening.
// The agent turn is not canceled.
func (c *Call) bargeIn() {
	c.gen.Add(1)
	c.bargeIns.Add(1)
	c.stopHold()
	c.bufMu.Lock()
	c.turnBuf = c.turnBuf[:0]
	c.vad.Reset()
	c.bufMu.Unlock()
	c.setState(StateListening)
	logger.DebugCF("channels", "voice barge-in", map[string]any{"call": c.callID})
}

// processTurn runs the STT + publish half of a completed turn.
func (c *Call) processTurn(pcm []int16) {
	if c.isClosed() {
		return
	}
	turn := c.turns.Add(1)
	// At least ~100 ms of audio: anything shorter is a cough, not a turn.
	if len(pcm) < c.ch.cfg.CaptureRate/10 {
		c.setState(StateListening)
		return
	}

	path := filepath.Join(os.TempDir(), fmt.Sprintf("odooclaw-voice-%s-%d.wav", c.callID, turn))
	if err := WriteWAV(path, pcm, c.ch.cfg.CaptureRate); err != nil {
		logger.WarnCF("channels", "voice turn wav write failed", map[string]any{
			"call": c.callID, "error": err.Error(),
		})
		c.sendEvent(wsEvent{Type: "error", Code: ErrCodeInternal})
		c.closeCall(OutcomeError)
		return
	}
	defer os.Remove(path)

	c.muMu.Lock()
	c.speechEndAt = time.Now()
	c.turnAudioSent = false
	c.muMu.Unlock()
	c.setState(StateThinking)

	resp, err := c.ch.stt.Transcribe(c.ctx, path)
	if err != nil {
		logger.WarnCF("channels", "voice STT failed", map[string]any{
			"call": c.callID, "error": err.Error(),
		})
		c.sendEvent(wsEvent{Type: "error", Code: ErrCodeSTT})
		c.closeCall(OutcomeSTTError)
		return
	}
	text := strings.TrimSpace(resp.Text)

	c.muMu.Lock()
	c.sttDoneAt = time.Now()
	c.muMu.Unlock()

	if text == "" {
		c.setState(StateListening)
		return
	}

	c.muMu.Lock()
	c.transcript = append(c.transcript, text)
	c.muMu.Unlock()
	c.sendEvent(wsEvent{Type: "transcript", Role: "user", Text: text})

	msg := bus.InboundMessage{
		Channel:   ChannelName,
		SenderID:  c.userID,
		Sender:    bus.SenderInfo{Platform: "web", PlatformID: c.userID, CanonicalID: "web:" + c.userID},
		ChatID:    c.callID,
		Content:   text,
		MessageID: fmt.Sprintf("%s:t%d", c.callID, turn),
		Metadata: map[string]string{
			"voice_call_id":         c.callID,
			"session_document":      "call:" + c.callID,
			"session_subject":       "voice:" + c.callID,
			"tool_result_max_chars": strconv.Itoa(c.ch.cfg.ToolResultMaxChars),
		},
	}
	c.muMu.Lock()
	c.publishAt = time.Now()
	c.muMu.Unlock()
	c.turnGenAtPublish.Store(c.gen.Load())

	if err := c.ch.b.PublishInbound(c.ctx, msg); err != nil {
		logger.WarnCF("channels", "voice inbound publish failed", map[string]any{
			"call": c.callID, "error": err.Error(),
		})
		c.sendEvent(wsEvent{Type: "error", Code: ErrCodeInternal})
		c.closeCall(OutcomeError)
		return
	}
	c.startHold()
}

// deliver speaks one agent response to the caller (channel.Send).
func (c *Call) deliver(ctx context.Context, msg bus.OutboundMessage) error {
	if c.isClosed() {
		return nil
	}
	c.muMu.Lock()
	c.arrivalAt = time.Now()
	c.muMu.Unlock()
	c.accumulateMeta(msg.Metadata)

	content := strings.TrimSpace(msg.Content)
	if content == "" {
		return nil
	}
	c.stopHold()

	interruptedWhileThinking := c.turnGenAtPublish.Load() != c.gen.Load()
	c.setState(StateThinking)
	if !interruptedWhileThinking {
		if err := c.speak(ctx, content, false); err != nil {
			// speak already emitted the error event / closed the call.
			return nil
		}
	}

	c.muMu.Lock()
	c.lastAssistant = firstLineOf(content)
	c.muMu.Unlock()
	c.sendEvent(wsEvent{Type: "transcript", Role: "assistant", Text: content})
	c.setState(StateListening)
	c.recordTurnLatency()

	// Limits (spec D4): tool calls and estimated cost end the call.
	if int(c.toolCalls.Load()) >= c.ch.cfg.MaxToolCalls {
		c.sendEvent(wsEvent{Type: "warning", Code: WarningTools})
		c.closeCall(OutcomeLimitTools)
		return nil
	}
	if c.ch.cfg.MaxCostUSD > 0 && float64(c.costNanos.Load())/1e6 >= c.ch.cfg.MaxCostUSD {
		c.sendEvent(wsEvent{Type: "warning", Code: WarningCost})
		c.closeCall(OutcomeLimitCost)
		return nil
	}
	return nil
}

// accumulateMeta folds the per-turn stats the agent loop publishes back into
// the call counters (tool calls for the limit, usage tokens for the cost
// estimate).
func (c *Call) accumulateMeta(meta map[string]string) {
	if len(meta) == 0 {
		return
	}
	if v, err := strconv.Atoi(meta["tool_calls"]); err == nil && v > 0 {
		c.toolCalls.Add(int32(v))
	}
	if c.ch.cfg.CostUSDPer1KTokens > 0 {
		p, _ := strconv.Atoi(meta["usage_prompt_tokens"])
		q, _ := strconv.Atoi(meta["usage_completion_tokens"])
		if p > 0 || q > 0 {
			cost := float64(p+q) / 1000.0 * c.ch.cfg.CostUSDPer1KTokens
			c.costNanos.Add(int64(cost * 1e6))
		}
	}
}

// speak synthesizes text sentence by sentence and streams PCM16 binary frames.
// It stops at the first checkpoint when the call closed or the generation
// moved (barge-in). Filler (hold prompt) does not reset turn audio tracking.
func (c *Call) speak(ctx context.Context, text string, filler bool) error {
	gen := c.gen.Load()
	sentences := SplitSentences(text)
	for _, s := range sentences {
		if c.isClosed() || c.gen.Load() != gen {
			return nil
		}
		audio, err := c.ch.tts.SynthesizeWithVoice(ctx, s, c.ch.cfg.Voice)
		if err != nil {
			logger.WarnCF("channels", "voice TTS failed", map[string]any{
				"call": c.callID, "error": err.Error(),
			})
			c.sendEvent(wsEvent{Type: "error", Code: ErrCodeTTS})
			c.closeCall(OutcomeTTSError)
			return err
		}
		pcm, rate, err := ParseWAV(audio)
		if err != nil {
			logger.WarnCF("channels", "voice TTS audio unparseable", map[string]any{
				"call": c.callID, "error": err.Error(),
			})
			c.sendEvent(wsEvent{Type: "error", Code: ErrCodeTTS})
			c.closeCall(OutcomeTTSError)
			return err
		}
		pcm = resampleLinear(pcm, rate, c.ch.cfg.SampleRate)
		for _, chunk := range chunkSamples(pcm, c.ch.cfg.SampleRate/50) {
			if c.isClosed() || c.gen.Load() != gen {
				return nil
			}
			c.writeMu.Lock()
			_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
			werr := c.conn.WriteMessage(websocket.BinaryMessage, encodePCM16LE(chunk))
			c.writeMu.Unlock()
			if werr != nil {
				if !c.isClosed() {
					c.closeCall(OutcomeError)
				}
				return werr
			}
			if !filler {
				c.muMu.Lock()
				first := !c.turnAudioSent
				c.turnAudioSent = true
				if first {
					c.firstAudioAt = time.Now()
				}
				c.muMu.Unlock()
			}
		}
	}
	return nil
}

// startHold arms the filler prompt: if the agent has not produced audio for
// the current turn within HoldPromptAfterSeconds, say something so the
// silence does not read as a dead call (spec D2).
func (c *Call) startHold() {
	d := c.ch.cfg.HoldPromptAfterSeconds
	if d <= 0 {
		return
	}
	c.stopHold()
	timer := time.AfterFunc(time.Duration(d)*time.Second, func() {
		if c.isClosed() {
			return
		}
		c.muMu.Lock()
		sent := c.turnAudioSent
		c.muMu.Unlock()
		if sent {
			return
		}
		go func() { _ = c.speak(c.ctx, c.ch.cfg.HoldPrompt, true) }()
	})
	c.holdMu.Lock()
	c.holdTimer = timer
	c.holdMu.Unlock()
}

func (c *Call) stopHold() {
	c.holdMu.Lock()
	if c.holdTimer != nil {
		c.holdTimer.Stop()
		c.holdTimer = nil
	}
	c.holdMu.Unlock()
}

// tickLoop enforces the duration and silence limits (spec D4).
func (c *Call) tickLoop() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if c.isClosed() {
			return
		}
		now := time.Now()
		elapsed := now.Sub(c.startedAt).Seconds()
		maxDur := float64(c.ch.cfg.MaxDurationSeconds)
		if maxDur > 0 {
			if !c.warnedDuration && elapsed >= 0.8*maxDur {
				c.warnedDuration = true
				c.sendEvent(wsEvent{Type: "warning", Code: WarningDuration80})
			}
			if elapsed >= maxDur {
				c.closeCall(OutcomeLimitDuration)
				return
			}
		}
		last := time.Unix(0, c.lastAudioNanos.Load())
		if c.currentState() == StateListening &&
			now.Sub(last).Seconds() >= float64(c.ch.cfg.SilenceTimeoutSeconds) {
			c.closeCall(OutcomeSilenceTimeout)
			return
		}
	}
}

// closeCall ends the call exactly once: closed event, WebSocket close,
// registry release, metrics, durable record and the session summary touch.
func (c *Call) closeCall(outcome string) {
	c.closedMu.Lock()
	if c.closed {
		c.closedMu.Unlock()
		return
	}
	c.closed = true
	c.outcome = outcome
	c.closedMu.Unlock()

	c.stopHold()
	c.cancel()

	c.sendEvent(wsEvent{Type: "closed", Reason: outcome})
	c.writeMu.Lock()
	if c.conn != nil {
		code := websocket.CloseNormalClosure
		if outcome != OutcomeCompleted {
			code = websocket.ClosePolicyViolation
		}
		_ = c.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(code, outcome), time.Now().Add(time.Second))
		_ = c.conn.Close()
	}
	c.writeMu.Unlock()

	c.ch.release(c.callID)

	durationS := time.Since(c.startedAt).Seconds()
	c.muMu.Lock()
	transcript := strings.Join(c.transcript, "\n")
	lastAssistant := c.lastAssistant
	// Snapshot the last line under the same lock: closeCall must never read
	// c.transcript outside muMu while processTurn appends (NRA-6813 B2).
	lastLine := ""
	if len(c.transcript) > 0 {
		lastLine = c.transcript[len(c.transcript)-1]
	}
	stages := c.turnStages
	turnLatency := make([]float64, 0, len(stages))
	for _, s := range stages {
		turnLatency = append(turnLatency, s.TotalMS)
	}
	greetingMS := c.greetingMS
	c.muMu.Unlock()

	c.ch.metrics.Add(CallMetrics{
		CallID:      c.callID,
		Caller:      c.userID,
		Outcome:     outcome,
		Turns:       int(c.turns.Load()),
		ToolCalls:   int(c.toolCalls.Load()),
		CostUSD:     float64(c.costNanos.Load()) / 1e6,
		GreetingMS:  greetingMS,
		TurnLatency: turnLatency,
		TurnStages:  stages,
		BargeIns:    int(c.bargeIns.Load()),
		DurationS:   durationS,
	})

	summary := lastAssistant
	if summary == "" && lastLine != "" {
		summary = firstLineOf(lastLine)
	}
	c.ch.record(CallRecord{
		CallID:     c.callID,
		Direction:  "inbound",
		Caller:     c.userID,
		StartedAt:  c.startedAt,
		EndedAt:    time.Now(),
		DurationS:  durationS,
		Turns:      int(c.turns.Load()),
		ToolCalls:  int(c.toolCalls.Load()),
		Outcome:    outcome,
		Transcript: transcript,
		EstCostUSD: float64(c.costNanos.Load()) / 1e6,
	})
	c.ch.summarize(CallSessionSummary{
		UserID:   c.userID,
		Document: "call:" + c.callID,
		Subject:  "voice:" + c.callID,
		Summary:  summary,
		Turns:    int(c.turns.Load()),
	})
	logger.InfoCF("channels", "voice call ended", map[string]any{
		"call": c.callID, "outcome": outcome, "turns": int(c.turns.Load()),
	})
}

func (c *Call) recordGreetingLatency() {
	c.muMu.Lock()
	defer c.muMu.Unlock()
	if !c.firstAudioAt.IsZero() {
		c.greetingMS = float64(c.firstAudioAt.Sub(c.startedAt).Milliseconds())
		c.firstAudioAt = time.Time{}
	}
}

func (c *Call) recordTurnLatency() {
	c.muMu.Lock()
	defer c.muMu.Unlock()
	if c.speechEndAt.IsZero() || c.firstAudioAt.IsZero() {
		c.speechEndAt = time.Time{}
		return
	}
	stage := TurnStages{
		TotalMS: float64(c.firstAudioAt.Sub(c.speechEndAt).Milliseconds()),
	}
	if !c.sttDoneAt.IsZero() {
		stage.STTMS = float64(c.sttDoneAt.Sub(c.speechEndAt).Milliseconds())
	}
	if !c.publishAt.IsZero() && !c.arrivalAt.IsZero() {
		stage.LLMS = float64(c.arrivalAt.Sub(c.publishAt).Milliseconds())
	}
	c.turnStages = append(c.turnStages, stage)
	c.speechEndAt = time.Time{}
	c.sttDoneAt = time.Time{}
	c.publishAt = time.Time{}
	c.arrivalAt = time.Time{}
	c.firstAudioAt = time.Time{}
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}
