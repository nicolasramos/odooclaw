package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
)

// orderedRecorder records, in order, when the loop publishes an outbound
// response and when it fires the turn boundary. Both events are observed on
// the same clock so the test can assert publish-before-boundary (§4.5).
type orderedRecorder struct {
	mu       sync.Mutex
	events   []string
	outbound chan bus.OutboundMessage
}

func (r *orderedRecorder) record(ev string) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *orderedRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.events))
	copy(out, r.events)
	return out
}

// boundarySpy fires TurnCompleted and records whether an outbound was
// already enqueued on the bus at that moment.
type boundarySpy struct {
	fakeChannel
	rec      *orderedRecorder
	outbound chan bus.OutboundMessage
}

func (s *boundarySpy) TurnCompleted(chatID string, err error) {
	// The loop enqueues the response with PublishOutbound BEFORE calling the
	// boundary. The subscriber goroutine forwards bus outbounds to
	// s.outbound; give it a moment to drain the message the loop just
	// published, then record whether the response was already visible.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case <-s.outbound:
			s.rec.record("boundary-after-publish")
			return
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	s.rec.record("boundary-before-publish")
}

// TestTurnCompleted_AfterPublish pins §4.5: the loop must publish the turn
// response on the bus BEFORE calling TurnCompleted. With the boundary fired
// first (the bug), the app channel closes its SSE stream before the delta
// arrives and the client never sees the turn text (CA7).
func TestTurnCompleted_AfterPublish(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	rec := &orderedRecorder{outbound: make(chan bus.OutboundMessage, 8)}
	spy := &boundarySpy{rec: rec, outbound: rec.outbound}
	chManager, err := channels.NewManager(defaultTestConfig(t), msgBus, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	chManager.RegisterChannel("app", spy)
	al.SetChannelManager(chManager)

	// Subscribe to the outbound bus directly: the manager's dispatcher only
	// runs inside StartAll, which this unit test does not start. The
	// subscriber forwards each outbound to rec.outbound so the boundary spy
	// can tell whether the response was already enqueued when it fired.
	go func() {
		for {
			msg, ok := msgBus.SubscribeOutbound(context.Background())
			if !ok {
				return
			}
			rec.outbound <- msg
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go al.Run(ctx)
	time.Sleep(50 * time.Millisecond)

	if err := msgBus.PublishInbound(ctx, bus.InboundMessage{
		Channel:    "app",
		SenderID:   "user-1",
		ChatID:     "sess-order",
		Content:    "hola",
		SessionKey: "agent:main:app:sess-order",
	}); err != nil {
		t.Fatalf("PublishInbound: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		evs := rec.snapshot()
		for _, e := range evs {
			if e == "boundary-after-publish" || e == "boundary-before-publish" {
				goto done
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
done:

	evs := rec.snapshot()
	var sawAfter, sawBefore bool
	for _, e := range evs {
		if e == "boundary-after-publish" {
			sawAfter = true
		}
		if e == "boundary-before-publish" {
			sawBefore = true
		}
	}
	if !sawAfter && !sawBefore {
		t.Fatalf("TurnCompleted never fired: %v", evs)
	}
	if sawBefore {
		t.Fatalf("CRITICAL 1: the turn boundary fired BEFORE the response was published (events: %v)", evs)
	}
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
