package tools

import (
	"context"
	"fmt"

	"github.com/nicolasramos/odooclaw/pkg/memory"
)

// SkillRestoreTool brings an archived learned skill back.
//
// It is the exact inverse of skill_archive: the skill returns to the active
// index and the archive stamp is cleared. Rollback only restores bodies and
// cannot undo an archive, so this is the only way back.
type SkillRestoreTool struct {
	skillToolBase
}

func NewSkillRestoreTool(store SkillStore) *SkillRestoreTool {
	return &SkillRestoreTool{skillToolBase: newSkillToolBase(store, SkillModeAuto)}
}

func (t *SkillRestoreTool) Name() string {
	return "skill_restore"
}

func (t *SkillRestoreTool) Description() string {
	return "Bring an archived learned skill back: it returns to the active index and its archive stamp is cleared. This is the only way back from skill_archive — skill_rollback restores bodies, not the archive status."
}

func (t *SkillRestoreTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug": map[string]any{"type": "string", "description": "Slug of the archived skill to restore."},
		},
		"required": []string{"slug"},
	}
}

func (t *SkillRestoreTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	slug, errResult := parseRequiredStringArg(args, "slug")
	if errResult != nil {
		return errResult
	}

	before, err := t.store.Get(slug)
	if err != nil {
		return skillStoreError("skill_restore", err)
	}

	skill, err := t.store.Restore(slug)
	if err != nil {
		return skillStoreError("skill_restore", err)
	}

	if before.Status != memory.SkillStatusArchived {
		// The store only reverses an archive; a skill that was already live is
		// reported as-is instead of pretending it had been retired.
		return SilentResult(fmt.Sprintf("Skill %q was already %s, nothing was restored.", skill.Slug, skill.Status))
	}

	return SilentResult(fmt.Sprintf("Restored skill %q: it is active again and back in the prompt index.", skill.Slug))
}