// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"regexp"
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// CompactedState is the structured state kept when a history is trimmed
// (NRA-6014 criterion 3): instead of dropping old turns wholesale, the
// agreements reached, the record ids mentioned and the pending changes are
// extracted and preserved.
type CompactedState struct {
	Agreements []string `json:"agreements,omitempty"`
	IDs        []string `json:"ids,omitempty"`
	Pending    []string `json:"pending,omitempty"`
}

// Caps keep the compacted state small enough to inject into every prompt
// without eating the context window.
const (
	maxAgreements = 20
	maxIDs        = 50
	maxPending    = 20
)

// odooRef matches Odoo record references such as "res.partner/42" or
// "sale.order/7" that appear in conversation about documents.
var odooRef = regexp.MustCompile(`(?i)\b[a-z][a-z0-9_]*(?:\.[a-z0-9_]+)*/\d+\b`)

// ExtractDocument returns the first Odoo record reference ("model/id") found
// in the text, lowercased, or "" when there is none. Used to derive the active
// document of a session from the conversation itself.
func ExtractDocument(text string) string {
	if m := odooRef.FindString(text); m != "" {
		return strings.ToLower(m)
	}
	return ""
}

// agreementMarkers are the phrases that mark a message as an agreement or a
// confirmed decision between user and agent.
var agreementMarkers = []string{"de acuerdo", "acordamos", "quedamos en", "confirmado", "perfecto, "}

// pendingMarkers mark a message as carrying a change still to be applied.
var pendingMarkers = []string{"pendiente", "por confirmar", "falta confirmar", "to do", "tareas pendientes"}

// Compact extracts the structured state (agreements, ids, pending changes)
// from a slice of messages about to be dropped. It returns nil when there is
// nothing structured to keep, so callers can skip persisting empty state.
// The extraction is deterministic: no LLM call, no heuristics beyond the
// marker lists, so a trimmed history always yields the same state.
func Compact(messages []providers.Message) *CompactedState {
	if len(messages) == 0 {
		return nil
	}
	state := &CompactedState{}
	seenIDs := map[string]bool{}

	for _, msg := range messages {
		text := strings.TrimSpace(msg.Content)
		if text == "" {
			continue
		}
		lower := strings.ToLower(text)

		for _, marker := range agreementMarkers {
			if strings.Contains(lower, marker) {
				if len(state.Agreements) < maxAgreements {
					state.Agreements = append(state.Agreements, trimForState(text))
				}
				break
			}
		}
		for _, marker := range pendingMarkers {
			if strings.Contains(lower, marker) {
				if len(state.Pending) < maxPending {
					state.Pending = append(state.Pending, trimForState(text))
				}
				break
			}
		}
		for _, ref := range odooRef.FindAllString(text, -1) {
			normalized := strings.ToLower(ref)
			if !seenIDs[normalized] && len(state.IDs) < maxIDs {
				seenIDs[normalized] = true
				state.IDs = append(state.IDs, normalized)
			}
		}
	}

	if len(state.Agreements) == 0 && len(state.IDs) == 0 && len(state.Pending) == 0 {
		return nil
	}
	return state
}

// trimForState keeps a single line, capped so one long message cannot bloat
// the compacted state.
func trimForState(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const maxLen = 200
	if len(s) > maxLen {
		s = s[:maxLen] + "…"
	}
	return strings.TrimSpace(s)
}
