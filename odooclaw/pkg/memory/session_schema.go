// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SessionMemory is the structured per-session memory (NRA-511 / NG AGENTE 3).
// Unlike raw conversation history, it captures the business state of the
// session: which partner/document/module is being worked on and which
// actions are pending confirmation. It is persisted as JSON per session key
// under <memoryDir>/session/<session_key>.json.
type SessionMemory struct {
	Key             string           `json:"key"`
	Channel         string           `json:"channel,omitempty"`
	ChatID          string           `json:"chat_id,omitempty"`
	SenderID        string           `json:"sender_id,omitempty"`
	CurrentCompany  int              `json:"current_company,omitempty"`
	CurrentPartner  int              `json:"current_partner,omitempty"`
	CurrentDocument *DocumentContext `json:"current_document,omitempty"`
	CurrentModule   string           `json:"current_module,omitempty"`
	PendingConfirm  []PendingAction  `json:"pending_confirmation,omitempty"`
	LastActivity    time.Time        `json:"last_activity"`
	MessageCount    int              `json:"message_count"`

	// Closed is set when the session is closed: the close summary (what was
	// agreed, the ids touched and the procedure followed) plus the promotion
	// outcome. It is the bridge between a finished session and a learned skill.
	Closed *SessionClose `json:"closed,omitempty"`

	// PendingBatch accumulates the changes proposed in this session that are
	// waiting to be applied as one batch. LastBatch points at the batch the
	// session applied last, so a rollback survives the run without asking the
	// model to carry ids across turns. FailedAttempts remembers the modules
	// that broke the registry, so the next attempt is refused before it
	// reaches Odoo. All three are optional: a session file written before
	// NRA-6016 loads unchanged.
	PendingBatch   []PendingChange `json:"pending_batch,omitempty"`
	LastBatch      *BatchRef       `json:"last_batch,omitempty"`
	FailedAttempts []FailedAttempt `json:"failed_attempts,omitempty"`
}

// PendingChange is one change waiting in the session's batch, in the order
// the agent proposed it. The ledger keeps the payload; the session only needs
// enough to show the pending batch and to detect a repeated proposal.
type PendingChange struct {
	ChangeID  int       `json:"change_id"`
	Reference string    `json:"reference,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Target    string    `json:"target,omitempty"`
	AddedAt   time.Time `json:"added_at"`
}

// BatchRef points at a batch in the ledger: the id the rollback call needs
// and the state the session last saw.
type BatchRef struct {
	BatchID   int       `json:"batch_id"`
	Reference string    `json:"reference,omitempty"`
	Status    string    `json:"status,omitempty"`
	At        time.Time `json:"at"`
}

// FailedAttempt is a module apply that broke the registry, kept structured
// so the session can refuse the same attempt without paying Odoo again.
type FailedAttempt struct {
	Module     string    `json:"module"`
	Model      string    `json:"model,omitempty"`
	Dependency string    `json:"dependency,omitempty"`
	Message    string    `json:"message,omitempty"`
	Reference  string    `json:"reference,omitempty"`
	At         time.Time `json:"at"`
}

// DocumentContext identifies the record currently being processed.
type DocumentContext struct {
	Model  string `json:"model"`
	ResID  int    `json:"res_id"`
	Action string `json:"action"` // review, create, edit, confirm
}

// PendingAction is a tool call awaiting explicit user confirmation.
type PendingAction struct {
	Tool   string         `json:"tool"`
	Args   map[string]any `json:"args,omitempty"`
	Reason string         `json:"reason,omitempty"`
}

// MinPromotionProcedureSteps is how many ordered steps a session has to
// document before its procedure counts as repeatable. One ad-hoc note is not
// a procedure; a run that can be repeated is a sequence of steps.
const MinPromotionProcedureSteps = 2

// SessionClose is the close record of one finished session: what was agreed,
// which ids were touched and the procedure that was followed. It is the bridge
// between a session that ended and a skill that has not been written yet — the
// promotion reads the procedure out of this record, so a session that never
// documented one cannot invent a skill.
type SessionClose struct {
	Key        string   `json:"key,omitempty"`
	Subject    string   `json:"subject"`
	Agreements []string `json:"agreements,omitempty"`
	IDs        []string `json:"ids,omitempty"`
	Procedure  []string `json:"procedure,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	Promotion  string   `json:"promotion,omitempty"`
	ClosedAt   int64    `json:"closed_at,omitempty"`
}

// RepeatableProcedure reports whether the close documented a procedure that can
// be run again: ordered, non-empty steps. Detection stays deterministic on
// purpose — a local model decides the content of the record, the rule below
// only decides whether that content is a procedure at all.
func (c SessionClose) RepeatableProcedure() bool {
	return len(cleanList(c.Procedure)) >= MinPromotionProcedureSteps
}

// BuildSummary renders the close summary that is stored with the session and
// reused as the body of a promoted skill.
func (c SessionClose) BuildSummary() string {
	var b strings.Builder
	subject := strings.TrimSpace(c.Subject)
	if subject == "" {
		subject = "(no subject recorded)"
	}
	fmt.Fprintf(&b, "Session close — %s", subject)

	b.WriteString("\n\nAgreed:\n")
	writeBullets(&b, c.Agreements)

	b.WriteString("\nIds touched:\n")
	writeBullets(&b, c.IDs)

	b.WriteString("\nProcedure:\n")
	steps := cleanList(c.Procedure)
	if len(steps) == 0 {
		b.WriteString("- none recorded")
	} else {
		for i, step := range steps {
			fmt.Fprintf(&b, "%d. %s\n", i+1, step)
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

// cleanList trims every entry and drops the empty ones, keeping the order.
func cleanList(values []string) []string {
	cleaned := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return cleaned
}

func writeBullets(b *strings.Builder, values []string) {
	cleaned := cleanList(values)
	if len(cleaned) == 0 {
		b.WriteString("- none recorded")
		return
	}
	for _, value := range cleaned {
		fmt.Fprintf(b, "- %s\n", value)
	}
}

// SessionMemoryStore persists SessionMemory per session key.
type SessionMemoryStore struct {
	dir string
}

// NewSessionMemoryStore creates the store under <memoryDir>/session.
func NewSessionMemoryStore(memoryDir string) *SessionMemoryStore {
	dir := filepath.Join(memoryDir, "session")
	os.MkdirAll(dir, 0o755)
	return &SessionMemoryStore{dir: dir}
}

func (s *SessionMemoryStore) path(key string) string {
	// Sanitize key for filesystem: channel:chatID -> channel_chatID
	safe := strings.NewReplacer(":", "_", "/", "_", " ", "_").Replace(key)
	return filepath.Join(s.dir, safe+".json")
}

// Load returns the session memory for key, or nil if none exists.
func (s *SessionMemoryStore) Load(key string) (*SessionMemory, error) {
	data, err := os.ReadFile(s.path(key))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var mem SessionMemory
	if err := json.Unmarshal(data, &mem); err != nil {
		return nil, err
	}
	return &mem, nil
}

// Save persists the session memory.
func (s *SessionMemoryStore) Save(key string, mem *SessionMemory) error {
	mem.Key = key
	mem.LastActivity = time.Now().UTC()
	data, err := json.MarshalIndent(mem, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path(key), data, 0o644)
}

// Touch increments the message counter and updates last activity.
func (s *SessionMemoryStore) Touch(key string) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}
	mem.MessageCount++
	return s.Save(key, mem)
}

// UpdateField sets a single field by name (smallest possible edit API).
// Supported: current_company, current_partner, current_module.
// current_document takes a JSON object: {"model": "...", "res_id": N, "action": "..."}
// pending_confirmation appends a PendingAction JSON object.
func (s *SessionMemoryStore) UpdateField(key, field string, value any) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}
	switch field {
	case "current_company":
		if v, ok := value.(float64); ok {
			mem.CurrentCompany = int(v)
		}
	case "current_partner":
		if v, ok := value.(float64); ok {
			mem.CurrentPartner = int(v)
		}
	case "current_module":
		mem.CurrentModule = fmt.Sprintf("%v", value)
	case "current_document":
		if v, ok := value.(map[string]any); ok {
			doc := &DocumentContext{}
			if m, ok := v["model"].(string); ok {
				doc.Model = m
			}
			if r, ok := v["res_id"].(float64); ok {
				doc.ResID = int(r)
			}
			if a, ok := v["action"].(string); ok {
				doc.Action = a
			}
			mem.CurrentDocument = doc
		}
	case "pending_confirmation":
		if v, ok := value.(map[string]any); ok {
			pa := PendingAction{}
			if t, ok := v["tool"].(string); ok {
				pa.Tool = t
			}
			if args, ok := v["args"].(map[string]any); ok {
				pa.Args = args
			}
			if r, ok := v["reason"].(string); ok {
				pa.Reason = r
			}
			mem.PendingConfirm = append(mem.PendingConfirm, pa)
		}
	default:
		return fmt.Errorf("unknown session memory field: %s", field)
	}
	return s.Save(key, mem)
}

// ClearPendingConfirmations empties the pending confirmation queue.
func (s *SessionMemoryStore) ClearPendingConfirmations(key string) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		return nil
	}
	mem.PendingConfirm = nil
	return s.Save(key, mem)
}

// CloseSession closes a session: it stores the close record with a generated
// summary and returns the stored memory. Closing is idempotent per key — the
// last close wins — because a chat can be reopened and closed again.
func (s *SessionMemoryStore) CloseSession(key string, in SessionClose) (*SessionMemory, error) {
	mem, err := s.Load(key)
	if err != nil {
		return nil, err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}

	in.Key = key
	in.Subject = strings.TrimSpace(in.Subject)
	in.Agreements = cleanList(in.Agreements)
	in.IDs = cleanList(in.IDs)
	in.Procedure = cleanList(in.Procedure)
	if strings.TrimSpace(in.Summary) == "" {
		in.Summary = in.BuildSummary()
	}
	if in.ClosedAt == 0 {
		in.ClosedAt = time.Now().UTC().Unix()
	}

	closed := in
	mem.Closed = &closed
	if err := s.Save(key, mem); err != nil {
		return nil, err
	}
	return mem, nil
}

// SetPromotionNote records what the skill promotion did with this close. It is
// written after the attempt, so a run with promotion switched off — or a failed
// attempt — still leaves a visible trace instead of a silent session.
func (s *SessionMemoryStore) SetPromotionNote(key, note string) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		return fmt.Errorf("session %q has no memory to annotate", key)
	}
	if mem.Closed == nil {
		mem.Closed = &SessionClose{}
	}
	mem.Closed.Promotion = strings.TrimSpace(note)
	return s.Save(key, mem)
}

// GetSessionSummary renders a compact prompt-injectable summary of the
// structured memory. Empty string when nothing relevant is set, so callers
// can skip injection entirely and save tokens.
func (s *SessionMemoryStore) GetSessionSummary(key string) string {
	mem, err := s.Load(key)
	if err != nil || mem == nil {
		return ""
	}
	var parts []string
	if mem.CurrentCompany > 0 {
		parts = append(parts, fmt.Sprintf("current company: %d", mem.CurrentCompany))
	}
	if mem.CurrentPartner > 0 {
		parts = append(parts, fmt.Sprintf("current partner: %d", mem.CurrentPartner))
	}
	if mem.CurrentDocument != nil && mem.CurrentDocument.Model != "" {
		parts = append(parts, fmt.Sprintf("current document: %s/%d (%s)",
			mem.CurrentDocument.Model, mem.CurrentDocument.ResID, mem.CurrentDocument.Action))
	}
	if mem.CurrentModule != "" {
		parts = append(parts, fmt.Sprintf("current module: %s", mem.CurrentModule))
	}
	for _, p := range mem.PendingConfirm {
		parts = append(parts, fmt.Sprintf("pending confirmation: %s (%s)", p.Tool, p.Reason))
	}
	if len(parts) == 0 {
		return ""
	}
	return "session: " + strings.Join(parts, "; ")
}
