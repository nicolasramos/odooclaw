package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
)

// syncSpy is a channel that records synchronous Send calls. The loop delivers
// the response of a stream-owning channel (the app channel) synchronously
// through Send, so the delta is on the wire before the turn boundary runs
// (NRA-6107 round 3, CRITICAL 1). PublishOutbound only enqueues; the worker
// that eventually delivers runs in another goroutine, which is what let the
// boundary close the stream before the delta landed.
type syncSpy struct {
	fakeChannel
	mu       sync.Mutex
	sent     []string
	boundary int
}

func (s *syncSpy) Send(ctx context.Context, msg bus.OutboundMessage) error {
	s.mu.Lock()
	s.sent = append(s.sent, msg.Content)
	s.mu.Unlock()
	return nil
}

func (s *syncSpy) TurnCompleted(chatID, turnID string, err error) {
	s.mu.Lock()
	s.boundary++
	s.mu.Unlock()
}

func (s *syncSpy) snapshot() (sent []string, boundary int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...), s.boundary
}

// TestTurnCompleted_DeliversResponseSynchronously pins §4.5 / CRITICAL 1: for
// a channel the manager can reach, the loop delivers the turn response
// SYNCHRONOUSLY (Send) before firing the turn boundary. The boundary spy and
// the send spy share one mutex, so the assertion is that the send happened on
// the same goroutine path that then fires the boundary — i.e. the delta is
// delivered before the stream is closed.
func TestTurnCompleted_DeliversResponseSynchronously(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	spy := &syncSpy{}
	chManager, err := channels.NewManager(defaultTestConfig(t), msgBus, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	chManager.RegisterChannel("app", spy)
	al.SetChannelManager(chManager)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go al.Run(ctx)
	time.Sleep(50 * time.Millisecond)

	if err := msgBus.PublishInbound(ctx, bus.InboundMessage{
		Channel:    "app",
		SenderID:   "user-1",
		ChatID:     "sess-sync",
		Content:    "hola",
		SessionKey: "agent:main:app:sess-sync",
	}); err != nil {
		t.Fatalf("PublishInbound: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sent, boundary := spy.snapshot()
		if boundary > 0 {
			if len(sent) == 0 {
				t.Fatalf("CRITICAL 1: boundary fired but the response was never delivered synchronously (sent=%v)", sent)
			}
			if sent[0] != "Mock response" {
				t.Fatalf("CRITICAL 1: delivered content = %q, want the turn response", sent[0])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("TurnCompleted never fired")
}

// TestTurnCompleted_NonStreamChannelKeepsAsyncBusPath is the regression test
// for the round-3 SendOutbound gate (NRA-6184): the synchronous delivery must
// apply ONLY to channels that own a per-turn stream (the app channel, which
// implements channels.TurnBoundary). A plain channel like telegram must keep
// the async bus path, because the manager's worker is what runs preSend
// (placeholder/typing cleanup), rate limiting, message splitting and retry.
// Bypassing it for telegram left the "Thinking... 💭" placeholder stale
// forever and delivered the answer as a second message.
func TestTurnCompleted_NonStreamChannelKeepsAsyncBusPath(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	// A channel WITHOUT TurnBoundary (like telegram): registered with the
	// manager, but not a stream owner.
	plain := &plainSpy{}
	chManager, err := channels.NewManager(defaultTestConfig(t), msgBus, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	chManager.RegisterChannel("telegram", plain)
	al.SetChannelManager(chManager)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go al.Run(ctx)
	time.Sleep(50 * time.Millisecond)

	if err := msgBus.PublishInbound(ctx, bus.InboundMessage{
		Channel:    "telegram",
		SenderID:   "user-1",
		ChatID:     "chat-plain",
		Content:    "hola",
		SessionKey: "agent:main:telegram:direct:1",
	}); err != nil {
		t.Fatalf("PublishInbound: %v", err)
	}

	// The response must arrive on the BUS (async worker path), never as a
	// synchronous Send that bypassed the manager.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msg, ok := msgBus.SubscribeOutbound(ctx)
		if ok {
			if msg.Channel != "telegram" || msg.ChatID != "chat-plain" {
				t.Fatalf("bus outbound wrong: %+v", msg)
			}
			sent, _ := plain.snapshot()
			if len(sent) != 0 {
				t.Fatalf("REGRESSION (NRA-6184): a non-stream channel got a synchronous Send (sent=%v); it must keep the async bus path so the manager runs preSend/rate-limit/split/retry", sent)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("response was never enqueued on the bus for a plain channel")
}

// plainSpy is a channel that does NOT implement TurnBoundary: like telegram,
// it must keep the async bus path.
type plainSpy struct {
	fakeChannel
	mu   sync.Mutex
	sent []string
}

func (s *plainSpy) Send(ctx context.Context, msg bus.OutboundMessage) error {
	s.mu.Lock()
	s.sent = append(s.sent, msg.Content)
	s.mu.Unlock()
	return nil
}

func (s *plainSpy) snapshot() ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...), len(s.sent)
}

// TestTurnCompleted_FallsBackToBusWhenChannelUnavailable verifies the loop
// still enqueues on the bus for a channel the manager cannot reach
// synchronously (no channel registered), so non-app channels keep working.
func TestTurnCompleted_FallsBackToBusWhenChannelUnavailable(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	// No channel manager wired at all: SendOutbound returns false, so the loop
	// must fall back to PublishOutbound.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go al.Run(ctx)
	time.Sleep(50 * time.Millisecond)

	if err := msgBus.PublishInbound(ctx, bus.InboundMessage{
		Channel:    "telegram",
		SenderID:   "user-1",
		ChatID:     "chat-fallback",
		Content:    "hola",
		SessionKey: "agent:main:telegram:direct:1",
	}); err != nil {
		t.Fatalf("PublishInbound: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msg, ok := msgBus.SubscribeOutbound(ctx)
		if ok {
			if msg.Channel != "telegram" || msg.ChatID != "chat-fallback" {
				t.Fatalf("fallback outbound wrong: %+v", msg)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("response was never enqueued on the bus for an unreachable channel")
}

// TestTurnCompleted_FiresOnPlainTurn verifies the boundary fires for the
// plain-text path too (the loop publishes the final content, SendResponse
// is false for app turns).
func TestTurnCompleted_FiresOnPlainTurn(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	spy := &turnBoundarySpy{}
	chManager, err := channels.NewManager(defaultTestConfig(t), msgBus, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	chManager.RegisterChannel("app", spy)
	al.SetChannelManager(chManager)

	runLoopWith(t, al, msgBus, spy, bus.InboundMessage{
		Channel:    "app",
		SenderID:   "user-1",
		ChatID:     "sess-plain",
		Content:    "hola",
		SessionKey: "agent:main:app:sess-plain",
	})

	got := spy.recorded()
	if len(got) != 1 || got[0] != "sess-plain" {
		t.Fatalf("TurnCompleted not called once on the plain-text path: %v", got)
	}
}
