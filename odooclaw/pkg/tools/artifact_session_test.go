package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The artifact has to carry the session the turn belongs to, and that identity
// comes from the registry, not from the model: a model that invents a session
// id would file the artifact under a session that does not exist.
func TestArtifactCreateUsesMetadataSessionOverModelArg(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": 7})
	}))
	defer srv.Close()

	tool := NewArtifactCreateTool(srv.URL, "secret")
	tool.SetMessageContext("odoo", "discuss.channel_1", "42", map[string]string{
		"session_id": "3f2a9c1b7d4e5061",
		"document":   "sale.order_21",
	})
	res := tool.Execute(context.Background(), map[string]any{
		"name":        "Quote",
		"content":     "<p>hi</p>",
		"session_id":  "invented-from-the-model",
		"artifact_role": "document",
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	if got["session_id"] != "3f2a9c1b7d4e5061" {
		t.Fatalf("metadata session must win over the model argument, got %v", got["session_id"])
	}
	if got["document"] != "sale.order_21" {
		t.Fatalf("document not taken from the turn: %v", got["document"])
	}
	if got["artifact_role"] != "document" {
		t.Fatalf("artifact_role not forwarded: %v", got["artifact_role"])
	}
}

// With no metadata there is no session to attach, and the artifact must still
// be saved: losing the artifact because the turn had no identity is worse than
// saving it unfiled.
func TestArtifactCreateWithoutMetadataStillSaves(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": 8})
	}))
	defer srv.Close()

	tool := NewArtifactCreateTool(srv.URL, "secret")
	res := tool.Execute(context.Background(), map[string]any{
		"name": "Note", "content": "<p>x</p>",
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	if _, ok := got["session_id"]; ok {
		t.Fatalf("no session must not invent one: %v", got["session_id"])
	}
}

// The tool must not expose state: deciding that a change is applied is Odoo's
// job, and a model that could declare it would be declaring its own approval.
//
// The session identity is not a parameter either. It comes from the turn, so
// offering it to the model would only invite it to invent one.
func TestArtifactCreateDoesNotExposeState(t *testing.T) {
	tool := NewArtifactCreateTool("http://x", "t")
	params := tool.Parameters()
	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatalf("parameters have no properties: %+v", params)
	}
	for _, forbidden := range []string{"state", "session_id"} {
		if _, exists := props[forbidden]; exists {
			t.Fatalf("%s must not be a model-settable parameter", forbidden)
		}
	}
	for _, want := range []string{"artifact_role", "change_reference", "proof"} {
		if _, exists := props[want]; !exists {
			t.Fatalf("missing parameter %q", want)
		}
	}
}

// The proof of an applied change is written as an artifact with role=proof, so
// the evidence is findable in the same place as everything else.
func TestArtifactCreateForwardsProofFields(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": 9})
	}))
	defer srv.Close()

	tool := NewArtifactCreateTool(srv.URL, "secret")
	res := tool.Execute(context.Background(), map[string]any{
		"name":             "Apply proof",
		"content":          "<p>done</p>",
		"artifact_role":    "proof",
		"change_reference": "CHG/00001",
		"proof":            `{"module": "sale", "version": "18.0.1.0.0"}`,
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	if got["artifact_role"] != "proof" {
		t.Fatalf("role not forwarded: %v", got["artifact_role"])
	}
	if got["change_reference"] != "CHG/00001" {
		t.Fatalf("change_reference not forwarded: %v", got["change_reference"])
	}
	if got["proof"] != `{"module": "sale", "version": "18.0.1.0.0"}` {
		t.Fatalf("proof not forwarded: %v", got["proof"])
	}
}

// A refusal from Odoo has to reach the model as an error, not as a success
// with a zero id: pretending to have saved something is the failure mode this
// tool must never have.
func TestArtifactCreateReportsOdooRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","reason":"Missing name"}`))
	}))
	defer srv.Close()

	tool := NewArtifactCreateTool(srv.URL, "secret")
	res := tool.Execute(context.Background(), map[string]any{
		"name": "x", "content": "<p>y</p>",
	})
	if !res.IsError {
		t.Fatal("a 400 from Odoo must be reported as an error")
	}
	if !strings.Contains(res.ForLLM, "400") {
		t.Fatalf("error must carry the status: %q", res.ForLLM)
	}
}