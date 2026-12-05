// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"path/filepath"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	reg, err := OpenRegistry(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	return reg
}

// Identity: the same user + workspace + document always resolves to the same
// session id, and the id is stable across calls.
func TestResolveOrCreate_StableIdentity(t *testing.T) {
	reg := testRegistry(t)

	first, err := reg.ResolveOrCreate("user-1", "ws-a", "telegram", "res.partner/42", "Alta de cliente")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	second, err := reg.ResolveOrCreate("user-1", "ws-a", "telegram", "res.partner/42", "Alta de cliente")
	if err != nil {
		t.Fatalf("ResolveOrCreate second: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("identity not stable: %q != %q", first.ID, second.ID)
	}
	if first.ID == "" {
		t.Fatal("session id must not be empty")
	}
	if first.UserID != "user-1" || first.Workspace != "ws-a" {
		t.Fatalf("identity fields not stored: %+v", first)
	}
}

// Continuity: the same user + document on a different channel resumes the
// same session (identity is user + document, not channel).
func TestResolveOrCreate_CrossChannelContinuity(t *testing.T) {
	reg := testRegistry(t)

	chat, err := reg.ResolveOrCreate("user-1", "ws-a", "odoo_chatter", "res.partner/42", "Alta de cliente")
	if err != nil {
		t.Fatalf("ResolveOrCreate chatter: %v", err)
	}
	tg, err := reg.ResolveOrCreate("user-1", "ws-a", "telegram", "res.partner/42", "Alta de cliente")
	if err != nil {
		t.Fatalf("ResolveOrCreate telegram: %v", err)
	}
	if chat.ID != tg.ID {
		t.Fatalf("channel switch must resume the same session: %q != %q", chat.ID, tg.ID)
	}
	// The channel is updated to the most recent one.
	if tg.Channel != "telegram" {
		t.Fatalf("channel should track the latest message, got %q", tg.Channel)
	}
}

// Isolation: a different user never resumes another user's session, and a
// different workspace never sees it either.
func TestResolveOrCreate_UserAndWorkspaceIsolation(t *testing.T) {
	reg := testRegistry(t)

	alice, err := reg.ResolveOrCreate("alice", "ws-a", "telegram", "res.partner/42", "Tarea de alice")
	if err != nil {
		t.Fatalf("ResolveOrCreate alice: %v", err)
	}
	bob, err := reg.ResolveOrCreate("bob", "ws-a", "telegram", "res.partner/42", "Tarea de bob")
	if err != nil {
		t.Fatalf("ResolveOrCreate bob: %v", err)
	}
	if alice.ID == bob.ID {
		t.Fatal("sessions must not be inherited between users")
	}
	carol, err := reg.ResolveOrCreate("alice", "ws-b", "telegram", "res.partner/42", "Otro workspace")
	if err != nil {
		t.Fatalf("ResolveOrCreate carol: %v", err)
	}
	if alice.ID == carol.ID {
		t.Fatal("sessions must not be inherited between workspaces")
	}

	// List is scoped: bob must not see alice's session.
	bobList, err := reg.List("bob", "ws-a")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, rec := range bobList {
		if rec.ID == alice.ID {
			t.Fatal("List leaked another user's session")
		}
	}
	aliceList, err := reg.List("alice", "ws-a")
	if err != nil {
		t.Fatalf("List alice: %v", err)
	}
	if len(aliceList) != 1 || aliceList[0].ID != alice.ID {
		t.Fatalf("List alice returned %d records, want exactly alice's", len(aliceList))
	}
}

// Restart: closing and reopening the SQLite file keeps the session and does
// not duplicate it on the next ResolveOrCreate.
func TestRegistry_SurvivesRestartWithoutDuplicates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.sqlite")

	reg, err := OpenRegistry(path)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	rec, err := reg.ResolveOrCreate("user-1", "ws-a", "telegram", "res.partner/42", "Alta")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	if err := reg.Touch(rec.ID, TouchUpdate{LastMessage: "último mensaje", Channel: "telegram"}); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	if err := reg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// "Gateway restart": reopen the same file.
	reg2, err := OpenRegistry(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reg2.Close()

	again, err := reg2.ResolveOrCreate("user-1", "ws-a", "telegram", "res.partner/42", "Alta")
	if err != nil {
		t.Fatalf("ResolveOrCreate after restart: %v", err)
	}
	if again.ID != rec.ID {
		t.Fatalf("restart changed session id: %q != %q", again.ID, rec.ID)
	}
	if again.LastMessage != "último mensaje" {
		t.Fatalf("restart lost last message: %q", again.LastMessage)
	}
	list, err := reg2.List("user-1", "ws-a")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("restart duplicated sessions: %d records, want 1", len(list))
	}
}

// Touch updates channel, last message and document, and Get reflects them.
func TestRegistry_TouchUpdatesFields(t *testing.T) {
	reg := testRegistry(t)

	rec, err := reg.ResolveOrCreate("user-1", "ws-a", "telegram", "", "Sin documento")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	if err := reg.Touch(rec.ID, TouchUpdate{
		Channel:        "odoo_chatter",
		LastMessage:    "confirma el pedido",
		Document:       "sale.order/7",
		SkillsProposed: []string{"invoice-ocr"},
		ChangesApplied: []string{"created sale.order/7"},
	}); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	got, err := reg.Get(rec.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Channel != "odoo_chatter" || got.LastMessage != "confirma el pedido" || got.Document != "sale.order/7" {
		t.Fatalf("fields not updated: %+v", got)
	}
	if len(got.SkillsProposed) != 1 || got.SkillsProposed[0] != "invoice-ocr" {
		t.Fatalf("skills proposed not stored: %+v", got.SkillsProposed)
	}
	if len(got.ChangesApplied) != 1 || got.ChangesApplied[0] != "created sale.order/7" {
		t.Fatalf("changes applied not stored: %+v", got.ChangesApplied)
	}
}

// Compaction integration: when a history is trimmed, the structured state
// extracted from the dropped messages is preserved on the record, keyed by
// the runtime session key. Unknown keys are a silent no-op.
func TestRegistry_CompactBySessionKey(t *testing.T) {
	reg := testRegistry(t)

	rec, err := reg.ResolveOrCreate("user-1", "ws-a", "telegram", "res.partner/42", "Alta")
	if err != nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	if err := reg.Touch(rec.ID, TouchUpdate{SessionKey: "agent:main:telegram:123"}); err != nil {
		t.Fatalf("Touch session key: %v", err)
	}

	dropped := []providers.Message{
		{Role: "assistant", Content: "De acuerdo: creamos el cliente en res.partner/42."},
		{Role: "user", Content: "Pendiente: confirmar posición fiscal"},
	}
	if err := reg.CompactBySessionKey("agent:main:telegram:123", dropped); err != nil {
		t.Fatalf("CompactBySessionKey: %v", err)
	}

	got, err := reg.Get(rec.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Compacted == nil {
		t.Fatal("compacted state not preserved")
	}
	if len(got.Compacted.Agreements) == 0 || len(got.Compacted.Pending) == 0 {
		t.Fatalf("compacted state incomplete: %+v", got.Compacted)
	}

	// Unknown session key: no error, nothing to corrupt.
	if err := reg.CompactBySessionKey("no-such-key", dropped); err != nil {
		t.Fatalf("CompactBySessionKey unknown key must be a no-op, got %v", err)
	}
}

// Get on an unknown id must not explode: it returns nil, nil.
func TestRegistry_GetUnknown(t *testing.T) {
	reg := testRegistry(t)
	rec, err := reg.Get("does-not-exist")
	if err != nil {
		t.Fatalf("Get unknown: %v", err)
	}
	if rec != nil {
		t.Fatalf("expected nil record, got %+v", rec)
	}
}
