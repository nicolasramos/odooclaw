package memory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func newBatchTestStore(t *testing.T) *SessionMemoryStore {
	t.Helper()
	dir := t.TempDir()
	return NewSessionMemoryStore(dir)
}

func TestBatchRoundtrip(t *testing.T) {
	store := newBatchTestStore(t)
	key := "telegram:6016"

	if _, err := store.AddToBatch(key, PendingChange{ChangeID: 147, Reference: "EVO-0147", Kind: "field"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddToBatch(key, PendingChange{ChangeID: 148, Reference: "EVO-0148", Kind: "view"}); err != nil {
		t.Fatal(err)
	}
	// Duplicate change ids are refused, order is kept.
	if _, err := store.AddToBatch(key, PendingChange{ChangeID: 147, Reference: "EVO-0147", Kind: "field"}); err != nil {
		t.Fatal(err)
	}
	mem, err := store.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(mem.PendingBatch) != 2 {
		t.Fatalf("expected 2 pending changes, got %d", len(mem.PendingBatch))
	}
	if mem.PendingBatch[0].ChangeID != 147 || mem.PendingBatch[1].ChangeID != 148 {
		t.Fatalf("order not kept: %+v", mem.PendingBatch)
	}

	if err := store.SetLastBatch(key, BatchRef{BatchID: 7, Reference: "EVB-0007", Status: "applied"}); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearBatch(key); err != nil {
		t.Fatal(err)
	}
	mem, err = store.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(mem.PendingBatch) != 0 {
		t.Fatalf("pending batch not cleared: %+v", mem.PendingBatch)
	}
	if mem.LastBatch == nil || mem.LastBatch.BatchID != 7 || mem.LastBatch.Status != "applied" {
		t.Fatalf("last batch not stored: %+v", mem.LastBatch)
	}
}

func TestRememberedFailureCapAndDedupe(t *testing.T) {
	store := newBatchTestStore(t)
	key := "telegram:cap"

	// Nine distinct modules first, then the same one three times: dedupe must
	// keep a single entry with the newest message, and the cap must drop the
	// oldest entry when the tenth distinct module arrives.
	for i := 1; i <= MaxRememberedFailures-1; i++ {
		if err := store.RememberFailure(key, FailedAttempt{
			Module: string(rune('a'+i)) + "_module",
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		message := "older message"
		if i == 2 {
			message = "latest message"
		}
		if err := store.RememberFailure(key, FailedAttempt{
			Module: "oc_mod_a", Message: message,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RememberFailure(key, FailedAttempt{Module: "z_module"}); err != nil {
		t.Fatal(err)
	}
	mem, err := store.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(mem.FailedAttempts) != MaxRememberedFailures {
		t.Fatalf("cap not enforced: %d", len(mem.FailedAttempts))
	}
	// Dedupe by module: oc_mod_a appears once and carries the newest message.
	seen := map[string]int{}
	for _, attempt := range mem.FailedAttempts {
		seen[attempt.Module]++
	}
	if seen["oc_mod_a"] != 1 {
		t.Fatalf("dedupe failed: %+v", mem.FailedAttempts)
	}
	for _, attempt := range mem.FailedAttempts {
		if attempt.Module == "oc_mod_a" && attempt.Message != "latest message" {
			t.Fatalf("newest message not kept: %+v", attempt)
		}
	}
	// The oldest entry (b_module) was dropped to respect the cap.
	if mem.FailedAttempts[0].Module == "b_module" {
		t.Fatalf("oldest entry not dropped: %+v", mem.FailedAttempts)
	}
}

func TestRememberedFailureMatchAndForget(t *testing.T) {
	store := newBatchTestStore(t)
	key := "telegram:match"
	if err := store.RememberFailure(key, FailedAttempt{
		Module: "oc_acl_x", Model: "ir.model.access", Dependency: "base.group_user",
		Message: "while parsing security/oc_acl.xml:3",
	}); err != nil {
		t.Fatal(err)
	}
	found, err := store.RememberedFailure(key, "oc_acl_x", "", "")
	if err != nil || found == nil {
		t.Fatalf("expected a remembered failure by module, got %v (%v)", found, err)
	}
	found, err = store.RememberedFailure(key, "", "ir.model.access", "base.group_user")
	if err != nil || found == nil {
		t.Fatalf("expected a remembered failure by model+dependency, got %v (%v)", found, err)
	}
	if found, _ = store.RememberedFailure(key, "oc_other", "", ""); found != nil {
		t.Fatal("another module must not be blocked")
	}
	removed, err := store.ForgetFailure(key, "oc_acl_x", "", "", false)
	if err != nil || removed != 1 {
		t.Fatalf("forget by module: removed=%d err=%v", removed, err)
	}
	if found, _ = store.RememberedFailure(key, "oc_acl_x", "", ""); found != nil {
		t.Fatal("failure still remembered after forgetting")
	}
}

func TestSessionBatchOldJSONStillLoads(t *testing.T) {
	dir := t.TempDir()
	store := NewSessionMemoryStore(dir)
	// A session file written before NRA-6016: none of the new fields exist.
	old := SessionMemory{Key: "telegram:old", CurrentModule: "sale"}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session", "telegram_old.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	mem, err := store.Load("telegram:old")
	if err != nil {
		t.Fatalf("an old session file must load unchanged: %v", err)
	}
	if mem.PendingBatch != nil || mem.LastBatch != nil || mem.FailedAttempts != nil {
		t.Fatalf("empty new fields must stay nil: %+v", mem)
	}
}
