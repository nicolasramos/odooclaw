// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools"
)

// NRA-6017 AC2/AC3/AC4/AC7: the rollback answer is built from the ledger
// result, never from the model text. A rollback claim without a confirmed
// rolled_back in the ledger is replaced by "no revertido" plus the real
// ledger reason, and carries no success assertion.

// AC3: the rollback tool errored, so the ledger did not confirm. The claim
// must be replaced by the real reason and no success statement.
func TestClaimsGuardCorrectsRollbackClaimWithLedgerError(t *testing.T) {
	response := runGuardTurn(t, nil, "dev_rollback",
		tools.ErrorResult("the ledger refused the rollback: change 7 is not in applied state"),
		"He revertido el cambio de la vista sale.order_pending.")

	if strings.Contains(response, "He revertido") {
		t.Fatalf("la afirmacion de exito llego al usuario: %q", response)
	}
	if !strings.Contains(response, "No se ha revertido") {
		t.Fatalf("falta la correccion de rollback, got: %q", response)
	}
	if !strings.Contains(response, "not in applied state") {
		t.Fatalf("el motivo no viene del ledger: %q", response)
	}
}

// AC3/AC7: the ledger confirms rolled_back, so the truthful claim stands.
func TestClaimsGuardKeepsRollbackClaimWithLedgerConfirm(t *testing.T) {
	final := "He revertido el cambio; la vista volvio a su estado anterior."
	response := runGuardTurn(t, nil, "dev_rollback",
		tools.NewToolResult(`{"change_id": 7, "status": "rolled_back"}`),
		final)

	if response != final {
		t.Fatalf("respuesta modificada sin motivo: %q", response)
	}
}

// AC3: the run applied a change but never rolled it back. A claim that mixes
// both is corrected on the rollback side with the ledger state as the reason.
func TestClaimsGuardCorrectsRollbackClaimWhenOnlyApplyHappened(t *testing.T) {
	outcomes := []toolOutcome{
		{Name: "dev_apply_change", Content: `{"change_id": 7, "status": "applied"}`, IsError: false},
	}
	guarded, fix := applyClaimsGuard(
		"He aplicado el cambio y ya lo he revertido tambien.", outcomes)

	if fix == nil {
		t.Fatal("esperaba una correccion: el ledger no confirma el rollback")
	}
	if strings.Contains(guarded, "he revertido") || strings.Contains(guarded, "He revertido") {
		t.Fatalf("la afirmacion de rollback sin confirmacion sobrevivio: %q", guarded)
	}
}

// AC3: a rollback claim with no dev activity at all gets the closing note
// about the rollback, not the apply note.
func TestClaimsGuardAnnotatesRollbackClaimWithoutActivity(t *testing.T) {
	guarded, fix := applyClaimsGuard("I rolled back the change on sale.order.", nil)

	if fix == nil || !fix.Annotated {
		t.Fatalf("esperaba una nota anotada, got: %+v", fix)
	}
	if !strings.Contains(guarded, "no se ha revertido") {
		t.Fatalf("la nota debe hablar del rollback, got: %q", guarded)
	}
}

// A truthful rollback denial is never corrected.
func TestClaimsGuardKeepsTruthfulRollbackDenial(t *testing.T) {
	outcomes := []toolOutcome{
		{Name: "dev_rollback", Content: "the ledger refused the rollback: change 7 is not in applied state", IsError: true},
	}
	final := "No se ha revertido ningun cambio: el ledger rechazo la operacion."

	guarded, fix := applyClaimsGuard(final, outcomes)
	if fix != nil {
		t.Fatalf("se corrigio una negacion veraz: %q", guarded)
	}
	if guarded != final {
		t.Fatalf("respuesta modificada: %q", guarded)
	}
}

// AC2/AC3 pattern table: past-tense rollback claims are detected, intentions
// and denials are not.
func TestClaimsRollbackPatterns(t *testing.T) {
	claims := []string{
		"He revertido el cambio de la vista.",
		"Se ha revertido la modificacion.",
		"El cambio quedo revertido.",
		"Reverti el cambio aplicado.",
		"I rolled back the change.",
		"The change has been rolled back.",
		"The change was reverted.",
	}
	for _, content := range claims {
		if !claimsRollback(content) {
			t.Errorf("no detecto la afirmacion de rollback: %q", content)
		}
	}

	nonClaims := []string{
		"Voy a revertir el cambio cuando confirmes.",
		"No se ha revertido ningun cambio.",
		"No he revertido nada.",
		"I did not revert the change.",
		"The change was not rolled back.",
		"",
	}
	for _, content := range nonClaims {
		if claimsRollback(content) {
			t.Errorf("falso positivo de rollback: %q", content)
		}
	}
}

// AC1/AC7: a state citation backed by the session ledger is not rewritten.
// The ledger confirmed the apply in an earlier turn; this run did nothing,
// and "el cambio ya esta aplicado" is the truth the guard must keep.
func TestClaimsGuardKeepsStateCitationBackedByHistory(t *testing.T) {
	history := []providers.Message{
		{Role: "tool", Content: `{"change_id": 7, "status": "applied"}`, ToolCallID: "c1"},
	}
	content := "El cambio de la vista ya esta aplicado; no hay nada pendiente."

	guarded, fix := applyClaimsGuardWithHistory(content, nil, history)
	if fix != nil {
		t.Fatalf("la guarda reescribio una cita de estado veraz: %q", guarded)
	}
	if guarded != content {
		t.Fatalf("respuesta modificada: %q", guarded)
	}
}

// The history does not excuse a failed attempt: when this run tried to apply
// and the ledger refused, the correction stands even if an earlier turn
// applied something else.
func TestClaimsGuardFailedRunCorrectedDespiteHistory(t *testing.T) {
	history := []providers.Message{
		{Role: "tool", Content: `{"change_id": 7, "status": "applied"}`, ToolCallID: "c1"},
	}
	outcomes := []toolOutcome{
		{Name: "dev_apply_change", Content: "the ledger rejected the payload: company mismatch", IsError: true},
	}

	guarded, fix := applyClaimsGuardWithHistory("He aplicado el cambio.", outcomes, history)
	if fix == nil {
		t.Fatal("esperaba la correccion: el intento de este turno fallo")
	}
	if !strings.Contains(guarded, "company mismatch") {
		t.Fatalf("el motivo real del ledger no llego: %q", guarded)
	}
}

// AC7: an apply claim stays corrected exactly as before — the rollback work
// must not weaken the existing apply truth.
func TestClaimsGuardApplyTruthUnchangedByRollbackWork(t *testing.T) {
	response := runGuardTurn(t, nil, "dev_view",
		tools.ErrorResult("dev_view refused the request and proposed nothing"),
		"He creado la vista sale.order_pending.")

	if strings.Contains(response, "He creado") {
		t.Fatalf("el claim de apply sin ledger sobrevivio: %q", response)
	}
	if !strings.Contains(response, "No se ha aplicado ningun cambio") {
		t.Fatalf("falta la correccion de apply, got: %q", response)
	}
}
