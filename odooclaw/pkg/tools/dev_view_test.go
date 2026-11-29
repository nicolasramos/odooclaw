package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// devViewCall is one request the tool sent to the evolution API.
type devViewCall struct {
	Path   string
	Params map[string]any
}

type devViewRecorder struct {
	mu    sync.Mutex
	calls []devViewCall
}

func (r *devViewRecorder) add(call devViewCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *devViewRecorder) snapshot() []devViewCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]devViewCall(nil), r.calls...)
}

// newDevViewServer fakes the evolution API: it returns a real arch per view
// type and records every proposal payload so a test can assert what the tool
// sent to the ledger.
func newDevViewServer(t *testing.T) (*DevClient, *devViewRecorder) {
	t.Helper()
	recorder := &devViewRecorder{}
	nextID := 10
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-OdooClaw-Token") != devTestToken {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"error": "unauthorized"}})
			return
		}
		var req struct {
			Params map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		recorder.add(devViewCall{Path: r.URL.Path, Params: req.Params})
		switch r.URL.Path {
		case "/odooclaw_evolution/api/context":
			viewType, _ := req.Params["view_type"].(string)
			model, _ := req.Params["model"].(string)
			xmlid := "sale.view_order_tree"
			arch := `<list create="false"><field name="name"/><field name="partner_id"/></list>`
			switch viewType {
			case "form":
				xmlid = "sale.view_order_form"
				arch = `<form><sheet><group name="main"><field name="partner_id"/></group></sheet></form>`
			case "kanban":
				xmlid = "crm.crm_case_kanban_view_leads"
				arch = `<kanban><templates><t t-name="card"><div class="o_kanban_record_body"><field name="name"/></div></t></templates></kanban>`
			}
			if model == "res.partner" {
				// A model whose resolved arch is not the requested view type.
				arch = `<form><sheet><group><field name="name"/></group></sheet></form>`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"model": req.Params["model"], "view_type": viewType,
					"view_id": 121, "view_xmlid": xmlid, "arch": arch,
				},
			})
		case "/odooclaw_evolution/api/fields":
			field, _ := req.Params["filter"].(string)
			fields := map[string]any{}
			if field == "x_margin" || field == "" {
				fields["x_margin"] = map[string]any{"type": "float", "string": "Margen"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"model": req.Params["model"], "fields": fields, "count": len(fields)},
			})
		case "/odooclaw_evolution/api/change":
			action, _ := req.Params["action"].(string)
			switch action {
			case "propose":
				kind, _ := req.Params["kind"].(string)
				payload, _ := req.Params["payload"].(map[string]any)
				if kind == "view" {
					if _, ok := payload["arch"]; !ok {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"result": map[string]any{
								"id": 9, "reference": "EVO-0009", "status": "draft",
								"validation_error": "invalid_payload", "message": "View payload requires model and arch.",
							},
						})
						return
					}
				}
				nextID++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": map[string]any{
						"id": nextID, "reference": fmt.Sprintf("EVO-%04d", nextID), "status": "draft",
					},
				})
			case "apply":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": map[string]any{"id": req.Params["change_id"], "status": "applied"},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"error": "unknown_action"}})
			}
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewDevClient(server.URL, devTestToken), recorder
}

// devViewResult is the JSON the tool returns.
type devViewResult struct {
	Model        string           `json:"model"`
	ViewType     string           `json:"view_type"`
	ViewXMLID    string           `json:"view_xmlid"`
	Arch         string           `json:"arch"`
	Anchor       string           `json:"anchor"`
	Applied      bool             `json:"applied"`
	Next         string           `json:"next"`
	ApplyOrder   []int            `json:"apply_order"`
	FieldChanges []map[string]any `json:"field_changes"`
	ViewChange   map[string]any   `json:"view_change"`
	ActionChange map[string]any   `json:"action_change"`
	MenuChange   map[string]any   `json:"menu_change"`
}

func devViewProposals(recorder *devViewRecorder) []map[string]any {
	var out []map[string]any
	for _, call := range recorder.snapshot() {
		if call.Path != "/odooclaw_evolution/api/change" {
			continue
		}
		if action, _ := call.Params["action"].(string); action == "propose" {
			out = append(out, call.Params)
		}
	}
	return out
}

func TestDevViewBuildsAListViewWithANewField(t *testing.T) {
	client, recorder := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":     "sale.order",
		"view_type": "list",
		"columns": []any{
			map[string]any{"field": "name", "label": "Referencia"},
			map[string]any{"field": "x_gross_margin", "new": map[string]any{
				"ttype": "float", "label": "Margen", "help": "Margen bruto del pedido",
			}},
			map[string]any{"field": "date_order"},
		},
		"order": "date_order desc",
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devViewResult
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v\n%s", err, res.ForLLM)
	}
	if !out.Applied || out.ViewXMLID != "sale.view_order_tree" {
		t.Fatalf("unexpected result: %+v", out)
	}
	for _, want := range []string{
		`<field name="name" string="Referencia"/>`,
		`<field name="x_gross_margin" string="Margen"/>`,
		`<field name="date_order"/>`,
		`position="after"`,
		`<attribute name="default_order">date_order desc</attribute>`,
	} {
		if !strings.Contains(out.Arch, want) {
			t.Fatalf("arch missing %q: %s", want, out.Arch)
		}
	}
	if len(out.FieldChanges) != 1 || out.FieldChanges[0]["created"] != true {
		t.Fatalf("the new field must be created once: %+v", out.FieldChanges)
	}

	proposals := devViewProposals(recorder)
	if len(proposals) != 2 {
		t.Fatalf("expected a field change and a view change, got %d", len(proposals))
	}
	fieldKind, _ := proposals[0]["kind"].(string)
	fieldPayload, _ := proposals[0]["payload"].(map[string]any)
	if fieldKind != "field" || fieldPayload["name"] != "x_gross_margin" || fieldPayload["help"] != "Margen bruto del pedido" {
		t.Fatalf("the field change must come first with its help: %+v", proposals[0])
	}
	viewKind, _ := proposals[1]["kind"].(string)
	if viewKind != "view" {
		t.Fatalf("the view change must come second: %+v", proposals[1])
	}
}

func TestDevViewReferencesAnExistingField(t *testing.T) {
	client, recorder := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":     "sale.order",
		"view_type": "list",
		"columns": []any{
			map[string]any{"field": "x_margin", "new": map[string]any{"ttype": "float", "help": "Margen"}},
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devViewResult
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.FieldChanges[0]["created"] != false {
		t.Fatalf("an existing field must not be created again: %+v", out.FieldChanges)
	}
	if proposals := devViewProposals(recorder); len(proposals) != 1 {
		t.Fatalf("only the view change must be proposed, got %d", len(proposals))
	}
}

func TestDevViewRefusesANewFieldWithoutHelp(t *testing.T) {
	client, recorder := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"columns": []any{
			map[string]any{"field": "x_margin", "new": map[string]any{"ttype": "float"}},
		},
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "needs new.help") {
		t.Fatalf("a new field without help must be an error: %s", res.ForLLM)
	}
	if calls := recorder.snapshot(); len(calls) != 0 {
		t.Fatalf("nothing may be sent before the request is valid: %+v", calls)
	}
}

func TestDevViewRefusesAFieldNameThatIsALabel(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":   "sale.order",
		"columns": []any{map[string]any{"field": "Margen (%)"}},
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "is not a field name") {
		t.Fatalf("a label is not a field name: %s", res.ForLLM)
	}
}

func TestDevViewCreatesTheActionAndTheMenu(t *testing.T) {
	client, recorder := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":       "sale.order",
		"view_type":   "list",
		"columns":     []any{map[string]any{"field": "name"}},
		"domain":      "[('state','=','sale')]",
		"group_by":    "partner_id",
		"menu":        "Pedidos confirmados",
		"menu_parent": "sale.menu_sale_order",
		"title":       "Pedidos confirmados",
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	proposals := devViewProposals(recorder)
	if len(proposals) != 3 {
		t.Fatalf("expected view, action and menu changes, got %d", len(proposals))
	}
	actionPayload, _ := proposals[1]["payload"].(map[string]any)
	if kind, _ := proposals[1]["kind"].(string); kind != "action" {
		t.Fatalf("second change must be the action: %+v", proposals[1])
	}
	for key, want := range map[string]any{
		"model":     "sale.order",
		"name":      "Pedidos confirmados",
		"view_mode": "list,form",
		"domain":    "[('state','=','sale')]",
		"context":   "{'group_by': 'partner_id'}",
	} {
		if actionPayload[key] != want {
			t.Fatalf("action payload %s = %v, want %v", key, actionPayload[key], want)
		}
	}
	code, _ := actionPayload["code"].(string)
	if code == "" {
		t.Fatalf("the action needs a code for the menu to point at: %+v", actionPayload)
	}
	menuPayload, _ := proposals[2]["payload"].(map[string]any)
	if kind, _ := proposals[2]["kind"].(string); kind != "menu" {
		t.Fatalf("third change must be the menu: %+v", proposals[2])
	}
	if menuPayload["action_xmlid"] != code || menuPayload["parent_xmlid"] != "sale.menu_sale_order" {
		t.Fatalf("menu payload wrong: %+v", menuPayload)
	}
}

func TestDevViewProposesWithoutApplying(t *testing.T) {
	client, recorder := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":   "sale.order",
		"columns": []any{map[string]any{"field": "name"}},
		"apply":   false,
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devViewResult
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.Applied || out.Next != "dev_apply_change" || len(out.ApplyOrder) != 1 {
		t.Fatalf("apply=false must leave the change in draft: %+v", out)
	}
	for _, call := range recorder.snapshot() {
		if call.Path == "/odooclaw_evolution/api/change" {
			if action, _ := call.Params["action"].(string); action == "apply" {
				t.Fatalf("apply=false must not apply anything")
			}
		}
	}
}

func TestDevViewBuildsAKanbanCardColumn(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":     "crm.lead",
		"view_type": "kanban",
		"columns":   []any{map[string]any{"field": "phone", "label": "Teléfono"}},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devViewResult
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if out.ViewXMLID != "crm.crm_case_kanban_view_leads" {
		t.Fatalf("unexpected view: %+v", out)
	}
	for _, want := range []string{`position="before"`, `<div class="text-muted"><field name="phone" string="Teléfono"/></div>`} {
		if !strings.Contains(out.Arch, want) {
			t.Fatalf("kanban arch missing %q: %s", want, out.Arch)
		}
	}
}

func TestDevViewBuildsAFormColumn(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":     "sale.order",
		"view_type": "form",
		"columns":   []any{map[string]any{"field": "partner_id"}},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devViewResult
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	if !strings.Contains(out.Arch, `expr='/form/sheet/group' position="inside"`) {
		t.Fatalf("form column must go inside the first group: %s", out.Arch)
	}
}

func TestDevViewRefusesAnArchOfAnotherViewType(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":     "res.partner",
		"view_type": "list",
		"columns":   []any{map[string]any{"field": "name"}},
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "not a list view") {
		t.Fatalf("an arch without a list must be refused: %s", res.ForLLM)
	}
}

func TestDevViewRefusesAMismatchedViewXMLID(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":      "sale.order",
		"view_type":  "list",
		"view_xmlid": "sale.view_order_list_custom",
		"columns":    []any{map[string]any{"field": "name"}},
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "instead of") {
		t.Fatalf("a view the engine does not read must be refused: %s", res.ForLLM)
	}
}

func TestDevViewRequiresAColumnOrAnOrder(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{"model": "sale.order"})
	if !res.IsError || !strings.Contains(res.ForLLM, "columns is required") {
		t.Fatalf("expected a columns error, got %#v", res)
	}
}

func TestDevViewRefusesABogusDomain(t *testing.T) {
	client, _ := newDevViewServer(t)
	res := NewDevViewTool(client).Execute(context.Background(), map[string]any{
		"model":   "sale.order",
		"columns": []any{map[string]any{"field": "name"}},
		"domain":  "state = sale",
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "domain must be") {
		t.Fatalf("expected a domain error, got %#v", res)
	}
}
