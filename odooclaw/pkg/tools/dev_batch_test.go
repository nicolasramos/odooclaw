package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
)

// batchTestServer is a fake evolution API that counts its requests, so a
// test can prove the remembered-failure guard refuses before Odoo is called.
type batchTestServer struct {
	server       *httptest.Server
	requests     atomic.Int64
	createBody   map[string]any
	applyBody    map[string]any
	applyFailure map[string]any
	detailKind   map[int]map[string]any
	// discardBody records the last discard call; discardStatus is what the
	// fake ledger answers (empty = the endpoint does not exist yet).
	discardBody   map[string]any
	discardStatus string
}

func newBatchTestServer(t *testing.T) (*batchTestServer, *DevClient, *corememory.SessionMemoryStore) {
	t.Helper()
	fake := &batchTestServer{detailKind: map[int]map[string]any{}}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests.Add(1)
		var req struct {
			Params map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		action, _ := req.Params["action"].(string)
		result := map[string]any{}
		switch r.URL.Path {
		case "/odooclaw_evolution/api/change":
			id := int(req.Params["change_id"].(float64))
			switch action {
			case "detail":
				if stored, ok := fake.detailKind[id]; ok {
					result = stored
				} else {
					result = map[string]any{
						"id": id, "reference": "EVO-0007", "status": "validated",
						"kind": "field", "target_model": "res.partner", "payload": `{}`,
					}
				}
			}
		case "/odooclaw_evolution/api/batch":
			switch action {
			case "create":
				fake.createBody = req.Params
				result = map[string]any{
					"id": 7, "reference": "EVB-0007", "status": "draft",
					"changes": []any{},
				}
			case "apply":
				fake.applyBody = req.Params
				if fake.applyFailure != nil {
					result = fake.applyFailure
					break
				}
				result = map[string]any{
					"id": 7, "reference": "EVB-0007", "status": "applied",
					"proof": []any{map[string]any{"kind": "field", "field_id": 1234}},
					"changes": []any{map[string]any{
						"id": 147, "reference": "EVO-0147", "kind": "field",
						"status": "applied",
						"proof": map[string]any{"kind": "field", "field_id": 1234},
					}},
				}
			case "rollback":
				result = map[string]any{
					"id": 7, "reference": "EVB-0007", "status": "rolled_back",
					"changes": []any{},
				}
			case "discard":
				fake.discardBody = req.Params
				status := fake.discardStatus
				if status == "" {
					status = "discarded"
				}
				result = map[string]any{
					"id": 7, "reference": "EVB-0007", "status": status,
					"changes": []any{},
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
	}))
	t.Cleanup(fake.server.Close)
	store := corememory.NewSessionMemoryStore(t.TempDir())
	return fake, NewDevClient(fake.server.URL, devTestToken), store
}

func setContext(tool interface{ SetMessageContext(string, string, string, map[string]string) }) {
	tool.SetMessageContext("telegram", "6016", "", nil)
}

func TestBatchAddKeepsOrderAndDeduplicates(t *testing.T) {
	_, client, store := newBatchTestServer(t)
	tool := NewDevBatchAddTool(client, store)
	setContext(tool)
	ctx := context.Background()

	for _, id := range []int{147, 148, 147} {
		res := tool.Execute(ctx, map[string]any{"change_id": id})
		if res.IsError {
			t.Fatalf("add %d: %s", id, res.ForLLM)
		}
	}
	mem, err := store.Load("telegram:6016")
	if err != nil {
		t.Fatal(err)
	}
	if len(mem.PendingBatch) != 2 || mem.PendingBatch[0].ChangeID != 147 || mem.PendingBatch[1].ChangeID != 148 {
		t.Fatalf("order/dedupe wrong: %+v", mem.PendingBatch)
	}
}

func TestBatchApplySendsOneRequestAndReturnsProofPerChange(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	add := NewDevBatchAddTool(client, store)
	setContext(add)
	apply := NewDevBatchApplyTool(client, store)
	setContext(apply)
	ctx := context.Background()

	add.Execute(ctx, map[string]any{"change_id": 147})
	add.Execute(ctx, map[string]any{"change_id": 148})
	before := fake.requests.Load()

	res := apply.Execute(ctx, map[string]any{})
	if res.IsError {
		t.Fatalf("apply: %s", res.ForLLM)
	}
	// Exactly two calls after the adds: create + apply.
	if got := fake.requests.Load() - before; got != 2 {
		t.Fatalf("expected create+apply (2 requests), got %d", got)
	}
	// The create call carries the accumulated ids; the apply points at the batch.
	ids, _ := fake.createBody["change_ids"].([]any)
	if len(ids) != 2 {
		t.Fatalf("create must send both changes: %v", fake.createBody)
	}
	if fake.applyBody["batch_id"] == nil {
		t.Fatalf("apply must point at the created batch: %v", fake.applyBody)
	}
	if !strings.Contains(res.ForLLM, "applied") || !strings.Contains(res.ForLLM, "proof") || !strings.Contains(res.ForLLM, "1234") {
		t.Fatalf("apply result must carry the proof per change:\n%s", res.ForLLM)
	}
	mem, _ := store.Load("telegram:6016")
	if len(mem.PendingBatch) != 0 {
		t.Fatalf("pending batch must be empty after apply: %+v", mem.PendingBatch)
	}
	if mem.LastBatch == nil || mem.LastBatch.BatchID != 7 {
		t.Fatalf("last batch not stored: %+v", mem.LastBatch)
	}
}

func TestBatchApplyRefusesRememberedFailureWithoutCallingOdoo(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	key := "telegram:6016"
	if err := store.RememberFailure(key, corememory.FailedAttempt{
		Module: "oc_acl_x", Message: "while parsing security/oc_acl.xml:3",
	}); err != nil {
		t.Fatal(err)
	}
	fake.detailKind[200] = map[string]any{
		"id": 200, "reference": "EVO-0200", "status": "validated", "kind": "module",
		"payload": `{"module": "oc_acl_x"}`,
	}
	add := NewDevBatchAddTool(client, store)
	setContext(add)
	apply := NewDevBatchApplyTool(client, store)
	setContext(apply)
	ctx := context.Background()

	add.Execute(ctx, map[string]any{"change_id": 200})
	before := fake.requests.Load()
	res := apply.Execute(ctx, map[string]any{})
	if res.IsError {
		t.Fatalf("refusal is an answer, not a tool error: %s", res.ForLLM)
	}
	// The guard answers from the session alone: zero requests reach Odoo.
	if got := fake.requests.Load() - before; got != 0 {
		t.Fatalf("a remembered failure must not call Odoo, got %d requests", got)
	}
	if fake.applyBody != nil {
		t.Fatal("the apply must not reach Odoo when the failure is remembered")
	}
	if !strings.Contains(res.ForLLM, "remembered_failure") || !strings.Contains(res.ForLLM, "oc_acl_x") {
		t.Fatalf("expected the remembered error back:\n%s", res.ForLLM)
	}
}

func TestBatchApplyRemembersStructuredRegistryFailure(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	fake.applyFailure = map[string]any{
		"id": 7, "reference": "EVB-0007", "status": "failed",
		"apply_error": "batch_failed",
		"failure": map[string]any{
			"module": "oc_acl_x", "model": "ir.model.access",
			"dependency": "base.group_user", "file": "security/oc_acl.xml",
			"line": 3, "message": "while parsing security/oc_acl.xml:3",
		},
		"message": "while parsing security/oc_acl.xml:3",
	}
	fake.detailKind[200] = map[string]any{
		"id": 200, "reference": "EVO-0200", "status": "validated", "kind": "module",
		"payload": `{"module": "oc_acl_x"}`,
	}
	add := NewDevBatchAddTool(client, store)
	setContext(add)
	apply := NewDevBatchApplyTool(client, store)
	setContext(apply)
	ctx := context.Background()

	add.Execute(ctx, map[string]any{"change_id": 200})
	res := apply.Execute(ctx, map[string]any{})
	if res.IsError {
		t.Fatalf("a failed batch is an answer, not a tool error: %s", res.ForLLM)
	}
	found, err := store.RememberedFailure("telegram:6016", "oc_acl_x", "", "")
	if err != nil || found == nil {
		t.Fatalf("the registry failure must be remembered: %v", err)
	}
	if found.Model != "ir.model.access" || found.Dependency != "base.group_user" {
		t.Fatalf("structured fields lost: %+v", found)
	}
}

func TestForgetFailureAllowsRetry(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	key := "telegram:6016"
	if err := store.RememberFailure(key, corememory.FailedAttempt{Module: "oc_acl_x"}); err != nil {
		t.Fatal(err)
	}
	fake.detailKind[200] = map[string]any{
		"id": 200, "reference": "EVO-0200", "status": "validated", "kind": "module",
		"payload": `{"module": "oc_acl_x"}`,
	}
	add := NewDevBatchAddTool(client, store)
	setContext(add)
	apply := NewDevBatchApplyTool(client, store)
	setContext(apply)
	forget := NewDevForgetFailureTool(client, store)
	setContext(forget)
	ctx := context.Background()

	add.Execute(ctx, map[string]any{"change_id": 200})
	res := forget.Execute(ctx, map[string]any{"module": "oc_acl_x"})
	if res.IsError || !strings.Contains(res.ForLLM, `"forgotten": 1`) {
		t.Fatalf("forget: %s", res.ForLLM)
	}
	applied := apply.Execute(ctx, map[string]any{})
	if applied.IsError {
		t.Fatalf("after forgetting, the apply must run: %s", applied.ForLLM)
	}
	if fake.applyBody == nil {
		t.Fatal("the apply must reach Odoo after forgetting the failure")
	}
}

func TestBatchRollbackIsIdempotent(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	if err := store.SetLastBatch("telegram:6016", corememory.BatchRef{BatchID: 7, Status: "applied"}); err != nil {
		t.Fatal(err)
	}
	tool := NewDevBatchRollbackTool(client, store)
	setContext(tool)
	ctx := context.Background()

	first := tool.Execute(ctx, map[string]any{})
	if first.IsError || !strings.Contains(first.ForLLM, "rolled_back") {
		t.Fatalf("first rollback: %s", first.ForLLM)
	}
	before := fake.requests.Load()
	second := tool.Execute(ctx, map[string]any{})
	if second.IsError || !strings.Contains(second.ForLLM, "rolled_back") {
		t.Fatalf("second rollback must answer rolled_back: %s", second.ForLLM)
	}
	// The ledger call still happens (the ledger owns idempotency); the tool
	// must not invent a local error.
	if fake.requests.Load()-before != 1 {
		t.Fatal("rollback must call the ledger once")
	}
}

func TestBatchApplyEmptyPendingDoesNotCallOdoo(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	tool := NewDevBatchApplyTool(client, store)
	setContext(tool)
	res := tool.Execute(context.Background(), map[string]any{})
	if !res.IsError || !strings.Contains(res.ForLLM, "empty") {
		t.Fatalf("an empty pending batch must be refused locally: %s", res.ForLLM)
	}
	if fake.requests.Load() != 0 {
		t.Fatal("no Odoo call is allowed with an empty batch")
	}
}

func TestBatchRollbackWithoutAppliedBatch(t *testing.T) {
	_, client, store := newBatchTestServer(t)
	tool := NewDevBatchRollbackTool(client, store)
	setContext(tool)
	res := tool.Execute(context.Background(), map[string]any{})
	if !res.IsError || !strings.Contains(res.ForLLM, "no applied batch") {
		t.Fatalf("expected the no-batch error: %s", res.ForLLM)
	}
}

// NRA-6016 review: a failed batch must have a way out inside the session.
// The pending batch survives the failure (the changes are still proposed),
// and dev_batch_discard empties it so the model can start over instead of
// being stuck on a batch the ledger refuses.
func TestBatchDiscardClearsPendingAfterFailure(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	fake.applyFailure = map[string]any{
		"id": 7, "reference": "EVB-0007", "status": "failed",
		"apply_error": "batch_failed", "message": "while parsing security/oc_acl.xml:3",
		"failure": map[string]any{
			"module": "oc_acl_x", "model": "ir.model.access",
			"dependency": "base.group_user", "file": "security/oc_acl.xml",
			"line": 3, "message": "while parsing security/oc_acl.xml:3",
		},
	}
	fake.detailKind[200] = map[string]any{
		"id": 200, "reference": "EVO-0200", "status": "validated", "kind": "module",
		"payload": `{"module": "oc_acl_x"}`,
	}
	add := NewDevBatchAddTool(client, store)
	setContext(add)
	apply := NewDevBatchApplyTool(client, store)
	setContext(apply)
	discard := NewDevBatchDiscardTool(client, store)
	setContext(discard)
	ctx := context.Background()

	add.Execute(ctx, map[string]any{"change_id": 200})
	failed := apply.Execute(ctx, map[string]any{})
	if failed.IsError {
		t.Fatalf("a failed batch is an answer, not a tool error: %s", failed.ForLLM)
	}
	// The failure is memorized and the pending batch is still there: the
	// changes were proposed and never applied.
	mem, _ := store.Load("telegram:6016")
	if len(mem.PendingBatch) != 1 {
		t.Fatalf("pending batch must survive the failure: %+v", mem.PendingBatch)
	}

	res := discard.Execute(ctx, map[string]any{})
	if res.IsError {
		t.Fatalf("discard: %s", res.ForLLM)
	}
	if fake.discardBody == nil || int(fake.discardBody["batch_id"].(float64)) != 7 {
		t.Fatalf("discard must point at the failed batch: %v", fake.discardBody)
	}
	mem, _ = store.Load("telegram:6016")
	if len(mem.PendingBatch) != 0 {
		t.Fatalf("discard must empty the pending batch: %+v", mem.PendingBatch)
	}
	if mem.LastBatch == nil || mem.LastBatch.Status != "discarded" {
		t.Fatalf("last batch must record the discard: %+v", mem.LastBatch)
	}
}

// The discard tool answers on its own when there is nothing to discard: no
// Odoo call, a clear error.
func TestBatchDiscardWithoutBatch(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	tool := NewDevBatchDiscardTool(client, store)
	setContext(tool)
	before := fake.requests.Load()
	res := tool.Execute(context.Background(), map[string]any{})
	if !res.IsError || !strings.Contains(res.ForLLM, "no batch to discard") {
		t.Fatalf("expected the no-batch error: %s", res.ForLLM)
	}
	if fake.requests.Load() != before {
		t.Fatal("discard without a batch must not call Odoo")
	}
}

// A discard is only meaningful on a batch that did not apply: the tool must
// refuse when the session's last batch is already applied or rolled back,
// because rolling that one back is the real exit.
func TestBatchDiscardRefusesAppliedBatch(t *testing.T) {
	fake, client, store := newBatchTestServer(t)
	if err := store.SetLastBatch("telegram:6016", corememory.BatchRef{
		BatchID: 7, Reference: "EVB-0007", Status: "applied",
	}); err != nil {
		t.Fatal(err)
	}
	tool := NewDevBatchDiscardTool(client, store)
	setContext(tool)
	before := fake.requests.Load()
	res := tool.Execute(context.Background(), map[string]any{})
	if !res.IsError || !strings.Contains(res.ForLLM, "applied") {
		t.Fatalf("an applied batch must be rolled back, not discarded: %s", res.ForLLM)
	}
	if fake.requests.Load() != before {
		t.Fatal("a refused discard must not call Odoo")
	}
}
