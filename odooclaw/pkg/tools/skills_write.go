package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nicolasramos/odooclaw/pkg/memory"
)

const (
	// SkillModeAuto lets the agent create and patch active learned skills.
	SkillModeAuto = "auto"
	// SkillModePropose stages every new skill and patch as "proposed": it is
	// written to the store but kept out of the prompt index until promoted.
	SkillModePropose = "propose"

	maxSkillToolDescriptionLength = 60
)

// SkillStore is the subset of the learned-skill store the tools need. Keeping
// it an interface lets tests run the tools against a fake without SQLite.
type SkillStore interface {
	Create(slug, name, description, body, status string) (*memory.Skill, error)
	Update(slug string, patch memory.SkillPatch) (*memory.Skill, error)
	Get(slug string) (*memory.Skill, error)
	List(status string) ([]memory.Skill, error)
	Rollback(slug string, version int) (*memory.Skill, error)
	TouchUsage(slug string) error
	Archive(slug, reason string) (*memory.Skill, error)
	Restore(slug, targetStatus string) (*memory.Skill, error)
}

// NormalizeSkillMode maps any value to auto or propose. Unknown values fall
// back to auto so a typo never disables learning silently.
func NormalizeSkillMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), SkillModePropose) {
		return SkillModePropose
	}
	return SkillModeAuto
}

// skillToolBase holds the store and mode shared by the five skill tools.
type skillToolBase struct {
	store SkillStore
	mode  string
}

func newSkillToolBase(store SkillStore, mode string) skillToolBase {
	return skillToolBase{store: store, mode: NormalizeSkillMode(mode)}
}

// writeStatus is the status a new skill gets in the current mode.
func (b skillToolBase) writeStatus() string {
	if b.mode == SkillModePropose {
		return memory.SkillStatusProposed
	}
	return memory.SkillStatusActive
}

// patchStatus is the status an update gets in the current mode. Empty keeps
// the stored status, which is what auto mode wants.
func (b skillToolBase) patchStatus() string {
	if b.mode == SkillModePropose {
		return memory.SkillStatusProposed
	}
	return ""
}

// SkillWriteTool creates a learned skill and mirrors it to
// skills/learned/<slug>/SKILL.md.
type SkillWriteTool struct {
	skillToolBase
}

func NewSkillWriteTool(store SkillStore, mode string) *SkillWriteTool {
	return &SkillWriteTool{skillToolBase: newSkillToolBase(store, mode)}
}

func (t *SkillWriteTool) Name() string {
	return "skill_write"
}

func (t *SkillWriteTool) Description() string {
	return "Create a reusable skill from what you just learned. The skill is stored with a version and indexed in the system prompt; its body is loaded on demand with skill_view. Fails if the slug already exists."
}

func (t *SkillWriteTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":        map[string]any{"type": "string", "description": "Unique slug, lowercase letters, digits and dashes (3-64 chars), e.g. 'odoo-invoice-rounding'."},
			"name":        map[string]any{"type": "string", "description": "Human-readable skill name."},
			"description": map[string]any{"type": "string", "description": "One-line description used in the prompt index (max 60 chars)."},
			"body":        map[string]any{"type": "string", "description": "Full Markdown body with the procedure, gotchas and examples."},
		},
		"required": []string{"slug", "name", "description", "body"},
	}
}

func (t *SkillWriteTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	slug, errResult := parseRequiredStringArg(args, "slug")
	if errResult != nil {
		return errResult
	}
	name, errResult := parseRequiredStringArg(args, "name")
	if errResult != nil {
		return errResult
	}
	description, errResult := parseRequiredStringArg(args, "description")
	if errResult != nil {
		return errResult
	}
	body, errResult := parseRequiredStringArg(args, "body")
	if errResult != nil {
		return errResult
	}
	if utf8.RuneCountInString(description) > maxSkillToolDescriptionLength {
		return ErrorResult(fmt.Sprintf("description must be %d characters or fewer", maxSkillToolDescriptionLength))
	}

	status := t.writeStatus()
	skill, err := t.store.Create(slug, name, description, body, status)
	if err != nil {
		return skillStoreError("skill_write", err)
	}

	message := fmt.Sprintf("Created skill %q at version %d (status %s). Mirrored to skills/learned/%s/SKILL.md.",
		skill.Slug, skill.Version, skill.Status, skill.Slug)
	if skill.Status == memory.SkillStatusProposed {
		message += " Propose mode is on: it stays out of the prompt index until promoted."
	}
	return SilentResult(message)
}

// SkillPatchTool versions an existing learned skill.
type SkillPatchTool struct {
	skillToolBase
}

func NewSkillPatchTool(store SkillStore, mode string) *SkillPatchTool {
	return &SkillPatchTool{skillToolBase: newSkillToolBase(store, mode)}
}

func (t *SkillPatchTool) Name() string {
	return "skill_patch"
}

func (t *SkillPatchTool) Description() string {
	return "Improve an existing learned skill. Every patch bumps the version and keeps the previous body, so skill_rollback can restore it. Requires body, description, or both."
}

func (t *SkillPatchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":        map[string]any{"type": "string", "description": "Slug of the skill to update."},
			"body":        map[string]any{"type": "string", "description": "New full Markdown body (optional)."},
			"description": map[string]any{"type": "string", "description": "New one-line description (optional, max 60 chars)."},
		},
		"required": []string{"slug"},
	}
}

func (t *SkillPatchTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	slug, errResult := parseRequiredStringArg(args, "slug")
	if errResult != nil {
		return errResult
	}

	var patch memory.SkillPatch
	if raw, ok := args["body"]; ok {
		body, ok := raw.(string)
		if !ok {
			return ErrorResult("body must be a string")
		}
		body = strings.TrimSpace(body)
		if body == "" {
			return ErrorResult("body cannot be empty")
		}
		patch.Body = &body
	}
	if raw, ok := args["description"]; ok {
		description, ok := raw.(string)
		if !ok {
			return ErrorResult("description must be a string")
		}
		description = strings.TrimSpace(description)
		if description == "" {
			return ErrorResult("description cannot be empty")
		}
		if utf8.RuneCountInString(description) > maxSkillToolDescriptionLength {
			return ErrorResult(fmt.Sprintf("description must be %d characters or fewer", maxSkillToolDescriptionLength))
		}
		patch.Description = &description
	}
	if patch.Body == nil && patch.Description == nil {
		return ErrorResult("skill_patch requires body, description, or both")
	}
	patch.Status = t.patchStatus()

	skill, err := t.store.Update(slug, patch)
	if err != nil {
		return skillStoreError("skill_patch", err)
	}

	message := fmt.Sprintf("Patched skill %q at version %d (status %s).", skill.Slug, skill.Version, skill.Status)
	if t.mode == SkillModePropose {
		message += " Propose mode is on: the new version is staged and stays out of the prompt index."
	}
	return SilentResult(message)
}

// SkillViewTool returns the full body of one learned skill.
type SkillViewTool struct {
	skillToolBase
}

func NewSkillViewTool(store SkillStore) *SkillViewTool {
	return &SkillViewTool{skillToolBase: newSkillToolBase(store, SkillModeAuto)}
}

func (t *SkillViewTool) Name() string {
	return "skill_view"
}

func (t *SkillViewTool) Description() string {
	return "Load the full body of a learned skill by slug. Use it when the prompt index lists a skill that matches the current task."
}

func (t *SkillViewTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug": map[string]any{"type": "string", "description": "Slug of the skill to load."},
		},
		"required": []string{"slug"},
	}
}

func (t *SkillViewTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	slug, errResult := parseRequiredStringArg(args, "slug")
	if errResult != nil {
		return errResult
	}

	skill, err := t.store.Get(slug)
	if err != nil {
		if errors.Is(err, memory.ErrSkillNotFound) {
			return ErrorResult(unknownSkillMessage(slug, t.store)).WithError(err)
		}
		return skillStoreError("skill_view", err)
	}

	// A successful load is the usage signal behind the usage counters.
	if err := t.store.TouchUsage(skill.Slug); err != nil {
		return ErrorResult(fmt.Sprintf("skill_view failed to record usage: %v", err)).WithError(err)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Skill %s (v%d, %s)\n%s\n\n%s", skill.Slug, skill.Version, skill.Status, skill.Description, skill.Body)
	return SilentResult(b.String())
}

// maxSlugsInNotFoundError caps how many available slugs an unknown skill_view
// echoes back. The index is short by design; ten covers it without flooding
// the context of a model that just guessed.
const maxSlugsInNotFoundError = 10

// unknownSkillMessage is the error a model gets when it invents a slug. It
// names what actually exists and forbids guessing again, which is the lesson
// from the run that called skill_view twice with made-up names and never
// wrote the skill.
func unknownSkillMessage(slug string, store SkillStore) string {
	message := fmt.Sprintf("skill not found: %q.", slug)
	if store == nil {
		return message + " no inventes slugs: usa los del índice o crea uno con skill_write."
	}
	skills, err := store.List(memory.SkillStatusActive)
	if err != nil || len(skills) == 0 {
		return message + " The active index is empty: no inventes slugs, create it with skill_write."
	}
	slugs := make([]string, 0, min(len(skills), maxSlugsInNotFoundError))
	for _, skill := range skills {
		if len(slugs) == maxSlugsInNotFoundError {
			break
		}
		slugs = append(slugs, skill.Slug)
	}
	message += fmt.Sprintf(" Available slugs (%d): %s.", len(skills), strings.Join(slugs, ", "))
	if len(skills) > len(slugs) {
		message += fmt.Sprintf(" (%d more, see skill_list.)", len(skills)-len(slugs))
	}
	return message + " no inventes slugs: use one of these, or create it with skill_write."
}

// SkillListTool prints the index of active learned skills.
type SkillListTool struct {
	skillToolBase
}

func NewSkillListTool(store SkillStore) *SkillListTool {
	return &SkillListTool{skillToolBase: newSkillToolBase(store, SkillModeAuto)}
}

func (t *SkillListTool) Name() string {
	return "skill_list"
}

func (t *SkillListTool) Description() string {
	return "List the active learned skills as a one-line index (slug: description). Use skill_view to load one."
}

func (t *SkillListTool) Parameters() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

func (t *SkillListTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	_ = args
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	skills, err := t.store.List(memory.SkillStatusActive)
	if err != nil {
		return ErrorResult(fmt.Sprintf("skill_list failed: %v", err)).WithError(err)
	}

	// Stable format whether or not the index has rows: the model reads the
	// header count first, and an empty index must still be recognisable as
	// an index rather than a failure.
	var b strings.Builder
	fmt.Fprintf(&b, "Learned skills (%d):\n", len(skills))
	if len(skills) == 0 {
		b.WriteString("(none yet — no inventes slugs: create one with skill_write)")
		return SilentResult(b.String())
	}
	for _, skill := range skills {
		fmt.Fprintf(&b, "- %s: %s\n", skill.Slug, skill.Description)
	}
	return SilentResult(strings.TrimRight(b.String(), "\n"))
}

// SkillRollbackTool restores an earlier version as a new version.
type SkillRollbackTool struct {
	skillToolBase
}

func NewSkillRollbackTool(store SkillStore) *SkillRollbackTool {
	return &SkillRollbackTool{skillToolBase: newSkillToolBase(store, SkillModeAuto)}
}

func (t *SkillRollbackTool) Name() string {
	return "skill_rollback"
}

func (t *SkillRollbackTool) Description() string {
	return "Restore an earlier version of a learned skill. The old body becomes a new version, so nothing is lost and the rollback itself can be reverted."
}

func (t *SkillRollbackTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":    map[string]any{"type": "string", "description": "Slug of the skill to roll back."},
			"version": map[string]any{"type": "integer", "description": "Version to restore, as returned by earlier skill_patch calls."},
		},
		"required": []string{"slug", "version"},
	}
}

func (t *SkillRollbackTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	_ = ctx
	if t.store == nil {
		return ErrorResult("skill store is not configured")
	}

	slug, errResult := parseRequiredStringArg(args, "slug")
	if errResult != nil {
		return errResult
	}
	version, errResult := parseRequiredVersionArg(args, "version")
	if errResult != nil {
		return errResult
	}

	skill, err := t.store.Rollback(slug, version)
	if err != nil {
		return skillStoreError("skill_rollback", err)
	}

	return SilentResult(fmt.Sprintf("Restored skill %q from version %d as version %d.", skill.Slug, version, skill.Version))
}

// parseRequiredVersionArg reads a positive integer version argument. JSON
// numbers arrive as float64, so both shapes are accepted.
func parseRequiredVersionArg(args map[string]any, key string) (int, *ToolResult) {
	raw, ok := args[key]
	if !ok {
		return 0, ErrorResult(fmt.Sprintf("%s is required", key))
	}
	var version int
	switch v := raw.(type) {
	case float64:
		if v != float64(int(v)) {
			return 0, ErrorResult(fmt.Sprintf("%s must be an integer", key))
		}
		version = int(v)
	case int:
		version = v
	default:
		return 0, ErrorResult(fmt.Sprintf("%s must be a number", key))
	}
	if version < 1 {
		return 0, ErrorResult(fmt.Sprintf("%s must be >= 1", key))
	}
	return version, nil
}

// skillStoreError maps store sentinels to actionable messages for the model.
func skillStoreError(tool string, err error) *ToolResult {
	switch {
	case errors.Is(err, memory.ErrSkillNotFound):
		return ErrorResult(fmt.Sprintf("skill not found: %v", err)).WithError(err)
	case errors.Is(err, memory.ErrSkillExists):
		return ErrorResult(fmt.Sprintf("%v. Use skill_patch to update the existing skill.", err)).WithError(err)
	case errors.Is(err, memory.ErrSkillVersionNotFound):
		return ErrorResult(fmt.Sprintf("version not found: %v", err)).WithError(err)
	default:
		return ErrorResult(fmt.Sprintf("%s failed: %v", tool, err)).WithError(err)
	}
}
