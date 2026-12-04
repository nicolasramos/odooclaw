package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
	"github.com/nicolasramos/odooclaw/pkg/tools"
)

// writeFileSkill creates a file-backed skill under workspace/skills so the
// prompt can be checked for duplicates between the loader and the store.
func writeFileSkill(t *testing.T, workspace, slug, description string) {
	t.Helper()
	dir := filepath.Join(workspace, "skills", slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create skill dir: %v", err)
	}
	content := "---\nname: " + slug + "\ndescription: " + description + "\n---\n\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write skill file: %v", err)
	}
}

func newPromptTestBuilder(t *testing.T, workspace string, store *corememory.SkillStore) *ContextBuilder {
	t.Helper()
	builder := NewContextBuilder(workspace, 200000, 4000)
	builder.SetModel("gpt-4.1")
	if store != nil {
		builder.SetSkillStore(store)
	}
	return builder
}

func TestSystemPromptListsActiveLearnedSkills(t *testing.T) {
	workspace := t.TempDir()
	writeFileSkill(t, workspace, "duplicate-skill", "file backed skill")

	store := corememory.NewSkillStore(workspace)
	if _, err := store.Create("duplicate-skill", "Duplicate", "learned copy of a file skill", "body", corememory.SkillStatusActive); err != nil {
		t.Fatalf("create duplicate: %v", err)
	}
	if _, err := store.Create("fresh-skill", "Fresh", "fresh description", "body", corememory.SkillStatusActive); err != nil {
		t.Fatalf("create fresh: %v", err)
	}
	if _, err := store.Create("staged-skill", "Staged", "staged description", "body", corememory.SkillStatusProposed); err != nil {
		t.Fatalf("create staged: %v", err)
	}

	prompt := newPromptTestBuilder(t, workspace, store).BuildSystemPrompt()

	if !strings.Contains(prompt, "# Learned skills") {
		t.Fatalf("learned skills section missing:\n%s", prompt)
	}
	if !strings.Contains(prompt, "- fresh-skill: fresh description") {
		t.Fatalf("active learned skill missing from the index:\n%s", prompt)
	}
	if strings.Contains(prompt, "- duplicate-skill:") {
		t.Fatalf("file-backed skill duplicated in the learned index:\n%s", prompt)
	}
	if strings.Contains(prompt, "staged-skill") {
		t.Fatalf("proposed skill leaked into the prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "skill_view") {
		t.Fatalf("index does not tell the model how to load a skill:\n%s", prompt)
	}
}

func TestSystemPromptWithoutSkillStoreHasNoLearnedSection(t *testing.T) {
	workspace := t.TempDir()
	prompt := newPromptTestBuilder(t, workspace, nil).BuildSystemPrompt()
	if strings.Contains(prompt, "# Learned skills") {
		t.Fatalf("learned section should stay absent without a store:\n%s", prompt)
	}
}

func TestProposeModeNeverReachesThePrompt(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)

	write := tools.NewSkillWriteTool(store, tools.SkillModePropose)
	result := write.Execute(t.Context(), map[string]any{
		"slug":        "proposed-skill",
		"name":        "Proposed",
		"description": "proposed description",
		"body":        "body",
	})
	if result.IsError {
		t.Fatalf("skill_write failed: %s", result.ForLLM)
	}

	stored, err := store.Get("proposed-skill")
	if err != nil {
		t.Fatalf("get proposed skill: %v", err)
	}
	if stored.Status != corememory.SkillStatusProposed {
		t.Fatalf("expected proposed status, got %q", stored.Status)
	}

	prompt := newPromptTestBuilder(t, workspace, store).BuildSystemPrompt()
	if strings.Contains(prompt, "proposed-skill") {
		t.Fatalf("propose mode leaked a skill into the prompt:\n%s", prompt)
	}
}

func TestCachedPromptPicksUpNewLearnedSkill(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)
	builder := newPromptTestBuilder(t, workspace, store)

	first := builder.BuildSystemPromptWithCache()
	if strings.Contains(first, "late-skill") {
		t.Fatalf("unexpected skill before creation:\n%s", first)
	}

	write := tools.NewSkillWriteTool(store, tools.SkillModeAuto)
	result := write.Execute(t.Context(), map[string]any{
		"slug":        "late-skill",
		"name":        "Late",
		"description": "created after the first prompt build",
		"body":        "body",
	})
	if result.IsError {
		t.Fatalf("skill_write failed: %s", result.ForLLM)
	}

	second := builder.BuildSystemPromptWithCache()
	if !strings.Contains(second, "- late-skill: created after the first prompt build") {
		t.Fatalf("cache did not pick up the new learned skill:\n%s", second)
	}
}
