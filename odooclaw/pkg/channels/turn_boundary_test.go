package channels

import (
	"context"
	"sync"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
)

// turnSpy records TurnCompleted calls.
type turnSpy struct {
	BaseChannel
	mu    sync.Mutex
	calls []turnCall
}

type turnCall struct {
	channel string
	chatID  string
	turnID  string
	err     error
}

func (s *turnSpy) Send(ctx context.Context, msg bus.OutboundMessage) error { return nil }
func (s *turnSpy) Start(ctx context.Context) error                         { return nil }
func (s *turnSpy) Stop(ctx context.Context) error                          { return nil }

func (s *turnSpy) TurnCompleted(chatID, turnID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, turnCall{channel: "app", chatID: chatID, turnID: turnID, err: err})
}

func (s *turnSpy) snapshot() []turnCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]turnCall, len(s.calls))
	copy(out, s.calls)
	return out
}

// Manager.TurnCompleted dispatches to the channel implementing the optional
// TurnBoundary interface (NRA-6107 §4.5): the app channel closes its SSE
// stream when the turn ends, not when an outbound message arrives.
func TestManagerTurnCompleted_DispatchesToImplementingChannel(t *testing.T) {
	m := newTestManager()
	spy := &turnSpy{}
	spy.name = "app"
	m.channels["app"] = spy

	m.TurnCompleted("app", "sess-1", "turn-1", nil)

	calls := spy.snapshot()
	if len(calls) != 1 {
		t.Fatalf("expected 1 TurnCompleted call, got %d", len(calls))
	}
	if calls[0].chatID != "sess-1" || calls[0].turnID != "turn-1" || calls[0].err != nil {
		t.Fatalf("unexpected call: %+v", calls[0])
	}
}

// Channels that do not implement TurnBoundary are silently skipped: no
// existing channel changes behaviour.
func TestManagerTurnCompleted_SkipsNonImplementingChannel(t *testing.T) {
	m := newTestManager()
	m.channels["telegram"] = &mockChannel{}

	// Must not panic and must not error.
	m.TurnCompleted("telegram", "chat-1", "turn-1", nil)
	m.TurnCompleted("unknown-channel", "chat-1", "turn-1", nil)
}

// A nil-safe path: TurnCompleted on a Manager with no channels at all is a
// no-op (the agent loop calls it with a possibly nil channel manager).
func TestManagerTurnCompleted_NilSafe(t *testing.T) {
	var m *Manager
	m.TurnCompleted("app", "sess-1", "turn-1", nil) // must not panic
}

// TestManagerSendOutbound_GatesOnTurnBoundary pins the round-4 regression fix
// (NRA-6184): the synchronous SendOutbound path applies ONLY to channels that
// own a per-turn stream (TurnBoundary implementers, i.e. the app channel). A
// plain channel like telegram must NOT get the synchronous path — the manager's
// worker is what runs preSend/rate-limit/split/retry, and bypassing it left
// the placeholder stale and delivered the answer twice. SendOutbound must
// return false for a plain channel so the caller falls back to PublishOutbound.
func TestManagerSendOutbound_GatesOnTurnBoundary(t *testing.T) {
	m := newTestManager()

	// A stream-owning channel (implements TurnBoundary via turnSpy).
	stream := &turnSpy{}
	stream.name = "app"
	m.channels["app"] = stream

	// A plain channel (no TurnBoundary), like telegram.
	syncCalls := 0
	plain := &mockChannel{sendFn: func(ctx context.Context, msg bus.OutboundMessage) error {
		syncCalls++
		return nil
	}}
	m.channels["telegram"] = plain

	msg := bus.OutboundMessage{Channel: "telegram", ChatID: "chat-1", Content: "respuesta"}

	// Plain channel: must return false (caller falls back to the bus) and must
	// NOT have called Send synchronously.
	if m.SendOutbound("telegram", msg) {
		t.Fatal("REGRESSION (NRA-6184): SendOutbound returned true for a non-stream channel; it must be gated on TurnBoundary")
	}
	if syncCalls != 0 {
		t.Fatalf("REGRESSION (NRA-6184): a plain channel got %d synchronous Send calls; it must keep the async bus path", syncCalls)
	}

	// Stream-owning channel: must return true and deliver synchronously.
	streamMsg := bus.OutboundMessage{Channel: "app", ChatID: "sess-1", Content: "delta"}
	if !m.SendOutbound("app", streamMsg) {
		t.Fatal("SendOutbound must deliver synchronously for a stream-owning channel")
	}
}
