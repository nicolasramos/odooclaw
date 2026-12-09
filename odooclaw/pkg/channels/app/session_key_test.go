package app

import (
	"context"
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
// same user get DIFFERENT keys (the bug shared one bucket per user).
func TestFreshSessionsOfSameUserDoNotCollide(t *testing.T) {
	ch, reg, _, _ := newTestChannel(t)

	recA, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/7", "A")
	recB, _ := reg.ResolveOrCreate("7", "ws-test", "app", "sale.order/8", "B")

	keyA := ch.sessionKeyFor(recA)
	keyB := ch.sessionKeyFor(recB)
	if keyA == keyB {
		t.Fatalf("CRITICAL 2: two fresh sessions of one user share key %q", keyA)
	}
	if !strings.HasPrefix(keyA, "agent:main:app:") || !strings.HasPrefix(keyB, "agent:main:app:") {
		t.Fatalf("keys must be agent-scoped per session: %q %q", keyA, keyB)
	}
}
