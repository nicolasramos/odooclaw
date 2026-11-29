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
)

// The claims guard enforces one product rule: the bot never tells the user it
// created, applied or installed something unless a tool in the same run really
// did. Small local models answer confidently after a rejection ("I've created
// a new view sale.order_pending") while the ledger holds nothing, so the final
// answer is checked against the run's tool outcomes before delivery.

// claimsGuardNote closes a message that claims work the run never did and
// offers no tool error to explain why.
const claimsGuardNote = "Nota: no se ha aplicado ningun cambio; el motor rechazo la peticion."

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
)

// applyClaimsGuard checks a final answer against the run's tool outcomes.
// It returns the content unchanged when the run applied a change, when the
// answer claims nothing, or when the answer already says nothing was applied.
// Otherwise it returns a truthful replacement (last tool error as the reason)
// or the original answer with the closing note.
func applyClaimsGuard(content string, outcomes []toolOutcome) (string, *claimsFix) {
	if !claimsApplication(content) {
		return content, nil
	}
	applied, reason := devRunApplied(outcomes)
	if applied {
		return content, nil
	}
	if reason == "" {
		return content + "\n\n" + claimsGuardNote, &claimsFix{Annotated: true}
	}
	return claimsCorrection(reason), &claimsFix{Reason: reason}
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
	guarded, fix := applyClaimsGuard(content, outcomes)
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
