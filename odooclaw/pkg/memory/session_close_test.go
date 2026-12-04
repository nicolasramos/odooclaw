package memory

import (
	"strings"
	"testing"
)

// T2 — the close record is what links a finished session to a skill, so the
// summary has to carry the three things the spec asks for: what was agreed,
// which ids were touched and the procedure that was followed.
func TestSessionCloseSummaryCarriesAgreementsIDsAndProcedure(t *testing.T) {
	c := SessionClose{
		Subject:    "Reverse charge position on supplier invoices",
		Agreements: []string{"Client confirms the 4% surcharge applies"},
		IDs:        []string{"res.partner/12", "account.move/340"},
		Procedure: []string{
			"Find the draft invoice",
			"Apply the fiscal position",
			"Validate and reconcile",
		},
	}

	summary := c.BuildSummary()
	for _, want := range []string{
		"Reverse charge position on supplier invoices",
		"Client confirms the 4% surcharge applies",
		"res.partner/12",
		"account.move/340",
		"Apply the fiscal position",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary is missing %q:\n%s", want, summary)
		}
	}
	for _, section := range []string{"Agreed", "Ids touched", "Procedure"} {
		if !strings.Contains(summary, section) {
			t.Fatalf("summary is missing the %q section:\n%s", section, summary)
		}
	}
}

// A repeatable procedure is an ordered set of steps that can be run again. One
// ad-hoc note is not a procedure, and blank steps must not fake one.
func TestSessionCloseRepeatableProcedureNeedsOrderedSteps(t *testing.T) {
	single := SessionClose{Subject: "one note", Procedure: []string{"Restart the container"}}
	if single.RepeatableProcedure() {
		t.Fatal("a single ad-hoc step must not count as a repeatable procedure")
	}

	repeatable := SessionClose{Procedure: []string{"Step one", "Step two"}}
	if !repeatable.RepeatableProcedure() {
		t.Fatal("two ordered steps must count as a repeatable procedure")
	}

	blanks := SessionClose{Procedure: []string{"   ", "", "Only real step"}}
	if blanks.RepeatableProcedure() {
		t.Fatal("blank steps must not be counted as procedure steps")
	}

	empty := SessionClose{Subject: "chat"}
	if empty.RepeatableProcedure() {
		t.Fatal("a session without a procedure is not repeatable")
	}
}

func TestCloseSessionPersistsSummaryAndPromotionNote(t *testing.T) {
	store := NewSessionMemoryStore(t.TempDir())

	mem, err := store.CloseSession("whatsapp:123", SessionClose{
		Subject:   "ITV expiry report",
		Procedure: []string{"Open fleet", "Run dev_report"},
	})
	if err != nil {
		t.Fatalf("close session: %v", err)
	}
	if mem.Closed == nil {
		t.Fatal("closed session must keep a close record")
	}
	if mem.Closed.Summary == "" {
		t.Fatal("close record must carry the generated summary")
	}
	if mem.Closed.ClosedAt == 0 {
		t.Fatal("close record must carry a close timestamp")
	}

	// The promotion note is written after the promotion attempt, so a run with
	// promotion disabled still leaves a visible trace in the close record.
	if err := store.SetPromotionNote("whatsapp:123", "Proposed skill 'itv-expiry-report' (skill_write)."); err != nil {
		t.Fatalf("set promotion note: %v", err)
	}

	reloaded, err := store.Load("whatsapp:123")
	if err != nil {
		t.Fatalf("reload session: %v", err)
	}
	if reloaded.Closed == nil {
		t.Fatal("close record must survive a reload")
	}
	if !strings.Contains(reloaded.Closed.Promotion, "itv-expiry-report") {
		t.Fatalf("promotion note was not persisted: %+v", reloaded.Closed)
	}
}
