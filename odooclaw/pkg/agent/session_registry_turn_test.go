// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"path/filepath"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/session"
)

// The registry touch has to hand the session id back, because the turn metadata
// is the only channel that reaches the tools: without it an artifact is filed
// with no session and the mobile client cannot find it (NRA-5685).
func TestTouchSessionRegistry_ReturnsSessionIDAndDocument(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	opts := processOptions{
		SessionKey:  "agent:main:odoo_chatter:1",
		Channel:     "odoo_chatter",
		SenderID:    "user-1",
		UserMessage: "revisa sale.order/21",
	}
	id, document := touchSessionRegistry(agent, opts)

	if id == "" {
		t.Fatal("session id must be returned so the turn can carry it")
	}
	// The id has to be the registry's own identity, not something derived here.
	list, err := reg.List("user-1", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected one session, got %d (err %v)", len(list), err)
	}
	if list[0].ID != id {
		t.Fatalf("returned id %q is not the registry record %q", id, list[0].ID)
	}
	if document != list[0].Document {
		t.Fatalf("returned document %q != registry %q", document, list[0].Document)
	}
	if len(id) != 16 {
		t.Fatalf("session id must be the 16-hex SessionID, got %q", id)
	}
}

// No identity means no session: the caller must be able to tell "unknown" from
// a real id, so it never files an artifact under a made-up session.
func TestTouchSessionRegistry_NoIdentityReturnsEmpty(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	id, document := touchSessionRegistry(
		agent, processOptions{SenderID: "  ", Channel: "telegram", UserMessage: "hola"},
	)
	if id != "" {
		t.Fatalf("a message without a sender must return no session id, got %q", id)
	}
	if document != "" {
		t.Fatalf("expected no document, got %q", document)
	}
}

// A nil registry (feature not wired) must stay a no-op and return nothing.
func TestTouchSessionRegistry_NilRegistryReturnsEmpty(t *testing.T) {
	agent := &AgentInstance{Workspace: "ws-test"}
	id, document := touchSessionRegistry(
		agent, processOptions{SenderID: "u", Channel: "telegram", UserMessage: "x"},
	)
	if id != "" || document != "" {
		t.Fatalf("nil registry must return empty, got id=%q document=%q", id, document)
	}
}