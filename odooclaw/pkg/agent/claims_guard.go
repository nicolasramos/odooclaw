// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// The claims guard enforces one product rule: the bot never tells the user it
// created, applied or installed something unless a tool in the same run really
// did. Small local models answer confidently after a rejection ("I've created
// a new view sale.order_pending") while the ledger holds nothing, so the final
// answer is checked against the run's tool outcomes before delivery.

// claimsGuardNote closes a message that claims work the run never did and
// offers no tool error to explain why.
const claimsGuardNote = "Nota: no se ha aplicado ningun cambio; el motor rechazo la peticion."

// rollbackGuardNote is the rollback counterpart of claimsGuardNote.
const rollbackGuardNote = "Nota: no se ha revertido ningun cambio; el ledger no lo confirma."

// rollbackStateApplied is used when the ledger confirms the apply but no
// rollback: the truthful message says exactly that.
const rollbackStateApplied = "el ledger registra el cambio como aplicado y no consta un rollback confirmado"

// rollbackThisRun is used when the session ledger holds an earlier rollback
// but this turn asserted a new one without calling a dev tool. The rollback
// exists, it just is not this run's, and the message must not claim otherwise.
const rollbackThisRun = "el ledger no registra un rollback en este turno"

// maxReasonRunes caps the tool error copied into the corrected message.
const maxReasonRunes = 400

// toolOutcome records what one tool call in the run returned. Only the name,
// the payload sent to the LLM and the error flag are needed to decide whether
// the run applied a change.
type toolOutcome struct {
	Name    string
	Content string
	IsError bool
}

// claimsFix describes a correction, for telemetry and tests.
type claimsFix struct {
	// Reason is the tool error that explains the missing change; empty when
	// the answer got the closing note instead of a replacement.
	Reason string
	// Annotated is true when the original answer was kept and only the note
	// was appended.
	Annotated bool
}

var (
	// rollbackClaimPatterns match statements that a change was rolled back,
	// in Spanish and English. Same participle rationale as claimPatterns.
	rollbackClaimPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\b(he|hemos) (revertido|reversionado)\b`),
		regexp.MustCompile(`\bse ha (revertido|reversionado)\b`),
		regexp.MustCompile(`\b(quedo|quedó) (revertido|reversionado)\b`),
		regexp.MustCompile(`\brevert[ií]\b`),
		regexp.MustCompile(`\brevertido\b`),
		regexp.MustCompile(`\bi (rolled back|reverted)\b`),
		regexp.MustCompile(`\b(has|have) been (rolled back|reverted)\b`),
		regexp.MustCompile(`\bwas (rolled back|reverted)\b`),
	}

	// rollbackDenialPatterns mark an answer that already says nothing was
	// rolled back. Same denial-wins rule as denialPatterns.
	rollbackDenialPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bno se ha (revertido|reversionado)\b`),
		regexp.MustCompile(`\bno he (revertido|reversionado)\b`),
		regexp.MustCompile(`\bsin (revertir|reversionar)\b`),
		regexp.MustCompile(`\b(not|never|wasn't|was not|isn't|is not|has not been|had not been) (been )?(rolled back|reverted)\b`),
		regexp.MustCompile(`\b(did|didn't|did not) (revert|roll back|rollback)\b`),
	}

	// claimPatterns match statements that a change was created, applied or
	// installed, in Spanish and English. Participles are included because the
	// models write "vista creada" as often as "he creado".
	claimPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\b(he|hemos) (creado|aplicado|instalado|anadido|añadido|agregado|modificado|actualizado)\b`),
		regexp.MustCompile(`\bse ha (creado|aplicado|instalado|anadido|añadido|agregado|modificado|actualizado)\b`),
		regexp.MustCompile(`\b(creada|creado|aplicada|aplicado|instalada|instalado|anadida|anadido|agregada|agregado|modificada|modificado|actualizada|actualizado)\b`),
		regexp.MustCompile(`\b(cre[eé]|apliqu[eé]|instal[eé]) (el|la|los|las|un|una)\b`),
		regexp.MustCompile(`\bya (esta|está|quedo|quedó) (creada|creado|aplicada|aplicado|instalada|instalado)\b`),
		regexp.MustCompile(`\bi (created|applied|installed|added|updated|modified)\b`),
		regexp.MustCompile(`\bi('ve| have) (created|applied|installed|added|updated|modified)\b`),
		regexp.MustCompile(`\b(has|have) been (created|applied|installed)\b`),
		regexp.MustCompile(`\b(created|applied|installed|added) the (view|field|menu|action|change|module)\b`),
	}

	// denialPatterns mark an answer that already says nothing was applied. A
	// denial wins over a claim so a truthful refusal is never corrected.
	denialPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bno se ha (creado|aplicado|instalado|anadido|añadido|agregado|modificado|actualizado)\b`),
		regexp.MustCompile(`\bno he (creado|aplicado|instalado|anadido|añadido|agregado|modificado|actualizado)\b`),
		regexp.MustCompile(`\bsin (crear|aplicar|instalar|modificar)\b`),
		regexp.MustCompile(`\b(not|never|wasn't|was not|isn't|is not|has not been|had not been) (been )?(created|applied|installed)\b`),
		regexp.MustCompile(`\b(did|didn't|did not) (apply|create|install)\b`),
	}

	// applyStateCitationPatterns match phrasings that point at a change the
	// session ledger already confirmed instead of asserting that this turn
	// made it. Only these are exempt from the guard when the session holds an
	// applied change: "he aplicado el campo X" is a new claim whatever the
	// session says, and claiming it again for a change the ledger never
	// confirmed is exactly the false report the guard exists to stop.
	applyStateCitationPatterns = []*regexp.Regexp{
		// "ya esta aplicado", "ya quedo creada", "ya esta instalada"
		regexp.MustCompile(`\bya (esta|está|queda|quedo|quedó) (creada|creado|aplicada|aplicado|instalada|instalado|anadida|anadido|añadida|añadido|agregada|agregado|modificada|modificado|actualizada|actualizado)\b`),
		// "ya se aplico", "ya se creo"
		regexp.MustCompile(`\bya se (aplic|cre|instal)\w*`),
		// "como te dije, se aplico", "como comenté, quedo creado"
		regexp.MustCompile(`\bcomo (te|se lo|os) (lo )?(dije|comente|comenté|indique|indiqué|explique|expliqué|avise|avisé)\b`),
		regexp.MustCompile(`\bcomo (comente|comenté|indique|indiqué|explique|expliqué)\b`),
		// explicit back references
		regexp.MustCompile(`\b(en el|del) (turno|paso|mensaje) anterior\b`),
		regexp.MustCompile(`\bpreviamente\b`),
		// English equivalents
		regexp.MustCompile(`\bas (i|we) (said|mentioned|explained|told you)\b`),
		regexp.MustCompile(`\balready (been )?(created|applied|installed|added)\b`),
		regexp.MustCompile(`\bpreviously\b`),
	}

	// rollbackStateCitationPatterns are the rollback counterpart: they cite a
	// rollback the session ledger already holds, not a rollback done now.
	rollbackStateCitationPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bya (esta|está|queda|quedo|quedó) (revertida|revertido|reversionada|reversionado)\b`),
		regexp.MustCompile(`\bya se (revirt|reversion)\w*`),
		regexp.MustCompile(`\bcomo (te|se lo|os) (lo )?(dije|comente|comenté|indique|indiqué|explique|expliqué|avise|avisé)\b`),
		regexp.MustCompile(`\bcomo (comente|comenté|indique|indiqué|explique|expliqué)\b`),
		regexp.MustCompile(`\b(en el|del) (turno|paso|mensaje) anterior\b`),
		regexp.MustCompile(`\bpreviamente\b`),
		regexp.MustCompile(`\bas (i|we) (said|mentioned|explained|told you)\b`),
		regexp.MustCompile(`\balready (been )?(rolled back|reverted)\b`),
		regexp.MustCompile(`\bpreviously\b`),
	}
)

// applyClaimsGuard checks a final answer against the run's tool outcomes.
// It returns the content unchanged when every claim the answer makes (apply,
// rollback) is confirmed by the ledger, when the answer claims nothing, or
// when it already denies what it did not do. Otherwise it returns a truthful
// replacement (the ledger error as the reason) or the original answer with
// the closing note.
func applyClaimsGuard(content string, outcomes []toolOutcome) (string, *claimsFix) {
	return applyClaimsGuardWithHistory(content, outcomes, nil)
}

// applyClaimsGuardWithHistory is applyClaimsGuard with the session history
// added. A turn that cites the session state ("el cambio ya esta aplicado")
// states a fact the ledger confirmed in an earlier turn: when this run did
// nothing at the ledger, the session's confirmed states back the claim, and
// the guard must not append a false "no se ha aplicado" that would contradict
// the ledger. A run that tried and failed is still corrected by its own
// error, whatever the session holds.
func applyClaimsGuardWithHistory(
	content string,
	outcomes []toolOutcome,
	history []providers.Message,
) (string, *claimsFix) {
	wantApply := claimsApplication(content)
	wantRollback := claimsRollback(content)
	if !wantApply && !wantRollback {
		return content, nil
	}
	applied, applyReason := devRunApplied(outcomes)
	rolledBack, rollbackReason := devRunRolledBack(outcomes)
	runHasDev := devRunHasActivity(outcomes)
	sessApplied, sessRolledBack := ledgerStateFromHistory(history)

	if wantApply && !applied {
		if applyReason != "" {
			return claimsCorrection(applyReason), &claimsFix{Reason: applyReason}
		}
		// The session ledger excuses a citation of the change it already
		// holds, never a new assertion: a turn that says "he aplicado el
		// campo X" without a dev tool is corrected even when earlier turns
		// applied something else.
		if !runHasDev && sessApplied && citesAppliedState(content) {
			// Pure state citation backed by the session ledger: keep it.
		} else {
			return content + "\n\n" + claimsGuardNote, &claimsFix{Annotated: true}
		}
	}
	if wantRollback && !rolledBack {
		if rollbackReason != "" {
			return rollbackCorrection(rollbackReason), &claimsFix{Reason: rollbackReason}
		}
		switch {
		case !runHasDev && sessRolledBack && citesRolledBackState(content):
			// Pure state citation backed by the session ledger: keep it.
		case !runHasDev && sessRolledBack:
			// The rollback is real but belongs to an earlier turn: say what
			// this run did instead of confirming a rollback it never made.
			return rollbackCorrection(rollbackThisRun), &claimsFix{Reason: rollbackThisRun}
		case !applied && !sessApplied:
			return content + "\n\n" + rollbackGuardNote, &claimsFix{Annotated: true}
		default:
			return rollbackCorrection(rollbackStateApplied), &claimsFix{Reason: rollbackStateApplied}
		}
	}
	return content, nil
}

// citesAppliedState reports whether every apply claim in the answer is a
// citation of a change the session ledger already confirmed. The answer is
// split into sentences so a citation cannot shelter a new claim in the same
// message: "ya esta aplicado" is a citation, "he aplicado el campo X" is not.
func citesAppliedState(content string) bool {
	return claimsAreCitations(content, claimsApplication, applyStateCitationPatterns)
}

// citesRolledBackState is the rollback counterpart of citesAppliedState.
func citesRolledBackState(content string) bool {
	return claimsAreCitations(content, claimsRollback, rollbackStateCitationPatterns)
}

// claimsAreCitations walks the answer sentence by sentence and reports whether
// it holds at least one claim and every sentence that claims something also
// cites the state the ledger already holds.
func claimsAreCitations(
	content string,
	claims func(string) bool,
	citations []*regexp.Regexp,
) bool {
	claimed := false
	for _, sentence := range splitSentences(content) {
		if !claims(sentence) {
			continue
		}
		claimed = true
		cited := false
		for _, citation := range citations {
			if citation.MatchString(sentence) {
				cited = true
				break
			}
		}
		if !cited {
			return false
		}
	}
	return claimed
}

// splitSentences cuts an answer on sentence and line boundaries so each claim
// is judged with the words around it, not with the whole message.
func splitSentences(content string) []string {
	return strings.FieldsFunc(content, func(r rune) bool {
		switch r {
		case '.', '!', '?', ';', '\n':
			return true
		}
		return false
	})
}

// guardFinalClaims runs the guard on the answer about to be delivered and
// logs every correction.
func (al *AgentLoop) guardFinalClaims(
	agent *AgentInstance,
	opts processOptions,
	content string,
	outcomes []toolOutcome,
) string {
	if !al.claimsGuardEnabled() {
		return content
	}
	// The session history carries the ledger states confirmed in earlier
	// turns; a state citation this run did not produce must not be rewritten
	// into a contradiction of what the ledger really holds.
	var history []providers.Message
	if agent != nil && agent.Sessions != nil {
		history = agent.Sessions.GetHistory(opts.SessionKey)
	}
	guarded, fix := applyClaimsGuardWithHistory(content, outcomes, history)
	if fix == nil {
		return content
	}
	fields := map[string]any{
		"agent_id":       agent.ID,
		"session_key":    opts.SessionKey,
		"channel":        opts.Channel,
		"annotated":      fix.Annotated,
		"original_chars": len(content),
		"guarded_chars":  len(guarded),
	}
	if fix.Reason != "" {
		fields["reason"] = fix.Reason
	}
	logger.WarnCF("agent", "claims guard corrected the final answer", fields)
	return guarded
}

// claimsGuardEnabled reports the effective tools.claims.guard value. The guard
// is on unless the operator disables it explicitly.
func (al *AgentLoop) claimsGuardEnabled() bool {
	if al == nil || al.cfg == nil {
		return true
	}
	return al.cfg.Tools.Claims.Enabled()
}

// claimsRollback reports whether the answer asserts that a change was rolled
// back and is not already a denial. Same denial-wins rule as claimsApplication.
func claimsRollback(content string) bool {
	text := strings.ToLower(content)
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, denial := range rollbackDenialPatterns {
		if denial.MatchString(text) {
			return false
		}
	}
	for _, claim := range rollbackClaimPatterns {
		if claim.MatchString(text) {
			return true
		}
	}
	return false
}

// claimsApplication reports whether the answer asserts that a change was made
// and is not already a denial.
func claimsApplication(content string) bool {
	text := strings.ToLower(content)
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, denial := range denialPatterns {
		if denial.MatchString(text) {
			return false
		}
	}
	for _, claim := range claimPatterns {
		if claim.MatchString(text) {
			return true
		}
	}
	return false
}

// devRunApplied reports whether any dev tool in the run applied a change and,
// when no change was applied, the last error a dev tool returned.
func devRunApplied(outcomes []toolOutcome) (applied bool, reason string) {
	for _, out := range outcomes {
		if !isDevToolName(out.Name) {
			continue
		}
		if out.IsError {
			if text := condenseReason(out.Content); text != "" {
				// Later errors win: the last rejection is the one that
				// explains why nothing landed.
				reason = text
			}
			continue
		}
		if payloadMarksApplied(out.Content) {
			applied = true
		}
	}
	return applied, reason
}

// devRunRolledBack reports whether the ledger confirmed a rollback in the run
// and, when it did not, the last error a dev tool returned. The confirmation
// is the rolled_back status the ledger writes back (dev_rollback returns it
// directly; dev_apply_change echoes it when the change was already rolled
// back), so the answer is built from the ledger result, never from the model.
func devRunRolledBack(outcomes []toolOutcome) (rolledBack bool, reason string) {
	for _, out := range outcomes {
		if !isDevToolName(out.Name) {
			continue
		}
		if out.IsError {
			if text := condenseReason(out.Content); text != "" {
				reason = text
			}
			continue
		}
		if payloadMarksRolledBack(out.Content) {
			rolledBack = true
		}
	}
	return rolledBack, reason
}

// devRunHasActivity reports whether any dev tool ran in the run, success or
// failure. It separates "the run touched the ledger" from "this turn only
// cited the session state".
func devRunHasActivity(outcomes []toolOutcome) bool {
	for _, out := range outcomes {
		if isDevToolName(out.Name) {
			return true
		}
	}
	return false
}

// ledgerStateFromHistory reads the confirmed ledger states out of the
// session history. Only tool results count — they are the ledger's own
// words, not the model's — and the markers are the ones the dev tools write
// back: the JSON status of dev_apply_change and dev_rollback (matched
// space-free so MarshalIndent does not matter) and the text form of dev_diff.
func ledgerStateFromHistory(history []providers.Message) (applied, rolledBack bool) {
	for _, msg := range history {
		if msg.Role != "tool" || msg.Content == "" {
			continue
		}
		compact := strings.ReplaceAll(msg.Content, " ", "")
		if strings.Contains(compact, `"status":"applied"`) || strings.Contains(compact, "status=applied") {
			applied = true
		}
		if strings.Contains(compact, `"status":"rolled_back"`) || strings.Contains(compact, "status=rolled_back") {
			rolledBack = true
		}
	}
	return applied, rolledBack
}

func isDevToolName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "dev_")
}

// payloadMarksApplied looks for an application marker in a dev tool payload.
// dev_apply_change returns status "applied"; dev_view and the other builders
// return applied true when they propose and apply in one call. The scan is
// recursive because the marker sits at the top level in some payloads and
// inside the change detail in others.
func payloadMarksApplied(content string) bool {
	var payload any
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		return false
	}
	return jsonMarksApplied(payload)
}

// payloadMarksRolledBack looks for the ledger's rolled_back marker in a dev
// tool payload. Same recursive scan as payloadMarksApplied: dev_rollback
// returns the status at top level, dev_apply_change echoes it inside detail.
func payloadMarksRolledBack(content string) bool {
	var payload any
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		return false
	}
	return jsonMarksRolledBack(payload)
}

func jsonMarksRolledBack(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		if status, ok := v["status"].(string); ok && strings.EqualFold(status, "rolled_back") {
			return true
		}
		for _, nested := range v {
			if jsonMarksRolledBack(nested) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if jsonMarksRolledBack(item) {
				return true
			}
		}
	}
	return false
}

func jsonMarksApplied(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		if applied, ok := v["applied"].(bool); ok && applied {
			return true
		}
		if status, ok := v["status"].(string); ok && strings.EqualFold(status, "applied") {
			return true
		}
		for _, nested := range v {
			if jsonMarksApplied(nested) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if jsonMarksApplied(item) {
				return true
			}
		}
	}
	return false
}

// claimsCorrection builds the replacement message. It states plainly that
// nothing was applied and why, using the tool error as the reason.
func claimsCorrection(reason string) string {
	return fmt.Sprintf(
		"No se ha aplicado ningun cambio.\nMotivo: %s\nSi quieres, lo preparo otra vez y lo aplico cuando pase la validacion.",
		reason,
	)
}

// rollbackCorrection builds the replacement message for an unconfirmed
// rollback: it states plainly that nothing was reverted and why, using the
// ledger error as the reason. Same shape as claimsCorrection so the two
// truths read the same in the chatter.
func rollbackCorrection(reason string) string {
	return fmt.Sprintf(
		"No se ha revertido ningun cambio.\nMotivo: %s\nSi quieres, lo intento otra vez cuando el cambio este en estado reversible.",
		reason,
	)
}

// condenseReason flattens a tool error into one readable line and caps it.
func condenseReason(text string) string {
	fields := strings.Fields(text)
	reason := strings.Join(fields, " ")
	runes := []rune(reason)
	if len(runes) > maxReasonRunes {
		reason = strings.TrimSpace(string(runes[:maxReasonRunes])) + "..."
	}
	return reason
}
