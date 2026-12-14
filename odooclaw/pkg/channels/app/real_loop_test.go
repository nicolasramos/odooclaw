package app

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/agent"
	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// fixedProvider always answers with a fixed text and no tool calls, so the
// turn takes the plain-text path (the loop publishes the response itself).
type fixedProvider struct{ text string }

func (f *fixedProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	return &providers.LLMResponse{Content: f.text, ToolCalls: []providers.ToolCall{}}, nil
}

func (f *fixedProvider) GetDefaultModel() string { return "fixed-model" }

// TestRealLoop_PlainTextTurnDeliversDeltaBeforeDone is the regression test
// for CRITICAL 1 (§4.5, CA7) against the REAL delivery path: a real
// AgentLoop, a real Manager with StartAll (so the outbound dispatcher and the
// channel worker exist), the real app channel, and SSE over a real server.
//
// The bug: PublishOutbound only ENQUEUES the response; the actual Send (which
// emits the delta) runs later in the manager's worker goroutine, while the
// synchronous TurnCompleted closes the stream first. A plain-text turn
// therefore reached the client as `error turn_failed` (or, before the W4
// change, `done` with no delta) instead of `delta` + `done`.
//
// This test asserts the acceptance criterion end-to-end: the client sees
// [accepted, delta(with the turn text), done] — never an error, and never a
// terminal event before the delta.
func TestRealLoop_PlainTextTurnDeliversDeltaBeforeDone(t *testing.T) {
	const wantText = "DELTA-FINAL-TEXTO"

	dir := t.TempDir()
	reg, err := session.OpenRegistry(filepath.Join(dir, "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	sessions := session.NewSessionManager(filepath.Join(dir, "history"))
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

	// Real AgentLoop over the same bus, answering with fixed text.
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         dir,
				Model:             "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
	al := agent.NewAgentLoop(cfg, msgBus, &fixedProvider{text: wantText})

	// Real Manager with StartAll: this is what makes the outbound dispatcher
	// and the channel worker run, i.e. the real async delivery path.
	mgr, err := channels.NewManager(&config.Config{}, msgBus, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	mgr.RegisterChannel("app", ch)
	mgrCtx, mgrCancel := context.WithCancel(context.Background())
	defer mgrCancel()
	if err := mgr.StartAll(mgrCtx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	t.Cleanup(func() { _ = mgr.StopAll(context.Background()) })

	al.SetChannelManager(mgr)

	loopCtx, loopCancel := context.WithCancel(context.Background())
	defer loopCancel()
	go func() { _ = al.Run(loopCtx) }()
	time.Sleep(50 * time.Millisecond)

	// Create a session through the real API and turn it.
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

	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, created.Session.ID, `{"message":"hola"}`)
	defer func() { _ = body.Close(); cancel() }()

	// Read the stream until the terminal event (done or error) arrives, then
	// collect everything seen. readEvents stops after `want` events, so ask
	// for more than the happy path produces (accepted + delta + done = 3).
	events := readEvents(t, body, 10*time.Second, 4)

	var sawDelta, sawDone, sawError bool
	var deltaText string
	for _, ev := range events {
		switch ev.Event {
		case "delta":
			sawDelta = true
			var d struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal([]byte(ev.Data), &d)
			deltaText = d.Text
		case "done":
			sawDone = true
		case "error":
			sawError = true
		}
	}

	if sawError {
		t.Fatalf("CRITICAL 1: plain-text turn ended in error, events: %+v", events)
	}
	if !sawDelta {
		t.Fatalf("CRITICAL 1: plain-text turn delivered no delta, events: %+v", events)
	}
	if deltaText != wantText {
		t.Fatalf("CRITICAL 1: delta text = %q, want %q", deltaText, wantText)
	}
	if !sawDone {
		t.Fatalf("CRITICAL 1: plain-text turn did not end with done, events: %+v", events)
	}
	// The delta must precede the terminal event.
	deltaIdx, doneIdx := -1, -1
	for i, ev := range events {
		if ev.Event == "delta" && deltaIdx < 0 {
			deltaIdx = i
		}
		if (ev.Event == "done" || ev.Event == "error") && doneIdx < 0 {
			doneIdx = i
		}
	}
	if deltaIdx >= 0 && doneIdx >= 0 && deltaIdx > doneIdx {
		t.Fatalf("CRITICAL 1: delta arrived after the terminal event: %+v", events)
	}
	_ = strings.TrimSpace
}
