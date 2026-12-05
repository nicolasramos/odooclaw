// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/session"
)

func TestNewSessionCommand_HasListAndShow(t *testing.T) {
	cmd := NewSessionCommand()
	if cmd == nil || cmd.Use != "session" {
		t.Fatalf("expected a 'session' command, got %v", cmd)
	}
	names := map[string]bool{}
	for _, sub := range cmd.Commands() {
		names[sub.Name()] = true
	}
	if !names["list"] {
		t.Error("missing 'list' subcommand")
	}
	if !names["show"] {
		t.Error("missing 'show' subcommand")
	}
}

func TestRenderList_ShowsIDSubjectChannelLastMessage(t *testing.T) {
	records := []session.Record{
		{
			ID:          "abc123",
			Subject:     "Alta de cliente",
			Channel:     "telegram",
			LastMessage: "confirma el pedido",
		},
	}
	out := renderList(records)
	for _, want := range []string{"abc123", "Alta de cliente", "telegram", "confirma el pedido"} {
		if !strings.Contains(out, want) {
			t.Errorf("renderList output missing %q:\n%s", want, out)
		}
	}
}

func TestRenderList_Empty(t *testing.T) {
	out := renderList(nil)
	if !strings.Contains(strings.ToLower(out), "no sessions") {
		t.Errorf("empty list should say so, got %q", out)
	}
}

func TestRenderShow_IncludesSkillsAndChanges(t *testing.T) {
	rec := &session.Record{
		ID:             "abc123",
		Subject:        "Alta de cliente",
		Channel:        "odoo_chatter",
		LastMessage:    "último",
		SkillsProposed: []string{"invoice-ocr"},
		ChangesApplied: []string{"created res.partner/42"},
	}
	out := renderShow(rec)
	for _, want := range []string{"abc123", "Alta de cliente", "odoo_chatter", "invoice-ocr", "created res.partner/42"} {
		if !strings.Contains(out, want) {
			t.Errorf("renderShow output missing %q:\n%s", want, out)
		}
	}
}
