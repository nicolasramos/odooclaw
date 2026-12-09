package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/memory"
)

// fakeSkillStore is an in-memory SkillStore that records the calls the tools
// make and lets each method be forced to fail.
type fakeSkillStore struct {
	skills map[string]*memory.Skill

	createCalls int
	lastStatus  string
	lastPatch   memory.SkillPatch
	listStatus  string
	touched     []string
	rollbackTo  int

	createErr   error
	updateErr   error
	getErr      error
	listErr     error
	rollbackErr error
	touchErr    error
	archiveErr  error

	archivedSlug  string
	archiveReason string
}

func newFakeSkillStore() *fakeSkillStore {
	return &fakeSkillStore{skills: map[string]*memory.Skill{}}
}

func (f *fakeSkillStore) Create(slug, name, description, body, status string) (*memory.Skill, error) {
	f.createCalls++
	f.lastStatus = status
	if f.createErr != nil {
		return nil, f.createErr
	}
	skill := &memory.Skill{
		Slug:        slug,
		Name:        name,
		Description: description,
		Body:        body,
		Version:     1,
		Status:      status,
	}
	f.skills[slug] = skill
	return skill, nil
}

func (f *fakeSkillStore) Update(slug string, patch memory.SkillPatch) (*memory.Skill, error) {
	f.lastPatch = patch
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	skill, ok := f.skills[slug]
	if !ok {
		return nil, memory.ErrSkillNotFound
	}
	if patch.Body != nil {
		skill.Body = *patch.Body
	}
	if patch.Description != nil {
		skill.Description = *patch.Description
	}
	if patch.Status != "" {
		skill.Status = patch.Status
	}
	skill.Version++
	return skill, nil
}

func (f *fakeSkillStore) Get(slug string) (*memory.Skill, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	skill, ok := f.skills[slug]
	if !ok {
		return nil, memory.ErrSkillNotFound
	}
	// Return a copy: the real store scans each row into a fresh struct, so a
	// caller's view of a skill must not change when the store mutates it.
	copied := *skill
	return &copied, nil
}

func (f *fakeSkillStore) List(status string) ([]memory.Skill, error) {
	f.listStatus = status
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []memory.Skill
	for _, skill := range f.skills {
		if status == "" || skill.Status == status {
			out = append(out, *skill)
		}
	}
	return out, nil
}

func (f *fakeSkillStore) Rollback(slug string, version int) (*memory.Skill, error) {
	f.rollbackTo = version
	if f.rollbackErr != nil {
		return nil, f.rollbackErr
	}
	skill, ok := f.skills[slug]
	if !ok {
		return nil, memory.ErrSkillNotFound
	}
	skill.Version++
	return skill, nil
}

func (f *fakeSkillStore) TouchUsage(slug string) error {
	f.touched = append(f.touched, slug)
	return f.touchErr
}

func (f *fakeSkillStore) Archive(slug, reason string) (*memory.Skill, error) {
	if f.archiveErr != nil {
		return nil, f.archiveErr
	}
	skill, ok := f.skills[slug]
	if !ok {
		return nil, memory.ErrSkillNotFound
	}
	f.archivedSlug = slug
	f.archiveReason = reason
	skill.Status = memory.SkillStatusArchived
	skill.ArchiveReason = reason
	skill.ArchivedAt = 1
	return skill, nil
}

func (f *fakeSkillStore) Restore(slug, targetStatus string) (*memory.Skill, error) {
	skill, ok := f.skills[slug]
	if !ok {
		return nil, memory.ErrSkillNotFound
	}
	if skill.Status != memory.SkillStatusArchived {
		return skill, nil
	}
	switch targetStatus {
	case memory.SkillStatusActive, memory.SkillStatusProposed:
	default:
		return nil, fmt.Errorf("invalid skill status %q", targetStatus)
	}
	skill.Status = targetStatus
	skill.ArchivedAt = 0
	skill.ArchiveReason = ""
	return skill, nil
}

func validWriteArgs() map[string]any {
	return map[string]any{
		"slug":        "odoo-invoice-rounding",
		"name":        "Invoice rounding",
		"description": "Handle invoice rounding differences",
		"body":        "# Procedure\n\nUse the rounding account.",
	}
}

func TestSkillWriteToolCreatesActiveByDefault(t *testing.T) {
	store := newFakeSkillStore()
	tool := NewSkillWriteTool(store, "")

	result := tool.Execute(context.Background(), validWriteArgs())
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.lastStatus != memory.SkillStatusActive {
		t.Fatalf("expected active status, got %q", store.lastStatus)
	}
	if !strings.Contains(result.ForLLM, "version 1") {
		t.Fatalf("unexpected message: %s", result.ForLLM)
	}
}

func TestSkillWriteToolProposeModeStages(t *testing.T) {
	store := newFakeSkillStore()
	tool := NewSkillWriteTool(store, SkillModePropose)

	result := tool.Execute(context.Background(), validWriteArgs())
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.lastStatus != memory.SkillStatusProposed {
		t.Fatalf("expected proposed status, got %q", store.lastStatus)
	}
	if !strings.Contains(result.ForLLM, "Propose mode") {
		t.Fatalf("expected propose notice, got %s", result.ForLLM)
	}
}

func TestSkillWriteToolValidation(t *testing.T) {
	store := newFakeSkillStore()
	tool := NewSkillWriteTool(store, "auto")

	longDescription := validWriteArgs()
	longDescription["description"] = strings.Repeat("x", 61)
	if result := tool.Execute(context.Background(), longDescription); !result.IsError {
		t.Fatal("expected error for a 61-char description")
	}

	missingBody := validWriteArgs()
	delete(missingBody, "body")
	if result := tool.Execute(context.Background(), missingBody); !result.IsError {
		t.Fatal("expected error for a missing body")
	}

	if store.createCalls != 0 {
		t.Fatalf("store should not be called on validation errors, got %d calls", store.createCalls)
	}
}

func TestSkillWriteToolDuplicatePointsToPatch(t *testing.T) {
	store := newFakeSkillStore()
	store.createErr = memory.ErrSkillExists
	tool := NewSkillWriteTool(store, "auto")

	result := tool.Execute(context.Background(), validWriteArgs())
	if !result.IsError {
		t.Fatal("expected duplicate error")
	}
	if !strings.Contains(result.ForLLM, "skill_patch") {
		t.Fatalf("duplicate error should point at skill_patch: %s", result.ForLLM)
	}
}

func TestSkillPatchToolPassesFieldsAndMode(t *testing.T) {
	store := newFakeSkillStore()
	store.skills["existing-skill"] = &memory.Skill{Slug: "existing-skill", Description: "old", Body: "old body", Version: 1, Status: memory.SkillStatusActive}

	auto := NewSkillPatchTool(store, "auto")
	result := auto.Execute(context.Background(), map[string]any{
		"slug": "existing-skill",
		"body": "new body",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.lastPatch.Body == nil || *store.lastPatch.Body != "new body" {
		t.Fatalf("body not forwarded: %+v", store.lastPatch)
	}
	if store.lastPatch.Status != "" {
		t.Fatalf("auto mode must keep the stored status, got %q", store.lastPatch.Status)
	}

	propose := NewSkillPatchTool(store, SkillModePropose)
	result = propose.Execute(context.Background(), map[string]any{
		"slug":        "existing-skill",
		"description": "new description",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.lastPatch.Status != memory.SkillStatusProposed {
		t.Fatalf("propose mode must stage the patch, got %q", store.lastPatch.Status)
	}
	if !strings.Contains(result.ForLLM, "Propose mode") {
		t.Fatalf("expected propose notice, got %s", result.ForLLM)
	}
}

func TestSkillPatchToolRequiresAField(t *testing.T) {
	store := newFakeSkillStore()
	tool := NewSkillPatchTool(store, "auto")

	if result := tool.Execute(context.Background(), map[string]any{"slug": "existing-skill"}); !result.IsError {
		t.Fatal("expected error when neither body nor description is given")
	}
}

func TestSkillPatchToolMissingSkill(t *testing.T) {
	store := newFakeSkillStore()
	tool := NewSkillPatchTool(store, "auto")

	result := tool.Execute(context.Background(), map[string]any{
		"slug": "missing-skill",
		"body": "new body",
	})
	if !result.IsError || !strings.Contains(result.ForLLM, "skill not found") {
		t.Fatalf("expected clear not-found error, got %s", result.ForLLM)
	}
}

func TestSkillViewToolReturnsBodyAndCountsUsage(t *testing.T) {
	store := newFakeSkillStore()
	store.skills["view-skill"] = &memory.Skill{
		Slug:        "view-skill",
		Description: "description",
		Body:        "the full procedure",
		Version:     2,
		Status:      memory.SkillStatusActive,
	}
	tool := NewSkillViewTool(store)

	result := tool.Execute(context.Background(), map[string]any{"slug": "view-skill"})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "the full procedure") {
		t.Fatalf("body missing from view: %s", result.ForLLM)
	}
	if len(store.touched) != 1 || store.touched[0] != "view-skill" {
		t.Fatalf("usage was not recorded: %+v", store.touched)
	}

	missing := tool.Execute(context.Background(), map[string]any{"slug": "missing-skill"})
	if !missing.IsError || !strings.Contains(missing.ForLLM, "skill not found") {
		t.Fatalf("expected not-found error, got %s", missing.ForLLM)
	}
}

func TestSkillListToolListsActiveOnly(t *testing.T) {
	store := newFakeSkillStore()
	store.skills["active-skill"] = &memory.Skill{Slug: "active-skill", Description: "active one", Status: memory.SkillStatusActive}
	store.skills["proposed-skill"] = &memory.Skill{Slug: "proposed-skill", Description: "staged one", Status: memory.SkillStatusProposed}

	result := NewSkillListTool(store).Execute(context.Background(), map[string]any{})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.listStatus != memory.SkillStatusActive {
		t.Fatalf("expected an active-only query, got %q", store.listStatus)
	}
	if !strings.Contains(result.ForLLM, "- active-skill: active one") {
		t.Fatalf("active skill missing from list: %s", result.ForLLM)
	}
	if strings.Contains(result.ForLLM, "proposed-skill") {
		t.Fatalf("proposed skill leaked into the list: %s", result.ForLLM)
	}
}

func TestSkillListToolEmpty(t *testing.T) {
	result := NewSkillListTool(newFakeSkillStore()).Execute(context.Background(), map[string]any{})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	// The empty index uses the same header as a populated one, so the model
	// can tell "no skills yet" from "the call failed".
	if !strings.Contains(result.ForLLM, "Learned skills (0):") {
		t.Fatalf("unexpected empty message: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "no inventes slugs") {
		t.Fatalf("empty index does not forbid invented slugs: %s", result.ForLLM)
	}
}

func TestSkillViewUnknownSlugListsAvailableSlugs(t *testing.T) {
	store := newFakeSkillStore()
	store.skills["informe-itv"] = &memory.Skill{Slug: "informe-itv", Description: "ITV report", Status: memory.SkillStatusActive}
	store.skills["cierre-caja"] = &memory.Skill{Slug: "cierre-caja", Description: "Cash close", Status: memory.SkillStatusActive}
	store.skills["staged"] = &memory.Skill{Slug: "staged", Description: "proposed", Status: memory.SkillStatusProposed}

	result := NewSkillViewTool(store).Execute(context.Background(), map[string]any{"slug": "report-patterns"})
	if !result.IsError {
		t.Fatal("an unknown slug must be an error")
	}
	for _, want := range []string{"report-patterns", "informe-itv", "cierre-caja", "no inventes slugs"} {
		if !strings.Contains(result.ForLLM, want) {
			t.Fatalf("not-found message missing %q: %s", want, result.ForLLM)
		}
	}
	if strings.Contains(result.ForLLM, "staged") {
		t.Fatalf("proposed skill leaked into the available list: %s", result.ForLLM)
	}
}

func TestSkillViewUnknownSlugCapsTheIndexAtTen(t *testing.T) {
	store := newFakeSkillStore()
	for i := 0; i < 15; i++ {
		slug := fmt.Sprintf("skill-%02d", i)
		store.skills[slug] = &memory.Skill{Slug: slug, Status: memory.SkillStatusActive}
	}

	result := NewSkillViewTool(store).Execute(context.Background(), map[string]any{"slug": "invented"})
	if !result.IsError {
		t.Fatal("an unknown slug must be an error")
	}
	if strings.Count(result.ForLLM, "skill-") != 10 {
		t.Fatalf("expected exactly 10 slugs in the error, got: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "5 more") {
		t.Fatalf("error should say how many slugs were left out: %s", result.ForLLM)
	}
}

func TestSkillRollbackTool(t *testing.T) {
	store := newFakeSkillStore()
	store.skills["rollback-skill"] = &memory.Skill{Slug: "rollback-skill", Version: 3, Status: memory.SkillStatusActive}
	tool := NewSkillRollbackTool(store)

	result := tool.Execute(context.Background(), map[string]any{"slug": "rollback-skill", "version": float64(1)})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.rollbackTo != 1 {
		t.Fatalf("expected rollback to version 1, got %d", store.rollbackTo)
	}
	if !strings.Contains(result.ForLLM, "version 1 as version 4") {
		t.Fatalf("unexpected message: %s", result.ForLLM)
	}

	if invalid := tool.Execute(context.Background(), map[string]any{"slug": "rollback-skill", "version": 0}); !invalid.IsError {
		t.Fatal("expected error for version 0")
	}
	if unknown := tool.Execute(context.Background(), map[string]any{"slug": "missing-skill", "version": 1}); !unknown.IsError {
		t.Fatal("expected error for unknown skill")
	}
}

func TestSkillStoreErrorsAreWrapped(t *testing.T) {
	store := newFakeSkillStore()
	store.createErr = errors.New("disk on fire")
	result := NewSkillWriteTool(store, "auto").Execute(context.Background(), validWriteArgs())
	if !result.IsError || !strings.Contains(result.ForLLM, "disk on fire") {
		t.Fatalf("underlying error was lost: %s", result.ForLLM)
	}
}

func TestSkillToolNames(t *testing.T) {
	store := newFakeSkillStore()
	tools := []Tool{
		NewSkillWriteTool(store, "auto"),
		NewSkillPatchTool(store, "auto"),
		NewSkillViewTool(store),
		NewSkillListTool(store),
		NewSkillRollbackTool(store),
	}
	want := []string{"skill_write", "skill_patch", "skill_view", "skill_list", "skill_rollback"}
	for i, tool := range tools {
		if tool.Name() != want[i] {
			t.Fatalf("tool %d name = %q, want %q", i, tool.Name(), want[i])
		}
		if tool.Description() == "" {
			t.Fatalf("tool %q has no description", tool.Name())
		}
	}
}
