package voice

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
)

// driveTurn pushes one caller turn (600 ms speech + 1 s silence) over the
// simulated WebSocket without waiting for anything on the bus.
func driveTurn(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	pushSpeech(t, conn, 30)
	pushSilence(t, conn, 50)
}

// readUntilClosed drains messages until the connection closes; returns the
// number of media events seen.
func readUntilClosed(t *testing.T, conn *websocket.Conn, timeout time.Duration) int {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	media := 0
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			return media
		}
		if ev.Event == "media" {
			media++
		}
	}
}

// ---------------------------------------------------------------------------
// End-to-end simulated call (spec D7 scenarios 1-3 and 5, acceptance
// criteria A1/A3-ish, B9, D15-D16 at the channel boundary)
// ---------------------------------------------------------------------------

func TestSimulatedCallEndToEnd(t *testing.T) {
	env := newTestEnv(t, nil)
	env.setSTTText("hola")

	resp, body := env.postIncoming(t, "CS_e2e", "+34600111222", "")
	if resp.StatusCode != 200 {
		t.Fatalf("webhook status = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "<Stream") || !strings.Contains(body, "call_sid=CS_e2e") || !strings.Contains(body, "token=") {
		t.Fatalf("TwiML must answer with a tokenized stream URL: %s", body)
	}

	conn := env.dialStream(t, body)

	// 1. Twilio-style start event first: media before `start` has no stream
	//    id and the operator drops it, so the greeting waits for it.
	env.sendEvent(t, conn, map[string]any{
		"event": "start",
		"start": map[string]any{"streamSid": "MS_e2e", "callSid": "CS_e2e"},
	})

	// 2. Greeting: the caller hears audio immediately after start (A1).
	greeting := readAudio(t, conn, 5*time.Second)
	pcm := ULawToPCM(greeting)
	loud := false
	for _, s := range pcm {
		if s > 100 || s < -100 {
			loud = true
			break
		}
	}
	if !loud {
		t.Error("greeting audio is silent")
	}

	// 3. One caller turn -> transcribed -> inbound on the bus with the
	//    per-call session key and the dedicated Odoo user as sender.
	inbound := env.runOneTurn(t, conn)
	if inbound.Channel != "voice" {
		t.Errorf("Channel = %q, want voice", inbound.Channel)
	}
	if inbound.ChatID != "CS_e2e" {
		t.Errorf("ChatID = %q", inbound.ChatID)
	}
	if inbound.Content != "hola" {
		t.Errorf("Content = %q, want the STT transcript", inbound.Content)
	}
	if inbound.SessionKey != "agent:ocl:voice:CS_e2e" {
		t.Errorf("SessionKey = %q, want agent:ocl:voice:CS_e2e (one session per call)", inbound.SessionKey)
	}
	if inbound.SenderID != "42" {
		t.Errorf("SenderID = %q, want the dedicated Odoo user 42 (criterion D16)", inbound.SenderID)
	}
	if inbound.Metadata["call_id"] != "CS_e2e" || inbound.Metadata["caller_number"] != "+34600111222" {
		t.Errorf("Metadata = %v", inbound.Metadata)
	}

	// 4. The agent answers (simulated): two sentences -> at least two audio
	//    messages on the WebSocket. The tool_calls metadata is consumed for
	//    the per-call limit (criterion D15/D18 plumbing).
	out := bus.OutboundMessage{
		Channel:  "voice",
		ChatID:   "CS_e2e",
		Content:  "Tienes dos facturas pendientes. ¿Alguna pregunta?",
		Metadata: map[string]string{"tool_calls": "2"},
	}
	if err := env.ch.Send(env.ctx, out); err != nil {
		t.Fatalf("Send: %v", err)
	}
	for i := 0; i < 2; i++ {
		audio := readAudio(t, conn, 10*time.Second)
		if len(audio) == 0 {
			t.Errorf("response audio %d is empty", i)
		}
	}

	// 5. Hang up: stop event -> record + metrics.
	env.sendEvent(t, conn, map[string]any{"event": "stop"})
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeCompleted {
		t.Errorf("Outcome = %q, want completed", rec.Outcome)
	}
	if rec.Turns != 1 {
		t.Errorf("Turns = %d, want 1", rec.Turns)
	}
	if rec.ToolCalls != 2 {
		t.Errorf("ToolCalls = %d, want 2", rec.ToolCalls)
	}
	if !strings.Contains(rec.Transcript, "hola") {
		t.Errorf("Transcript = %q", rec.Transcript)
	}
	if rec.Caller != "+34600111222" || rec.Direction != "inbound" {
		t.Errorf("Caller/Direction = %q/%q", rec.Caller, rec.Direction)
	}
	if rec.SessionKey != "agent:ocl:voice:CS_e2e" {
		t.Errorf("SessionKey = %q", rec.SessionKey)
	}

	// 6. Latency metrics recorded and reported (criterion B9).
	rep := env.ch.metrics.Report()
	if rep.Calls != 1 {
		t.Errorf("report Calls = %d, want 1", rep.Calls)
	}
	if rep.GreetingP50MS <= 0 {
		t.Errorf("GreetingP50 = %v, want > 0", rep.GreetingP50MS)
	}
	if rep.TurnP50MS <= 0 {
		t.Errorf("TurnP50 = %v, want > 0", rep.TurnP50MS)
	}
	if rep.Outcomes[OutcomeCompleted] != 1 {
		t.Errorf("Outcomes = %v", rep.Outcomes)
	}
}

// ---------------------------------------------------------------------------
// Hold prompt (criterion B8): a turn slower than the configured window makes
// the caller hear a brief notice instead of silence.
// ---------------------------------------------------------------------------

func TestHoldPromptFiresOnSlowAgent(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.HoldPromptAfterSeconds = 1
	})
	_, body := env.postIncoming(t, "CS_hold", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_hold"}})
	readAudio(t, conn, 5*time.Second) // greeting
	inboundCh := make(chan bus.InboundMessage, 1)
	go func() {
		msg, _ := env.bus.ConsumeInbound(env.ctx)
		inboundCh <- msg
	}()
	pushSpeech(t, conn, 30)
	pushSilence(t, conn, 50)

	select {
	case <-inboundCh:
	case <-time.After(10 * time.Second):
		t.Fatal("turn never reached the bus")
	}

	// The hold prompt must arrive BEFORE any agent response (we have not
	// called Send yet): reading audio here proves it.
	_ = readAudio(t, conn, 3*time.Second)

	// Now the agent answers; response audio follows.
	if err := env.ch.Send(env.ctx, bus.OutboundMessage{Channel: "voice", ChatID: "CS_hold", Content: "Listo."}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	readAudio(t, conn, 5*time.Second)

	env.sendEvent(t, conn, map[string]any{"event": "stop"})
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeCompleted {
		t.Errorf("Outcome = %q, want completed", rec.Outcome)
	}
}

// ---------------------------------------------------------------------------
// STT failure (criterion C14 / D7 scenario 9): clear spoken notice and a
// clean close — never silence, never a technical error.
// ---------------------------------------------------------------------------

func TestSTTFailureSpeaksErrorAndCloses(t *testing.T) {
	env := newTestEnv(t, nil)
	env.setSTTCode(500)

	_, body := env.postIncoming(t, "CS_sttfail", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_sttfail"}})
	readAudio(t, conn, 5*time.Second) // greeting

	driveTurn(t, conn)

	// The caller hears the error notice...
	errAudio := readAudio(t, conn, 5*time.Second)
	if len(errAudio) == 0 {
		t.Error("no spoken notice after STT failure")
	}
	// ...and the call closes cleanly (next read fails).
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			break // closed
		}
	}
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeSTTError {
		t.Errorf("Outcome = %q, want stt_error", rec.Outcome)
	}
}

// ---------------------------------------------------------------------------
// Voice fallback (criterion C12): a configured voice the engine does not know
// falls back to the default voice; the call does not fail.
// ---------------------------------------------------------------------------

func TestVoiceFallbackOnUnknownVoice(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.Voice = "Nope" // engine will reject this voice
	})
	env.setTTSReject("Nope")

	_, body := env.postIncoming(t, "CS_voice", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_voice"}})

	// Greeting still arrives (fallback to Alba).
	greeting := readAudio(t, conn, 5*time.Second)
	if len(greeting) == 0 {
		t.Fatal("no greeting audio with fallback voice")
	}
	inbound := env.runOneTurn(t, conn)
	if inbound.Content != "hola" {
		t.Fatalf("Content = %q", inbound.Content)
	}
	if err := env.ch.Send(env.ctx, bus.OutboundMessage{Channel: "voice", ChatID: "CS_voice", Content: "Claro que sí."}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	readAudio(t, conn, 5*time.Second)

	env.sendEvent(t, conn, map[string]any{"event": "stop"})
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeCompleted {
		t.Errorf("Outcome = %q, want completed (fallback must not fail the call)", rec.Outcome)
	}
}

// ---------------------------------------------------------------------------
// Tool-call limit (criterion D18): exhausted max tool calls -> spoken notice
// and hangup.
// ---------------------------------------------------------------------------

func TestToolCallLimitHangsUp(t *testing.T) {
	env := newTestEnv(t, nil) // default MaxToolCalls = 20

	_, body := env.postIncoming(t, "CS_tools", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_tools"}})
	readAudio(t, conn, 5*time.Second) // greeting

	inboundCh := make(chan bus.InboundMessage, 1)
	go func() {
		msg, _ := env.bus.ConsumeInbound(env.ctx)
		inboundCh <- msg
	}()
	pushSpeech(t, conn, 30)
	pushSilence(t, conn, 50)
	<-inboundCh

	// The response reports 20 tool calls -> limit reached.
	if err := env.ch.Send(env.ctx, bus.OutboundMessage{
		Channel: "voice", ChatID: "CS_tools", Content: "Ya lo tengo todo.",
		Metadata: map[string]string{"tool_calls": "20"},
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	readAudio(t, conn, 5*time.Second) // tool-limit notice

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			break
		}
	}
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeLimitTools {
		t.Errorf("Outcome = %q, want limit_tools", rec.Outcome)
	}
	if rec.ToolCalls != 20 {
		t.Errorf("ToolCalls = %d, want 20", rec.ToolCalls)
	}
}

// ---------------------------------------------------------------------------
// Duration limit (criterion D19): warning at 80%, farewell + hangup at 100%.
// ---------------------------------------------------------------------------

func TestDurationLimitWarnsAndHangsUp(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.MaxDurationSeconds = 1
		cfg.SilenceTimeoutSeconds = 60 // isolate: the silence timer must not fire
	})

	_, body := env.postIncoming(t, "CS_dur", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_dur"}})

	// Collect audio until the call closes: greeting + 80% warning + farewell.
	mediaCount := 0
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			break
		}
		if ev.Event == "media" {
			mediaCount++
		}
	}
	if mediaCount < 3 {
		t.Errorf("media messages = %d, want >= 3 (greeting + warning + farewell)", mediaCount)
	}
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeLimitDuration {
		t.Errorf("Outcome = %q, want limit_duration", rec.Outcome)
	}
}

// ---------------------------------------------------------------------------
// Silence timeout (D4 limits): no audio after the greeting -> close.
// ---------------------------------------------------------------------------

func TestSilenceTimeoutCloses(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.SilenceTimeoutSeconds = 1
	})

	_, body := env.postIncoming(t, "CS_silence", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_silence"}})

	mediaCount := 0
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			break
		}
		if ev.Event == "media" {
			mediaCount++
		}
	}
	if mediaCount < 2 {
		t.Errorf("media messages = %d, want >= 2 (greeting + farewell)", mediaCount)
	}
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeSilenceTimeout {
		t.Errorf("Outcome = %q, want silence_timeout", rec.Outcome)
	}
}

// ---------------------------------------------------------------------------
// Cost limit (criterion D20): max estimated cost -> notice and hangup.
// ---------------------------------------------------------------------------

func TestCostLimitHangsUp(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.MaxCostUSD = 0.001
		cfg.CostPerMinuteUSD = 1000 // any elapsed minute blows the cap instantly
	})

	_, body := env.postIncoming(t, "CS_cost", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_cost"}})
	readAudio(t, conn, 5*time.Second) // greeting

	inboundCh := make(chan bus.InboundMessage, 1)
	go func() {
		msg, _ := env.bus.ConsumeInbound(env.ctx)
		inboundCh <- msg
	}()
	pushSpeech(t, conn, 30)
	pushSilence(t, conn, 50)
	<-inboundCh

	if err := env.ch.Send(env.ctx, bus.OutboundMessage{Channel: "voice", ChatID: "CS_cost", Content: "Y el total es..."}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	readAudio(t, conn, 5*time.Second) // cost warning

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var ev wsEvent
		if err := conn.ReadJSON(&ev); err != nil {
			break
		}
	}
	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeLimitCost {
		t.Errorf("Outcome = %q, want limit_cost", rec.Outcome)
	}
	if rec.EstCostUSD <= 0 {
		t.Errorf("EstCostUSD = %v, want > 0", rec.EstCostUSD)
	}
}

// ---------------------------------------------------------------------------
// Silence timeout with a quiet line (regression): Twilio keeps sending a
// 20 ms media frame on silence, so the timer must only re-arm on caller
// voice, not on every frame.
// ---------------------------------------------------------------------------

func TestSilenceTimeoutClosesWithSilentMedia(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.VoiceCallConfig) {
		cfg.SilenceTimeoutSeconds = 1
	})

	_, body := env.postIncoming(t, "CS_silence_media", "+34600111222", "")
	conn := env.dialStream(t, body)
	env.sendEvent(t, conn, map[string]any{"event": "start", "start": map[string]any{"streamSid": "MS_silence_media"}})
	readAudio(t, conn, 5*time.Second) // greeting

	stop := make(chan struct{})
	go func() {
		payload := base64.StdEncoding.EncodeToString(PCMToULaw(make([]int16, 160)))
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := conn.WriteJSON(map[string]any{
				"event":     "media",
				"media":     map[string]any{"payload": payload},
				"streamSid": "MS_silence_media",
			}); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	defer close(stop)

	rec := env.recorder.last(t, 5*time.Second)
	if rec.Outcome != OutcomeSilenceTimeout {
		t.Errorf("Outcome = %q, want silence_timeout while silent media frames keep arriving", rec.Outcome)
	}
}
