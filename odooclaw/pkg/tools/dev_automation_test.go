package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// devAutomationPayload is the JSON the tool returns.
type devAutomationPayload struct {
	Module  string `json:"module"`
	Model   string `json:"model"`
	Name    string `json:"name"`
	Trigger string `json:"trigger"`
	Action  string `json:"action"`
	Applied bool   `json:"applied"`
}

func TestDevAutomationBuildsAWriteAutomation(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model":            "sale.order",
		"name":             "Marcar margen alto",
		"trigger":          "write",
		"watch_fields":     []any{"name"},
		"condition_domain": "[('amount_total','>',1000)]",
		"action": map[string]any{
			"set_field": map[string]any{"field": "x_margin", "value": 5},
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devAutomationPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v\n%s", err, res.ForLLM)
	}
	if out.Module != "oc_automation_marcar_margen_alto" || out.Trigger != "write" || out.Action != "set_field" || !out.Applied {
		t.Fatalf("unexpected result: %+v", out)
	}

	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest",
		"'depends': ['base', 'sale']",
		"'license': 'LGPL-3'",
		"'version': '18.0.1.0.0'",
	)
	python := files["models/oc_automation.py"]
	devAssertContains(t, python, "automation python",
		"_inherit = 'sale.order'",
		"def write(self, vals):",
		"if not any(name in vals for name in self._oc_marcar_margen_alto_watch_fields):",
		"matched = records.filtered_domain([('amount_total','>',1000)])",
		"matched.write({'x_margin': 5})",
		"self.with_context(**{'oc_marcar_margen_alto_guard': True})",
	)
	if strings.Contains(python, "sudo") || strings.Contains(python, "eval(") {
		t.Fatalf("the automation must not use sudo or eval:\n%s", python)
	}
	if strings.Contains(python, "def create(") {
		t.Fatalf("a write automation must not override create:\n%s", python)
	}
}

func TestDevAutomationBuildsAMessageAutomation(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Avisar al confirmar",
		"action": map[string]any{
			"message": map[string]any{"body": "Pedido confirmado"},
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devAutomationPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.Trigger != "create" {
		t.Fatalf("the default trigger is create: %+v", out)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest", "'depends': ['base', 'mail', 'sale']")
	devAssertContains(t, files["models/oc_automation.py"], "automation python",
		"@api.model_create_multi",
		"records = super().create(vals_list)",
		"matched.message_post(body='Pedido confirmado')",
	)
}

func TestDevAutomationInfersWriteFromWatchFields(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model":        "sale.order",
		"name":         "Avisar del estado",
		"watch_fields": []any{"name"},
		"action": map[string]any{
			"message": map[string]any{"body": "Cambio de estado"},
		},
	})
	if res.IsError {
		t.Fatalf("watch_fields without trigger must be accepted: %s", res.ForLLM)
	}
	var out devAutomationPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.Trigger != "write" {
		t.Fatalf("watch_fields imply trigger=write: %+v", out)
	}
	python := devSingleModuleProposal(t, recorder, "sale.order")["models/oc_automation.py"]
	devAssertContains(t, python, "automation python",
		"def write(self, vals):",
		"if not any(name in vals for name in self._oc_avisar_del_estado_watch_fields):",
	)
	if strings.Contains(python, "def create(") {
		t.Fatalf("a write automation must not override create:\n%s", python)
	}
}

func TestDevAutomationBuildsAnActivityAutomation(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Llamar al cliente",
		"action": map[string]any{
			"activity": map[string]any{"summary": "Llamar", "note": "Confirmar entrega"},
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["models/oc_automation.py"], "automation python",
		"matched.activity_schedule(summary='Llamar', note='Confirmar entrega')",
	)
	devAssertContains(t, files["__manifest__.py"], "manifest", "'depends': ['base', 'mail', 'sale']")
}

func TestDevAutomationRefusesAnUnknownWatchField(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model":        "sale.order",
		"name":         "Avisar",
		"trigger":      "write",
		"watch_fields": []any{"stat"},
		"action": map[string]any{
			"message": map[string]any{"body": "Cambio"},
		},
	})
	if !res.IsError {
		t.Fatalf("an unknown watch field must be refused: %s", res.ForLLM)
	}
	devAssertContains(t, res.ForLLM, "error",
		"dev_automation refused the request and proposed nothing",
		"field stat does not exist on sale.order",
	)
	devAssertNoProposal(t, recorder)
}

func TestDevAutomationRefusesAnUnknownActionField(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Marcar",
		"action": map[string]any{
			"set_field": map[string]any{"field": "x_checked_flag", "value": true},
		},
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "field x_checked_flag does not exist on sale.order") {
		t.Fatalf("an unknown action field must be refused: %s", res.ForLLM)
	}
	devAssertNoProposal(t, recorder)
}

func TestDevAutomationValidatesParameters(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "no name",
			args: map[string]any{
				"model":  "sale.order",
				"action": map[string]any{"message": map[string]any{"body": "Hola"}},
			},
			want: "name is required",
		},
		{
			name: "bad trigger",
			args: map[string]any{
				"model":   "sale.order",
				"name":    "Avisar",
				"trigger": "delete",
				"action":  map[string]any{"message": map[string]any{"body": "Hola"}},
			},
			want: "trigger must be create or write",
		},
		{
			name: "watch fields with an explicit create trigger",
			args: map[string]any{
				"model":        "sale.order",
				"name":         "Avisar",
				"trigger":      "create",
				"watch_fields": []any{"name"},
				"action":       map[string]any{"message": map[string]any{"body": "Hola"}},
			},
			want: "watch_fields only applies to trigger=write",
		},
		{
			name: "no action",
			args: map[string]any{
				"model": "sale.order",
				"name":  "Avisar",
			},
			want: "action is required",
		},
		{
			name: "two actions",
			args: map[string]any{
				"model": "sale.order",
				"name":  "Avisar",
				"action": map[string]any{
					"message":  map[string]any{"body": "Hola"},
					"activity": map[string]any{"summary": "Llamar"},
				},
			},
			want: "pass only one action",
		},
		{
			name: "set_field without value",
			args: map[string]any{
				"model":  "sale.order",
				"name":   "Avisar",
				"action": map[string]any{"set_field": map[string]any{"field": "x_margin"}},
			},
			want: "action.set_field.value is required",
		},
		{
			name: "activity without summary",
			args: map[string]any{
				"model":  "sale.order",
				"name":   "Avisar",
				"action": map[string]any{"activity": map[string]any{"note": "Llamar"}},
			},
			want: "action.activity.summary is required",
		},
		{
			name: "bogus condition",
			args: map[string]any{
				"model":            "sale.order",
				"name":             "Avisar",
				"condition_domain": "state = sale",
				"action":           map[string]any{"message": map[string]any{"body": "Hola"}},
			},
			want: "condition_domain must be an Odoo domain list",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, recorder := newDevModuleServer(t)
			res := NewDevAutomationTool(client).Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.ForLLM, tc.want) {
				t.Fatalf("expected %q, got %s", tc.want, res.ForLLM)
			}
			devAssertNoCalls(t, recorder)
		})
	}
}
