package memory

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestSkillStore(t *testing.T) (*SkillStore, string) {
	t.Helper()
	workspace := t.TempDir()
	store := NewSkillStore(workspace)
	if store.initErr != nil {
		t.Fatalf("init skill store: %v", store.initErr)
	}
	return store, workspace
}

func TestSkillStoreCreatePersistsAndMirrors(t *testing.T) {
	store, workspace := newTestSkillStore(t)

	skill, err := store.Create(
		"odoo-invoice-rounding",
		"Invoice rounding",
		"Handle Odoo invoice rounding differences",
		"# Procedure\n\nUse the rounding account.",
		SkillStatusActive,
	)
	if err != nil {
		t.Fatalf("create skill: %v", err)
	}
	if skill.Version != 1 || skill.Status != SkillStatusActive {
		t.Fatalf("unexpected skill header: %+v", skill)
	}

	if _, err := os.Stat(store.DBPath()); err != nil {
		t.Fatalf("expected skills db to exist: %v", err)
	}

	mirror := filepath.Join(workspace, "skills", "learned", "odoo-invoice-rounding", "SKILL.md")
	raw, err := os.ReadFile(mirror)
	if err != nil {
		t.Fatalf("expected SKILL.md mirror: %v", err)
	}
	content := string(raw)
	for _, want := range []string{
		"---\n",
		"name: 'Invoice rounding'\n",
		"description: 'Handle Odoo invoice rounding differences'\n",
		"version: 1\n",
		"Use the rounding account.",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("mirror missing %q:\n%s", want, content)
		}
	}

	got, err := store.Get("odoo-invoice-rounding")
	if err != nil {
		t.Fatalf("get skill: %v", err)
	}
	if got.Body != "# Procedure\n\nUse the rounding account." {
		t.Fatalf("unexpected body: %q", got.Body)
	}
	if got.Description != "Handle Odoo invoice rounding differences" {
		t.Fatalf("unexpected description: %q", got.Description)
	}
}

func TestSkillStoreCreateDuplicate(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("dup-skill", "Dup", "first", "body one", SkillStatusActive); err != nil {
		t.Fatalf("first create: %v", err)
	}
	_, err := store.Create("dup-skill", "Dup", "second", "body two", SkillStatusActive)
	if !errors.Is(err, ErrSkillExists) {
		t.Fatalf("expected ErrSkillExists, got %v", err)
	}

	got, err := store.Get("dup-skill")
	if err != nil {
		t.Fatalf("get skill: %v", err)
	}
	if got.Body != "body one" || got.Description != "first" {
		t.Fatalf("duplicate create overwrote the skill: %+v", got)
	}
}

func TestSkillStoreInvalidSlug(t *testing.T) {
	store, _ := newTestSkillStore(t)

	cases := []string{
		"",
		"ab",
		"AB",
		"-abc",
		"a b c",
		"skill_underscore",
		strings.Repeat("a", 65),
	}
	for _, slug := range cases {
		t.Run(slug, func(t *testing.T) {
			_, err := store.Create(slug, "Name", "description", "body", SkillStatusActive)
			if !errors.Is(err, ErrInvalidSkillSlug) {
				t.Fatalf("expected ErrInvalidSkillSlug for %q, got %v", slug, err)
			}
		})
	}
}

func TestSkillStoreRejectsLongDescriptionAndEmptyBody(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("long-desc", "Name", strings.Repeat("x", 61), "body", SkillStatusActive); err == nil {
		t.Fatal("expected description length error")
	}
	if _, err := store.Create("empty-body", "Name", "short", "   ", SkillStatusActive); err == nil {
		t.Fatal("expected empty body error")
	}
}

func TestSkillStoreUpdateBumpsVersionAndKeepsHistory(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("versioned-skill", "Versioned", "first description", "body v1", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}

	newBody := "body v2"
	updated, err := store.Update("versioned-skill", SkillPatch{Body: &newBody})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Version != 2 || updated.Body != "body v2" || updated.Description != "first description" {
		t.Fatalf("unexpected update result: %+v", updated)
	}

	newDescription := "second description"
	updated, err = store.Update("versioned-skill", SkillPatch{Description: &newDescription})
	if err != nil {
		t.Fatalf("update description: %v", err)
	}
	if updated.Version != 3 || updated.Description != "second description" || updated.Body != "body v2" {
		t.Fatalf("unexpected second update: %+v", updated)
	}

	versions, err := store.ListVersions("versioned-skill")
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 3 {
		t.Fatalf("expected 3 versions, got %d", len(versions))
	}
	if versions[0].Body != "body v1" {
		t.Fatalf("version 1 body was not preserved: %+v", versions[0])
	}
	if versions[2].Version != 3 || versions[2].Description != "second description" {
		t.Fatalf("version 3 snapshot wrong: %+v", versions[2])
	}
}

func TestSkillStorePatchMissingSkill(t *testing.T) {
	store, _ := newTestSkillStore(t)

	body := "body"
	_, err := store.Update("missing-skill", SkillPatch{Body: &body})
	if !errors.Is(err, ErrSkillNotFound) {
		t.Fatalf("expected ErrSkillNotFound, got %v", err)
	}
}

func TestSkillStoreUpdateRequiresAField(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("needs-patch", "Needs", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Update("needs-patch", SkillPatch{}); err == nil {
		t.Fatal("expected error for empty patch")
	}
}

func TestSkillStoreListFiltersStatusAndIsOrdered(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("beta-skill", "Beta", "beta description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create beta: %v", err)
	}
	if _, err := store.Create("alpha-skill", "Alpha", "alpha description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create alpha: %v", err)
	}
	if _, err := store.Create("gamma-skill", "Gamma", "gamma description", "body", SkillStatusProposed); err != nil {
		t.Fatalf("create gamma: %v", err)
	}

	active, err := store.List(SkillStatusActive)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("expected 2 active skills, got %d", len(active))
	}
	if active[0].Slug != "alpha-skill" || active[1].Slug != "beta-skill" {
		t.Fatalf("expected slug ordering, got %q, %q", active[0].Slug, active[1].Slug)
	}
	if active[0].Body != "" {
		t.Fatalf("list should not load bodies, got %q", active[0].Body)
	}

	proposed, err := store.List(SkillStatusProposed)
	if err != nil {
		t.Fatalf("list proposed: %v", err)
	}
	if len(proposed) != 1 || proposed[0].Slug != "gamma-skill" {
		t.Fatalf("unexpected proposed list: %+v", proposed)
	}

	all, err := store.List("")
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 skills with empty status, got %d", len(all))
	}
}

func TestSkillStoreRollbackRestoresAsNewVersion(t *testing.T) {
	store, workspace := newTestSkillStore(t)

	if _, err := store.Create("rollback-skill", "Rollback", "first", "body v1", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	v2 := "body v2"
	if _, err := store.Update("rollback-skill", SkillPatch{Body: &v2}); err != nil {
		t.Fatalf("update v2: %v", err)
	}
	v3 := "body v3"
	if _, err := store.Update("rollback-skill", SkillPatch{Body: &v3}); err != nil {
		t.Fatalf("update v3: %v", err)
	}

	restored, err := store.Rollback("rollback-skill", 1)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if restored.Version != 4 {
		t.Fatalf("expected version 4 after rollback, got %d", restored.Version)
	}
	if restored.Body != "body v1" {
		t.Fatalf("expected body v1 restored, got %q", restored.Body)
	}

	mirror, err := os.ReadFile(filepath.Join(workspace, "skills", "learned", "rollback-skill", "SKILL.md"))
	if err != nil {
		t.Fatalf("read mirror: %v", err)
	}
	if !strings.Contains(string(mirror), "version: 4") || !strings.Contains(string(mirror), "body v1") {
		t.Fatalf("mirror was not refreshed after rollback:\n%s", string(mirror))
	}

	versions, err := store.ListVersions("rollback-skill")
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 4 || versions[3].Body != "body v1" {
		t.Fatalf("unexpected history after rollback: %+v", versions)
	}
}

func TestSkillStoreRollbackUnknownVersion(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("rollback-skill", "Rollback", "first", "body v1", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Rollback("rollback-skill", 9); !errors.Is(err, ErrSkillVersionNotFound) {
		t.Fatalf("expected ErrSkillVersionNotFound, got %v", err)
	}
	if _, err := store.Rollback("missing-skill", 1); !errors.Is(err, ErrSkillNotFound) {
		t.Fatalf("expected ErrSkillNotFound, got %v", err)
	}
}

func TestSkillStoreTouchUsage(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("used-skill", "Used", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := store.TouchUsage("used-skill"); err != nil {
		t.Fatalf("touch: %v", err)
	}
	if err := store.TouchUsage("used-skill"); err != nil {
		t.Fatalf("second touch: %v", err)
	}

	got, err := store.Get("used-skill")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.UsageCount != 2 || got.LastUsedAt == 0 {
		t.Fatalf("usage counters not updated: %+v", got)
	}

	if err := store.TouchUsage("missing-skill"); !errors.Is(err, ErrSkillNotFound) {
		t.Fatalf("expected ErrSkillNotFound, got %v", err)
	}
}

func TestSkillStoreReopensExistingDatabase(t *testing.T) {
	workspace := t.TempDir()
	first := NewSkillStore(workspace)
	if _, err := first.Create("persisted-skill", "Persisted", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}

	second := NewSkillStore(workspace)
	got, err := second.Get("persisted-skill")
	if err != nil {
		t.Fatalf("get after reopen: %v", err)
	}
	if got.Version != 1 || got.Body != "body" {
		t.Fatalf("unexpected reopened skill: %+v", got)
	}
}

// NRA-6015 fix 1: archiving must be reversible. Restore brings a retired skill
// back and clears the archive stamp, so the skill returns to the index with the
// record of why it was retired gone.
func TestSkillStoreRestoreReversesArchive(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("retired-skill", "Retired", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Archive("retired-skill", "Superseded"); err != nil {
		t.Fatalf("archive: %v", err)
	}

	restored, err := store.Restore("retired-skill", SkillStatusActive)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.Status != SkillStatusActive {
		t.Fatalf("status = %q, want %q", restored.Status, SkillStatusActive)
	}
	if restored.ArchivedAt != 0 || restored.ArchiveReason != "" {
		t.Fatalf("restore must clear the archive stamp, got at=%d reason=%q", restored.ArchivedAt, restored.ArchiveReason)
	}

	// The archive stamp is cleared in the database too, not only in the
	// returned struct: a second reader must see the same.
	got, err := store.Get("retired-skill")
	if err != nil {
		t.Fatalf("get after restore: %v", err)
	}
	if got.ArchivedAt != 0 || got.ArchiveReason != "" {
		t.Fatalf("the stored skill still carries an archive stamp: %+v", got)
	}

	// The restored skill is back in the active index.
	active, err := store.List(SkillStatusActive)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	found := false
	for _, row := range active {
		if row.Slug == "retired-skill" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a restored skill must be in the active index: %+v", active)
	}
}

// Restoring a skill that is not archived is a no-op that reports the current
// status, so the caller is never told a skill was restored when it was already
// live.
func TestSkillStoreRestoreIsIdempotentForNonArchived(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("live-skill", "Live", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}

	restored, err := store.Restore("live-skill", SkillStatusActive)
	if err != nil {
		t.Fatalf("restore a live skill: %v", err)
	}
	if restored.Status != SkillStatusActive {
		t.Fatalf("status = %q, want %q", restored.Status, SkillStatusActive)
	}

	if _, err := store.Restore("missing-skill", SkillStatusActive); !errors.Is(err, ErrSkillNotFound) {
		t.Fatalf("expected ErrSkillNotFound, got %v", err)
	}
}

// NRA-6015 fix 4: Restore must honour the status the caller asks for, so a
// restore in propose mode lands the skill back as proposed — out of the prompt
// index — instead of publishing it as active.
func TestSkillStoreRestoreToProposedStaysOutOfIndex(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("proposed-skill", "Proposed", "description", "body", SkillStatusProposed); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Archive("proposed-skill", "Superseded"); err != nil {
		t.Fatalf("archive: %v", err)
	}

	restored, err := store.Restore("proposed-skill", SkillStatusProposed)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.Status != SkillStatusProposed {
		t.Fatalf("status = %q, want %q", restored.Status, SkillStatusProposed)
	}
	if restored.ArchivedAt != 0 || restored.ArchiveReason != "" {
		t.Fatalf("restore must clear the archive stamp, got at=%d reason=%q", restored.ArchivedAt, restored.ArchiveReason)
	}

	// A skill restored as proposed must NOT be in the active index.
	active, err := store.List(SkillStatusActive)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	for _, row := range active {
		if row.Slug == "proposed-skill" {
			t.Fatalf("a skill restored as proposed must stay out of the active index: %+v", active)
		}
	}
}

// Restore rejects an empty or unknown target status rather than silently
// defaulting to active — a restore that publishes on a typo would be exactly
// the defect this fix exists to prevent.
func TestSkillStoreRestoreRejectsBadStatus(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("retired-skill", "Retired", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Archive("retired-skill", "Superseded"); err != nil {
		t.Fatalf("archive: %v", err)
	}

	// "" is rejected (a restore must name its target); the rest are statuses the
	// store does not know. Case and surrounding space are NOT in this list: the
	// store deliberately normalises "ACTIVE " to active.
	for _, bad := range []string{"", "   ", "published", "live", "retired"} {
		if _, err := store.Restore("retired-skill", bad); err == nil {
			t.Fatalf("restore with status %q must be rejected", bad)
		}
	}

	// The rejected restores must not have changed the stored status.
	got, err := store.Get("retired-skill")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status != SkillStatusArchived {
		t.Fatalf("a rejected restore must not change the status, got %q", got.Status)
	}
}

// Archiving records when the skill was retired: updated_at must move, so the
// row's last-modified stamp reflects the archive decision. The create and the
// archive can land in the same wall-clock second, so the stored updated_at is
// pushed into the past first to make the bump observable.
func TestSkillStoreArchiveBumpsUpdatedAt(t *testing.T) {
	store, _ := newTestSkillStore(t)

	if _, err := store.Create("stamped-skill", "Stamped", "description", "body", SkillStatusActive); err != nil {
		t.Fatalf("create: %v", err)
	}

	db, err := sql.Open(sqliteDriver, store.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE skills SET updated_at = 1 WHERE slug = ?`, "stamped-skill"); err != nil {
		t.Fatalf("age the row: %v", err)
	}

	before, err := store.Get("stamped-skill")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if before.UpdatedAt != 1 {
		t.Fatalf("seed updated_at = %d, want 1", before.UpdatedAt)
	}

	archived, err := store.Archive("stamped-skill", "Superseded")
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if archived.UpdatedAt <= 1 {
		t.Fatalf("archive must bump updated_at, got %d", archived.UpdatedAt)
	}

	got, err := store.Get("stamped-skill")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.UpdatedAt <= 1 {
		t.Fatalf("the stored updated_at must reflect the archive, got %d", got.UpdatedAt)
	}
}
