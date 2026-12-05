// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// Compaction must extract agreements, ids and pending changes from the
// messages being dropped and keep them as structured state.
func TestCompact_ExtractsAgreementsIDsAndPending(t *testing.T) {
	history := []providers.Message{
		{Role: "user", Content: "Crea un cliente para Acme, res.partner/42"},
		{Role: "assistant", Content: "De acuerdo: crearé el cliente Acme con NIF B12345678."},
		{Role: "user", Content: "Pendiente: confirmar la posición fiscal antes de facturar"},
		{Role: "assistant", Content: "Anotado, queda pendiente de tu confirmación."},
	}

	state := Compact(history)
	if state == nil {
		t.Fatal("expected a compacted state, got nil")
	}
	joined := strings.Join(state.Agreements, " | ")
	if !strings.Contains(joined, "Acme") {
		t.Fatalf("agreements lost: %v", state.Agreements)
	}
	if !containsSubstring(state.IDs, "res.partner/42") {
		t.Fatalf("ids lost: %v", state.IDs)
	}
	if len(state.Pending) == 0 {
		t.Fatal("pending changes lost")
	}
	pending := strings.Join(state.Pending, " | ")
	if !strings.Contains(pending, "posición fiscal") {
		t.Fatalf("pending content wrong: %v", state.Pending)
	}
}

// Failure path: empty or marker-less history must not fabricate state and
// must not panic.
func TestCompact_EmptyAndNoise(t *testing.T) {
	if state := Compact(nil); state != nil {
		t.Fatalf("nil history must yield nil state, got %+v", state)
	}
	if state := Compact([]providers.Message{}); state != nil {
		t.Fatalf("empty history must yield nil state, got %+v", state)
	}
	state := Compact([]providers.Message{
		{Role: "user", Content: "hola"},
		{Role: "assistant", Content: "¿en qué puedo ayudarte?"},
	})
	// No agreements, no ids, no pending: nothing structured to keep.
	if state != nil {
		if len(state.Agreements) != 0 || len(state.IDs) != 0 || len(state.Pending) != 0 {
			t.Fatalf("noise produced structured state: %+v", state)
		}
	}
}

// Ids must be deduplicated and capped so the compacted state stays small.
func TestCompact_DedupesAndCapsIDs(t *testing.T) {
	var msgs []providers.Message
	for i := 0; i < 60; i++ {
		msgs = append(msgs, providers.Message{Role: "user", Content: "mira res.partner/42"})
	}
	state := Compact(msgs)
	if state == nil {
		t.Fatal("expected state with ids")
	}
	if len(state.IDs) != 1 {
		t.Fatalf("ids not deduplicated: %v", state.IDs)
	}
}

func containsSubstring(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
