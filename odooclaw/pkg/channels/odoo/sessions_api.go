package odoo

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// NRA-6602: read-only sessions API for the Odoo module, served under the
// channel webhook path:
//
//	GET <webhook>/sessions?user_id=&limit=&offset=   → list
//	GET <webhook>/sessions/<id>?user_id=&limit=      → detail + transcript
//
// Authentication is the module webhook token (X-OdooClaw-Token), like the
// /system sub-route. Unlike the chat webhook, an EMPTY configured token
// denies every request (D6): a transcript must never be open because a
// config value is blank. The read reuses the agent's registry and history
// handles injected via SetSessionSource — the SQLite file is never opened a
// second time (D7).

// Error codes of the sessions API (spec §4.1). The body is always
// {"ok": false, "error": "<code>"} and never carries session data.
const (
	sessionsErrUnauthorized        = "unauthorized"
	sessionsErrInvalidRequest      = "invalid_request"
	sessionsErrSessionNotFound     = "session_not_found"
	sessionsErrMethodNotAllowed    = "method_not_allowed"
	sessionsErrRegistryUnavailable = "registry_unavailable"
)

// List limits (spec §4.1): list limit 1-200 default 50, offset >= 0;
// transcript limit 1-500 default 200.
const (
	sessionsDefaultLimit      = 50
	sessionsMaxLimit          = 200
	sessionsDefaultTranscript = 200
	sessionsMaxTranscript     = 500
)

// sessionsWebhookPath returns the sessions-list sub-route of this channel
// (e.g. /webhook/odoo/sessions). The detail route is the subtree
// sessionsWebhookPath() + "/" so the shared mux reaches /sessions/<id>.
func (c *OdooChannel) sessionsWebhookPath() string {
	return strings.TrimSuffix(c.WebhookPath(), "/") + "/sessions"
}

// SetSessionSource wires the agent's read-only session handles (NRA-6602).
// It implements channels.SessionSourceSetter; the agent loop calls it after
// startup. Never opens a second SQLite connection (D7).
func (c *OdooChannel) SetSessionSource(src channels.OdooSessionSource) {
	c.sessionSource = src
}

// sessionsJSON is the wire shape of one session record (spec §4.1). Every
// documented key is always present; an empty document serialises as "".
type sessionsJSON struct {
	ID          string `json:"id"`
	UserID      string `json:"user_id"`
	Subject     string `json:"subject"`
	Channel     string `json:"channel"`
	Document    string `json:"document"`
	State       string `json:"state"`
	LastMessage string `json:"last_message"`
	Created     string `json:"created"`
	Updated     string `json:"updated"`
}

// sessionsDetailJSON extends the list shape with the fields the Odoo detail
// view shows on a single session; they follow the record's omitempty JSON.
type sessionsDetailJSON struct {
	sessionsJSON
	SkillsProposed []string                `json:"skills_proposed,omitempty"`
	ChangesApplied []string                `json:"changes_applied,omitempty"`
	Compacted      *session.CompactedState `json:"compacted,omitempty"`
}

// transcriptEntryJSON is one user/assistant turn of the exposed transcript.
type transcriptEntryJSON struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func toSessionsJSON(rec *session.Record) sessionsJSON {
	return sessionsJSON{
		ID:          rec.ID,
		UserID:      rec.UserID,
		Subject:     rec.Subject,
		Channel:     rec.Channel,
		Document:    rec.Document,
		State:       rec.State,
		LastMessage: rec.LastMessage,
		Created:     rec.Created.UTC().Format(time.RFC3339),
		Updated:     rec.Updated.UTC().Format(time.RFC3339),
	}
}

func toSessionsDetailJSON(rec *session.Record) sessionsDetailJSON {
	return sessionsDetailJSON{
		sessionsJSON:   toSessionsJSON(rec),
		SkillsProposed: rec.SkillsProposed,
		ChangesApplied: rec.ChangesApplied,
		Compacted:      rec.Compacted,
	}
}

func writeSessionsJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeSessionsError writes the spec error body {"ok": false, "error": code}.
func writeSessionsError(w http.ResponseWriter, status int, code string) {
	writeSessionsJSON(w, status, map[string]any{"ok": false, "error": code})
}

// serveSessionsAPI dispatches the read-only sessions routes. It is reached
// from ServeHTTP for the list path and the detail subtree; both routes are
// mounted on every gateway (D8) because they ride WebhookExtraPaths.
func (c *OdooChannel) serveSessionsAPI(w http.ResponseWriter, r *http.Request) {
	// D6: default-deny. An empty configured token rejects every request, and
	// a mismatching or missing header is rejected the same way. Checked
	// before the method so an unauthenticated POST cannot probe the routes.
	if c.config.WebhookToken == "" || r.Header.Get("X-OdooClaw-Token") != c.config.WebhookToken {
		slog.Warn("Rejected sessions API request: invalid token", "remote", r.RemoteAddr, "path", r.URL.Path)
		writeSessionsError(w, http.StatusUnauthorized, sessionsErrUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		writeSessionsError(w, http.StatusMethodNotAllowed, sessionsErrMethodNotAllowed)
		return
	}

	base := c.sessionsWebhookPath()
	if r.URL.Path == base {
		c.serveSessionsList(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, base+"/") {
		id := strings.TrimPrefix(r.URL.Path, base+"/")
		if id == "" || strings.Contains(id, "/") {
			writeSessionsError(w, http.StatusNotFound, sessionsErrSessionNotFound)
			return
		}
		c.serveSessionDetail(w, r, id)
		return
	}
	writeSessionsError(w, http.StatusNotFound, sessionsErrSessionNotFound)
}

// serveSessionsList serves GET <webhook>/sessions. An omitted user_id lists
// every session of the agent workspace (the Odoo admin case); a given one
// narrows to that user. Order is updated descending (the registry guarantees
// it). limit/offset are validated before touching the registry.
func (c *OdooChannel) serveSessionsList(w http.ResponseWriter, r *http.Request) {
	limit := sessionsDefaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > sessionsMaxLimit {
			writeSessionsError(w, http.StatusBadRequest, sessionsErrInvalidRequest)
			return
		}
		limit = n
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeSessionsError(w, http.StatusBadRequest, sessionsErrInvalidRequest)
			return
		}
		offset = n
	}

	reg := c.sessionSource.Registry
	if reg == nil {
		slog.Warn("Sessions API: registry not wired")
		writeSessionsError(w, http.StatusServiceUnavailable, sessionsErrRegistryUnavailable)
		return
	}

	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	records, err := reg.ListFiltered(session.Filter{UserID: userID, Workspace: c.sessionSource.Workspace})
	if err != nil {
		slog.Error("Sessions API: registry list failed", "error", err)
		writeSessionsError(w, http.StatusServiceUnavailable, sessionsErrRegistryUnavailable)
		return
	}

	if offset >= len(records) {
		records = nil
	} else {
		records = records[offset:]
		if len(records) > limit {
			records = records[:limit]
		}
	}

	out := make([]sessionsJSON, 0, len(records))
	for i := range records {
		out = append(out, toSessionsJSON(&records[i]))
	}
	writeSessionsJSON(w, http.StatusOK, map[string]any{"ok": true, "sessions": out})
}

// serveSessionDetail serves GET <webhook>/sessions/<id>. The user_id query
// is an ownership assertion, not a filter: when given and it does not match
// the record owner, the response is 404 without data (spec §4.1, CA4). The
// transcript holds only user/assistant turns with non-empty content, in
// chronological order, the last `limit` of them; tool messages never leave
// the gateway.
func (c *OdooChannel) serveSessionDetail(w http.ResponseWriter, r *http.Request, id string) {
	limit := sessionsDefaultTranscript
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > sessionsMaxTranscript {
			writeSessionsError(w, http.StatusBadRequest, sessionsErrInvalidRequest)
			return
		}
		limit = n
	}

	reg := c.sessionSource.Registry
	if reg == nil {
		slog.Warn("Sessions API: registry not wired")
		writeSessionsError(w, http.StatusServiceUnavailable, sessionsErrRegistryUnavailable)
		return
	}

	rec, err := reg.Get(id)
	if err != nil {
		slog.Error("Sessions API: registry get failed", "error", err, "session", id)
		writeSessionsError(w, http.StatusServiceUnavailable, sessionsErrRegistryUnavailable)
		return
	}
	if rec == nil {
		writeSessionsError(w, http.StatusNotFound, sessionsErrSessionNotFound)
		return
	}
	if userID := strings.TrimSpace(r.URL.Query().Get("user_id")); userID != "" && rec.UserID != userID {
		// Another user's session: indistinguishable from a missing one.
		writeSessionsError(w, http.StatusNotFound, sessionsErrSessionNotFound)
		return
	}

	transcript := c.readTranscript(rec.SessionKey, limit)
	writeSessionsJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"session":    toSessionsDetailJSON(rec),
		"transcript": transcript,
	})
}

// readTranscript returns the exposed conversation for a session key: only
// user/assistant messages with non-empty content, in order, the last limit
// of them. An empty (non-nil) slice when there is nothing to read, so the
// JSON always carries an array.
func (c *OdooChannel) readTranscript(sessionKey string, limit int) []transcriptEntryJSON {
	out := make([]transcriptEntryJSON, 0)
	if c.sessionSource.History == nil || sessionKey == "" {
		return out
	}
	msgs := c.sessionSource.History.GetHistory(sessionKey)
	filtered := make([]transcriptEntryJSON, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if m.Content == "" {
			continue
		}
		filtered = append(filtered, transcriptEntryJSON{Role: m.Role, Content: m.Content})
	}
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	return append(out, filtered...)
}