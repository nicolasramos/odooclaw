package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// devModuleCall is one request a generic dev_* builder sent to the evolution
// API.
type devModuleCall struct {
	Path   string
	Params map[string]any
}

type devModuleRecorder struct {
	mu    sync.Mutex
	calls []devModuleCall
}

func (r *devModuleRecorder) add(call devModuleCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *devModuleRecorder) snapshot() []devModuleCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]devModuleCall(nil), r.calls...)
}

// proposals returns the change proposals the tool sent, in order.
func (r *devModuleRecorder) proposals() []map[string]any {
	var out []map[string]any
	for _, call := range r.snapshot() {
		if call.Path != "/odooclaw_evolution/api/change" {
			continue
		}
		if action, _ := call.Params["action"].(string); action == "propose" {
			out = append(out, call.Params)
		}
	}
	return out
}

// devKnownGroups are the group xmlids the faked ir.model.data answers, so a
// test can tell a real group from an invented one.
var devKnownGroups = map[string]bool{
	"base.group_user":                true,
	"base.group_system":              true,
	"base.group_portal":              true,
	"sales_team.group_sale_salesman": true,
	"stock.group_stock_user":         true,
	"account.group_account_invoice":  true,
	"project.group_project_user":     true,
	"hr.group_hr_user":               true,
}

// devRecordsGroupExists reads the module and name of an ir.model.data search
// domain and reports whether the fake instance knows that group.
func devRecordsGroupExists(domain any) bool {
	clauses, _ := domain.([]any)
	module, name := "", ""
	for _, raw := range clauses {
		clause, _ := raw.([]any)
		if len(clause) != 3 {
			continue
		}
		field, _ := clause[0].(string)
		value, _ := clause[2].(string)
		switch field {
		case "module":
			module = value
		case "name":
			name = value
		}
	}
	return devKnownGroups[module+"."+name]
}

// newDevModuleServer fakes the evolution API for the generic builders: the
// fields endpoint answers with the same model field sets dev_view uses, the
// records endpoint answers a row count or an ir.model.data search, and the
// change endpoint records every proposal and refuses a module payload without
// files, like the ledger does.
func newDevModuleServer(t *testing.T) (*DevClient, *devModuleRecorder) {
	t.Helper()
	return newDevModuleServerRows(t, 2)
}

// newDevModuleServerRows is newDevModuleServer with the count the records
// endpoint reports, so a test can prove the import verifies what it created.
func newDevModuleServerRows(t *testing.T, rows int) (*DevClient, *devModuleRecorder) {
	t.Helper()
	recorder := &devModuleRecorder{}
	nextID := 20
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
		recorder.add(devModuleCall{Path: r.URL.Path, Params: req.Params})
		switch r.URL.Path {
		case "/odooclaw_evolution/api/context":
			// The composite builder reads the base view to inherit it; the
			// fake serves the same arches dev_view's fake serves, so the
			// xpath assertions are shared between the two tools.
			viewType, _ := req.Params["view_type"].(string)
			xmlid, arch := "sale.view_order_tree", `<list create="false"><field name="name"/><field name="partner_id"/></list>`
			switch viewType {
			case "form":
				xmlid, arch = "sale.view_order_form", `<form><sheet><group name="main"><field name="partner_id"/></group></sheet></form>`
			case "kanban":
				xmlid, arch = "crm.crm_case_kanban_view_leads", `<kanban><templates><t t-name="card"><div class="o_kanban_record_body"><field name="name"/></div></t></templates></kanban>`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"model": req.Params["model"], "view_type": viewType,
					"view_id": 121, "view_xmlid": xmlid, "arch": arch,
				},
			})
		case "/odooclaw_evolution/api/fields":
			model, _ := req.Params["model"].(string)
			out := map[string]any{}
			for name, raw := range devViewModelFieldSets[model] {
				out[name] = raw
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"model": model, "fields": out, "count": len(out)},
			})
		case "/odooclaw_evolution/api/records":
			if action, _ := req.Params["action"].(string); action == "search" {
				count := 0
				if devRecordsGroupExists(req.Params["domain"]) {
					count = 1
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": map[string]any{"model": req.Params["model"], "count": count, "records": []any{}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"model": req.Params["model"], "count": rows},
			})
		case "/odooclaw_evolution/api/change":
			action, _ := req.Params["action"].(string)
			switch action {
			case "propose":
				kind, _ := req.Params["kind"].(string)
				payload, _ := req.Params["payload"].(map[string]any)
				if kind == "module" {
					name, _ := payload["module"].(string)
					files, _ := payload["files"].(map[string]any)
					if name == "" || len(files) == 0 {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"result": map[string]any{
								"id": 19, "reference": "EVO-0019", "status": "draft",
								"validation_error": "invalid_payload",
								"message":          "Module payload requires module and files.",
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

// devModuleFiles reads the files of a recorded module proposal.
func devModuleFiles(t *testing.T, proposal map[string]any) map[string]string {
	t.Helper()
	payload, ok := proposal["payload"].(map[string]any)
	if !ok {
		t.Fatalf("proposal has no payload: %+v", proposal)
	}
	raw, ok := payload["files"].(map[string]any)
	if !ok {
		t.Fatalf("proposal payload has no files: %+v", payload)
	}
	files := make(map[string]string, len(raw))
	for path, content := range raw {
		text, ok := content.(string)
		if !ok {
			t.Fatalf("file %s is not text: %T", path, content)
		}
		files[path] = text
	}
	return files
}

// devModuleNameOf reads the module name of a recorded module proposal.
func devModuleNameOf(t *testing.T, proposal map[string]any) string {
	t.Helper()
	payload, ok := proposal["payload"].(map[string]any)
	if !ok {
		t.Fatalf("proposal has no payload: %+v", proposal)
	}
	name, _ := payload["module"].(string)
	return name
}

// devSingleModuleProposal asserts the builder proposed exactly one module for
// the model and returns its files.
func devSingleModuleProposal(t *testing.T, recorder *devModuleRecorder, model string) map[string]string {
	t.Helper()
	proposals := recorder.proposals()
	if len(proposals) != 1 {
		t.Fatalf("expected one proposal, got %d: %+v", len(proposals), proposals)
	}
	proposal := proposals[0]
	if kind, _ := proposal["kind"].(string); kind != "module" {
		t.Fatalf("the change must be kind=module: %+v", proposal)
	}
	if level, _ := proposal["level"].(string); level != "n2" {
		t.Fatalf("a new module must be level n2: %+v", proposal)
	}
	if target, _ := proposal["target_model"].(string); target != model {
		t.Fatalf("target_model = %v, want %s", target, model)
	}
	name := devModuleNameOf(t, proposal)
	if !devModuleNamePattern.MatchString(name) {
		t.Fatalf("module name %q does not match %s", name, devModuleNamePattern.String())
	}
	return devModuleFiles(t, proposal)
}

// devAssertContains fails when the text is missing one of the fragments.
func devAssertContains(t *testing.T, text, what string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(text, fragment) {
			t.Fatalf("%s missing %q:\n%s", what, fragment, text)
		}
	}
}

// devAssertNoProposal fails when the tool reached the ledger at all.
func devAssertNoProposal(t *testing.T, recorder *devModuleRecorder) {
	t.Helper()
	if proposals := recorder.proposals(); len(proposals) != 0 {
		t.Fatalf("a refused request must not reach the proposer: %+v", proposals)
	}
}

// devAssertNoCalls fails when the tool sent any request.
func devAssertNoCalls(t *testing.T, recorder *devModuleRecorder) {
	t.Helper()
	if calls := recorder.snapshot(); len(calls) != 0 {
		t.Fatalf("nothing may be sent before the request is valid: %+v", calls)
	}
}

// devFilePaths lists the file paths of a generated module, sorted, so a failure
// names what the module actually carries.
func devFilePaths(files map[string]string) []string {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// devAssertNoFileReads fails when a generated Python file reads the filesystem
// or imports a module the generated-code gate rejects. The gate allows odoo,
// datetime, decimal, logging, json, math, re, collections, itertools, functools,
// uuid, hashlib, base64, zoneinfo, dateutil and pytz, so a module that imports
// csv or os is rejected before it can be installed.
func devAssertNoFileReads(t *testing.T, python string) {
	t.Helper()
	for _, forbidden := range []string{"import csv", "import os", "open(", "os.path"} {
		if strings.Contains(python, forbidden) {
			t.Fatalf("generated python must not contain %q:\n%s", forbidden, python)
		}
	}
}
