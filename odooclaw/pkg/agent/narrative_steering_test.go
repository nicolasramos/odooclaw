// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// NRA-6017 AC1/AC5/AC6: one narrative per session and proportional output.
// Once the session has ledger activity, the per-turn steering tells the model
// to cite the current state instead of repeating the plan, keeps the answer
// proportional, and forbids "he aplicado" without a verified artifact.

// ledgerHistory is a session history whose second turn follows a real ledger
// operation: the tool result carries the change id, like dev_apply_change does.
func ledgerHistory() []providers.Message {
	return []providers.Message{
		{Role: "user", Content: "Anade una vista para pedidos pendientes"},
		{Role: "assistant", Content: "Voy a proponer el cambio de la vista."},
		{Role: "tool", Content: `{"change_id": 7, "status": "applied", "detail": {"id": 7}}`, ToolCallID: "call_1"},
		{Role: "assistant", Content: "Se ha aplicado el cambio de la vista."},
	}
}

// AC1: on a second turn over a session with ledger activity, the steering
// orders the model to cite the state and not repeat the plan.
func TestNarrativeSteeringInjectedAfterLedgerActivity(t *testing.T) {
	builder := newPromptTestBuilder(t, t.TempDir(), nil)

	messages := builder.BuildMessages(ledgerHistory(), "", "y ahora que pasa", nil, "odoo", "res.partner_42", "18", nil)
	system := messages[0].Content

	if !strings.Contains(system, "Relato por sesion") {
		t.Fatalf("falta el bloque de relato por sesion:\n%s", system)
	}
	if !strings.Contains(system, "no repitas el plan") {
		t.Fatalf("el steering no ordena no repetir el plan:\n%s", system)
	}
	if !strings.Contains(system, "cita el estado") {
		t.Fatalf("el steering no ordena citar el estado:\n%s", system)
	}
}

// AC1 boundary: a session without ledger activity gets no narrative block —
// the first plan still belongs in the first answer.
func TestNarrativeSteeringAbsentWithoutLedgerActivity(t *testing.T) {
	builder := newPromptTestBuilder(t, t.TempDir(), nil)
	history := []providers.Message{
		{Role: "user", Content: "hola"},
		{Role: "assistant", Content: "hola, en que te ayudo"},
	}

	messages := builder.BuildMessages(history, "", "anade una vista", nil, "odoo", "res.partner_42", "18", nil)
	if strings.Contains(messages[0].Content, "Relato por sesion") {
		t.Fatalf("el bloque de relato aparecio sin actividad del ledger:\n%s", messages[0].Content)
	}
}

// AC5/AC6: the block carries the proportionality rule — one line for a
// trivial change, detail only for the four triggers.
func TestNarrativeSteeringCarriesProportionalityRule(t *testing.T) {
	builder := newPromptTestBuilder(t, t.TempDir(), nil)

	messages := builder.BuildMessages(ledgerHistory(), "", "sigue", nil, "odoo", "res.partner_42", "18", nil)
	system := messages[0].Content

	for _, want := range []string{"Salida proporcional", "una linea", "riesgo", "coste", "destructiva", "decision"} {
		if !strings.Contains(system, want) {
			t.Fatalf("el bloque no menciona %q:\n%s", want, system)
		}
	}
}

// AC7: the block forbids claiming application without the ledger artifact.
func TestNarrativeSteeringForbidsUnverifiedClaim(t *testing.T) {
	builder := newPromptTestBuilder(t, t.TempDir(), nil)

	messages := builder.BuildMessages(ledgerHistory(), "", "sigue", nil, "odoo", "res.partner_42", "18", nil)
	system := messages[0].Content

	if !strings.Contains(system, "he aplicado") {
		t.Fatalf("el bloque no menciona la prohibicion de 'he aplicado':\n%s", system)
	}
	if !strings.Contains(system, "ledger") {
		t.Fatalf("el bloque no ata la verdad al ledger:\n%s", system)
	}
}

// The steering can be switched off, like the skills steering.
func TestNarrativeSteeringDisabled(t *testing.T) {
	builder := newPromptTestBuilder(t, t.TempDir(), nil)
	builder.SetNarrativeSteering(false)

	messages := builder.BuildMessages(ledgerHistory(), "", "sigue", nil, "odoo", "res.partner_42", "18", nil)
	if strings.Contains(messages[0].Content, "Relato por sesion") {
		t.Fatalf("steering=false no desactivo el bloque:\n%s", messages[0].Content)
	}
}

// sessionHasLedgerActivity recognizes the three ledger shapes the dev tools
// leave in history: applied, rolled_back and the dev_diff text form.
func TestSessionHasLedgerActivity(t *testing.T) {
	yes := [][]providers.Message{
		{{Role: "tool", Content: `{"change_id": 7, "status": "applied"}`, ToolCallID: "c1"}},
		{{Role: "tool", Content: `{"change_id": 7, "status": "rolled_back"}`, ToolCallID: "c1"}},
		{{Role: "tool", Content: "change CH-7 status=applied\napplied: {...}\n", ToolCallID: "c1"}},
	}
	for i, history := range yes {
		if !sessionHasLedgerActivity(history) {
			t.Errorf("historia %d deberia tener actividad del ledger", i)
		}
	}

	no := [][]providers.Message{
		nil,
		{{Role: "user", Content: "hola"}, {Role: "assistant", Content: "hola"}},
		{{Role: "tool", Content: `{"items": [], "count": 0}`, ToolCallID: "c1"}},
	}
	for i, history := range no {
		if sessionHasLedgerActivity(history) {
			t.Errorf("historia %d no deberia tener actividad del ledger", i)
		}
	}
}
