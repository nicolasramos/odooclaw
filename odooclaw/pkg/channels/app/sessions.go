package app

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/agent"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// sessionJSON is the serialised session record exposed by the API. The
// session_key is deliberately omitted (§5.3).
type sessionJSON struct {
	ID          string `json:"id"`
	Subject     string `json:"subject"`
	Channel     string `json:"channel"`
	Document    string `json:"document,omitempty"`
	State       string `json:"state"`
	LastMessage string `json:"last_message,omitempty"`
	Created     string `json:"created"`
	Updated     string `json:"updated"`
}

func toSessionJSON(rec *session.Record) sessionJSON {
	return sessionJSON{
		ID:          rec.ID,
		Subject:     rec.Subject,
		Channel:     rec.Channel,
		Document:    rec.Document,
		State:       rec.State,
		LastMessage: rec.LastMessage,
		Created:     rec.Created.UTC().Format(time.RFC3339),
		Updated:     rec.Updated.UTC().Format(time.RFC3339),
	}
}

// sessionDetailJSON extends the list shape with the fields the app shows
// on a single session (§5.4).
type sessionDetailJSON struct {
	sessionJSON
	SkillsProposed []string                `json:"skills_proposed,omitempty"`
	ChangesApplied []string                `json:"changes_applied,omitempty"`
	Compacted      *session.CompactedState `json:"compacted,omitempty"`
}

// handleListSessions serves GET /app/sessions (§5.2).
func (c *Channel) handleListSessions(w http.ResponseWriter, r *http.Request, claims *tokenClaims) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			writeError(w, http.StatusBadRequest, codeInvalidRequest, "limit must be between 1 and 200")
			return
		}
		limit = n
	}

	reg := c.reader.Registry()
	if reg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []sessionJSON{}})
		return
	}
	records, err := reg.ListFiltered(session.Filter{UserID: claims.Subject, Workspace: c.reader.Workspace()})
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return
	}
	if len(records) > limit {
		records = records[:limit]
	}
	out := make([]sessionJSON, 0, len(records))
	for i := range records {
		out = append(out, toSessionJSON(&records[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// documentPattern validates an Odoo record reference (§5.3), same shape as
// session.ExtractDocument.
var documentPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*/\d+$`)

// handleCreateSession serves POST /app/sessions (§5.3).
func (c *Channel) handleCreateSession(w http.ResponseWriter, r *http.Request, claims *tokenClaims) {
	var body struct {
		Document string `json:"document"`
		Subject  string `json:"subject"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if bodyTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalidRequest, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid JSON body")
		return
	}

	document := strings.TrimSpace(body.Document)
	subject := strings.TrimSpace(body.Subject)

	if document == "" && subject == "" {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "document or subject is required")
		return
	}
	if document != "" {
		document = strings.ToLower(document)
		if !documentPattern.MatchString(document) {
			writeError(w, http.StatusBadRequest, codeInvalidRequest, "document must be a model/id reference")
			return
		}
	}
	if subject != "" && runeLen(subject) > 200 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "subject must be at most 200 characters")
		return
	}

	reg := c.reader.Registry()
	if reg == nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "session registry unavailable")
		return
	}
	rec, err := reg.ResolveOrCreate(claims.Subject, c.reader.Workspace(), "app", document, subject)
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": toSessionJSON(rec)})
}

// handleSessionSubroutes dispatches /app/sessions/{id}/... .
func (c *Channel) handleSessionSubroutes(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rest string) {
	// rest is "{id}" or "{id}/{sub}" or "{id}/{sub}/{jobID}".
	parts := strings.SplitN(rest, "/", 3)
	id := parts[0]
	sub := ""
	jobID := ""
	if len(parts) > 1 {
		sub = parts[1]
	}
	if len(parts) > 2 {
		jobID = parts[2]
	}

	// Isolation: a session of another user (or a malformed id) is 404,
	// never 403 — the API does not distinguish "not yours" from "not here".
	rec, ok := c.ownSession(w, claims, id)
	if !ok {
		return
	}

	switch {
	case sub == "" && r.Method == http.MethodGet:
		c.handleGetSession(w, r, claims, rec)
	case sub == "message" && r.Method == http.MethodPost:
		c.handleMessage(w, r, claims, rec)
	case sub == "artifacts" && r.Method == http.MethodGet:
		c.handleArtifacts(w, r, claims, rec)
	case sub == "jobs" && r.Method == http.MethodGet:
		c.handleListJobs(w, r, claims, rec)
	case sub == "jobs" && r.Method == http.MethodPost:
		c.handleCreateJob(w, r, claims, rec)
	case sub == "jobs" && jobID != "" && r.Method == http.MethodPatch:
		c.handlePatchJob(w, r, claims, rec, jobID)
	case sub == "jobs" || sub == "message" || sub == "artifacts":
		// The subroute exists, the method does not (§5.1: 405 with Allow).
		// The Allow list is per-subroute (WARNING 5): a blanket "GET, POST"
		// would advertise methods the route does not accept.
		w.Header().Set("Allow", allowFor(sub, jobID != ""))
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
	case sub == "":
		// GET /app/sessions/{id} exists; any other method is 405 (§5.1).
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
	default:
		// An unknown subroute under a valid session is a 404. The code is
		// invalid_request, not session_not_found: the session WAS found, the
		// sub-path does not exist (NIT).
		writeError(w, http.StatusNotFound, codeInvalidRequest, "not found")
	}
}

// allowFor returns the Allow header value for a subroute that exists but was
// called with a method it does not accept (WARNING 5).
func allowFor(sub string, hasJobID bool) string {
	switch sub {
	case "message":
		return "POST"
	case "artifacts":
		return "GET"
	case "jobs":
		if hasJobID {
			return "PATCH"
		}
		return "GET, POST"
	default:
		return ""
	}
}

// ownSession resolves the session id against the token's user. Returns
// false (having written the 404) when the session is not the user's.
func (c *Channel) ownSession(w http.ResponseWriter, claims *tokenClaims, id string) (*session.Record, bool) {
	reg := c.reader.Registry()
	if reg == nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "session registry unavailable")
		return nil, false
	}
	rec, err := reg.Get(id)
	if err != nil || rec == nil {
		writeError(w, http.StatusNotFound, codeSessionNotFound, "session not found")
		return nil, false
	}
	if rec.UserID != claims.Subject || rec.Workspace != c.reader.Workspace() {
		writeError(w, http.StatusNotFound, codeSessionNotFound, "session not found")
		return nil, false
	}
	return rec, true
}

// handleGetSession serves GET /app/sessions/{id} with the transcript (§5.4).
func (c *Channel) handleGetSession(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rec *session.Record) {
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			writeError(w, http.StatusBadRequest, codeInvalidRequest, "limit must be between 1 and 500")
			return
		}
		limit = n
	}

	transcript := c.reader.History(rec.SessionKey, limit)
	detail := sessionDetailJSON{
		sessionJSON:    toSessionJSON(rec),
		SkillsProposed: rec.SkillsProposed,
		ChangesApplied: rec.ChangesApplied,
		Compacted:      rec.Compacted,
	}
	if transcript == nil {
		transcript = []agent.HistoryMessage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session":    detail,
		"transcript": transcript,
	})
}
