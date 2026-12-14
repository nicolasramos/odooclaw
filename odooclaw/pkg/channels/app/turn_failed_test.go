package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// These tests pin the §5.5 terminal-event contract for a turn that errors:
//
//	`error` con `turn_failed` si TurnCompleted trae error Y no se emitió
//	ningún delta.
//
// The reviewer's WARNING 2: the old code used OR semantics (any error, or any
// missing delta → error), and the "error despite delivered text" branch had no
// test at all. The cases below walk the full HTTP + real-manager path so the
// assertions are about what the client actually sees on the wire.

type boundarySetup struct {
	ch        *Channel
	sessionID string
	srv       *sseServer // one server for the whole test: a second server
	// would leave the first handler parked on its select, holding the
	// in-flight slot (409)
	published chan bus.InboundMessage
	// ONE scanner goroutine per stream, for the whole test. readEvents
	// spawns a scanner per call, and two scanners over one body race for the
	// buffered bytes (the second read returns nothing). So the test owns a
	// single event channel per turn instead.
	events chan sseEvent
}

// newBoundaryChannel builds the app channel plus a real Manager (StartAll),
// so outbound messages are delivered by the manager's worker goroutine exactly
// as in production, and creates one session with no turn in flight. Each test
// posts its own turns with postTurn.
func newBoundaryChannel(t *testing.T) *boundarySetup {
	t.Helper()
	dir := t.TempDir()
	reg, err := session.OpenRegistry(filepath.Join(dir, "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	sessions := session.NewSessionManager(filepath.Join(dir, "sessions-json"))
	crons := cron.NewCronService(filepath.Join(dir, "cron", "jobs.json"), nil)
	reader := &testReader{reg: reg, workspace: "ws-test", sessions: sessions}
	msgBus := bus.NewMessageBus()
	ch := New(config.AppConfig{
		Enabled:            true,
		TokenSecret:        testSecret,
		PublicURL:          "https://gw.example.test",
		TurnTimeoutSeconds: 30,
		MaxJobsPerSession:  50,
	}, msgBus, reader, crons, "", "odoo-webhook-token")

	mgr, err := channels.NewManager(&config.Config{}, msgBus, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	mgr.RegisterChannel("app", ch)
	mgrCtx, mgrCancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		mgrCancel()
		_ = mgr.StopAll(context.Background())
	})
	if err := mgr.StartAll(mgrCtx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}

	// Capture every published turn for the whole test.
	published := make(chan bus.InboundMessage, 8)
	go func() {
		for {
			inbound, ok := msgBus.ConsumeInbound(context.Background())
			if !ok {
				return
			}
			published <- inbound
		}
	}()

	tok := tokenFor(t, "7")
	w := do(t, ch, http.MethodPost, "/app/sessions", `{"document":"sale.order/7","subject":"P"}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("create session: want 200, got %d", w.Code)
	}
	var created struct {
		Session sessionJSON `json:"session"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return &boundarySetup{
		ch:        ch,
		sessionID: created.Session.ID,
		srv:       newSSEServer(t, ch, tokenFor(t, "7")),
		published: published,
	}
}

// postTurn sends one message on the session, waits for `accepted`, and
// returns the turn id the channel published. The turn's events flow through a
// single scanner goroutine owned by the setup (s.events).
func (s *boundarySetup) postTurn(t *testing.T, message string) string {
	t.Helper()
	body, cancel := s.srv.postMessage(t, s.sessionID, `{"message":`+strconv.Quote(message)+`}`)

	// One scanner for the whole life of this stream.
	events := make(chan sseEvent, 64)
	s.events = events
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(body)
		var ev sseEvent
		haveEvent, haveData := false, false
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.Event = strings.TrimPrefix(line, "event: ")
				haveEvent = true
			case strings.HasPrefix(line, "data: "):
				ev.Data = strings.TrimPrefix(line, "data: ")
				haveData = true
			case line == "" && (haveEvent || haveData):
				events <- ev
				ev = sseEvent{}
				haveEvent, haveData = false, false
			}
		}
	}()

	// Wait for `accepted` on the single scanner.
	accepted := waitFor(t, events, 3*time.Second, "accepted")
	if accepted == nil {
		t.Fatal("no accepted event")
	}

	var turnID string
	select {
	case inbound := <-s.published:
		if inbound.ChatID != s.sessionID {
			t.Fatalf("turn published for %q, want %q", inbound.ChatID, s.sessionID)
		}
		turnID = inbound.Metadata["app_turn_id"]
		if turnID == "" {
			t.Fatal("turn must carry app_turn_id")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn never published")
	}
	t.Cleanup(func() { _ = body.Close(); cancel() })
	return turnID
}

// waitFor pulls events off the single scanner until one matches `name` or the
// deadline hits. It returns the matching event, or nil.
func waitFor(t *testing.T, events <-chan sseEvent, deadline time.Duration, name string) *sseEvent {
	t.Helper()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			if ev.Event == name {
				return &ev
			}
		case <-timer.C:
			return nil
		}
	}
}

// collectEvents drains the single scanner until a terminal event (done or
// error) lands, then returns everything seen.
func (s *boundarySetup) collectEvents(t *testing.T) []sseEvent {
	t.Helper()
	var out []sseEvent
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
collect:
	for {
		select {
		case ev, ok := <-s.events:
			if !ok {
				break collect
			}
			out = append(out, ev)
			if ev.Event == "done" || ev.Event == "error" {
				break collect
			}
		case <-timer.C:
			break collect
		}
	}
	return out
}

// TestTurnCompleted_ErrorAfterDeltaClosesWithDone is the branch that had no
// test (WARNING 2): the turn errors even though it already delivered its text
// through the channel. The client has the answer, so §5.5 requires `done`,
// not a misleading `error`.
func TestTurnCompleted_ErrorAfterDeltaClosesWithDone(t *testing.T) {
	s := newBoundaryChannel(t)
	turnID := s.postTurn(t, "hola")

	// The engine delivers the answer through the channel (the stream emits
	// the delta), then reports an errored boundary.
	_ = s.ch.Send(context.Background(), bus.OutboundMessage{
		Channel: "app", ChatID: s.sessionID, Content: "respuesta parcial",
	})
	s.ch.TurnCompleted(s.sessionID, turnID, errors.New("tool server exploded"))

	events := s.collectEvents(t)
	var sawDelta, sawDone, sawError bool
	for _, ev := range events {
		switch ev.Event {
		case "delta":
			sawDelta = true
		case "done":
			sawDone = true
		case "error":
			sawError = true
		}
	}
	if !sawDelta {
		t.Fatalf("the delivered text must appear as a delta: %+v", events)
	}
	if sawError {
		t.Fatalf("§5.5: error despite delivered text must close with done, not error: %+v", events)
	}
	if !sawDone {
		t.Fatalf("want done after delta: %+v", events)
	}
}

// TestTurnCompleted_NoDeltaWithErrorIsTurnFailed: the spec's exact case —
// error AND no delta → `error turn_failed` carrying the error text.
func TestTurnCompleted_NoDeltaWithErrorIsTurnFailed(t *testing.T) {
	s := newBoundaryChannel(t)
	turnID := s.postTurn(t, "hola")

	s.ch.TurnCompleted(s.sessionID, turnID, errors.New("modelo caído"))

	events := s.collectEvents(t)
	if len(events) == 0 {
		t.Fatal("no events on the stream")
	}
	last := events[len(events)-1]
	if last.Event != "error" {
		t.Fatalf("want error terminal, got %+v", events)
	}
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(last.Data), &payload); err != nil {
		t.Fatalf("decode error payload: %v", err)
	}
	if payload.Code != "turn_failed" {
		t.Fatalf("want code turn_failed, got %q", payload.Code)
	}
	if payload.Message != "modelo caído" {
		t.Fatalf("want the engine error text, got %q", payload.Message)
	}
}

// TestTurnCompleted_NoDeltaNoErrorIsTurnFailed: the turn ends cleanly but
// never emitted a delta — the client would otherwise see `done` with no
// answer. §5.5 still requires `error turn_failed`.
func TestTurnCompleted_NoDeltaNoErrorIsTurnFailed(t *testing.T) {
	s := newBoundaryChannel(t)
	turnID := s.postTurn(t, "hola")

	s.ch.TurnCompleted(s.sessionID, turnID, nil)

	events := s.collectEvents(t)
	if len(events) == 0 {
		t.Fatal("no events on the stream")
	}
	last := events[len(events)-1]
	if last.Event != "error" {
		t.Fatalf("want error terminal, got %+v", events)
	}
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(last.Data), &payload); err != nil {
		t.Fatalf("decode error payload: %v", err)
	}
	if payload.Code != "turn_failed" {
		t.Fatalf("want code turn_failed, got %q", payload.Code)
	}
}

// TestTurnCompleted_StaleBoundaryDoesNotTouchLiveTurn is WARNING 1 (CA8): the
// boundary matches by turn identity. A boundary carrying another turn's id
// must be a no-op: it may not close the live stream nor delete its slot.
func TestTurnCompleted_StaleBoundaryDoesNotTouchLiveTurn(t *testing.T) {
	s := newBoundaryChannel(t)
	turnID := s.postTurn(t, "hola")

	// Fire a boundary with the WRONG turn id.
	s.ch.TurnCompleted(s.sessionID, "turn-id-de-otro-turno", nil)

	v, ok := s.ch.streams.Load(s.sessionID)
	if !ok {
		t.Fatalf("CA8: stale boundary deleted the live turn's stream slot")
	}
	stream := v.(*turnStream)
	if stream.turnID != turnID {
		t.Fatalf("slot replaced by a stranger: %q", stream.turnID)
	}
	if stream.finished() {
		t.Fatalf("CA8: stale boundary closed the live turn's stream")
	}

	// The matching boundary must close it and free the slot.
	s.ch.TurnCompleted(s.sessionID, turnID, nil)
	if !stream.finished() {
		t.Fatal("the matching boundary must close the live stream")
	}
	if _, busy := s.ch.streams.Load(s.sessionID); busy {
		t.Fatal("the matching boundary must free the slot")
	}
}
