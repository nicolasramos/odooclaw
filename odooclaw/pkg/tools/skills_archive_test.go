package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/memory"
)

func TestSkillArchiveToolArchivesWithoutDeleting(t *testing.T) {
	store := newFakeSkillStore()
	if _, err := store.Create("itv-expiry-report", "ITV report", "ITV expiry report", "body", memory.SkillStatusProposed); err != nil {
		t.Fatalf("seed skill: %v", err)
	}

	tool := NewSkillArchiveTool(store)
	result := tool.Execute(context.Background(), map[string]any{
		"slug":   "itv-expiry-report",
		"reason": "Superseded by the fleet module",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if store.archiveReason != "Superseded by the fleet module" {
		t.Fatalf("the reason must reach the store, got %q", store.archiveReason)
	}
	if store.archivedSlug != "itv-expiry-report" {
		t.Fatalf("archived slug = %q", store.archivedSlug)
	}
	// The message has to make the non-destructive contract explicit.
	for _, want := range []string{"Archived skill", "Nothing was deleted", "Superseded by the fleet module"} {
		if !strings.Contains(result.ForLLM, want) {
			t.Fatalf("archive message is missing %q: %s", want, result.ForLLM)
		}
	}
}

// NRA-6015 fix 1: the archive message used to promise that skill_rollback
// could restore the skill. Rollback only restores bodies, not the archive
// status, so the promise was false. The message must point at skill_restore.
func TestSkillArchiveToolPointsAtTheRealWayBack(t *testing.T) {
	store := newFakeSkillStore()
	if _, err := store.Create("itv-expiry-report", "ITV report", "ITV expiry report", "body", memory.SkillStatusActive); err != nil {
		t.Fatalf("seed skill: %v", err)
	}

	tool := NewSkillArchiveTool(store)
	result := tool.Execute(context.Background(), map[string]any{
		"slug":   "itv-expiry-report",
		"reason": "Superseded by the fleet module",
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "skill_restore") {
		t.Fatalf("the archive message must name the real way back, got: %s", result.ForLLM)
	}
	if strings.Contains(result.ForLLM, "skill_rollback can still restore") {
		t.Fatalf("the archive message still promises the false skill_rollback way back: %s", result.ForLLM)
	}
}

func TestSkillArchiveToolRequiresReason(t *testing.T) {
	store := newFakeSkillStore()
	if _, err := store.Create("itv-expiry-report", "ITV report", "ITV expiry report", "body", memory.SkillStatusActive); err != nil {
		t.Fatalf("seed skill: %v", err)
	}

	tool := NewSkillArchiveTool(store)
	for _, args := range []map[string]any{
		{"slug": "itv-expiry-report"},
		{"slug": "itv-expiry-report", "reason": "   "},
		{"reason": "no slug"},
	} {
		result := tool.Execute(context.Background(), args)
		if !result.IsError {
			t.Fatalf("args %v must be rejected", args)
		}
	}
	if store.archivedSlug != "" {
		t.Fatal("a rejected archive must not touch the store")
	}
}

func TestSkillArchiveToolUnknownSlug(t *testing.T) {
	store := newFakeSkillStore()

	tool := NewSkillArchiveTool(store)
	result := tool.Execute(context.Background(), map[string]any{
		"slug":   "does-not-exist",
		"reason": "no such skill",
	})
	if !result.IsError {
		t.Fatal("archiving an unknown slug must fail")
	}
	if !strings.Contains(result.ForLLM, "not found") {
		t.Fatalf("unexpected message: %s", result.ForLLM)
	}
}
