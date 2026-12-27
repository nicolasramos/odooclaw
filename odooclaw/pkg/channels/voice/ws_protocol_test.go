package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	pkgvoice "github.com/nicolasramos/odooclaw/pkg/voice"
)

// These tests drive the web voice channel with a simulated browser client
// speaking the F1 protocol: auth -> ready -> start -> PCM frames ->
// interrupt/end (spec scenario (1)-(4), decision D7).

// ---------- fakes ----------

type fakeSTT struct {
	mu    sync.Mutex
	text  string
	err   error
	delay time.Duration
	calls int32
	paths []string
	avail bool
}

func (f *fakeSTT) IsAvailable() bool { return f.avail }
func (f *fakeSTT) Transcribe(_ context.Context, path string) (*pkgvoice.TranscriptionResponse, error) {
	atomic.AddInt32(&f.calls, 1)
	f.mu.Lock()
	f.paths = append(f.paths, path)
	text, err, delay := f.text, f.err, f.delay
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if err != nil {
		return nil, err
	}
	return &pkgvoice.TranscriptionResponse{Text: text, Language: "es"}, nil
}

type fakeTTS struct {
	mu        sync.Mutex
	wav       []byte
	err       error
	delay     time.Duration
	calls     int32
	texts     []string
	lastVoice string
	avail     bool
}

func (f *fakeTTS) IsAvailable() bool { return f.avail }
func (f *fakeTTS) Synthesize(ctx context.Context, text string) ([]byte, error) {
	return f.SynthesizeWithVoice(ctx, text, "")
}
func (f *fakeTTS) SynthesizeWithVoice(_ context.Context, text, voice string) ([]byte, error) {
	atomic.AddInt32(&f.calls, 1)
	f.mu.Lock()
	f.texts = append(f.texts, text)
	f.lastVoice = voice
	err, delay, wav := f.err, f.delay, f.wav
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if err != nil {
		return nil, err
	}
	return wav, nil
}

type fakeRecorder struct {
	mu      sync.Mutex
	records []CallRecord
}

func (f *fakeRecorder) OnCallEnded(_ context.Context, rec CallRecord) {
	f.mu.Lock()
	f.records = append(f.records, rec)
	f.mu.Unlock()
}

type sinkCall struct {
	UserID   string
	Document string
	Summary  string
}

// wavBytes builds a minimal 16-bit PCM WAV in memory.
func wavBytes(pcm []int16, rate int) []byte {
	var buf bytes.Buffer
	dataSize := len(pcm) * 2
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	binary.Write(&buf, binary.LittleEndian, uint32(rate))
	binary.Write(&buf, binary.LittleEndian, uint32(rate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	for _, s := range pcm {
		binary.Write(&buf, binary.LittleEndian, s)
	}
	return buf.Bytes()
}

// speechFrame builds a 20 ms PCM16LE mono 16 kHz frame at the given amplitude.
func speechFrame(amp int) []byte {
	const samples = 320 // 20 ms at 16 kHz
	buf := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		v := int16(amp)
		if i%2 == 1 {
			v = -int16(amp)
		}
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(v))
	}
	return buf
}

func silenceFrame() []byte { return speechFrame(0) }

// ---------- harness ----------

type testEnv struct {
	ch    *VoiceWebChannel
	srv   *httptest.Server
	stt   *fakeSTT
	tts   *fakeTTS
	rec   *fakeRecorder
	sinkM sync.Mutex
	sinks []sinkCall
	bus   *bus.MessageBus
}

func newTestEnv(t *testing.T, mutate func(*config.VoiceWebConfig)) *testEnv {
	t.Helper()
	cfg := &config.Config{}
	cfg.Voice.Web.Enabled = true
	cfg.Voice.Web.TokenSecret = testSecret
	cfg.Voice.Web.PublicURL = "http://gateway.test:8080"
	cfg.Voice.STT.BaseURL = "http://stt.test/v1"
	cfg.Voice.TTS.BaseURL = "http://tts.test/v1"
	cfg.Voice.TTS.Format = "wav"
	// Fast, deterministic timings for tests.
	cfg.Voice.Web.AuthTimeoutSeconds = 1
	cfg.Voice.Web.MinSpeechMS = 100
	cfg.Voice.Web.MinSilenceMS = 200
	cfg.Voice.Web.VadThreshold = 100
	cfg.Voice.Web.MetricsToken = "metrics-token"
	if mutate != nil {
		mutate(&cfg.Voice.Web)
	}
	b := bus.NewMessageBus()
	ch, err := NewVoiceWebChannel(cfg, b)
	if err != nil {
		t.Fatalf("NewVoiceWebChannel: %v", err)
	}
	env := &testEnv{ch: ch, bus: b}
	env.stt = &fakeSTT{text: "hola", avail: true}
	env.tts = &fakeTTS{wav: wavBytes(make([]int16, 4800), 24000), avail: true} // 200 ms
	env.rec = &fakeRecorder{}
	ch.stt = env.stt
	ch.tts = env.tts
	ch.SetCallRecorder(env.rec)
	ch.SetCallSessionSink(func(s CallSessionSummary) {
		env.sinkM.Lock()
		env.sinks = append(env.sinks, sinkCall{s.UserID, s.Document, s.Summary})
		env.sinkM.Unlock()
	})
	env.srv = httptest.NewServer(ch)
	t.Cleanup(func() {
		env.srv.Close()
		ch.Stop(context.Background())
	})
	return env
}

func (e *testEnv) wsURL() string {
	return "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/voice/web/ws"
}

func (e *testEnv) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(e.wsURL(), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func (e *testEnv) auth(t *testing.T, conn *websocket.Conn, sub string) string {
	t.Helper()
	now := time.Now()
	tok, _, err := IssueToken(testSecret, sub, "http://gateway.test:8080", 10*time.Minute, now)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if err := conn.WriteJSON(wsControl{Type: "auth", Token: tok}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	return tok
}

// readEvent reads the next control (JSON text) message, skipping binary audio.
func readEvent(t *testing.T, conn *websocket.Conn, timeout time.Duration) wsEvent {
	t.Helper()
	deadline := time.After(timeout)
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		_ = deadline
		if mt == websocket.BinaryMessage {
			continue // audio frame; keep scanning for control events
		}
		var ev wsEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatalf("unmarshal event %q: %v", data, err)
		}
		return ev
	}
}

// expectEventOfType waits for a control event with the given type (skipping
// binary audio and other events).
func expectEventOfType(t *testing.T, conn *websocket.Conn, typ string, timeout time.Duration) wsEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn.SetReadDeadline(deadline)
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %q: %v", typ, err)
		}
		if mt == websocket.BinaryMessage {
			continue
		}
		var ev wsEvent
		if err := json.Unmarshal(data, &ev); err == nil && ev.Type == typ {
			return ev
		}
	}
	t.Fatalf("timed out waiting for event %q", typ)
	return wsEvent{}
}

// readUntil reads messages until pred matches a control event, accumulating
// the binary audio frames seen along the way. Tests must never let the client
// read deadline expire: gorilla poisons the connection after a deadline
// error and every later read fails immediately (learned the hard way here).
func readUntil(t *testing.T, conn *websocket.Conn, timeout time.Duration, pred func(wsEvent) bool) ([]byte, wsEvent) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var audio []byte
	for time.Now().Before(deadline) {
		conn.SetReadDeadline(deadline)
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("readUntil: %v", err)
		}
		if mt == websocket.BinaryMessage {
			audio = append(audio, data...)
			continue
		}
		var ev wsEvent
		if json.Unmarshal(data, &ev) == nil && pred(ev) {
			return audio, ev
		}
	}
	t.Fatalf("readUntil: timed out waiting for predicate")
	return nil, wsEvent{}
}

func expectClose(t *testing.T, conn *websocket.Conn, code int, timeout time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			if closeErr, ok := err.(*websocket.CloseError); ok {
				if closeErr.Code != code {
					t.Fatalf("close code = %d, want %d (last msg %q type %d)", closeErr.Code, code, data, mt)
				}
				return
			}
			t.Fatalf("want close %d, got %v", code, err)
		}
		if mt == websocket.TextMessage {
			var ev wsEvent
			if json.Unmarshal(data, &ev) == nil && ev.Type == "closed" {
				continue // let the close frame arrive
			}
		}
	}
}

func consumeInbound(t *testing.T, b *bus.MessageBus, timeout time.Duration) bus.InboundMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	msg, ok := b.ConsumeInbound(ctx)
	if !ok {
		t.Fatalf("no inbound message within %v", timeout)
	}
	return msg
}

// ---------- tests ----------

func TestWSBinaryBeforeAuthIsRejected(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t)
	if err := conn.WriteMessage(websocket.BinaryMessage, speechFrame(3000)); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	expectClose(t, conn, websocket.ClosePolicyViolation, 3*time.Second)
}

func TestWSAuthTimeoutCloses(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t)
	// No auth message: the 1 s test window must expire and close with 1008.
	expectClose(t, conn, websocket.ClosePolicyViolation, 4*time.Second)
}

func TestWSBadTokenRejected(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t)
	if err := conn.WriteJSON(wsControl{Type: "auth", Token: "v1.abc.def"}); err != nil {
		t.Fatalf("write auth: %v", err)
	}
	ev := expectEventOfType(t, conn, "error", 3*time.Second)
	if ev.Code == "" {
		t.Errorf("error event must carry a code, got %+v", ev)
	}
	expectClose(t, conn, websocket.ClosePolicyViolation, 3*time.Second)
	// No call must have been recorded.
	env.rec.mu.Lock()
	defer env.rec.mu.Unlock()
	for _, r := range env.rec.records {
		if !r.Rejected {
			t.Errorf("bad token must not create a call record, got %+v", r)
		}
	}
}

func TestWSHappyPathAuthReadyGreetingTurnAndEnd(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t)
	env.auth(t, conn, "42")

	ready := expectEventOfType(t, conn, "ready", 3*time.Second)
	if ready.CallID == "" {
		t.Fatalf("ready must carry call_id: %+v", ready)
	}
	if ready.SampleRate != 24000 {
		t.Errorf("ready sample_rate = %d, want 24000", ready.SampleRate)
	}
	if ready.Voice == "" {
		t.Errorf("ready must declare the voice, got %+v", ready)
	}

	// Greeting audio follows, then the channel returns to listening. Read
	// until the listening state arrives; the audio seen on the way is the
	// greeting.
	audio, st := readUntil(t, conn, 3*time.Second, func(ev wsEvent) bool {
		return ev.Type == "state" && ev.State == StateListening
	})
	if len(audio) == 0 {
		t.Fatal("greeting audio missing after ready")
	}
	_ = st

	// start + one spoken turn.
	if err := conn.WriteJSON(wsControl{Type: "start"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	for i := 0; i < 20; i++ { // 400 ms of speech (> MinSpeechMS 100)
		if err := conn.WriteMessage(websocket.BinaryMessage, speechFrame(3000)); err != nil {
			t.Fatalf("speech frame: %v", err)
		}
	}
	for i := 0; i < 25; i++ { // 500 ms of silence (> MinSilenceMS 200)
		if err := conn.WriteMessage(websocket.BinaryMessage, silenceFrame()); err != nil {
			t.Fatalf("silence frame: %v", err)
		}
	}

	// The user transcript event must arrive.
	tr := expectEventOfType(t, conn, "transcript", 5*time.Second)
	if tr.Text != "hola" || tr.Role != "user" {
		t.Errorf("user transcript = %+v, want role=user text=hola", tr)
	}

	// The agent must have received the turn on the bus.
	in := consumeInbound(t, env.bus, 5*time.Second)
	if in.Channel != "voice" {
		t.Errorf("inbound channel = %q, want voice", in.Channel)
	}
	if in.SenderID != "42" {
		t.Errorf("inbound sender = %q, want the token sub 42", in.SenderID)
	}
	if in.Content != "hola" {
		t.Errorf("inbound content = %q, want hola", in.Content)
	}
	if in.Metadata["voice_call_id"] != ready.CallID {
		t.Errorf("inbound metadata voice_call_id = %q, want %q", in.Metadata["voice_call_id"], ready.CallID)
	}
	if in.Metadata["session_document"] != "call:"+ready.CallID {
		t.Errorf("inbound session_document = %q, want call:%s", in.Metadata["session_document"], ready.CallID)
	}
	if atomic.LoadInt32(&env.stt.calls) != 1 {
		t.Errorf("STT calls = %d, want 1", env.stt.calls)
	}

	// The agent's response arrives through Send: spoken + transcribed.
	err := env.ch.Send(context.Background(), bus.OutboundMessage{
		Channel: "voice",
		ChatID:  ready.CallID,
		Content: "Hola. ¿En qué puedo ayudarte?",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	spoken := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn.SetReadDeadline(deadline)
		mt, data, rerr := conn.ReadMessage()
		if rerr != nil {
			t.Fatalf("read response: %v", rerr)
		}
		if mt == websocket.BinaryMessage {
			spoken = true
			continue
		}
		var ev wsEvent
		if json.Unmarshal(data, &ev) == nil && ev.Type == "transcript" && ev.Role == "assistant" {
			break
		}
	}
	if !spoken {
		t.Error("response audio missing")
	}

	// Hang up: closed event, recorder record, session sink summary.
	if err := conn.WriteJSON(wsControl{Type: "end"}); err != nil {
		t.Fatalf("end: %v", err)
	}
	cl := expectEventOfType(t, conn, "closed", 3*time.Second)
	if cl.Reason != OutcomeCompleted {
		t.Errorf("closed reason = %q, want %q", cl.Reason, OutcomeCompleted)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		env.rec.mu.Lock()
		n := len(env.rec.records)
		env.rec.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	env.rec.mu.Lock()
	rec := env.rec.records[len(env.rec.records)-1]
	env.rec.mu.Unlock()
	if rec.Outcome != OutcomeCompleted || rec.CallID != ready.CallID || rec.Turns != 1 {
		t.Errorf("recorder record = %+v, want completed call %s with 1 turn", rec, ready.CallID)
	}
	env.sinkM.Lock()
	defer env.sinkM.Unlock()
	if len(env.sinks) == 0 || env.sinks[0].UserID != "42" || env.sinks[0].Document != "call:"+ready.CallID {
		t.Errorf("session sink = %+v, want summary for user 42 document call:%s", env.sinks, ready.CallID)
	}
}

func TestWSInterruptStopsCurrentSpeech(t *testing.T) {
	env := newTestEnv(t, nil)
	env.tts.mu.Lock()
	env.tts.delay = 300 * time.Millisecond
	env.tts.mu.Unlock()
	conn := env.dial(t)
	env.auth(t, conn, "42")
	ready := expectEventOfType(t, conn, "ready", 3*time.Second)
	// Wait for the greeting to finish so the TTS counter starts clean.
	expectEventOfType(t, conn, "state", 3*time.Second) // speaking
	expectEventOfType(t, conn, "state", 3*time.Second) // listening

	// Deliver a 3-sentence response; the slow fake TTS gives us a window to
	// interrupt while the first response sentence is still synthesizing.
	go func() {
		_ = env.ch.Send(context.Background(), bus.OutboundMessage{
			Channel: "voice", ChatID: ready.CallID,
			Content: "Una. Dos. Tres.",
		})
	}()
	// Wait until the greeting (1) + first response sentence (2) started, then
	// interrupt.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&env.tts.calls) < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	if err := conn.WriteJSON(wsControl{Type: "interrupt"}); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	_, st := readUntil(t, conn, 3*time.Second, func(ev wsEvent) bool {
		return ev.Type == "state" && ev.State == StateListening
	})
	_ = st
	time.Sleep(900 * time.Millisecond) // let any in-flight synthesis finish
	calls := atomic.LoadInt32(&env.tts.calls)
	if calls > 3 {
		t.Errorf("TTS synthesized %d sentences total, want <= 3 (greeting + interrupted response, remaining phrases dropped)", calls)
	}
}

func TestWSConcurrencyLimits(t *testing.T) {
	env := newTestEnv(t, func(c *config.VoiceWebConfig) {
		c.MaxConcurrentCalls = 1
		c.MaxCallsPerUser = 2
	})
	c1 := env.dial(t)
	env.auth(t, c1, "42")
	expectEventOfType(t, c1, "ready", 3*time.Second)

	// Second connection, different user: global limit reached.
	c2 := env.dial(t)
	env.auth(t, c2, "43")
	ev := expectEventOfType(t, c2, "error", 3*time.Second)
	if ev.Code != "busy" {
		t.Errorf("busy error code = %q, want busy", ev.Code)
	}
	expectClose(t, c2, websocket.ClosePolicyViolation, 3*time.Second)

	// Per-user limit: fresh channel, two calls from the same user.
	env2 := newTestEnv(t, func(c *config.VoiceWebConfig) {
		c.MaxConcurrentCalls = 4
		c.MaxCallsPerUser = 1
	})
	a := env2.dial(t)
	env2.auth(t, a, "42")
	expectEventOfType(t, a, "ready", 3*time.Second)
	b := env2.dial(t)
	env2.auth(t, b, "42")
	ev = expectEventOfType(t, b, "error", 3*time.Second)
	if ev.Code != "per_user_limit" {
		t.Errorf("per-user error code = %q, want per_user_limit", ev.Code)
	}
}

func TestWSDurationLimitWarnsThenHangsUp(t *testing.T) {
	env := newTestEnv(t, func(c *config.VoiceWebConfig) {
		c.MaxDurationSeconds = 1
	})
	conn := env.dial(t)
	env.auth(t, conn, "42")
	expectEventOfType(t, conn, "ready", 3*time.Second)
	warn := expectEventOfType(t, conn, "warning", 6*time.Second)
	if warn.Code != "duration_80" {
		t.Errorf("warning code = %q, want duration_80", warn.Code)
	}
	cl := expectEventOfType(t, conn, "closed", 6*time.Second)
	if cl.Reason != OutcomeLimitDuration {
		t.Errorf("closed reason = %q, want %q", cl.Reason, OutcomeLimitDuration)
	}
}

func TestWSSilenceTimeoutHangsUp(t *testing.T) {
	env := newTestEnv(t, func(c *config.VoiceWebConfig) {
		c.SilenceTimeoutSeconds = 1
	})
	conn := env.dial(t)
	env.auth(t, conn, "42")
	expectEventOfType(t, conn, "ready", 3*time.Second)
	cl := expectEventOfType(t, conn, "closed", 6*time.Second)
	if cl.Reason != OutcomeSilenceTimeout {
		t.Errorf("closed reason = %q, want %q", cl.Reason, OutcomeSilenceTimeout)
	}
}

func TestWSToolCallLimitHangsUp(t *testing.T) {
	env := newTestEnv(t, func(c *config.VoiceWebConfig) {
		c.MaxToolCalls = 2
	})
	conn := env.dial(t)
	env.auth(t, conn, "42")
	ready := expectEventOfType(t, conn, "ready", 3*time.Second)

	for i, tc := range []string{"1", "2"} {
		err := env.ch.Send(context.Background(), bus.OutboundMessage{
			Channel:  "voice",
			ChatID:   ready.CallID,
			Content:  fmt.Sprintf("respuesta %d", i),
			Metadata: map[string]string{"tool_calls": tc},
		})
		if err != nil {
			t.Fatalf("Send %d: %v", i, err)
		}
	}
	cl := expectEventOfType(t, conn, "closed", 5*time.Second)
	if cl.Reason != OutcomeLimitTools {
		t.Errorf("closed reason = %q, want %q", cl.Reason, OutcomeLimitTools)
	}
	env.rec.mu.Lock()
	defer env.rec.mu.Unlock()
	if len(env.rec.records) == 0 || env.rec.records[len(env.rec.records)-1].Outcome != OutcomeLimitTools {
		t.Errorf("recorder outcomes = %+v, want last %s", env.rec.records, OutcomeLimitTools)
	}
}

func TestWSMetricsEndpointGated(t *testing.T) {
	env := newTestEnv(t, nil)
	url := env.srv.URL + "/voice/metrics"

	resp, err := http.Get(url) // no token
	if err != nil {
		t.Fatalf("metrics get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("metrics without token = %d, want 403", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-OdooClaw-Voice-Token", "metrics-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("metrics get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("metrics with token = %d, want 200", resp.StatusCode)
	}
	var report MetricsReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
}
