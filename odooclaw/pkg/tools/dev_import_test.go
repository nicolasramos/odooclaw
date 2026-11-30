package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// devImportPayload is the JSON the tool returns.
type devImportPayload struct {
	Module  string `json:"module"`
	Model   string `json:"model"`
	Mode    string `json:"mode"`
	Rows    int    `json:"rows"`
	Columns int    `json:"columns"`
	Applied bool   `json:"applied"`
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
	if out.Module != "oc_import_res_partner" || out.Mode != "create" || out.Rows != 2 || out.Columns != 2 {
		t.Fatalf("unexpected result: %+v", out)
	}

	files := devSingleModuleProposal(t, recorder, "res.partner")
	devAssertContains(t, files["__manifest__.py"], "manifest",
		"'post_init_hook': 'post_init_hook'",
		"'depends': ['base']",
	)
	if strings.Contains(files["__manifest__.py"], "import.csv") {
		t.Fatalf("the csv is read by the hook, so it must not be a data file:\n%s", files["__manifest__.py"])
	}
	devAssertContains(t, files["data/import.csv"], "csv", "Name,Phone", "Acme,+34600000000")
	devAssertContains(t, files["__init__.py"], "package init", "from .models.oc_import import post_init_hook")
	python := files["models/oc_import.py"]
	devAssertContains(t, python, "import python",
		"_MODEL = 'res.partner'",
		"_MODE = 'create'",
		"'Name': 'name'",
		"'Phone': 'phone'",
		"def post_init_hook(env):",
		"with env.cr.savepoint():",
		"model.create(values)",
		"_logger.info(",
	)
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
		"if _MODE in ('update', 'upsert'):",
		"record = model.search([(_KEY_FIELD, '=', key)], limit=1)",
		"elif _MODE == 'update':",
	)
	if strings.Contains(python, "sudo") {
		t.Fatalf("the hook must not escalate privileges:\n%s", python)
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
