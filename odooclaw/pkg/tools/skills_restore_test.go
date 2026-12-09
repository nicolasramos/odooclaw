package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/memory"
)

// NRA-6015 fix 1: the archive path promised a way back and had none. The
// restore tool must close the loop: archive a skill, restore it, and the
// skill is back in the active index that skill_list prints.
func TestSkillRestoreToolRestoresArchivedSkillIntoIndex(t *testing.T) {
	store := newFakeSkillStore()
	if _, err := store.Create("itv-expiry-report", "ITV report", "ITV expiry report", "body", memory.SkillStatusActive); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if _, err := store.Archive("itv-expiry-report", "Superseded by the fleet module"); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if store.skills["itv-expiry-report"].Status != memory.SkillStatusArchived {
		t.Fatal("the skill must be archived before the restore test")
	}

	tool := NewSkillRestoreTool(store)
	result := tool.Execute(context.Background(), map[string]any{
		"slug": "itv-expiry-report",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}

	skill, err := store.Get("itv-expiry-report")
	if err != nil {
		t.Fatalf("get skill: %v", err)
	}
	if skill.Status != memory.SkillStatusActive {
		t.Fatalf("status = %q, want %q", skill.Status, memory.SkillStatusActive)
	}
	if skill.ArchivedAt != 0 || skill.ArchiveReason != "" {
		t.Fatalf("the archive stamp must be cleared, got at=%d reason=%q", skill.ArchivedAt, skill.ArchiveReason)
	}

	// The acceptance evidence names skill_list: after the restore the skill is
	// in the active index again.
	list := NewSkillListTool(store).Execute(context.Background(), nil)
	if list.IsError {
		t.Fatalf("skill_list failed: %s", list.ForLLM)
	}
	if !strings.Contains(list.ForLLM, "itv-expiry-report") {
		t.Fatalf("a restored skill must be in the active index: %s", list.ForLLM)
	}

	if !strings.Contains(result.ForLLM, "Restored skill") {
		t.Fatalf("the tool must report the restore: %s", result.ForLLM)
	}
}

func TestSkillRestoreToolRequiresSlug(t *testing.T) {
	store := newFakeSkillStore()

	tool := NewSkillRestoreTool(store)
	result := tool.Execute(context.Background(), map[string]any{})
	if !result.IsError {
		t.Fatal("a restore without a slug must fail")
	}
}

func TestSkillRestoreToolUnknownSlug(t *testing.T) {
	store := newFakeSkillStore()

	tool := NewSkillRestoreTool(store)
	result := tool.Execute(context.Background(), map[string]any{
		"slug": "does-not-exist",
	})
	if !result.IsError {
		t.Fatal("restoring an unknown slug must fail")
	}
	if !strings.Contains(result.ForLLM, "not found") {
		t.Fatalf("unexpected message: %s", result.ForLLM)
	}
}