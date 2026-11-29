package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

func selectionTestConfig(t *testing.T, mode string) *config.Config {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "agent-selection-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(tmpDir) })

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         tmpDir,
				Model:             "test-model",
				MaxTokens:         2048,
				MaxToolIterations: 5,
			},
		},
	}
	cfg.Tools.Selection.Mode = mode
	return cfg
}

func TestResolveToolSelectionDefaults(t *testing.T) {
	sel := resolveToolSelection(&config.Config{})
	if sel.Mode != selection.ModeDynamic {
		t.Fatalf("mode = %q, want dynamic", sel.Mode)
	}
	if sel.MaxTools != 12 {
		t.Fatalf("max_tools = %d, want 12", sel.MaxTools)
	}
	if len(sel.Always) == 0 {
		t.Fatal("always must default to the fixed core")
	}
}

func TestResolveToolSelectionKeepsModeAll(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tools.Selection.Mode = "ALL"
	if got := resolveToolSelection(cfg).Mode; got != selection.ModeAll {
		t.Fatalf("mode = %q, want all", got)
	}
}

func TestNewAgentInstanceRegistersFindToolsOnlyWhenDynamic(t *testing.T) {
	dynamicCfg := selectionTestConfig(t, selection.ModeDynamic)
	dynamic := NewAgentInstance(nil, &dynamicCfg.Agents.Defaults, dynamicCfg, &mockProvider{})
	if _, ok := dynamic.Tools.Get(selection.FindToolsName); !ok {
		t.Fatal("find_tools must be registered in dynamic mode")
	}

	allCfg := selectionTestConfig(t, selection.ModeAll)
	legacy := NewAgentInstance(nil, &allCfg.Agents.Defaults, allCfg, &mockProvider{})
	if _, ok := legacy.Tools.Get(selection.FindToolsName); ok {
		t.Fatal("find_tools must not be registered in mode=all: that mode must stay unchanged")
	}
}

func TestApplyToolSelectionCapsAndKeepsCore(t *testing.T) {
	cfg := selectionTestConfig(t, selection.ModeDynamic)
	agent := NewAgentInstance(nil, &cfg.Agents.Defaults, cfg, &mockProvider{})

	// Pad the catalogue past the cap with Odoo-shaped tools and the dev
	// tools the fixed core expects (they are off unless the Odoo channel is
	// enabled, which this config does not do).
	defs := agent.Tools.ToProviderDefs()
	defs = append(defs, agentDef("dev_view", "Build an inherited view"), agentDef("dev_get_fields", "Read model fields"))
	for i := 0; i < 20; i++ {
		defs = append(defs, agentDef("odoo_extra_tool_"+string(rune('a'+i)), "Extra Odoo helper"))
	}

	messages := []providers.Message{{Role: "user", Content: "crea una factura para el cliente Acme"}}
	picked := applyToolSelection(agent, defs, messages, true)

	if len(picked) > agent.ToolSelectionMaxTools {
		t.Fatalf("offered %d tools, want <= %d", len(picked), agent.ToolSelectionMaxTools)
	}
	got := make(map[string]bool, len(picked))
	for _, d := range picked {
		got[d.Function.Name] = true
	}
	for _, name := range []string{"read_file", "write_file", "dev_view", selection.FindToolsName} {
		if !got[name] {
			t.Fatalf("core tool %q missing from %v", name, got)
		}
	}
}

func TestRecentToolNames(t *testing.T) {
	messages := []providers.Message{
		{Role: "user", Content: "hola"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{Name: "read_file"}}},
		{Role: "tool", Content: "ok"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{Name: "odoo_create_invoice"}}},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{Name: "read_file"}}},
	}
	got := recentToolNames(messages, 3)
	want := []string{"read_file", "odoo_create_invoice"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("recentToolNames = %v, want %v", got, want)
	}
}

func TestToolAreaForName(t *testing.T) {
	cases := map[string]string{
		"mcp_odoo-mcp_odoo_find_pending_invoices": "accounting",
		"mcp_odoo-mcp_odoo_create_sale_order":     "sales",
		"mcp_odoo-mcp_odoo_find_task":             "project",
		"read_file":                               "",
	}
	for name, want := range cases {
		if got := toolAreaForName(name); got != want {
			t.Errorf("toolAreaForName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFindToolsIsCallableFromTheShortList(t *testing.T) {
	cfg := selectionTestConfig(t, selection.ModeDynamic)
	agent := NewAgentInstance(nil, &cfg.Agents.Defaults, cfg, &mockProvider{})

	result := agent.Tools.Execute(t.Context(), selection.FindToolsName, map[string]any{"query": "read a file"})
	if result.IsError {
		t.Fatalf("find_tools failed: %s", result.ForLLM)
	}
	if len(result.ForLLM) == 0 {
		t.Fatal("find_tools returned an empty result")
	}
	if !strings.Contains(result.ForLLM, "read_file") {
		t.Fatalf("find_tools did not find read_file: %s", result.ForLLM)
	}
}

func TestUnknownToolReturnsSuggestions(t *testing.T) {
	cfg := selectionTestConfig(t, selection.ModeDynamic)
	agent := NewAgentInstance(nil, &cfg.Agents.Defaults, cfg, &mockProvider{})

	result := agent.Tools.Execute(t.Context(), "read_fil", map[string]any{})
	if !result.IsError {
		t.Fatal("unknown tool must be an error")
	}
	if !strings.Contains(result.ForLLM, "read_file") {
		t.Fatalf("error carries no suggestions: %q", result.ForLLM)
	}
}

func TestApplyToolSelectionUsesActiveAreas(t *testing.T) {
	cfg := selectionTestConfig(t, selection.ModeDynamic)
	cfg.Tools.Selection.Areas = []string{"accounting"}
	agent := NewAgentInstance(nil, &cfg.Agents.Defaults, cfg, &mockProvider{})

	defs := []providers.ToolDefinition{
		agentDef("read_file", "Read a file"),
		agentDef("odoo_create_sale_order", "Create a sale order"),
		agentDef("odoo_create_invoice", "Create a customer invoice"),
	}
	picked := applyToolSelection(agent, defs, []providers.Message{{Role: "user", Content: "crea una factura"}}, true)
	names := make(map[string]bool, len(picked))
	for _, d := range picked {
		names[d.Function.Name] = true
	}
	if names["odoo_create_sale_order"] {
		t.Fatalf("inactive area tool offered: %v", names)
	}
	if !names["odoo_create_invoice"] {
		t.Fatalf("active area tool missing: %v", names)
	}
}

func agentDef(name, desc string) providers.ToolDefinition {
	return providers.ToolDefinition{
		Type: "function",
		Function: providers.ToolFunctionDefinition{
			Name:        name,
			Description: desc,
			Parameters:  map[string]any{"type": "object"},
		},
	}
}
