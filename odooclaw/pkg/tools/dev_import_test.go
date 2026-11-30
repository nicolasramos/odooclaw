package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// devImportPayload is the JSON the tool returns.
type devImportPayload struct {
	Module    string `json:"module"`
	Model     string `json:"model"`
	Mode      string `json:"mode"`
	Rows      int    `json:"rows"`
	Columns   int    `json:"columns"`
	RowsFound int    `json:"rows_found"`
	Applied   bool   `json:"applied"`
}

func TestDevImportBuildsAModuleThatLoadsTheCSV(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
		"model": "res.partner",
		"csv":   "Name,Phone\nAcme,+34600000000\nBeta,+34600000001\n",
		"mapping": map[string]any{
			"Name":  "name",
			"Phone": "phone",
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devImportPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v\n%s", err, res.ForLLM)
	}
	if !strings.HasPrefix(out.Module, "oc_import_res_partner_") || len(out.Module) != len("oc_import_res_partner_")+8 ||
		out.Mode != "create" || out.Rows != 2 || out.Columns != 2 || out.RowsFound != 2 {
		t.Fatalf("unexpected result: %+v", out)
	}

	files := devSingleModuleProposal(t, recorder, "res.partner")
	devAssertContains(t, files["__manifest__.py"], "manifest",
		"'post_init_hook': 'post_init_hook'",
		"'depends': ['base']",
	)
	if strings.Contains(files["__manifest__.py"], "import.csv") {
		t.Fatalf("the csv is parsed into the module, so it must not be a data file:\n%s", files["__manifest__.py"])
	}
	if _, ok := files["data/import.csv"]; ok {
		t.Fatalf("the module must not carry a csv file: %v", devFilePaths(files))
	}
	devAssertContains(t, files["__init__.py"], "package init", "from .models.oc_import import post_init_hook")
	python := files["models/oc_import.py"]
	devAssertContains(t, python, "import python",
		"_MODEL = 'res.partner'",
		"_MODE = 'create'",
		"'Name': 'name'",
		"'Phone': 'phone'",
		"_ROWS = [",
		"{'Name': 'Acme', 'Phone': '+34600000000'}",
		"{'Name': 'Beta', 'Phone': '+34600000001'}",
		"def post_init_hook(env):",
		"for number, row in enumerate(_ROWS, start=2):",
		"with env.cr.savepoint():",
		"model.create(values)",
		"_logger.info(",
	)
	devAssertNoFileReads(t, python)
}

func TestDevImportUpdatesByIdempotently(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
		"model":     "res.partner",
		"csv":       "Ref,Name\nA1,Acme\nA2,Beta\n",
		"mapping":   map[string]any{"Ref": "ref", "Name": "name"},
		"mode":      "update",
		"key_field": "ref",
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devImportPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.Mode != "update" {
		t.Fatalf("unexpected mode: %+v", out)
	}
	files := devSingleModuleProposal(t, recorder, "res.partner")
	python := files["models/oc_import.py"]
	devAssertContains(t, python, "import python",
		"_MODE = 'update'",
		"_KEY_FIELD = 'ref'",
		"{'Ref': 'A1', 'Name': 'Acme'}",
		"{'Ref': 'A2', 'Name': 'Beta'}",
		"if _MODE in ('update', 'upsert'):",
		"record = model.search([(_KEY_FIELD, '=', key)], limit=1)",
		"elif _MODE == 'update':",
	)
	if strings.Contains(python, "sudo") {
		t.Fatalf("the hook must not escalate privileges:\n%s", python)
	}
	devAssertNoFileReads(t, python)
}

func TestDevImportRowsMatchTheCSV(t *testing.T) {
	header, rows, err := devImportParseCSV("Name,Note,Amount\nAcme,\"Hello, world\",12.5\n\"Beta, S.L.\",Plain,3\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := devImportRows(header, rows, []string{"Name", "Note", "Amount"})
	for _, want := range []string{
		"{'Name': 'Acme', 'Note': 'Hello, world', 'Amount': '12.5'}",
		"{'Name': 'Beta, S.L.', 'Note': 'Plain', 'Amount': '3'}",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("rows missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "{") != len(rows) {
		t.Fatalf("expected %d rows, got:\n%s", len(rows), got)
	}
}

func TestDevImportEscapesQuotesInTheRowLiterals(t *testing.T) {
	header, rows, err := devImportParseCSV("Name\nO'Neil\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := devImportRows(header, rows, []string{"Name"})
	if !strings.Contains(got, `{'Name': 'O\'Neil'}`) {
		t.Fatalf("quote not escaped:\n%s", got)
	}
}

func TestDevImportAcceptsCSVWithEscapedLineBreaks(t *testing.T) {
	// A model often sends the file as one JSON string, so the line breaks
	// arrive as a backslash and an n. The header then reads "email\\nCliente"
	// and the mapping fails on a file that is fine.
	realCSV := "Name,Email\nAcme,a@acme.es\nBeta,b@beta.es\n"
	for _, escaped := range []string{
		`Name,Email\nAcme,a@acme.es\nBeta,b@beta.es`,
		`Name,Email\r\nAcme,a@acme.es\r\nBeta,b@beta.es\r\n`,
		`  Name,Email\nAcme,a@acme.es\nBeta,b@beta.es  `,
	} {
		header, rows, err := devImportParseCSV(devImportNormalizeCSV(escaped))
		if err != nil {
			t.Fatalf("parse %q: %v", escaped, err)
		}
		wantHeader, wantRows, err := devImportParseCSV(devImportNormalizeCSV(realCSV))
		if err != nil {
			t.Fatalf("parse the real csv: %v", err)
		}
		if strings.Join(header, "|") != strings.Join(wantHeader, "|") {
			t.Fatalf("header = %v, want %v", header, wantHeader)
		}
		if len(rows) != len(wantRows) {
			t.Fatalf("%q gave %d rows, want %d", escaped, len(rows), len(wantRows))
		}
		for i, row := range rows {
			if strings.Join(row, "|") != strings.Join(wantRows[i], "|") {
				t.Fatalf("row %d = %v, want %v", i, row, wantRows[i])
			}
		}
	}
}

func TestDevImportKeepsARealCSVUnchanged(t *testing.T) {
	realCSV := "Name,Email\nAcme,a@acme.es\n\nBeta,b@beta.es\n"
	if got := devImportNormalizeCSV(realCSV); got != strings.TrimSpace(realCSV) {
		t.Fatalf("a real csv must not change, got %q", got)
	}
	// A quoted cell keeps its escaped text when the file already has real
	// line breaks: only the payload with no real break at all is rewritten.
	quoted := "Name,Note\nAcme,\"line\\ninside\"\n"
	if got := devImportNormalizeCSV(quoted); got != strings.TrimSpace(quoted) {
		t.Fatalf("a quoted cell must not be rewritten, got %q", got)
	}
}

func TestDevImportBuildsTheSameModuleFromEscapedBreaks(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	importCSV := func(csv string) (string, string) {
		t.Helper()
		res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
			"model":   "res.partner",
			"csv":     csv,
			"mapping": map[string]any{"Name": "name", "Email": "email"},
			"apply":   false,
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", res.ForLLM)
		}
		proposals := recorder.proposals()
		proposal := proposals[len(proposals)-1]
		return devModuleNameOf(t, proposal), devModuleFiles(t, proposal)["models/oc_import.py"]
	}
	escapedModule, escapedPython := importCSV(`Name,Email\nCliente Final Tres,tres@example.com\nCliente Final Cuatro,cuatro@example.com`)
	realModule, realPython := importCSV("Name,Email\nCliente Final Tres,tres@example.com\nCliente Final Cuatro,cuatro@example.com\n")
	if escapedModule != realModule {
		t.Fatalf("the same rows must get the same module: %s vs %s", escapedModule, realModule)
	}
	if escapedPython != realPython {
		t.Fatalf("the generated python must match:\n%s\n---\n%s", escapedPython, realPython)
	}
	devAssertContains(t, escapedPython, "import python",
		"{'Name': 'Cliente Final Tres', 'Email': 'tres@example.com'}",
		"{'Name': 'Cliente Final Cuatro', 'Email': 'cuatro@example.com'}",
	)
}

func TestDevImportDependsOnTheModelModule(t *testing.T) {
	// The import creates records of a model that belongs to another module, so
	// the manifest must depend on that module or Odoo fails to build the
	// registry on install.
	depends, err := devDependsArg(map[string]any{}, "sale.order")
	if err != nil {
		t.Fatalf("depends: %v", err)
	}
	if strings.Join(depends, ",") != "base,sale" {
		t.Fatalf("depends = %v, want base and sale", depends)
	}
}

func TestDevImportRefusesAnUnknownField(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
		"model":   "res.partner",
		"csv":     "Nmae\nAcme\n",
		"mapping": map[string]any{"Nmae": "nmae"},
	})
	if !res.IsError {
		t.Fatalf("an unknown field must be refused: %s", res.ForLLM)
	}
	devAssertContains(t, res.ForLLM, "error",
		"dev_import refused the request and proposed nothing",
		"field nmae does not exist on res.partner",
		"did you mean name",
	)
	devAssertNoProposal(t, recorder)
}

func TestDevImportValidatesTheCSVAndTheMapping(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "no csv",
			args: map[string]any{
				"model":   "res.partner",
				"mapping": map[string]any{"Name": "name"},
			},
			want: "csv is required",
		},
		{
			name: "no mapping",
			args: map[string]any{
				"model": "res.partner",
				"csv":   "Name\nAcme\n",
			},
			want: "mapping is required",
		},
		{
			name: "empty mapping",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name\nAcme\n",
				"mapping": map[string]any{},
			},
			want: "mapping is empty",
		},
		{
			name: "ragged csv",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name,Phone\nAcme\n",
				"mapping": map[string]any{"Name": "name"},
			},
			want: "csv is not valid",
		},
		{
			name: "header only",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name\n",
				"mapping": map[string]any{"Name": "name"},
			},
			want: "csv has a header but no data rows",
		},
		{
			name: "column not in the header",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name\nAcme\n",
				"mapping": map[string]any{"Nombre": "name"},
			},
			want: `mapping column "Nombre" is not in the CSV header (Name)`,
		},
		{
			name: "update without key",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name\nAcme\n",
				"mapping": map[string]any{"Name": "name"},
				"mode":    "update",
			},
			want: "mode update needs key_field",
		},
		{
			name: "key not mapped",
			args: map[string]any{
				"model":     "res.partner",
				"csv":       "Name\nAcme\n",
				"mapping":   map[string]any{"Name": "name"},
				"mode":      "upsert",
				"key_field": "ref",
			},
			want: "key_field ref is not mapped",
		},
		{
			name: "key on create",
			args: map[string]any{
				"model":     "res.partner",
				"csv":       "Ref,Name\nA1,Acme\n",
				"mapping":   map[string]any{"Ref": "ref", "Name": "name"},
				"key_field": "ref",
			},
			want: "key_field only applies to mode update or upsert",
		},
		{
			name: "bad mode",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name\nAcme\n",
				"mapping": map[string]any{"Name": "name"},
				"mode":    "replace",
			},
			want: "mode must be create, update or upsert",
		},
		{
			name: "two columns to one field",
			args: map[string]any{
				"model":   "res.partner",
				"csv":     "Name,Other\nAcme,Beta\n",
				"mapping": map[string]any{"Name": "name", "Other": "name"},
			},
			want: "each field takes one column",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, recorder := newDevModuleServer(t)
			res := NewDevImportTool(client).Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.ForLLM, tc.want) {
				t.Fatalf("expected %q, got %s", tc.want, res.ForLLM)
			}
			devAssertNoCalls(t, recorder)
		})
	}
}

func TestDevImportNamesTheModuleByItsContent(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	importCSV := func(csv string) string {
		t.Helper()
		res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
			"model":   "res.partner",
			"csv":     csv,
			"mapping": map[string]any{"Name": "name"},
			"apply":   false,
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", res.ForLLM)
		}
		proposals := recorder.proposals()
		return devModuleNameOf(t, proposals[len(proposals)-1])
	}
	first := importCSV("Name\nAcme\n")
	if again := importCSV("Name\nAcme\n"); again != first {
		t.Fatalf("the same rows must reuse the module %s, got %s", first, again)
	}
	if other := importCSV("Name\nBeta\n"); other == first {
		t.Fatalf("different rows must get a different module, both got %s", first)
	}
	if !strings.HasPrefix(first, "oc_import_res_partner_") {
		t.Fatalf("unexpected module name: %s", first)
	}
}

func TestDevImportReportsTheRowsItFound(t *testing.T) {
	client, recorder := newDevModuleServerRows(t, 2)
	res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
		"model":   "res.partner",
		"csv":     "Name\nAcme\nBeta\n",
		"mapping": map[string]any{"Name": "name"},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devImportPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.RowsFound != 2 {
		t.Fatalf("rows_found = %d, want 2: %s", out.RowsFound, res.ForLLM)
	}
	var counted bool
	for _, call := range recorder.snapshot() {
		if call.Path != "/odooclaw_evolution/api/records" {
			continue
		}
		counted = true
		if field, _ := call.Params["field"].(string); field != "name" {
			t.Fatalf("the count must key on the first mapped field, got %v", call.Params["field"])
		}
		values, _ := call.Params["values"].([]any)
		if len(values) != 2 || values[0] != "Acme" || values[1] != "Beta" {
			t.Fatalf("unexpected count values: %+v", call.Params["values"])
		}
	}
	if !counted {
		t.Fatalf("the applied import must ask Odoo for the row count")
	}
}

func TestDevImportFailsWhenNoRowsWereCreated(t *testing.T) {
	client, _ := newDevModuleServerRows(t, 0)
	res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
		"model":   "res.partner",
		"csv":     "Name\nAcme\n",
		"mapping": map[string]any{"Name": "name"},
	})
	if !res.IsError {
		t.Fatalf("zero rows must be an error, not a success: %s", res.ForLLM)
	}
	if !strings.Contains(res.ForLLM, "The module was applied but no rows were found for the import keys; the data was not created.") {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
}

func TestDevImportProposesWithoutApplying(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevImportTool(client).Execute(context.Background(), map[string]any{
		"model":   "res.partner",
		"csv":     "Name\nAcme\n",
		"mapping": map[string]any{"Name": "name"},
		"apply":   false,
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devImportPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.Applied {
		t.Fatalf("apply=false must leave the change in draft: %+v", out)
	}
	for _, call := range recorder.snapshot() {
		if call.Path == "/odooclaw_evolution/api/change" {
			if action, _ := call.Params["action"].(string); action == "apply" {
				t.Fatalf("apply=false must not apply anything")
			}
		}
	}
	if proposals := recorder.proposals(); len(proposals) != 1 {
		t.Fatalf("the module must still be proposed, got %d", len(proposals))
	}
}
