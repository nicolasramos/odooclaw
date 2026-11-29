package selection

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

func tool(name, desc string, params map[string]any) Tool {
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return Tool{
		Name:        name,
		Description: desc,
		Definition: providers.ToolDefinition{
			Type: "function",
			Function: providers.ToolFunctionDefinition{
				Name:        name,
				Description: desc,
				Parameters:  params,
			},
		},
	}
}

func catalogue() []Tool {
	return []Tool{
		tool("read_file", "Read a file from the workspace", nil),
		tool("write_file", "Write a file into the workspace", nil),
		tool("list_dir", "List the entries of a directory", nil),
		tool("edit_file", "Replace text inside a file", nil),
		tool("append_file", "Append text to a file", nil),
		tool("dev_view", "Build an inherited Odoo view from parameters", nil),
		tool("dev_get_fields", "Read the field metadata of an Odoo model", nil),
		tool("find_tools", "Search the full tool catalogue", nil),
		tool("odoo_create_invoice", "Create a customer invoice (account.move)", nil),
		tool("odoo_find_pending_invoices", "List unpaid customer invoices", nil),
		tool("odoo_create_sale_order", "Create a sale order", nil),
		tool("odoo_find_partner", "Find a partner by name", nil),
		tool("odoo_log_timesheet", "Log hours on a task", nil),
		tool("odoo_check_in", "Register the attendance check-in", nil),
		tool("odoo_get_ar_ap_aging", "Accounts receivable and payable aging", nil),
		tool("knowledge_search", "Search the local knowledge base", nil),
	}
}

func namesOf(tools []Tool) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

func contains(tools []Tool, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func TestSelectKeepsCoreAndCapsList(t *testing.T) {
	cfg := Config{Mode: ModeDynamic, MaxTools: 12, Always: []string{"read_file", "dev_view"}}
	picked, stats := Select("crea una factura para el cliente Acme", catalogue(), cfg)

	if len(picked) > 12 {
		t.Fatalf("offered %d tools, want <= 12", len(picked))
	}
	if !contains(picked, "read_file") || !contains(picked, "dev_view") {
		t.Fatalf("core tools missing: %v", namesOf(picked))
	}
	if !contains(picked, FindToolsName) {
		t.Fatalf("find_tools must always be offered: %v", namesOf(picked))
	}
	if stats.Offered != len(picked) || stats.Total != len(catalogue()) {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.SavedChars <= 0 {
		t.Fatalf("expected schema savings, got %d", stats.SavedChars)
	}
}

func TestSelectRanksByTokenOverlap(t *testing.T) {
	cfg := Config{Mode: ModeDynamic, MaxTools: 8, Always: []string{"read_file"}}
	picked, _ := Select("cuantas facturas pendientes tengo sin pagar", catalogue(), cfg)

	if !contains(picked, "odoo_find_pending_invoices") {
		t.Fatalf("invoice tool not selected: %v", namesOf(picked))
	}
	if contains(picked, "odoo_check_in") {
		t.Fatalf("unrelated attendance tool selected: %v", namesOf(picked))
	}
}

func TestSelectIsDeterministic(t *testing.T) {
	cfg := Config{Mode: ModeDynamic, MaxTools: 6, Always: []string{"read_file"}}
	first, _ := Select("busca el partner Acme", catalogue(), cfg)
	for i := 0; i < 5; i++ {
		again, _ := Select("busca el partner Acme", catalogue(), cfg)
		if strings.Join(namesOf(first), ",") != strings.Join(namesOf(again), ",") {
			t.Fatalf("selection not deterministic:\n%v\n%v", namesOf(first), namesOf(again))
		}
	}
}

func TestSelectRecentToolsGetBonus(t *testing.T) {
	cfg := Config{
		Mode:     ModeDynamic,
		MaxTools: 7,
		Always:   []string{"read_file", "find_tools"},
		Recent:   []string{"odoo_log_timesheet"},
	}
	picked, _ := Select("apunta dos horas de reunion en la tarea 45", catalogue(), cfg)
	if !contains(picked, "odoo_log_timesheet") {
		t.Fatalf("recently used tool not kept: %v", namesOf(picked))
	}
}

func TestSelectCoreWinsOverCap(t *testing.T) {
	cfg := Config{Mode: ModeDynamic, MaxTools: 3, Always: []string{"read_file", "write_file", "dev_view"}}
	picked, _ := Select("factura", catalogue(), cfg)
	// find_tools is mandatory too, so the core alone can exceed the cap.
	if !contains(picked, "find_tools") {
		t.Fatalf("find_tools dropped by cap: %v", namesOf(picked))
	}
	for _, name := range []string{"read_file", "write_file", "dev_view"} {
		if !contains(picked, name) {
			t.Fatalf("core %q dropped by cap: %v", name, namesOf(picked))
		}
	}
}

func TestSelectModeAllReturnsCatalogue(t *testing.T) {
	all := catalogue()
	picked, stats := Select("facturas", all, Config{Mode: ModeAll, MaxTools: 2})
	if len(picked) != len(all) {
		t.Fatalf("mode=all offered %d tools, want %d", len(picked), len(all))
	}
	for i := range all {
		if picked[i].Name != all[i].Name {
			t.Fatalf("mode=all reordered the catalogue at %d", i)
		}
	}
	if stats.SavedChars != 0 || stats.Offered != len(all) {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestSelectAreaFilter(t *testing.T) {
	all := catalogue()
	for i := range all {
		switch {
		case strings.Contains(all[i].Name, "invoice"), strings.Contains(all[i].Name, "aging"):
			all[i].Area = "accounting"
		case strings.Contains(all[i].Name, "sale"):
			all[i].Area = "sales"
		}
	}
	cfg := Config{Mode: ModeDynamic, MaxTools: 12, Areas: []string{"accounting"}}
	picked, _ := Select("crea una factura de cliente", all, cfg)

	if contains(picked, "odoo_create_sale_order") {
		t.Fatalf("tool from an inactive area was offered: %v", namesOf(picked))
	}
	if !contains(picked, "odoo_create_invoice") {
		t.Fatalf("tool from the active area was dropped: %v", namesOf(picked))
	}
	if !contains(picked, "read_file") {
		t.Fatalf("area filter must not drop area-less core tools: %v", namesOf(picked))
	}
}

func TestSelectWithoutAreasDoesNotFilter(t *testing.T) {
	all := catalogue()
	all[8].Area = "accounting"
	picked, _ := Select("crea una orden de venta", all, Config{Mode: ModeDynamic, MaxTools: 12})
	if !contains(picked, "odoo_create_sale_order") {
		t.Fatalf("no areas configured: nothing should be filtered, got %v", namesOf(picked))
	}
}

func TestSelectCutsLargeCatalogueToTwelve(t *testing.T) {
	all := catalogue()
	areas := []string{"sales", "accounting", "inventory", "crm", "project", "hr", "purchases"}
	for i := 0; i < 120; i++ {
		all = append(all, tool(
			"odoo_bulk_"+strings.Repeat("x", i%3)+strconv.Itoa(i),
			"Bulk helper number "+strconv.Itoa(i)+" for "+areas[i%len(areas)],
			nil,
		))
	}
	picked, stats := Select("cuantas facturas pendientes tengo", all, Config{Mode: ModeDynamic, MaxTools: 12})
	if len(picked) > 12 {
		t.Fatalf("offered %d tools for a %d-tool catalogue, want <= 12", len(picked), len(all))
	}
	if stats.Total != len(all) || stats.SavedChars <= 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if !contains(picked, "odoo_find_pending_invoices") {
		t.Fatalf("invoice tool lost among bulk tools: %v", namesOf(picked))
	}
}

func TestSearchFindsCatalogueTools(t *testing.T) {
	found := Search("log hours timesheet task", catalogue(), 5)
	if len(found) == 0 || found[0].Name != "odoo_log_timesheet" {
		t.Fatalf("search = %v, want odoo_log_timesheet first", namesOf(found))
	}
	if len(found) > 5 {
		t.Fatalf("search returned %d tools, want <= 5", len(found))
	}
	for _, found := range Search("log hours timesheet task", catalogue(), 5) {
		if found.Name == FindToolsName {
			t.Fatalf("search must not return the meta-tool")
		}
	}
}

func TestSearchMissReturnsNothing(t *testing.T) {
	if found := Search("zzz nonsense", catalogue(), 5); len(found) != 0 {
		t.Fatalf("search = %v, want empty", namesOf(found))
	}
}

func TestSuggestUnknownName(t *testing.T) {
	got := SuggestFromNames("odoo_create_invoce", []string{
		"read_file", "odoo_create_invoice", "odoo_create_sale_order",
	}, 3)
	if len(got) == 0 || got[0] != "odoo_create_invoice" {
		t.Fatalf("suggestions = %v, want odoo_create_invoice first", got)
	}
}

func TestSuggestRejectsDistantNames(t *testing.T) {
	got := SuggestFromNames("xyz", []string{"read_file", "write_file"}, 3)
	if len(got) != 0 {
		t.Fatalf("suggestions = %v, want none", got)
	}
}

func TestScoreNameBeatsDescription(t *testing.T) {
	tokens := tokenize("pending invoices")
	byName := Score(tokens, tool("odoo_find_pending_invoices", "List records", nil), false)
	byDesc := Score(tokens, tool("odoo_generic", "pending invoices helper", nil), false)
	if byName <= byDesc {
		t.Fatalf("name match (%d) should outrank description match (%d)", byName, byDesc)
	}
}

func TestTokenizeDropsStopwordsAndAccents(t *testing.T) {
	got := tokenize("Crea una factura para el cliente con acentos: recepción")
	joined := strings.Join(got, " ")
	for _, stop := range []string{"una", "para", "el", "con"} {
		if strings.Contains(" "+joined+" ", " "+stop+" ") {
			t.Fatalf("stopword %q kept in %v", stop, got)
		}
	}
	if !strings.Contains(joined, "recepcion") {
		t.Fatalf("accents not stripped: %v", got)
	}
}

func TestEditDistance(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"", "abc", 3},
		{"abc", "abc", 0},
		{"kitten", "sitting", 3},
	}
	for _, tc := range cases {
		if got := EditDistance(tc.a, tc.b); got != tc.want {
			t.Errorf("EditDistance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
