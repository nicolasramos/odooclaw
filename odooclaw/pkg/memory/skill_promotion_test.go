package memory

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromoteSessionCloseWritesProposedSkill(t *testing.T) {
	store, workspace := newTestSkillStore(t)
	promoter := NewSkillPromoter(store)

	record := SessionClose{
		Subject:    "Reconcile bank statement lines",
		Agreements: []string{"Only matched lines are auto-reconciled"},
		IDs:        []string{"account.bank.statement/88"},
		Procedure: []string{
			"Open the statement",
			"Match lines by reference",
			"Validate the statement",
		},
	}

	result, err := promoter.PromoteSessionClose(record)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if result.Action != PromotionActionWrite {
		t.Fatalf("action = %q, want %q", result.Action, PromotionActionWrite)
	}
	if result.Slug != "reconcile-bank-statement-lines" {
		t.Fatalf("slug = %q, want the subject slug", result.Slug)
	}
	if result.Status != SkillStatusProposed {
		t.Fatalf("status = %q, want %q", result.Status, SkillStatusProposed)
	}

	// Acceptance criterion 1: a row with status=proposed in skills.sqlite.
	skill, err := store.Get(result.Slug)
	if err != nil {
		t.Fatalf("the promoted skill must exist in the store: %v", err)
	}
	if skill.Status != SkillStatusProposed {
		t.Fatalf("stored status = %q, want %q", skill.Status, SkillStatusProposed)
	}
	if skill.Version != 1 {
		t.Fatalf("stored version = %d, want 1", skill.Version)
	}
	assertProposedRowInSQLite(t, store.DBPath(), result.Slug)

	// Acceptance criterion 1, second half: the active index must not show it.
	active, err := store.List(SkillStatusActive)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	for _, row := range active {
		if row.Slug == result.Slug {
			t.Fatalf("a proposed skill must not appear in the active index: %+v", active)
		}
	}

	// Acceptance criterion 5: the Markdown mirror exists and carries the body.
	mirror := filepath.Join(workspace, "skills", "learned", result.Slug, "SKILL.md")
	raw, err := os.ReadFile(mirror)
	if err != nil {
		t.Fatalf("expected the SKILL.md mirror: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"Only matched lines are auto-reconciled", "account.bank.statement/88", "Match lines by reference"} {
		if !strings.Contains(content, want) {
			t.Fatalf("mirror is missing %q:\n%s", want, content)
		}
	}
}

// Acceptance criterion 2: a session without a repeatable procedure must leave
// nothing behind — no row, no mirror.
func TestPromoteSessionCloseWithoutProcedureWritesNothing(t *testing.T) {
	store, workspace := newTestSkillStore(t)
	promoter := NewSkillPromoter(store)

	result, err := promoter.PromoteSessionClose(SessionClose{
		Subject:    "Asked about opening hours",
		Agreements: []string{"Nothing to change"},
		IDs:        []string{"res.partner/3"},
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if result.Action != PromotionActionNone {
		t.Fatalf("action = %q, want %q", result.Action, PromotionActionNone)
	}
	if !strings.Contains(strings.ToLower(result.Reason), "procedure") {
		t.Fatalf("reason should explain the missing procedure, got %q", result.Reason)
	}

	rows, err := store.List("")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("nothing must be stored, got %+v", rows)
	}
	if _, err := os.Stat(filepath.Join(workspace, "skills", "learned")); !os.IsNotExist(err) {
		t.Fatalf("no mirror directory must be created, stat err = %v", err)
	}
}

// Acceptance criterion 3: an existing slug is patched, never duplicated. The
// slug is patchable only when it is out of the prompt index (proposed or
// archived), so this seeds a proposed skill.
func TestPromoteSessionClosePatchesExistingSlug(t *testing.T) {
	store, _ := newTestSkillStore(t)
	promoter := NewSkillPromoter(store)

	const slug = "reconcile-bank-statement-lines"
	if _, err := store.Create(slug, "Reconcile bank statement lines", "Reconcile bank statement lines", "Old body", SkillStatusProposed); err != nil {
		t.Fatalf("seed existing skill: %v", err)
	}

	result, err := promoter.PromoteSessionClose(SessionClose{
		Subject: "Reconcile bank statement lines",
		Procedure: []string{
			"Open the statement",
			"Match lines by reference",
			"Validate the statement",
		},
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if result.Action != PromotionActionPatch {
		t.Fatalf("action = %q, want %q", result.Action, PromotionActionPatch)
	}
	if result.Version != 2 {
		t.Fatalf("version = %d, want 2", result.Version)
	}

	rows, err := store.List("")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the slug must not be duplicated, got %+v", rows)
	}

	skill, err := store.Get(slug)
	if err != nil {
		t.Fatalf("get patched skill: %v", err)
	}
	if !strings.Contains(skill.Body, "Match lines by reference") {
		t.Fatalf("the patch did not reach the body:\n%s", skill.Body)
	}
	// A promotion never demotes a live skill out of the prompt index: the
	// status of the existing skill is preserved.
	if skill.Status != SkillStatusProposed {
		t.Fatalf("status = %q, want the existing %q to be preserved", skill.Status, SkillStatusProposed)
	}

	versions, err := store.ListVersions(slug)
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("the patch must keep history, got %d versions", len(versions))
	}
}

// NRA-6015 fix 2: a close must never rewrite a skill that is already live. An
// active skill is part of the prompt index, so letting a session close patch it
// would push unreviewed text straight into every later run. The slug is left
// untouched and the close reports a skip instead.
func TestPromoteSessionCloseSkipsActiveSkill(t *testing.T) {
	store, _ := newTestSkillStore(t)
	promoter := NewSkillPromoter(store)

	const slug = "reconcile-bank-statement-lines"
	if _, err := store.Create(slug, "Reconcile bank statement lines", "Reconcile bank statement lines", "Old body", SkillStatusActive); err != nil {
		t.Fatalf("seed active skill: %v", err)
	}

	result, err := promoter.PromoteSessionClose(SessionClose{
		Subject: "Reconcile bank statement lines",
		Procedure: []string{
			"Open the statement",
			"Match lines by reference",
			"Validate the statement",
		},
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if result.Action != PromotionActionSkipped {
		t.Fatalf("action = %q, want %q", result.Action, PromotionActionSkipped)
	}
	if result.Slug != slug {
		t.Fatalf("slug = %q, want the untouched %q", result.Slug, slug)
	}

	// The live skill must be byte-identical to what it was before the close.
	skill, err := store.Get(slug)
	if err != nil {
		t.Fatalf("get skill: %v", err)
	}
	if skill.Body != "Old body" {
		t.Fatalf("a close rewrote the body of a live skill:\n%s", skill.Body)
	}
	if skill.Version != 1 {
		t.Fatalf("version = %d, want 1: a live skill must not gain a version", skill.Version)
	}
	if skill.Status != SkillStatusActive {
		t.Fatalf("status = %q, want %q", skill.Status, SkillStatusActive)
	}
}

// An archived slug is out of the index, so a close may still patch it.
func TestPromoteSessionClosePatchesArchivedSlug(t *testing.T) {
	store, _ := newTestSkillStore(t)
	promoter := NewSkillPromoter(store)

	const slug = "reconcile-bank-statement-lines"
	if _, err := store.Create(slug, "Reconcile bank statement lines", "Reconcile bank statement lines", "Old body", SkillStatusActive); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if _, err := store.Archive(slug, "Superseded"); err != nil {
		t.Fatalf("archive: %v", err)
	}

	result, err := promoter.PromoteSessionClose(SessionClose{
		Subject:   "Reconcile bank statement lines",
		Procedure: []string{"Open the statement", "Match lines by reference"},
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if result.Action != PromotionActionPatch {
		t.Fatalf("action = %q, want %q", result.Action, PromotionActionPatch)
	}
}

func TestSkillSlugForSubject(t *testing.T) {
	cases := []struct {
		subject string
		want    string
	}{
		{"Reconcile bank statement lines", "reconcile-bank-statement-lines"},
		{"Invoice Rounding!", "invoice-rounding"},
		// Spanish subjects are the real input: accents and case must go.
		{"Creación de una posición fiscal", "creacion-de-una-posicion-fiscal"},
		{"  Trailing spaces  ", "trailing-spaces"},
		{"", defaultPromotionSlug},
		{"?!?", defaultPromotionSlug},
		{"a", defaultPromotionSlug},
	}
	for _, tc := range cases {
		got, err := SkillSlugForSubject(tc.subject)
		if err != nil {
			t.Fatalf("slug for %q: %v", tc.subject, err)
		}
		if got != tc.want {
			t.Fatalf("slug for %q = %q, want %q", tc.subject, got, tc.want)
		}
	}

	long, err := SkillSlugForSubject(strings.Repeat("word ", 40))
	if err != nil {
		t.Fatalf("slug for a long subject: %v", err)
	}
	if len(long) > 64 || strings.HasSuffix(long, "-") {
		t.Fatalf("long subject produced an out-of-range slug: %q (%d)", long, len(long))
	}
	if _, err := ValidateSkillSlug(long); err != nil {
		t.Fatalf("the long slug must satisfy the store rule: %v", err)
	}
}

// assertProposedRowInSQLite reads skills.sqlite directly: the acceptance
// evidence is a row in that file, not only an in-memory object.
func assertProposedRowInSQLite(t *testing.T, dbPath, slug string) {
	t.Helper()

	db, err := sql.Open(sqliteDriver, dbPath)
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer db.Close()

	var status string
	if err := db.QueryRow(`SELECT status FROM skills WHERE slug = ?`, slug).Scan(&status); err != nil {
		t.Fatalf("expected a row for %q in skills.sqlite: %v", slug, err)
	}
	if status != SkillStatusProposed {
		t.Fatalf("skills.sqlite row status = %q, want %q", status, SkillStatusProposed)
	}
}
