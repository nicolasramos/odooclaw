package tools

import (
	"context"
	"fmt"
	"strings"
)

// SkillArchiveTool retires a learned skill without deleting anything.
//
// The store has no delete on purpose: a skill can carry months of accumulated
// corrections. Archiving is the reversible half of that decision — the row,
// every version and the skills/learned mirror stay, and the skill leaves the
// index. The reason is mandatory so the decision is reviewable later.
type SkillArchiveTool struct {
	skillToolBase
}

func NewSkillArchiveTool(store SkillStore) *SkillArchiveTool {
	return &SkillArchiveTool{skillToolBase: newSkillToolBase(store, SkillModeAuto)}
}

func (t *SkillArchiveTool) Name() string {
	return "skill_archive"
}

func (t *SkillArchiveTool) Description() string {
	return "Retire a learned skill without deleting anything: the row, every version and the skills/learned mirror are kept and the skill leaves the index. Always requires a reason. Use it when a skill is superseded or wrong; use skill_patch when it only needs a fix."
}

func (t *SkillArchiveTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":   map[string]any{"type": "string", "description": "Slug of the skill to archive."},
			"reason": map[string]any{"type": "string", "description": "Why this skill is retired, e.g. 'Superseded by the fleet module report'."},
		},
		"required": []string{"slug", "reason"},
	}
}

func (t *SkillArchiveTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	slug, errResult := parseRequiredStringArg(args, "slug")
	if errResult != nil {
		return errResult
	}
	reason, errResult := parseRequiredStringArg(args, "reason")
	if errResult != nil {
		return errResult
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ErrorResult("skill_archive requires a reason naming why the skill is retired")
	}

	skill, err := t.store.Archive(slug, reason)
	if err != nil {
		return skillStoreError("skill_archive", err)
	}

	return SilentResult(fmt.Sprintf(
		"Archived skill %q at version %d (status %s). Nothing was deleted: the row, its version history and skills/learned/%s/SKILL.md are kept, and skill_rollback can still restore it. Reason: %s",
		skill.Slug, skill.Version, skill.Status, skill.Slug, reason,
	))
}
