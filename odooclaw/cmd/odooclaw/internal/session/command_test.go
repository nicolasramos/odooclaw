// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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
			Workspace:   "/home/agent/.odooclaw/workspace",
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
		UserID:         "123456789",
		Workspace:      "/home/agent/.odooclaw/workspace",
		Subject:        "Alta de cliente",
		Channel:        "odoo_chatter",
		LastMessage:    "último",
		SkillsProposed: []string{"invoice-ocr"},
		ChangesApplied: []string{"created res.partner/42"},
	}
	out := renderShow(rec)
	for _, want := range []string{
		"abc123", "Alta de cliente", "odoo_chatter", "invoice-ocr",
		"created res.partner/42", "123456789",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("renderShow output missing %q:\n%s", want, out)
		}
	}
}

// TestSessionListAndShow_FindSessionsOutsideDefaultUserAndWorkspace is the
// regression test for the review blockers: `list` filtered by a hardcoded
// "default" user and only opened the default workspace, so a normal install
// printed "no sessions". The session here lives in an agent workspace and is
// owned by a channel sender id, which is what a real install records.
func TestSessionListAndShow_FindSessionsOutsideDefaultUserAndWorkspace(t *testing.T) {
	root := t.TempDir()
	defaultWorkspace := filepath.Join(root, "workspace")
	agentWorkspace := filepath.Join(root, "workspace-billing")

	writeTestConfig(t, root, defaultWorkspace)

	// A session in the default workspace owned by one channel sender.
	defaultReg, err := session.OpenRegistry(filepath.Join(defaultWorkspace, "sessions", "sessions.sqlite"))
	if err != nil {
		t.Fatalf("open default registry: %v", err)
	}
	defer defaultReg.Close()
	telegramRec, err := defaultReg.ResolveOrCreate("telegram:42", defaultWorkspace, "telegram", "", "Alta de cliente")
	if err != nil {
		t.Fatalf("create default-workspace session: %v", err)
	}
	if err := defaultReg.Touch(telegramRec.ID, session.TouchUpdate{LastMessage: "confirma el pedido"}); err != nil {
		t.Fatalf("touch default-workspace session: %v", err)
	}

	// The session that used to be invisible: another workspace, another user.
	agentReg, err := session.OpenRegistry(filepath.Join(agentWorkspace, "sessions", "sessions.sqlite"))
	if err != nil {
		t.Fatalf("open agent registry: %v", err)
	}
	defer agentReg.Close()
	agentRec, err := agentReg.ResolveOrCreate("123456789", agentWorkspace, "odoo_chatter", "", "Factura 2026/7")
	if err != nil {
		t.Fatalf("create agent-workspace session: %v", err)
	}
	if err := agentReg.Touch(agentRec.ID, session.TouchUpdate{
		LastMessage:    "revisa el importe",
		ChangesApplied: []string{"created account.move/77"},
	}); err != nil {
		t.Fatalf("touch agent-workspace session: %v", err)
	}

	listOut := runSessionCommand(t, "list")
	for _, want := range []string{telegramRec.ID, agentRec.ID, "workspace-billing", "Factura 2026/7"} {
		if !strings.Contains(listOut, want) {
			t.Errorf("list is missing %q:\n%s", want, listOut)
		}
	}

	showOut := runSessionCommand(t, "show", agentRec.ID)
	for _, want := range []string{agentRec.ID, "123456789", "Factura 2026/7", "odoo_chatter", "created account.move/77"} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show is missing %q:\n%s", want, showOut)
		}
	}

	// `--user` still narrows the listing to one sender.
	filteredOut := runSessionCommand(t, "list", "--user", "123456789")
	if strings.Contains(filteredOut, telegramRec.ID) {
		t.Errorf("--user filter leaked another user's session:\n%s", filteredOut)
	}
	if !strings.Contains(filteredOut, agentRec.ID) {
		t.Errorf("--user filter dropped the matching session:\n%s", filteredOut)
	}

	// `--workspace` accepts an explicit workspace.
	scopedOut := runSessionCommand(t, "list", "--workspace", defaultWorkspace)
	if strings.Contains(scopedOut, agentRec.ID) {
		t.Errorf("--workspace filter leaked another workspace's session:\n%s", scopedOut)
	}
	if !strings.Contains(scopedOut, telegramRec.ID) {
		t.Errorf("--workspace filter dropped the matching session:\n%s", scopedOut)
	}
}

func runSessionCommand(t *testing.T, args ...string) string {
	t.Helper()
	cmd := NewSessionCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("session %s: %v\n%s", strings.Join(args, " "), err, buf.String())
	}
	return buf.String()
}

func writeTestConfig(t *testing.T, root, workspace string) {
	t.Helper()
	cfg := map[string]any{
		"agents": map[string]any{
			"defaults": map[string]any{"workspace": workspace},
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal test config: %v", err)
	}
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	t.Setenv("ODOOCLAW_CONFIG", path)
	t.Setenv("ODOOCLAW_HOME", root)
}
