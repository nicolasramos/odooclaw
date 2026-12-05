// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// One narrative per session, proportional output (NRA-6017). The chatter bot
// used to re-expose its whole plan on every turn and to mix "no se ha
// aplicado ningun cambio" with answers implying the opposite. The claims
// guard already rewrites false completion claims at delivery time; this file
// keeps the story coherent before the model answers: once the session has
// real ledger activity, the per-turn steering orders the model to cite the
// current state instead of repeating the plan, to answer proportionally, and
// to tie every "he aplicado"/"he revertido" to the ledger.

// narrativeSteeringEnabled reports the effective switch: unset (nil) means on,
// same convention as the skills steering.
func (cb *ContextBuilder) narrativeSteeringEnabled() bool {
	return cb.narrativeSteering == nil || *cb.narrativeSteering
}

// SetNarrativeSteering sets the tools.claims.steering switch. False keeps the
// narrative block out of the dynamic context.
func (cb *ContextBuilder) SetNarrativeSteering(enabled bool) {
	cb.narrativeSteering = &enabled
}

// sessionHasLedgerActivity reports whether the session history already holds
// a confirmed ledger state — an applied or rolled_back change. It reuses the
// guard's own reader so the steering and the guard always agree on what the
// ledger has confirmed.
func sessionHasLedgerActivity(history []providers.Message) bool {
	applied, rolledBack := ledgerStateFromHistory(history)
	return applied || rolledBack
}

// narrativeSteeringInstruction is the per-turn block appended to the dynamic
// part of the system prompt once the session has ledger activity. It is the
// prompt-side half of the spec: one narrative per session, proportional
// output, and truth tied to the ledger. The delivery-side half is the claims
// guard, which rewrites whatever the model still gets wrong.
func narrativeSteeringInstruction() string {
	return "## Relato por sesion\n" +
		"La sesion ya tiene cambios registrados en el ledger. En esta respuesta:\n" +
		"- no repitas el plan: cita el estado actual (que se entendio, que se va a tocar, que se aplico y que no).\n" +
		"- Salida proporcional: una linea si el cambio es trivial; detalle solo si hay riesgo, coste, consecuencia destructiva o una decision que deba tomar el usuario.\n" +
		"- Verdad del ledger: di \"he aplicado\" o \"he revertido\" solo cuando el ledger lo confirme con su resultado; si no lo confirma, di \"no aplicado\" o \"no revertido\" con el motivo real."
}
