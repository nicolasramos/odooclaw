package agent

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// turnBoundarySpy records TurnCompleted calls made by the agent loop.
type turnBoundarySpy struct {
	fakeChannel
	mu    sync.Mutex
	calls []string
}

func (s *turnBoundarySpy) TurnCompleted(chatID, turnID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, chatID)
}

func (s *turnBoundarySpy) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.calls))
	copy(out, s.calls)
	return out
}

// failingProvider always fails, so the turn takes the error path.
type failingProvider struct{}

func (f *failingProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	return nil, fmt.Errorf("provider down")
}

func (f *failingProvider) GetDefaultModel() string { return "failing-model" }

func defaultTestConfig(t *testing.T) *config.Config {
	t.Helper()
	tmpDir := t.TempDir()
	return &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         tmpDir,
				Model:             "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
}

// runLoopWith publishes one inbound message through the real Run loop and
// waits (up to the deadline) for the spy to record a TurnCompleted call.
func runLoopWith(t *testing.T, al *AgentLoop, msgBus *bus.MessageBus, spy *turnBoundarySpy, msg bus.InboundMessage) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go al.Run(ctx)

	// Give the loop a moment to be consuming.
	time.Sleep(50 * time.Millisecond)
	if err := msgBus.PublishInbound(ctx, msg); err != nil {
		t.Fatalf("PublishInbound: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(spy.recorded()) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// After a turn completes (success path), the loop must notify the channel
// manager exactly once (NRA-6107 §4.5): the app channel closes its SSE
// stream with `done`.
func TestTurnCompletedNotified_OnSuccess(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	spy := &turnBoundarySpy{}
	chManager, err := channels.NewManager(defaultTestConfig(t), bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	chManager.RegisterChannel("app", spy)
	al.SetChannelManager(chManager)

	runLoopWith(t, al, msgBus, spy, bus.InboundMessage{
		Channel:    "app",
		SenderID:   "user-1",
		ChatID:     "sess-42",
		Content:    "hola",
		SessionKey: "agent:main:app:sess-42",
	})

	got := spy.recorded()
	if len(got) != 1 || got[0] != "sess-42" {
		t.Fatalf("TurnCompleted not called once with the session chatID: %v", got)
	}
}

// The error path must also notify: the app channel closes the stream with
// `error` when the turn failed and emitted nothing.
func TestTurnCompletedNotified_OnError(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	spy := &turnBoundarySpy{}
	chManager, err := channels.NewManager(defaultTestConfig(t), bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	chManager.RegisterChannel("app", spy)
	al.SetChannelManager(chManager)

	// A provider that always fails makes the turn error.
	al.registry.GetDefaultAgent().Provider = &failingProvider{}

	runLoopWith(t, al, msgBus, spy, bus.InboundMessage{
		Channel:    "app",
		SenderID:   "user-1",
		ChatID:     "sess-77",
		Content:    "hola",
		SessionKey: "agent:main:app:sess-77",
	})

	got := spy.recorded()
	if len(got) != 1 || got[0] != "sess-77" {
		t.Fatalf("TurnCompleted not called on the error path: %v", got)
	}
}

// A nil channel manager must not break the loop (the app channel may not
// be wired): TurnCompleted is null-safe on the Manager.
func TestTurnCompleted_NilManagerDoesNotPanic(t *testing.T) {
	al, _, msgBus, _, cleanup := newTestAgentLoop(t)
	defer cleanup()

	spy := &turnBoundarySpy{}
	// No channel manager wired at all.

	ctx, cancel := context.WithTimeout(context.Background(), responseTimeout)
	defer cancel()

	msg := bus.InboundMessage{
		Channel:    "app",
		SenderID:   "user-1",
		ChatID:     "sess-1",
		Content:    "hola",
		SessionKey: "agent:main:app:sess-1",
	}
	if _, err := al.processMessage(ctx, msg); err != nil {
		t.Fatalf("processMessage with nil channel manager: %v", err)
	}
	_ = msgBus
	_ = spy
}
