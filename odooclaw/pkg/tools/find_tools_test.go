package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

func findToolsPayload(t *testing.T, res *ToolResult) []foundTool {
	t.Helper()
	if res.IsError {
		t.Fatalf("find_tools returned an error: %s", res.ForLLM)
	}
	var out struct {
		Tools []foundTool `json:"tools"`
	}
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("find_tools payload is not JSON: %v (%q)", err, res.ForLLM)
	}
	return out.Tools
}

func TestFindToolsSearchesTheWholeCatalogue(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(newMockTool("read_file", "Read a file from the workspace"))
	reg.Register(newMockTool("odoo_create_invoice", "Create a customer invoice (account.move)"))
	reg.Register(newMockTool("odoo_check_in", "Register the attendance check-in"))
	reg.Register(NewFindToolsTool(reg))

	res := reg.Execute(context.Background(), "find_tools", map[string]any{"query": "create invoice"})
	found := findToolsPayload(t, res)
	if len(found) == 0 || found[0].Name != "odoo_create_invoice" {
		t.Fatalf("find_tools = %+v, want odoo_create_invoice first", found)
	}
	if found[0].Parameters == nil {
		t.Fatal("find_tools must return the parameter schema")
	}
}

func TestFindToolsCapsAtFive(t *testing.T) {
	reg := NewToolRegistry()
	for _, name := range []string{
		"odoo_find_partner", "odoo_find_task", "odoo_find_product",
		"odoo_find_sale_order", "odoo_find_purchase_order", "odoo_find_variant",
	} {
		reg.Register(newMockTool(name, "Find a record"))
	}
	reg.Register(NewFindToolsTool(reg))

	found := findToolsPayload(t, reg.Execute(context.Background(), "find_tools", map[string]any{"query": "find record"}))
	if len(found) != 5 {
		t.Fatalf("find_tools returned %d tools, want 5", len(found))
	}
}

func TestFindToolsRequiresQuery(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(NewFindToolsTool(reg))
	if res := reg.Execute(context.Background(), "find_tools", map[string]any{}); !res.IsError {
		t.Fatal("find_tools without a query must be an error")
	}
}

func TestFindToolsNeverReturnsItself(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(newMockTool("odoo_find_partner", "Find a partner"))
	reg.Register(NewFindToolsTool(reg))

	found := findToolsPayload(t, reg.Execute(context.Background(), "find_tools", map[string]any{"query": "find tools"}))
	for _, f := range found {
		if f.Name == "find_tools" {
			t.Fatal("find_tools must not offer itself")
		}
	}
}

func TestUnselectedToolStillExecutes(t *testing.T) {
	reg := NewToolRegistry()
	for i := 0; i < 20; i++ {
		reg.Register(newMockTool(fmt.Sprintf("odoo_helper_%02d", i), "Odoo helper for records"))
	}
	reg.Register(newMockTool("odoo_create_invoice", "Create a customer invoice"))

	all := selection.FromDefinitions(reg.ToProviderDefs(), nil)
	picked, _ := selection.Select("create invoice", all, selection.Config{
		Mode:     selection.ModeDynamic,
		MaxTools: 10,
		Always:   []string{"odoo_create_invoice"},
	})
	selected := make(map[string]bool, len(picked))
	for _, tool := range picked {
		selected[tool.Name] = true
	}

	var missing string
	for _, tool := range all {
		if !selected[tool.Name] {
			missing = tool.Name
			break
		}
	}
	if missing == "" {
		t.Fatal("test needs at least one tool outside the short list")
	}
	if res := reg.Execute(context.Background(), missing, map[string]any{}); res.IsError {
		t.Fatalf("tool outside the short list failed to execute: %s", res.ForLLM)
	}
}

func TestUnknownToolSuggestsClosestNames(t *testing.T) {
	reg := NewToolRegistry()
	reg.Register(newMockTool("read_file", "Read a file"))
	reg.Register(newMockTool("write_file", "Write a file"))

	res := reg.Execute(context.Background(), "read_fil", map[string]any{})
	if !res.IsError {
		t.Fatal("unknown tool must be an error")
	}
	if !strings.Contains(res.ForLLM, "read_file") {
		t.Fatalf("error carries no suggestions: %q", res.ForLLM)
	}
}
