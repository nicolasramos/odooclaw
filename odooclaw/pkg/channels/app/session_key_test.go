package app

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/bus"
)

// TestFreshSessionGetsPerSessionKey is the regression test for CRITICAL 2
// (§4.3): the first turn of a session that has no SessionKey must publish an
// explicit per-session key (agent:<agent>:app:<id>), NOT the per-user bucket
// the routing would assign. Without it, every fresh session of a user shares
// one SessionKey and one mixed transcript.
func TestFreshSessionGetsPerSessionKey(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")

	// A brand-new session: no SessionKey yet.
	rec, err := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "Pedido 7")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	if rec.SessionKey != "" {
		t.Fatalf("test premise broken: fresh record already has a key %q", rec.SessionKey)
	}

	// Capture what the channel publishes.
	published := make(chan bus.InboundMessage, 1)
	go func() {
		msg, ok := ch.bus.ConsumeInbound(context.Background())
		if ok {
			published <- msg
		}
	}()

	srv := newSSEServer(t, ch, tok)
	body, cancel := srv.postMessage(t, rec.ID, `{"message":"hola"}`)
	defer func() { _ = body.Close(); cancel() }()
	readEvents(t, body, 2*time.Second, 1)

	select {
	case msg := <-published:
		want := "agent:main:app:" + rec.ID
		if msg.SessionKey != want {
			t.Fatalf("CRITICAL 2: fresh session published key %q, want per-session %q", msg.SessionKey, want)
		}
		if !strings.HasPrefix(msg.SessionKey, "agent:") {
			t.Fatalf("key must carry the agent: prefix the loop honours: %q", msg.SessionKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn never published")
	}
}

// TestFreshSessionsOfSameUserDoNotCollide proves two fresh sessions of the
// same user get DIFFERENT keys (the bug shared one bucket per user). It walks
// the real path: create each session through the API, run its first turn, and
// capture the SessionKey the channel actually publishes. No direct calls into
// the implementation's key helper.
func TestFreshSessionsOfSameUserDoNotCollide(t *testing.T) {
	ch, _, _, _ := newTestChannel(t)
	tok := tokenFor(t, "7")
	srv := newSSEServer(t, ch, tok)

	published := make(chan bus.InboundMessage, 2)
	go func() {
		for {
			msg, ok := ch.bus.ConsumeInbound(context.Background())
			if !ok {
				return
			}
			published <- msg
		}
	}()

	keyOf := func(document string) string {
		t.Helper()
		w := do(t, ch, http.MethodPost, "/app/sessions", `{"document":`+strconv.Quote(document)+`}`, tok)
		if w.Code != http.StatusOK {
			t.Fatalf("create session: want 200, got %d: %s", w.Code, w.Body.String())
		}
		var created struct {
			Session sessionJSON `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if created.Session.ID == "" {
			t.Fatal("created session must carry an id")
		}
		body, cancel := srv.postMessage(t, created.Session.ID, `{"message":"hola"}`)
		defer func() { _ = body.Close(); cancel() }()

		// One scanner for this stream's whole life: readEvents spawns a
		// scanner per call, and two over one body race for the buffered bytes.
		events := make(chan sseEvent, 8)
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
		// Drain the first event (accepted) so the handler has published.
		select {
		case <-events:
		case <-time.After(2 * time.Second):
			t.Fatal("no accepted event")
		}

		select {
		case msg := <-published:
			return msg.SessionKey
		case <-time.After(2 * time.Second):
			t.Fatal("turn never published")
			return ""
		}
	}

	// Session identity is (user, workspace, document): two sessions of one
	// user need two documents, or they resolve to the same record.
	keyA := keyOf("sale.order/7")
	keyB := keyOf("sale.order/8")
	if keyA == keyB {
		t.Fatalf("CRITICAL 2: two fresh sessions of one user share key %q", keyA)
	}
	if !strings.HasPrefix(keyA, "agent:main:app:") || !strings.HasPrefix(keyB, "agent:main:app:") {
		t.Fatalf("keys must be agent-scoped per session: %q %q", keyA, keyB)
	}
}
