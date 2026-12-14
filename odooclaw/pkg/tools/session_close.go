package tools

import (
	"context"
	"fmt"
	"strings"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
)

// SkillPromoter is the session-close half of the self-improvement loop: it
// turns a close record into a proposed skill. Keeping it an interface lets the
// tool be tested without a SQLite store.
type SkillPromoter interface {
	PromoteSessionClose(c corememory.SessionClose) (corememory.PromotionResult, error)
}

// SessionCloseTool closes the current session.
//
// A close does two things, in that order: it writes the close record (what was
// agreed, which ids were touched and the procedure followed) into the
// structured session memory, and then it asks the promoter whether that
// procedure deserves a skill. The record is written first and kept even when
// the promotion is switched off or fails, so a session always ends with a
// summary and with a note saying what happened to it.
type SessionCloseTool struct {
	store          *corememory.SessionMemoryStore
	promoter       SkillPromoter
	promoteEnabled bool

	channel string
	chatID  string
}

func NewSessionCloseTool(store *corememory.SessionMemoryStore, promoter SkillPromoter, promoteEnabled bool) *SessionCloseTool {
	return &SessionCloseTool{store: store, promoter: promoter, promoteEnabled: promoteEnabled}
}

func (t *SessionCloseTool) Name() string {
	return "session_close"
}

func (t *SessionCloseTool) Description() string {
	return "Close the current session: record what was agreed, which ids were touched and the ordered procedure that was followed. When the procedure can be run again it is proposed as a skill (status proposed, out of the prompt index). Call it when a piece of work is finished."
}

func (t *SessionCloseTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"subject":    map[string]any{"type": "string", "description": "What this session was about, in one line. It becomes the skill name and slug when the procedure is promoted."},
			"agreements": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "What was agreed with the user (decisions, confirmations, constraints)."},
			"ids":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Odoo ids touched, as model/id, e.g. 'account.move/340'."},
			"procedure":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "The ordered steps actually executed, reusable as-is. Two or more steps are required for the session to be promoted as a skill."},
		},
		"required": []string{"subject"},
	}
}

// SetMessageContext binds the tool to the session of the inbound message.
func (t *SessionCloseTool) SetMessageContext(channel, chatID, senderID string, metadata map[string]string) {
	_ = senderID
	_ = metadata
	t.channel = channel
	t.chatID = chatID
}

func (t *SessionCloseTool) sessionKey() string {
	if t.chatID == "" {
		return "default"
	}
	return t.channel + ":" + t.chatID
}

func (t *SessionCloseTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("session memory is not configured")
	}

	subject, errResult := parseRequiredStringArg(args, "subject")
	if errResult != nil {
		return errResult
	}
	agreements, errResult := stringSliceArg(args, "agreements")
	if errResult != nil {
		return errResult
	}
	ids, errResult := stringSliceArg(args, "ids")
	if errResult != nil {
		return errResult
	}
	procedure, errResult := stringSliceArg(args, "procedure")
	if errResult != nil {
		return errResult
	}

	key := t.sessionKey()
	record := corememory.SessionClose{
		Subject:    subject,
		Agreements: agreements,
		IDs:        ids,
		Procedure:  procedure,
	}

	// The close record is written before anything else: a later failure must not
	// take the summary down with it.
	mem, err := t.store.CloseSession(key, record)
	if err != nil {
		return ErrorResult(fmt.Sprintf("session_close failed to store the close record: %v", err)).WithError(err)
	}

	note, failure := t.promote(*mem.Closed)
	if err := t.store.SetPromotionNote(key, note); err != nil {
		failure = fmt.Sprintf("the promotion note could not be stored: %v", err)
	}

	message := mem.Closed.Summary + "\n\n" + note
	if failure != "" {
		return ErrorResult(message + "\n" + failure).WithError(fmt.Errorf("%s", failure))
	}
	return SilentResult(message)
}

// promote runs the promotion and renders the note stored with the close. The
// second return value is non-empty when the attempt failed.
func (t *SessionCloseTool) promote(c corememory.SessionClose) (string, string) {
	if !t.promoteEnabled {
		return "No skill proposed: promotion on session close is switched off (tools.skills.self_improvement.promote_on_session_close = false).", ""
	}
	if t.promoter == nil {
		return "No skill proposed: the learned-skill store is not available.", ""
	}

	result, err := t.promoter.PromoteSessionClose(c)
	if err != nil {
		return fmt.Sprintf("No skill proposed: the promotion failed (%v).", err), fmt.Sprintf("promotion failed: %v", err)
	}

	switch result.Action {
	case corememory.PromotionActionWrite:
		return fmt.Sprintf("Proposed skill %q with skill_write (status %s, version %d). It stays out of the prompt index until someone promotes it.",
			result.Slug, result.Status, result.Version), ""
	case corememory.PromotionActionPatch:
		return fmt.Sprintf("Proposed skill %q with skill_patch (status %s, version %d): the slug already existed, so nothing was duplicated. %s",
			result.Slug, result.Status, result.Version, result.Reason), ""
	case corememory.PromotionActionSkipped:
		return fmt.Sprintf("No skill written: %s Review or archive it with the skill tools if the new procedure should replace it.", result.Reason), ""
	default:
		return fmt.Sprintf("No skill proposed: %s", result.Reason), ""
	}
}

// stringSliceArg reads an array-of-strings argument. A single string is accepted
// as one item so a model that sends a lone step does not fail the call.
func stringSliceArg(args map[string]any, key string) ([]string, *ToolResult) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil, nil
	}

	switch value := raw.(type) {
	case string:
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return []string{trimmed}, nil
		}
		return nil, nil
	case []string:
		return value, nil
	case []any:
		items := make([]string, 0, len(value))
		for _, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, ErrorResult(fmt.Sprintf("%s must be an array of strings", key))
			}
			items = append(items, text)
		}
		return items, nil
	default:
		return nil, ErrorResult(fmt.Sprintf("%s must be an array of strings", key))
	}
}
