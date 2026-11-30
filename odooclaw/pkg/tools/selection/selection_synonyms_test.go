package selection

import "testing"

// devCatalogue is the shape the live agent sees: the file core, the four new
// dev_* builders and enough unrelated tools that the short list has to choose.
// Without the noise every tool would fit and the test would prove nothing.
func devCatalogue() []Tool {
	return []Tool{
		tool("read_file", "Read a file from the workspace", nil),
		tool("write_file", "Write a file into the workspace", nil),
		tool("list_dir", "List the entries of a directory", nil),
		tool("edit_file", "Replace text inside a file", nil),
		tool("append_file", "Append text to a file", nil),
		tool("dev_view", "Build an inherited Odoo view from parameters", nil),
		tool("dev_get_fields", "Read the field metadata of an Odoo model", nil),
		tool("find_tools", "Search the full tool catalogue", nil),
		tool("dev_report", "Build a printable PDF report for an Odoo model from parameters, without writing XML", nil),
		tool("dev_automation", "Build an automation on an Odoo model from parameters: model, name, trigger (create or write) and one action", nil),
		tool("dev_acl", "Give a group access to an Odoo model from parameters, without writing XML", nil),
		tool("dev_import", "Load a CSV of records into an Odoo model from parameters, without writing Python", nil),
		tool("dev_propose_change", "Propose a change to the evolution ledger", nil),
		tool("dev_apply_change", "Apply a proposed change", nil),
		tool("dev_get_context", "Read the view context of a record", nil),
		tool("dev_add_field_to_view", "Insert a field into an inherited view", nil),
		tool("dev_set_view_field_visibility", "Hide or show a field in a view", nil),
		tool("web_search", "Search the web", nil),
		tool("browser_open", "Open a page in the browser", nil),
		tool("send_email", "Send an email to a recipient", nil),
		tool("get_weather", "Current weather for a city", nil),
		tool("translate_text", "Translate a text between languages", nil),
		tool("take_screenshot", "Capture the screen", nil),
	}
}

// selectFor runs the selector with room for the core plus two candidates, so a
// tool that only ranks low is left out of the short list.
func selectFor(message string) []Tool {
	picked, _ := Select(message, devCatalogue(), Config{Mode: ModeDynamic, MaxTools: 10})
	return picked
}

func TestSelectSpanishReportRequestOffersDevReport(t *testing.T) {
	if picked := selectFor("Crea un informe de pedidos"); !contains(picked, "dev_report") {
		t.Fatalf("dev_report not offered: %v", namesOf(picked))
	}
	if picked := selectFor("Necesito un informe de ventas por cliente"); !contains(picked, "dev_report") {
		t.Fatalf("dev_report not offered for the plural form: %v", namesOf(picked))
	}
}

func TestSelectSpanishPermissionRequestOffersDevACL(t *testing.T) {
	if picked := selectFor("Da permisos de escritura al grupo Ventas"); !contains(picked, "dev_acl") {
		t.Fatalf("dev_acl not offered: %v", namesOf(picked))
	}
	if picked := selectFor("Configura el acceso de ese grupo al modelo"); !contains(picked, "dev_acl") {
		t.Fatalf("dev_acl not offered for acceso: %v", namesOf(picked))
	}
}

func TestSelectSpanishImportRequestOffersDevImport(t *testing.T) {
	if picked := selectFor("Importa este CSV de contactos"); !contains(picked, "dev_import") {
		t.Fatalf("dev_import not offered: %v", namesOf(picked))
	}
	if picked := selectFor("Quiero hacer una importacion de clientes"); !contains(picked, "dev_import") {
		t.Fatalf("dev_import not offered for importacion: %v", namesOf(picked))
	}
}

func TestSelectSpanishTriggerRequestOffersDevAutomation(t *testing.T) {
	if picked := selectFor("Cuando se confirme un pedido, avisa al responsable"); !contains(picked, "dev_automation") {
		t.Fatalf("dev_automation not offered: %v", namesOf(picked))
	}
	if picked := selectFor("Crea una automatizacion en los pedidos"); !contains(picked, "dev_automation") {
		t.Fatalf("dev_automation not offered for automatizacion: %v", namesOf(picked))
	}
}

func TestSelectEnglishMessagesKeepTheirTools(t *testing.T) {
	cases := []struct {
		message string
		want    string
	}{
		{"Create a report of orders", "dev_report"},
		{"Give the sales group access to the order model", "dev_acl"},
		{"Import this CSV of contacts", "dev_import"},
		{"Build an automation on sale orders", "dev_automation"},
	}
	for _, tc := range cases {
		picked := selectFor(tc.message)
		if !contains(picked, tc.want) {
			t.Errorf("%q must still offer %s, got %v", tc.message, tc.want, namesOf(picked))
		}
	}
}

func TestSelectSpanishSynonymsDoNotFloodTheList(t *testing.T) {
	// Adding synonyms must not make every dev tool match every Spanish
	// message: the report request should not drag dev_import in.
	picked := selectFor("Crea un informe de pedidos")
	if !contains(picked, "dev_report") {
		t.Fatalf("dev_report not offered: %v", namesOf(picked))
	}
	if picked[0].Name == "dev_import" {
		t.Fatalf("dev_import ranked first for a report request: %v", namesOf(picked))
	}
}
