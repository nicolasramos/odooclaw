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

// The agent must touch the session registry on every processed message so
// the session record tracks the channel and the last message, and two
// channels from the same user resume the same record.
func TestTouchSessionRegistry_TracksChannelAndMessage(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	opts := processOptions{
		SessionKey:  "agent:main:telegram:123",
		Channel:     "telegram",
		SenderID:    "user-1",
		UserMessage: "crea un cliente res.partner/42",
	}
	touchSessionRegistry(agent, opts)

	list, err := reg.List("user-1", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected one session, got %d (err %v)", len(list), err)
	}
	if list[0].Channel != "telegram" {
		t.Fatalf("channel not tracked: %+v", list[0])
	}
	if list[0].LastMessage != "crea un cliente res.partner/42" {
		t.Fatalf("last message not tracked: %+v", list[0])
	}
	if list[0].Document != "res.partner/42" {
		t.Fatalf("document not extracted: %+v", list[0])
	}
	firstID := list[0].ID

	// Same user, same document, different channel: same record resumes.
	opts2 := processOptions{
		SessionKey:  "agent:main:odoo_chatter:999",
		Channel:     "odoo_chatter",
		SenderID:    "user-1",
		UserMessage: "confirma el pedido de res.partner/42",
	}
	touchSessionRegistry(agent, opts2)

	list2, err := reg.List("user-1", "ws-test")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list2) != 1 {
		t.Fatalf("channel switch duplicated the session: %d records", len(list2))
	}
	if list2[0].ID != firstID {
		t.Fatalf("channel switch must resume the same session: %q != %q", list2[0].ID, firstID)
	}
	if list2[0].Channel != "odoo_chatter" {
		t.Fatalf("channel must follow the latest message: %+v", list2[0])
	}
}

// A message without a sender identity must not create a record (no user to
// own it) and must not panic.
func TestTouchSessionRegistry_NoSender(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	touchSessionRegistry(agent, processOptions{Channel: "telegram", UserMessage: "hola"})

	list, err := reg.List("", "ws-test")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("messages without a sender must not create sessions, got %d", len(list))
	}
}

// A nil registry (feature disabled or not yet wired) must be a no-op.
func TestTouchSessionRegistry_NilRegistry(t *testing.T) {
	agent := &AgentInstance{Workspace: "ws-test"}
	touchSessionRegistry(agent, processOptions{SenderID: "u", Channel: "telegram", UserMessage: "x"})
}

// The channel that knows the document declares it: Metadata["document"]
// wins over the regex on the message text (NRA-6107 §4.4). Without this,
// an app turn "prepara el presupuesto" over a session opened from chatter
// (which carried the document) would extract "" and fork a second session.
func TestTouchSessionRegistry_PrefersMetadataDocument(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	// The chatter turn declared the document through metadata.
	opts := processOptions{
		SessionKey:  "agent:main:odoo:7_42",
		Channel:     "odoo",
		SenderID:    "user-1",
		UserMessage: "confirma el pedido",
		Metadata:    map[string]string{"document": "sale.order/7"},
	}
	touchSessionRegistry(agent, opts)

	list, err := reg.List("user-1", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected one session, got %d (err %v)", len(list), err)
	}
	if list[0].Document != "sale.order/7" {
		t.Fatalf("document not taken from metadata: %+v", list[0])
	}
	firstID := list[0].ID

	// An app turn without any model/id reference in the text, but the same
	// document declared in metadata, must resume the SAME record.
	opts2 := processOptions{
		SessionKey:  "agent:main:app:" + firstID,
		Channel:     "app",
		SenderID:    "user-1",
		UserMessage: "prepara el presupuesto",
		Metadata:    map[string]string{"document": "sale.order/7"},
	}
	touchSessionRegistry(agent, opts2)

	list2, err := reg.List("user-1", "ws-test")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list2) != 1 {
		t.Fatalf("app turn forked the session: %d records", len(list2))
	}
	if list2[0].ID != firstID {
		t.Fatalf("app turn must resume the same session: %q != %q", list2[0].ID, firstID)
	}
}

// When metadata carries no document, the regex on the text is the fallback
// (existing behaviour preserved).
func TestTouchSessionRegistry_FallsBackToRegex(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()
	agent := &AgentInstance{Workspace: "ws-test", Registry: reg}

	touchSessionRegistry(agent, processOptions{
		SessionKey:  "agent:main:app:abc",
		Channel:     "app",
		SenderID:    "user-1",
		UserMessage: "crea un cliente res.partner/42",
	})

	list, err := reg.List("user-1", "ws-test")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected one session, got %d (err %v)", len(list), err)
	}
	if list[0].Document != "res.partner/42" {
		t.Fatalf("regex fallback broken: %+v", list[0])
	}
}

// summarizeSession must preserve the structured state of the dropped turns
// on the registry record before truncating the history (NRA-6014 criterion 3
// wired into the real trim path, not a dead helper).
func TestSummarizeSession_PreservesStructuredState(t *testing.T) {
	reg, err := session.OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	defer reg.Close()

	sessionsDir := t.TempDir()
	agent := &AgentInstance{
		ID:            "main",
		Model:         "mock-model",
		Workspace:     "ws-test",
		Registry:      reg,
		Sessions:      session.NewSessionManager(sessionsDir),
		Provider:      &simpleMockProvider{response: "resumen"},
		ContextWindow: 100000,
	}

	const key = "agent:main:telegram:555"
	// Resolve the record and bind the runtime session key, as the loop does.
	rec, err := reg.ResolveOrCreate("user-9", "ws-test", "telegram", "res.partner/42", "Alta")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	if err := reg.Touch(rec.ID, session.TouchUpdate{SessionKey: key}); err != nil {
		t.Fatalf("Touch: %v", err)
	}

	// 8 messages: the first 4 will be summarized and dropped.
	agent.Sessions.AddMessage(key, "user", "De acuerdo: creamos res.partner/42")
	agent.Sessions.AddMessage(key, "assistant", "perfecto, hecho")
	agent.Sessions.AddMessage(key, "user", "Pendiente: confirmar posición fiscal")
	agent.Sessions.AddMessage(key, "assistant", "anotado")
	agent.Sessions.AddMessage(key, "user", "siguiente")
	agent.Sessions.AddMessage(key, "assistant", "vale")
	agent.Sessions.AddMessage(key, "user", "y esto")
	agent.Sessions.AddMessage(key, "assistant", "fin")

	al := &AgentLoop{}
	al.summarizeSession(agent, key)

	got, err := reg.Get(rec.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Compacted == nil {
		t.Fatal("summarizeSession did not preserve structured state on the record")
	}
	if len(got.Compacted.IDs) == 0 {
		t.Fatalf("ids not preserved through the real trim path: %+v", got.Compacted)
	}
	// History was truncated to the last 4.
	if h := agent.Sessions.GetHistory(key); len(h) != 4 {
		t.Fatalf("history not truncated by summarization: %d messages", len(h))
	}
}
