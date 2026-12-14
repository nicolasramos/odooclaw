package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
)

// errPromoterDown stands in for a store that cannot be written.
var errPromoterDown = errors.New("promotion store unavailable")

// fakePromoter records what the session-close tool asks the promoter to do.
type fakePromoter struct {
	calls  int
	last   corememory.SessionClose
	result corememory.PromotionResult
	err    error
}

func (f *fakePromoter) PromoteSessionClose(c corememory.SessionClose) (corememory.PromotionResult, error) {
	f.calls++
	f.last = c
	if f.err != nil {
		return corememory.PromotionResult{}, f.err
	}
	if f.result.Action != "" {
		return f.result, nil
	}
	return corememory.PromotionResult{
		Action: corememory.PromotionActionWrite,
		Slug:   "promoted-skill",
		Status: corememory.SkillStatusProposed,
	}, nil
}

// newSessionCloseFixture wires the tool against a real session store and a
// real skills.sqlite so the evidence matches what the issue asks for.
func newSessionCloseFixture(t *testing.T, promoteEnabled bool) (*SessionCloseTool, *corememory.SessionMemoryStore, *corememory.SkillStore, string) {
	t.Helper()

	workspace := t.TempDir()
	sessionStore := corememory.NewSessionMemoryStore(filepath.Join(workspace, "memory"))
	skillStore := corememory.NewSkillStore(workspace)
	if _, err := skillStore.List(""); err != nil {
		t.Fatalf("init skill store: %v", err)
	}
	tool := NewSessionCloseTool(sessionStore, corememory.NewSkillPromoter(skillStore), promoteEnabled)
	tool.SetMessageContext("whatsapp", "chat-1", "sender-1", nil)
	return tool, sessionStore, skillStore, workspace
}

func repeatableCloseArgs() map[string]any {
	return map[string]any{
		"subject":    "Reconcile bank statement lines",
		"agreements": []any{"Only matched lines are auto-reconciled"},
		"ids":        []any{"account.bank.statement/88"},
		"procedure":  []any{"Open the statement", "Match lines by reference", "Validate the statement"},
	}
}

// Closing a session that ended with a repeatable procedure must leave a
// proposed skill and a close summary, and the skill must stay out of the index.
func TestSessionCloseToolProposesSkillFromRepeatableProcedure(t *testing.T) {
	tool, sessionStore, skillStore, workspace := newSessionCloseFixture(t, true)

	result := tool.Execute(context.Background(), repeatableCloseArgs())
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}

	skill, err := skillStore.Get("reconcile-bank-statement-lines")
	if err != nil {
		t.Fatalf("the close must propose a skill: %v", err)
	}
	if skill.Status != corememory.SkillStatusProposed {
		t.Fatalf("status = %q, want %q", skill.Status, corememory.SkillStatusProposed)
	}

	mirror := filepath.Join(workspace, "skills", "learned", "reconcile-bank-statement-lines", "SKILL.md")
	if _, err := os.ReadFile(mirror); err != nil {
		t.Fatalf("expected the mirror file: %v", err)
	}

	// The acceptance evidence names skill_list: the proposed skill is not there.
	list := NewSkillListTool(skillStore).Execute(context.Background(), nil)
	if list.IsError {
		t.Fatalf("skill_list failed: %s", list.ForLLM)
	}
	if strings.Contains(list.ForLLM, "reconcile-bank-statement-lines") {
		t.Fatalf("a proposed skill must stay out of the active index: %s", list.ForLLM)
	}

	mem, err := sessionStore.Load("whatsapp:chat-1")
	if err != nil || mem == nil || mem.Closed == nil {
		t.Fatalf("the session must keep its close record: %v", err)
	}
	for _, want := range []string{"Only matched lines are auto-reconciled", "account.bank.statement/88", "Match lines by reference"} {
		if !strings.Contains(mem.Closed.Summary, want) {
			t.Fatalf("close summary is missing %q:\n%s", want, mem.Closed.Summary)
		}
	}
	if !strings.Contains(mem.Closed.Promotion, "reconcile-bank-statement-lines") {
		t.Fatalf("close record must say what was promoted: %+v", mem.Closed)
	}
	if !strings.Contains(result.ForLLM, "reconcile-bank-statement-lines") {
		t.Fatalf("the tool must report the proposal: %s", result.ForLLM)
	}
}

// A session without a procedure still gets a close summary, but no skill.
func TestSessionCloseToolWithoutProcedureWritesNothing(t *testing.T) {
	tool, sessionStore, skillStore, workspace := newSessionCloseFixture(t, true)

	result := tool.Execute(context.Background(), map[string]any{
		"subject":    "Asked about opening hours",
		"agreements": []any{"Nothing to change"},
		"ids":        []any{"res.partner/3"},
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}

	rows, err := skillStore.List("")
	if err != nil {
		t.Fatalf("list skills: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("a session without a procedure must not create a skill: %+v", rows)
	}
	if _, err := os.Stat(filepath.Join(workspace, "skills", "learned")); !os.IsNotExist(err) {
		t.Fatalf("no mirror directory must exist, stat err = %v", err)
	}

	mem, err := sessionStore.Load("whatsapp:chat-1")
	if err != nil || mem == nil || mem.Closed == nil {
		t.Fatalf("the session must still be closed: %v", err)
	}
	if !strings.Contains(strings.ToLower(mem.Closed.Promotion), "procedure") {
		t.Fatalf("the close record must explain why nothing was promoted: %q", mem.Closed.Promotion)
	}
}

// Acceptance criterion 4: with the switch off, closing a session writes no
// skill and says so in the close record.
func TestSessionCloseToolDisabledByConfig(t *testing.T) {
	tool, sessionStore, skillStore, _ := newSessionCloseFixture(t, false)

	result := tool.Execute(context.Background(), repeatableCloseArgs())
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}

	rows, err := skillStore.List("")
	if err != nil {
		t.Fatalf("list skills: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("promotion is switched off, got %+v", rows)
	}

	mem, err := sessionStore.Load("whatsapp:chat-1")
	if err != nil || mem == nil || mem.Closed == nil {
		t.Fatalf("the session must still be closed: %v", err)
	}
	if !strings.Contains(mem.Closed.Promotion, "promote_on_session_close") {
		t.Fatalf("the close record must name the switch that disabled promotion: %q", mem.Closed.Promotion)
	}
}

// The promoter is reached with the close record, not with a re-derived one.
func TestSessionCloseToolPassesTheCloseRecordToThePromoter(t *testing.T) {
	workspace := t.TempDir()
	sessionStore := corememory.NewSessionMemoryStore(filepath.Join(workspace, "memory"))
	promoter := &fakePromoter{}
	tool := NewSessionCloseTool(sessionStore, promoter, true)
	tool.SetMessageContext("whatsapp", "chat-9", "sender", nil)

	if result := tool.Execute(context.Background(), repeatableCloseArgs()); result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if promoter.calls != 1 {
		t.Fatalf("promoter calls = %d, want 1", promoter.calls)
	}
	if promoter.last.Subject != "Reconcile bank statement lines" || len(promoter.last.Procedure) != 3 {
		t.Fatalf("the promoter got the wrong record: %+v", promoter.last)
	}
	if len(promoter.last.IDs) != 1 || promoter.last.IDs[0] != "account.bank.statement/88" {
		t.Fatalf("the promoter lost the ids: %+v", promoter.last.IDs)
	}
}

// A promoter failure must not lose the close: the summary is already written
// and the tool reports the failure instead of pretending nothing happened.
func TestSessionCloseToolReportsPromoterFailure(t *testing.T) {
	workspace := t.TempDir()
	sessionStore := corememory.NewSessionMemoryStore(filepath.Join(workspace, "memory"))
	tool := NewSessionCloseTool(sessionStore, &fakePromoter{err: errPromoterDown}, true)
	tool.SetMessageContext("whatsapp", "chat-7", "sender", nil)

	result := tool.Execute(context.Background(), repeatableCloseArgs())
	if !result.IsError {
		t.Fatal("a failed promotion must be reported as an error")
	}
	mem, err := sessionStore.Load("whatsapp:chat-7")
	if err != nil || mem == nil || mem.Closed == nil {
		t.Fatalf("the close summary must survive a failed promotion: %v", err)
	}
}

// NRA-6015 fix 2: when the slug already exists as a live skill, the close must
// not rewrite it — it reports that the live skill was left untouched.
func TestSessionCloseToolReportsSkipForActiveSlug(t *testing.T) {
	workspace := t.TempDir()
	sessionStore := corememory.NewSessionMemoryStore(filepath.Join(workspace, "memory"))
	skillStore := corememory.NewSkillStore(workspace)
	if _, err := skillStore.Create("reconcile-bank-statement-lines", "Reconcile bank statement lines", "live skill", "Old body", corememory.SkillStatusActive); err != nil {
		t.Fatalf("seed active skill: %v", err)
	}
	tool := NewSessionCloseTool(sessionStore, corememory.NewSkillPromoter(skillStore), true)
	tool.SetMessageContext("whatsapp", "chat-3", "sender", nil)

	result := tool.Execute(context.Background(), repeatableCloseArgs())
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}

	skill, err := skillStore.Get("reconcile-bank-statement-lines")
	if err != nil {
		t.Fatalf("get skill: %v", err)
	}
	if skill.Body != "Old body" || skill.Version != 1 {
		t.Fatalf("the close rewrote a live skill: %+v", skill)
	}
	lower := strings.ToLower(result.ForLLM)
	if !strings.Contains(lower, "untouched") || !strings.Contains(lower, "active") {
		t.Fatalf("the close must say the live skill was left untouched: %s", result.ForLLM)
	}
}

func TestSessionCloseToolRequiresSubject(t *testing.T) {
	tool, _, _, _ := newSessionCloseFixture(t, true)

	result := tool.Execute(context.Background(), map[string]any{
		"procedure": []any{"one", "two"},
	})
	if !result.IsError {
		t.Fatal("a close without a subject must fail")
	}
}

// The model may send a JSON array or a Go slice; both must parse.
func TestSessionCloseToolAcceptsJSONArrays(t *testing.T) {
	tool, _, skillStore, _ := newSessionCloseFixture(t, true)

	var args map[string]any
	raw := `{"subject":"Reconcile bank statement lines","procedure":["Open the statement","Match lines by reference"]}`
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatalf("unmarshal args: %v", err)
	}
	if result := tool.Execute(context.Background(), args); result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	rows, err := skillStore.List("")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 || rows[0].Slug != "reconcile-bank-statement-lines" {
		t.Fatalf("unexpected rows after a JSON close: %+v", rows)
	}
}
