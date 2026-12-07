package memory

import (
	"os"
	"path/filepath"
	"testing"
)

// The archive is the only retirement path a learned skill has, so it must be
// non-destructive: the row, every version and the Markdown mirror stay.
func TestSkillStoreArchiveIsNonDestructive(t *testing.T) {
	store, workspace := newTestSkillStore(t)

	const slug = "itv-expiry-report"
	if _, err := store.Create(slug, "ITV expiry report", "ITV expiry report on fleet", "Step one", SkillStatusProposed); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if _, err := store.Update(slug, SkillPatch{Body: ptr("Step two")}); err != nil {
		t.Fatalf("seed second version: %v", err)
	}
	mirror := filepath.Join(workspace, "skills", "learned", slug, "SKILL.md")
	before, err := os.ReadFile(mirror)
	if err != nil {
		t.Fatalf("mirror before the archive: %v", err)
	}

	archived, err := store.Archive(slug, "Superseded by the fleet module report")
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if archived.Status != SkillStatusArchived {
		t.Fatalf("status = %q, want %q", archived.Status, SkillStatusArchived)
	}
	// The decision is documented: which skill and why.
	if archived.ArchiveReason != "Superseded by the fleet module report" {
		t.Fatalf("archive reason = %q", archived.ArchiveReason)
	}
	if archived.ArchivedAt == 0 {
		t.Fatal("the archive must record when it happened")
	}

	// Nothing is deleted: the row, its versions and the mirror all survive.
	got, err := store.Get(slug)
	if err != nil {
		t.Fatalf("the archived skill must still be readable: %v", err)
	}
	if got.Body != "Step two" || got.Version != 2 {
		t.Fatalf("the archive changed the skill body: %+v", got)
	}
	versions, err := store.ListVersions(slug)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("the archive must keep every version, got %d", len(versions))
	}
	after, err := os.ReadFile(mirror)
	if err != nil {
		t.Fatalf("the mirror must survive the archive: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("the mirror must not be rewritten by an archive")
	}

	// And it leaves both indexes: neither active nor proposed.
	for _, status := range []string{SkillStatusActive, SkillStatusProposed} {
		rows, err := store.List(status)
		if err != nil {
			t.Fatalf("list %s: %v", status, err)
		}
		for _, row := range rows {
			if row.Slug == slug {
				t.Fatalf("an archived skill must not be listed as %s: %+v", status, rows)
			}
		}
	}
}

// The motive is what makes an archive reviewable, so it is required.
func TestSkillStoreArchiveRequiresReason(t *testing.T) {
	store, _ := newTestSkillStore(t)
	if _, err := store.Create("some-report", "Some report", "Some report", "Step one", SkillStatusActive); err != nil {
		t.Fatalf("seed skill: %v", err)
	}

	if _, err := store.Archive("some-report", "   "); err == nil {
		t.Fatal("archiving without a reason must fail")
	}
	if _, err := store.Archive("does-not-exist", "no such skill"); err == nil {
		t.Fatal("archiving an unknown slug must fail")
	}

	skill, err := store.Get("some-report")
	if err != nil {
		t.Fatalf("the failed archive must leave the skill alone: %v", err)
	}
	if skill.Status != SkillStatusActive {
		t.Fatalf("a failed archive changed the status to %q", skill.Status)
	}
}

// An archived skill can be brought back without losing history, which is what
// makes the archive reversible instead of a delete.
func TestSkillStoreArchiveIsReversible(t *testing.T) {
	store, _ := newTestSkillStore(t)
	if _, err := store.Create("some-report", "Some report", "Some report", "Step one", SkillStatusActive); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if _, err := store.Archive("some-report", "Retired for a month"); err != nil {
		t.Fatalf("archive: %v", err)
	}

	restored, err := store.Update("some-report", SkillPatch{Status: SkillStatusActive})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.Status != SkillStatusActive {
		t.Fatalf("status = %q, want %q", restored.Status, SkillStatusActive)
	}
}

func ptr(value string) *string {
	return &value
}
