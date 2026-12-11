package tools

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/cron"
)

// recordingExecutor captures the arguments of ProcessDirectWithChannel.
type recordingExecutor struct {
	mu       sync.Mutex
	calls    []executorCall
	response string
}

type executorCall struct {
	content    string
	sessionKey string
	channel    string
	chatID     string
}

func (e *recordingExecutor) ProcessDirectWithChannel(ctx context.Context, content, sessionKey, channel, chatID string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, executorCall{content, sessionKey, channel, chatID})
	return e.response, nil
}

func (e *recordingExecutor) snapshot() []executorCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]executorCall, len(e.calls))
	copy(out, e.calls)
	return out
}

// NewCronToolForTest builds a CronTool without the exec-tool machinery:
// the session-bound path never touches exec, and the unbound path only
// needs the executor.
func NewCronToolForTest(t *testing.T, msgBus *bus.MessageBus, exec JobExecutor) *CronTool {
	t.Helper()
	return &CronTool{
		cronService: nil,
		executor:    exec,
		msgBus:      msgBus,
	}
}

// A session-bound job (NRA-6107 §5.10) must publish an InboundMessage with
// the owner's identity, the session key and the document — NOT go through
// ProcessDirectWithChannel with SenderID "cron", which would create a ghost
// session owned by "cron".
func TestExecuteJob_SessionBoundPublishesInbound(t *testing.T) {
	msgBus := bus.NewMessageBus()
	exec := &recordingExecutor{response: "ok"}

	tool := NewCronToolForTest(t, msgBus, exec)

	job := &cron.CronJob{
		ID:   "job-1",
		Name: "Recordatorio",
		Payload: cron.CronPayload{
			Kind:        "agent_turn",
			Message:     "Recuérdame revisar el presupuesto",
			Deliver:     false,
			Channel:     "app",
			SessionID:   "sess-42",
			SessionUser: "7",
			SessionKey:  "agent:main:app:sess-42",
			Document:    "sale.order/7",
		},
	}

	// Drain the bus in a goroutine so PublishInbound does not block.
	consumed := make(chan bus.InboundMessage, 4)
	go func() {
		for {
			msg, ok := msgBus.ConsumeInbound(context.Background())
			if !ok {
				return
			}
			consumed <- msg
		}
	}()

	tool.ExecuteJob(context.Background(), job)

	select {
	case msg := <-consumed:
		if msg.Channel != "app" {
			t.Fatalf("channel = %q, want app", msg.Channel)
		}
		if msg.SenderID != "7" {
			t.Fatalf("sender = %q, want the session owner 7", msg.SenderID)
		}
		if msg.ChatID != "sess-42" {
			t.Fatalf("chatID = %q, want the session id", msg.ChatID)
		}
		if msg.SessionKey != "agent:main:app:sess-42" {
			t.Fatalf("session key = %q, want the bound one", msg.SessionKey)
		}
		if msg.Metadata["document"] != "sale.order/7" {
			t.Fatalf("document metadata = %q", msg.Metadata["document"])
		}
		if msg.Metadata["scheduled_job_id"] != "job-1" {
			t.Fatalf("scheduled_job_id metadata = %q", msg.Metadata["scheduled_job_id"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session-bound job did not publish an InboundMessage")
	}

	// And it must NOT have gone through ProcessDirectWithChannel.
	if calls := exec.snapshot(); len(calls) != 0 {
		t.Fatalf("session-bound job must not call the executor: %v", calls)
	}
}

// A job without session binding keeps the current behaviour: the executor
// runs with the cron session key.
func TestExecuteJob_UnboundKeepsExecutorPath(t *testing.T) {
	msgBus := bus.NewMessageBus()
	exec := &recordingExecutor{response: "ok"}

	tool := NewCronToolForTest(t, msgBus, exec)

	job := &cron.CronJob{
		ID:   "job-2",
		Name: "Legacy",
		Payload: cron.CronPayload{
			Kind:    "agent_turn",
			Message: "tarea",
			Channel: "cli",
			To:      "direct",
		},
	}

	tool.ExecuteJob(context.Background(), job)

	calls := exec.snapshot()
	if len(calls) != 1 {
		t.Fatalf("expected 1 executor call, got %d", len(calls))
	}
	if calls[0].sessionKey != "cron-job-2" {
		t.Fatalf("session key = %q, want cron-job-2", calls[0].sessionKey)
	}
}
