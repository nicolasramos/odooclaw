package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An apply has to leave its proof behind as an artifact, so what was applied is
// findable later and not only inside the tool output that scrolled away (NRA-5685).
func TestDevApplyChangeLeavesAProofArtifact(t *testing.T) {
	var proofPayload map[string]any
	var applied bool
	ledger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		action, _ := req.Params["action"].(string)
		switch action {
		case "apply":
			applied = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"id": 7, "status": "applied"},
			})
		case "detail":
			// Before the apply the change is still a draft; only once it has
			// been applied does the ledger report the snapshot. Reporting
			// "applied" up front would make the tool skip the apply.
			status := "draft"
			result := map[string]any{"id": 7, "reference": "EVO-0007", "status": status}
			if applied {
				status = "applied"
				result["status"] = status
				result["snapshot"] = `{"kind":"module","module":"sale_bonus","version":"18.0.1.0.0"}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{}})
		}
	}))
	defer ledger.Close()

	artifacts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&proofPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": 55})
	}))
	defer artifacts.Close()

	client := NewDevClient(ledger.URL, "secret")
	client.ArtifactURL = artifacts.URL
	tool := NewDevApplyChangeTool(client)

	res := tool.Execute(context.Background(), map[string]any{"change_id": 7})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	if proofPayload == nil {
		t.Fatal("an applied change must leave a proof artifact")
	}
	if proofPayload["artifact_role"] != "proof" {
		t.Fatalf("the artifact must be a proof, got %v", proofPayload["artifact_role"])
	}
	if proofPayload["change_reference"] != "EVO-0007" {
		t.Fatalf("the proof must name the change, got %v", proofPayload["change_reference"])
	}
	proofRaw, _ := proofPayload["proof"].(string)
	var proof map[string]any
	if err := json.Unmarshal([]byte(proofRaw), &proof); err != nil {
		t.Fatalf("proof must be JSON: %v (%q)", err, proofRaw)
	}
	if proof["module"] != "sale_bonus" {
		t.Fatalf("proof must carry the module: %+v", proof)
	}
	if proof["version"] != "18.0.1.0.0" {
		t.Fatalf("proof must carry the version: %+v", proof)
	}
}

// A change that was already applied must not produce a second piece of
// evidence: the retry is the engine trying again, not a second apply.
func TestDevApplyChangeAlreadyAppliedLeavesNoNewProof(t *testing.T) {
	var calls int
	ledger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		action, _ := req.Params["action"].(string)
		if action == "apply" {
			calls++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": map[string]any{"id": 7, "reference": "EVO-0007", "status": "applied"},
		})
	}))
	defer ledger.Close()

	artifacts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": 1})
	}))
	defer artifacts.Close()

	client := NewDevClient(ledger.URL, "secret")
	client.ArtifactURL = artifacts.URL
	tool := NewDevApplyChangeTool(client)

	res := tool.Execute(context.Background(), map[string]any{"change_id": 7})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	if calls != 0 {
		t.Fatalf("an already-applied change must not call apply or the artifact endpoint, got %d calls", calls)
	}
}

// A failed artifact write must not fail the apply: the change is already
// written, and reporting it as failed would tell the user something untrue.
func TestDevApplyChangeSurvivesAnArtifactFailure(t *testing.T) {
	var applied bool
	var proofCalls int
	ledger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		action, _ := req.Params["action"].(string)
		if action == "apply" {
			applied = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"id": 7, "status": "applied"},
			})
			return
		}
		status := "draft"
		result := map[string]any{"id": 7, "reference": "EVO-0007", "status": status}
		if applied {
			status = "applied"
			result["status"] = status
			result["snapshot"] = `{"kind":"module","module":"m","version":"18.0.1.0.0"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
	}))
	defer ledger.Close()

	artifacts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proofCalls++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer artifacts.Close()

	client := NewDevClient(ledger.URL, "secret")
	client.ArtifactURL = artifacts.URL
	tool := NewDevApplyChangeTool(client)

	res := tool.Execute(context.Background(), map[string]any{"change_id": 7})
	if res.IsError {
		t.Fatalf("the apply succeeded, so the tool must not report failure: %s", res.ForLLM)
	}
	if proofCalls != 1 {
		t.Fatalf("the proof must have been attempted once, got %d", proofCalls)
	}
}

// Without an artifact URL configured the tool must still work: the proof is a
// bonus, not a precondition of applying.
func TestDevApplyChangeWithoutArtifactURL(t *testing.T) {
	var appliedNoURL bool
	ledger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		action, _ := req.Params["action"].(string)
		if action == "apply" {
			appliedNoURL = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"id": 7, "status": "applied"},
			})
			return
		}
		status := "draft"
		result := map[string]any{"id": 7, "reference": "EVO-0007", "status": status}
		if appliedNoURL {
			status = "applied"
			result["status"] = status
			result["snapshot"] = `{"kind":"module","module":"m","version":"18.0.1.0.0"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
	}))
	defer ledger.Close()

	client := NewDevClient(ledger.URL, "secret")
	tool := NewDevApplyChangeTool(client)

	res := tool.Execute(context.Background(), map[string]any{"change_id": 7})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
}