// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/providers"
	_ "modernc.org/sqlite"
)

// Record is the inspectable session entity (NRA-6014). Unlike the raw
// conversation history kept by SessionManager, a Record is the business
// identity of a session: who owns it, which document it works on, which
// channel last touched it, and what was proposed and applied. It is
// persisted in SQLite so a gateway restart never loses or duplicates it.
type Record struct {
	ID             string          `json:"id"`
	UserID         string          `json:"user_id"`
	Workspace      string          `json:"workspace"`
	Channel        string          `json:"channel"`
	Document       string          `json:"document,omitempty"`
	Subject        string          `json:"subject"`
	State          string          `json:"state"`
	LastMessage    string          `json:"last_message,omitempty"`
	SkillsProposed []string        `json:"skills_proposed,omitempty"`
	ChangesApplied []string        `json:"changes_applied,omitempty"`
	SessionKey     string          `json:"session_key,omitempty"`
	Compacted      *CompactedState `json:"compacted,omitempty"`
	Created        time.Time       `json:"created"`
	Updated        time.Time       `json:"updated"`
}

// TouchUpdate carries partial updates for a session. Zero strings leave the
// stored value untouched; nil slices leave the stored lists untouched.
type TouchUpdate struct {
	Channel        string
	LastMessage    string
	Document       string
	Subject        string
	SessionKey     string
	SkillsProposed []string
	ChangesApplied []string
}

// Registry persists session records in SQLite. The identity of a session is
// user + workspace + document — never the channel — so the same topic resumed
// from chatter or Telegram lands on the same record.
type Registry struct {
	db *sql.DB
}

// OpenRegistry opens (creating if needed) the SQLite registry at path.
func OpenRegistry(path string) (*Registry, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create session registry dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open session registry: %w", err)
	}
	// SQLite serializes writes anyway; a single connection avoids SQLITE_BUSY
	// races between concurrent readers/writers in-process.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init session registry schema: %w", err)
	}
	return &Registry{db: db}, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS session_records (
	id                TEXT PRIMARY KEY,
	user_id           TEXT NOT NULL,
	workspace         TEXT NOT NULL,
	channel           TEXT NOT NULL DEFAULT '',
	document          TEXT NOT NULL DEFAULT '',
	subject           TEXT NOT NULL DEFAULT '',
	state             TEXT NOT NULL DEFAULT 'active',
	last_message      TEXT NOT NULL DEFAULT '',
	skills_proposed   TEXT NOT NULL DEFAULT '[]',
	changes_applied   TEXT NOT NULL DEFAULT '[]',
	session_key       TEXT NOT NULL DEFAULT '',
	compacted         TEXT NOT NULL DEFAULT '',
	created           TEXT NOT NULL,
	updated           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_records_owner
	ON session_records (user_id, workspace);
CREATE INDEX IF NOT EXISTS idx_session_records_key
	ON session_records (session_key);
`

// SessionID derives the stable identity of a session from user + workspace +
// document. The channel is deliberately absent: switching channels must not
// fork the session. An empty document falls back to the subject so a topic
// without a concrete record still has a stable id.
func SessionID(userID, workspace, document, subject string) string {
	key := strings.ToLower(strings.TrimSpace(userID)) + "\x00" +
		strings.TrimSpace(workspace) + "\x00" +
		strings.ToLower(strings.TrimSpace(document))
	if strings.TrimSpace(document) == "" {
		key += "\x00" + strings.ToLower(strings.TrimSpace(subject))
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// ResolveOrCreate returns the session for user + workspace + document,
// creating it on first use. Repeated calls with the same identity return the
// same record and never duplicate it, even across process restarts.
func (r *Registry) ResolveOrCreate(userID, workspace, channel, document, subject string) (*Record, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("session registry: user id is required")
	}
	if strings.TrimSpace(workspace) == "" {
		return nil, fmt.Errorf("session registry: workspace is required")
	}
	id := SessionID(userID, workspace, document, subject)
	now := time.Now().UTC()

	var existing bool
	err := r.db.QueryRow(
		`SELECT 1 FROM session_records WHERE id = ?`, id,
	).Scan(&existing)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("session registry lookup: %w", err)
	}
	if err == sql.ErrNoRows {
		if _, err := r.db.Exec(
			`INSERT INTO session_records
				(id, user_id, workspace, channel, document, subject, state, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?)`,
			id, userID, workspace, channel, document, subject,
			now.Format(time.RFC3339), now.Format(time.RFC3339),
		); err != nil {
			return nil, fmt.Errorf("session registry insert: %w", err)
		}
	} else {
		// Resume: the channel follows the latest message; the subject is
		// refreshed when the caller supplies one.
		if _, err := r.db.Exec(
			`UPDATE session_records
			    SET channel = COALESCE(NULLIF(?, ''), channel),
			        subject = COALESCE(NULLIF(?, ''), subject),
			        updated = ?
			  WHERE id = ?`,
			channel, subject, now.Format(time.RFC3339), id,
		); err != nil {
			return nil, fmt.Errorf("session registry resume: %w", err)
		}
	}
	return r.Get(id)
}

// Touch applies a partial update to a session record.
func (r *Registry) Touch(id string, upd TouchUpdate) error {
	rec, err := r.Get(id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("session registry: unknown session %q", id)
	}
	if upd.Channel != "" {
		rec.Channel = upd.Channel
	}
	if upd.LastMessage != "" {
		rec.LastMessage = upd.LastMessage
	}
	if upd.Document != "" {
		rec.Document = upd.Document
	}
	if upd.Subject != "" {
		rec.Subject = upd.Subject
	}
	if upd.SessionKey != "" {
		rec.SessionKey = upd.SessionKey
	}
	if upd.SkillsProposed != nil {
		rec.SkillsProposed = upd.SkillsProposed
	}
	if upd.ChangesApplied != nil {
		rec.ChangesApplied = upd.ChangesApplied
	}
	rec.Updated = time.Now().UTC()
	return r.put(rec)
}

// CompactBySessionKey preserves the structured state extracted from a
// history that is about to be trimmed (NRA-6014 criterion 3): agreements,
// ids and pending changes survive the trim on the record whose runtime
// session key matches. Unknown keys are a silent no-op: the registry is an
// index, and messages from unindexed sessions must not fail summarization.
func (r *Registry) CompactBySessionKey(sessionKey string, dropped []providers.Message) error {
	if strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	state := Compact(dropped)
	if state == nil {
		return nil
	}
	rows, err := r.db.Query(
		`SELECT id FROM session_records WHERE session_key = ?`, sessionKey,
	)
	if err != nil {
		return fmt.Errorf("session registry compact lookup: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("session registry compact rows: %w", err)
	}
	for _, id := range ids {
		rec, err := r.Get(id)
		if err != nil || rec == nil {
			continue
		}
		rec.Compacted = state
		rec.Updated = time.Now().UTC()
		if err := r.put(rec); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) put(rec *Record) error {
	skills, err := json.Marshal(rec.SkillsProposed)
	if err != nil {
		return err
	}
	changes, err := json.Marshal(rec.ChangesApplied)
	if err != nil {
		return err
	}
	compacted := ""
	if rec.Compacted != nil {
		data, err := json.Marshal(rec.Compacted)
		if err != nil {
			return err
		}
		compacted = string(data)
	}
	_, err = r.db.Exec(
		`UPDATE session_records
		    SET channel=?, document=?, subject=?, state=?, last_message=?,
		        skills_proposed=?, changes_applied=?, session_key=?, compacted=?, updated=?
		  WHERE id=?`,
		rec.Channel, rec.Document, rec.Subject, rec.State, rec.LastMessage,
		string(skills), string(changes), rec.SessionKey, compacted,
		rec.Updated.Format(time.RFC3339), rec.ID,
	)
	if err != nil {
		return fmt.Errorf("session registry update: %w", err)
	}
	return nil
}

// Get returns the record with the given id, or nil when it does not exist.
func (r *Registry) Get(id string) (*Record, error) {
	row := r.db.QueryRow(
		`SELECT id, user_id, workspace, channel, document, subject, state,
		        last_message, skills_proposed, changes_applied, session_key,
		        compacted, created, updated
		   FROM session_records WHERE id = ?`, id,
	)
	return scanRecord(row)
}

// Filter narrows a session listing. An empty field matches every value, so the
// zero Filter lists the whole registry. Callers that need strict isolation
// (the default `list` behaviour before NRA-6014 review) still pass both.
type Filter struct {
	UserID    string
	Workspace string
}

// ListFiltered returns the sessions matching filter, most recently updated
// first. Empty filter fields are treated as wildcards: an operator inspecting
// an install needs to see sessions whatever sender id the channel supplied.
func (r *Registry) ListFiltered(f Filter) ([]Record, error) {
	query := `SELECT id, user_id, workspace, channel, document, subject, state,
	                 last_message, skills_proposed, changes_applied, session_key,
	                 compacted, created, updated
	            FROM session_records`
	var (
		clauses []string
		args    []any
	)
	if strings.TrimSpace(f.UserID) != "" {
		clauses = append(clauses, "user_id = ?")
		args = append(args, f.UserID)
	}
	if strings.TrimSpace(f.Workspace) != "" {
		clauses = append(clauses, "workspace = ?")
		args = append(args, f.Workspace)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY updated DESC"

	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("session registry list: %w", err)
	}
	defer rows.Close()

	var out []Record
	for rows.Next() {
		rec, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			continue
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// List returns the sessions owned by user + workspace, most recently
// updated first. A user never sees another user's sessions and a workspace
// never sees another workspace's.
func (r *Registry) List(userID, workspace string) ([]Record, error) {
	return r.ListFiltered(Filter{UserID: userID, Workspace: workspace})
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRecord(row rowScanner) (*Record, error) {
	var (
		rec       Record
		skills    string
		changes   string
		compacted string
		created   string
		updated   string
	)
	err := row.Scan(
		&rec.ID, &rec.UserID, &rec.Workspace, &rec.Channel, &rec.Document,
		&rec.Subject, &rec.State, &rec.LastMessage, &skills, &changes,
		&rec.SessionKey, &compacted, &created, &updated,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session registry scan: %w", err)
	}
	_ = json.Unmarshal([]byte(skills), &rec.SkillsProposed)
	_ = json.Unmarshal([]byte(changes), &rec.ChangesApplied)
	if compacted != "" {
		var state CompactedState
		if err := json.Unmarshal([]byte(compacted), &state); err == nil {
			rec.Compacted = &state
		}
	}
	rec.Created, _ = time.Parse(time.RFC3339, created)
	rec.Updated, _ = time.Parse(time.RFC3339, updated)
	return &rec, nil
}

// Close releases the underlying database handle.
func (r *Registry) Close() error {
	if r.db == nil {
		return nil
	}
	return r.db.Close()
}
