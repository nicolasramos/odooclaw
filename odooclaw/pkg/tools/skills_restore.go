package tools

import (
	"context"
	"fmt"

	"github.com/nicolasramos/odooclaw/pkg/memory"
)

// SkillRestoreTool brings an archived learned skill back.
//
// It is the exact inverse of skill_archive: the archive stamp is cleared and
// the skill returns to the status the current mode implies — active in auto
// mode (back in the prompt index), proposed in propose mode (still out of it).
// Rollback only restores bodies and cannot undo an archive, so this is the
// only way back.
type SkillRestoreTool struct {
	skillToolBase
}

func NewSkillRestoreTool(store SkillStore, mode string) *SkillRestoreTool {
	return &SkillRestoreTool{skillToolBase: newSkillToolBase(store, mode)}
}

func (t *SkillRestoreTool) Name() string {
	return "skill_restore"
}

func (t *SkillRestoreTool) Description() string {
	return "Bring an archived learned skill back and clear its archive stamp. In auto mode it returns to the active index; in propose mode it returns as proposed, out of the index. This is the only way back from skill_archive — skill_rollback restores bodies, not the archive status."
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

	// The target status follows the current mode, exactly like a new write: in
	// propose mode a restore must not publish the skill into the prompt index.
	targetStatus := t.writeStatus()

	skill, err := t.store.Restore(slug, targetStatus)
	if err != nil {
		return skillStoreError("skill_restore", err)
	}

	if before.Status != memory.SkillStatusArchived {
		// The store only reverses an archive; a skill that was already live is
		// reported as-is instead of pretending it had been retired.
		return SilentResult(fmt.Sprintf("Skill %q was already %s, nothing was restored.", skill.Slug, skill.Status))
	}

	if skill.Status == memory.SkillStatusProposed {
		return SilentResult(fmt.Sprintf("Restored skill %q as proposed: the archive stamp is cleared, but it stays out of the prompt index until it is promoted.", skill.Slug))
	}
	return SilentResult(fmt.Sprintf("Restored skill %q: it is active again and back in the prompt index.", skill.Slug))
}
