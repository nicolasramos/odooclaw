package selection

import (
	"fmt"
	"strings"
	"testing"
)

// chatterNoise is what the Odoo channel really puts around the user text: the
// record header and the mention markup with data-oe-* attributes.
const chatterNoise = `<p>[Odoo Context: sale.order ID=21]
Crea un informe de pedidos de venta con numero, cliente, fecha de entrega e importe total
<a href="#" class="o_mention" data-oe-model="res.partner" data-oe-id="5">@Maria Lopez</a></p>`

// chatterCatalogue mirrors the live catalogue: the five core tools, the four
// generic dev_* builders and a long tail of Odoo MCP tools whose names and
// descriptions share the words of any Spanish request. Without the long tail
// every tool would fit and the tests would prove nothing.
func chatterCatalogue() []Tool {
	cat := []Tool{
		tool("find_tools", "Search the full tool catalogue", nil),
		tool("dev_view", "Build an inherited Odoo view from parameters", nil),
		tool("dev_get_fields", "Read the field metadata of an Odoo model", nil),
		tool("mcp_odoo-mcp_odoo_search_read", "Search and read records of an Odoo model", nil),
		tool("mcp_odoo-mcp_odoo_write", "Write fields of an Odoo model record", nil),
		tool("dev_report", "Build a printable PDF report for an Odoo model from parameters, without writing XML: model, title, columns, optional domain, orientation, header_text, footer_text and an optional menu entry.", nil),
		tool("dev_automation", "Build an automation on an Odoo model from parameters: model, name, trigger (create or write), watch_fields, an optional condition_domain and one action: set a field, post a message or schedule an activity.", nil),
		tool("dev_acl", "Give a group access to an Odoo model from parameters, without writing XML: model, group xmlid, the read/write/create/delete booleans and an optional record rule.", nil),
		tool("dev_import", "Load a CSV of records into an Odoo model from parameters, without writing Python: model, csv content, mapping from column to field, mode and key_field.", nil),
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
	models := []string{
		"res.partner", "sale.order", "sale.order.line", "account.move", "account.move.line",
		"purchase.order", "product.product", "stock.picking", "stock.move", "project.task",
		"crm.lead", "hr.employee", "mail.message", "ir.model", "ir.model.fields", "res.users",
		"res.groups", "ir.rule", "ir.actions.report", "ir.ui.view",
	}
	actions := []string{
		"find", "get_summary", "create", "update", "confirm", "cancel", "post_message",
		"read_chatter", "export", "aggregate", "count", "get_fields", "get_access",
		"list_groups", "search_read", "write", "unlink", "get_report", "get_columns",
		"get_context",
	}
	for _, model := range models {
		for _, action := range actions {
			name := fmt.Sprintf("mcp_odoo-mcp_odoo_%s_%s", action, strings.ReplaceAll(model, ".", "_"))
			desc := fmt.Sprintf("Odoo MCP tool: %s on the %s model. Returns records with their fields, columns and context.", strings.ReplaceAll(action, "_", " "), model)
			cat = append(cat, tool(name, desc, nil))
		}
	}
	return cat
}

// selectChatter runs the selector with its defaults, the way the live agent
// does: DefaultAlways core, DefaultMaxTools cap.
func selectChatter(message string) []Tool {
	picked, _ := Select(message, chatterCatalogue(), Config{Mode: ModeDynamic})
	return picked
}

// The four messages below are the ones from the real chatter test. Each one has
// to reach its generic builder without naming the tool.
func TestChatterMessagesReachGenericDevTools(t *testing.T) {
	cases := []struct {
		message string
		want    string
	}{
		{"Crea un informe de pedidos de venta con numero, cliente, fecha de entrega e importe total", "dev_report"},
		{"Cuando se confirme un pedido, avisa en el chatter del pedido", "dev_automation"},
		{"Da permisos de lectura y escritura del modelo de pedidos al grupo de usuarios internos", "dev_acl"},
		{"Importa estos clientes desde CSV con nombre, telefono y correo", "dev_import"},
	}
	for _, tc := range cases {
		picked := selectChatter(tc.message)
		if !contains(picked, tc.want) {
			t.Errorf("%q must offer %s, got %v", tc.message, tc.want, namesOf(picked))
		}
	}
}

func TestChatterNoiseDoesNotDisplaceDevTools(t *testing.T) {
	cases := []struct {
		message string
		want    string
	}{
		{"[Odoo Context: sale.order ID=21]\nCrea un informe de pedidos de venta con numero, cliente, fecha de entrega e importe total", "dev_report"},
		{"[Odoo Context: sale.order ID=21]\nCuando se confirme un pedido, avisa en el chatter del pedido", "dev_automation"},
		{"[Odoo Context: sale.order ID=21]\nDa permisos de lectura y escritura del modelo de pedidos al grupo de usuarios internos", "dev_acl"},
		{"[Odoo Context: sale.order ID=21]\nImporta estos clientes desde CSV con nombre, telefono y correo", "dev_import"},
	}
	for _, tc := range cases {
		picked := selectChatter(tc.message)
		if !contains(picked, tc.want) {
			t.Errorf("record header displaced %s: %v", tc.want, namesOf(picked))
		}
	}

	// The full chatter body, header and mention markup included.
	picked := selectChatter(chatterNoise)
	if !contains(picked, "dev_report") {
		t.Fatalf("mention markup displaced dev_report: %v", namesOf(picked))
	}
	// And the noise must not put the noisy words first: no tool wins just
	// because the header or the mention repeats "odoo", "model" or "partner".
	if picked[0].Name != FindToolsName && !strings.HasPrefix(picked[0].Name, "dev_report") {
		if strings.Contains(picked[0].Name, "res_partner") || strings.Contains(picked[0].Name, "post_message") {
			t.Fatalf("mention markup drove the ranking: %v", namesOf(picked))
		}
	}
}

func TestChatterNoiseLeavesTheUserWordsAlone(t *testing.T) {
	clean := cleanMessage(chatterNoise)
	if strings.Contains(strings.ToLower(clean), "odoo context") {
		t.Fatalf("record header kept: %q", clean)
	}
	for _, noise := range []string{"href", "data-oe-model", "res.partner\"", "<p>", "<a"} {
		if strings.Contains(clean, noise) {
			t.Fatalf("markup %q kept: %q", noise, clean)
		}
	}
	for _, want := range []string{"informe", "pedidos", "importe", "Maria Lopez"} {
		if !strings.Contains(clean, want) {
			t.Fatalf("user text %q lost: %q", want, clean)
		}
	}
}

func TestCleanMessageHandlesBareAttributesAndEntities(t *testing.T) {
	got := cleanMessage(`data-oe-model="res.partner" data-oe-id="5" Informe&nbsp;de&nbsp;ventas &#39;2026&#39;`)
	if strings.Contains(got, "data-oe") || strings.Contains(got, "&nbsp") || strings.Contains(got, "&#39") {
		t.Fatalf("noise kept: %q", got)
	}
	if !strings.Contains(got, "Informe") || !strings.Contains(got, "ventas") {
		t.Fatalf("user text lost: %q", got)
	}
}

// The core is five tools: find_tools, dev_view, dev_get_fields and the generic
// Odoo read/write pair, which arrive MCP-prefixed.
func TestDefaultCoreIsFiveTools(t *testing.T) {
	picked, _ := Select("hola", chatterCatalogue(), Config{Mode: ModeDynamic})
	core := []string{FindToolsName, "dev_view", "dev_get_fields", "mcp_odoo-mcp_odoo_search_read", "mcp_odoo-mcp_odoo_write"}
	for _, name := range core {
		if !contains(picked, name) {
			t.Fatalf("core tool %q missing: %v", name, namesOf(picked))
		}
	}
	if len(picked) != DefaultMaxTools {
		t.Fatalf("offered %d tools, want the default cap %d: %v", len(picked), DefaultMaxTools, namesOf(picked))
	}
}

func TestDefaultMaxToolsLeavesRoomForCandidates(t *testing.T) {
	if DefaultMaxTools != 14 {
		t.Fatalf("DefaultMaxTools = %d, want 14", DefaultMaxTools)
	}
	if len(DefaultAlways) != 4 {
		t.Fatalf("DefaultAlways = %v, want the four core names find_tools is added to", DefaultAlways)
	}
	for _, name := range []string{"read_file", "write_file", "list_dir", "edit_file", "append_file"} {
		for _, core := range DefaultAlways {
			if core == name {
				t.Fatalf("%s must not be pinned: the core would grow past five", name)
			}
		}
	}
}

func TestScorePrefersTheFullToolName(t *testing.T) {
	full := Score(tokenize("dev_report"), tool("dev_report", "Build a PDF report", nil), false)
	part := Score(tokenize("dev_report"), tool("odoo_get_report", "Odoo report helper", nil), false)
	if full <= part {
		t.Fatalf("full name match (%d) must beat a part match (%d)", full, part)
	}

	// The same name written as two words, as one word and with the
	// separators the catalogue uses all count as the full name.
	for _, msg := range []string{"dev report", "devreport", "dev_report"} {
		got := Score(tokenize(msg), tool("dev_report", "Build a PDF report", nil), false)
		if got < 12 {
			t.Fatalf("%q did not match the full name: score %d", msg, got)
		}
	}
}

func TestIntentBoostsMapSpanishWording(t *testing.T) {
	cases := []struct {
		message string
		tool    string
	}{
		{"Crea un informe de pedidos", "dev_report"},
		{"Necesito un listado en pdf", "dev_report"},
		{"Da permisos al grupo Ventas", "dev_acl"},
		{"Configura el acceso de ese grupo", "dev_acl"},
		{"Importa este CSV de contactos", "dev_import"},
		{"Haz una carga de clientes", "dev_import"},
		{"Cuando se confirme un pedido, avisa al responsable", "dev_automation"},
		{"Automatiza el aviso al responsable", "dev_automation"},
		{"Anade una columna a la vista de pedidos", "dev_view"},
		{"Filtra por menu en la vista", "dev_view"},
		{"Anade un campo a la vista", "dev_add_field_to_view"},
	}
	for _, tc := range cases {
		if got := intentBoosts(tc.message)[tc.tool]; got == 0 {
			t.Errorf("%q gave no boost to %s", tc.message, tc.tool)
		}
	}
	if got := intentBoosts("Crea un informe de pedidos"); got["dev_import"] != 0 {
		t.Errorf("report wording boosted dev_import: %v", got)
	}
}

func TestChatterNoiseDoesNotChangeTheSelection(t *testing.T) {
	clean := namesOf(selectChatter("Crea un informe de pedidos de venta con numero, cliente, fecha de entrega e importe total"))
	noisy := namesOf(selectChatter("[Odoo Context: sale.order ID=21]\nCrea un informe de pedidos de venta con numero, cliente, fecha de entrega e importe total"))
	if strings.Join(clean, ",") != strings.Join(noisy, ",") {
		t.Fatalf("record header changed the short list:\n%v\n%v", clean, noisy)
	}
}

func TestNoiseWordsCarryNoScore(t *testing.T) {
	if got := tokenize("odoo model id data href oe"); len(got) != 0 {
		t.Fatalf("noise words tokenized to %v, want nothing", got)
	}
	// A body made only of the channel noise keeps just the mention display
	// name: no header word, no attribute word.
	got := tokenize(cleanMessage("[Odoo Context: sale.order ID=21]\n<a href=\"#\" data-oe-model=\"res.partner\" data-oe-id=\"5\">@Maria</a>"))
	if strings.Join(got, " ") != "maria" {
		t.Fatalf("noise-only body tokenized to %v, want just the mention name", got)
	}
}

// The plain file tools are not pinned any more, so their wording has to rank
// them in on its own.
func TestFileWordingReachesFileTools(t *testing.T) {
	all := append(chatterCatalogue(),
		tool("read_file", "Read a file from the workspace", nil),
		tool("write_file", "Write a file into the workspace", nil),
		tool("list_dir", "List the entries of a directory", nil),
	)
	cases := []struct {
		message string
		want    string
	}{
		{"lee el archivo config.json", "read_file"},
		{"escribe un fichero de notas", "write_file"},
		{"lista los ficheros del directorio", "list_dir"},
	}
	for _, tc := range cases {
		picked, _ := Select(tc.message, all, Config{Mode: ModeDynamic})
		if !contains(picked, tc.want) {
			t.Errorf("%q must offer %s, got %v", tc.message, tc.want, namesOf(picked))
		}
	}
}
