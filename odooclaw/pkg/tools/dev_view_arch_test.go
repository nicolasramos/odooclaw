package tools

import (
	"strings"
	"testing"
)

func TestBuildDevViewArchListInsertsAfterTheLastColumn(t *testing.T) {
	base := `<list><field name="name"/><field name="partner_id"/><control><create name="create"/></control></list>`
	built, err := buildDevViewArch(base, "list", []DevViewColumn{
		{Field: "date_order", Label: "Fecha"},
		{Field: "amount_total"},
	}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := `<data><xpath expr='/list/field[2]' position="after"><field name="date_order" string="Fecha"/><field name="amount_total"/></xpath></data>`
	if built.Arch != want {
		t.Fatalf("arch mismatch\n got: %s\nwant: %s", built.Arch, want)
	}
	if built.Anchor != "/list/field[2]" || built.Position != "after" {
		t.Fatalf("anchor mismatch: %+v", built)
	}
}

func TestBuildDevViewArchListAcceptsTreeAndAnEmptyList(t *testing.T) {
	tree := `<tree><field name="name"/></tree>`
	built, err := buildDevViewArch(tree, "list", []DevViewColumn{{Field: "state"}}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if built.Anchor != "/tree/field" || !strings.Contains(built.Arch, `position="after"`) {
		t.Fatalf("tree view not handled: %+v", built)
	}

	empty := `<list create="false"/>`
	built, err = buildDevViewArch(empty, "list", []DevViewColumn{{Field: "state"}}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if built.Anchor != "/list" || built.Position != "inside" {
		t.Fatalf("an empty list must be filled inside: %+v", built)
	}
}

func TestBuildDevViewArchFormInsertsInsideTheFirstGroup(t *testing.T) {
	base := `<form><sheet><group name="first"><field name="partner_id"/><field name="date_order"/></group><group name="second"><field name="note"/></group></sheet></form>`
	built, err := buildDevViewArch(base, "form", []DevViewColumn{{Field: "x_margin", Label: "Margen"}}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := `<data><xpath expr='/form/sheet/group' position="inside"><field name="x_margin" string="Margen"/></xpath></data>`
	if built.Arch != want {
		t.Fatalf("arch mismatch\n got: %s\nwant: %s", built.Arch, want)
	}
}

// An explicit anchor places the columns right after that field, not at the
// view's default insertion point.
func TestBuildDevViewArchAfterPlacesColumnsAfterTheNamedField(t *testing.T) {
	base := `<form><sheet><group name="first"><field name="partner_id"/><field name="date_order"/></group></sheet></form>`
	built, err := buildDevViewArchAfter(base, "form", []DevViewColumn{{Field: "x_margin", Label: "Margen"}}, "", "partner_id")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := `<data><xpath expr='/form/sheet/group/field' position="after"><field name="x_margin" string="Margen"/></xpath></data>`
	if built.Arch != want {
		t.Fatalf("arch mismatch\n got: %s\nwant: %s", built.Arch, want)
	}
	if built.Anchor != "/form/sheet/group/field" || built.Position != "after" {
		t.Fatalf("unexpected anchor: %+v", built)
	}
}

// The second occurrence keeps its sibling index in the xpath.
func TestBuildDevViewArchAfterIndexesSecondFieldSibling(t *testing.T) {
	base := `<form><sheet><group><field name="name"/><field name="partner_id"/></group></sheet></form>`
	built, err := buildDevViewArchAfter(base, "form", []DevViewColumn{{Field: "x_margin"}}, "", "partner_id")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if built.Anchor != "/form/sheet/group/field[2]" {
		t.Fatalf("the anchor must be the field position, got %q", built.Anchor)
	}
}

// A requested anchor the base view does not have is refused, never silently
// replaced by the default insertion point.
func TestBuildDevViewArchAfterRefusesMissingAnchor(t *testing.T) {
	base := `<form><sheet><group><field name="partner_id"/></group></sheet></form>`
	_, err := buildDevViewArchAfter(base, "form", []DevViewColumn{{Field: "x_margin"}}, "", "nonexistent")
	if err == nil || !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("a missing anchor must name the field, got %v", err)
	}
}

func TestBuildDevViewArchFormWithoutGroupUsesTheLastSheetField(t *testing.T) {
	base := `<form><sheet><field name="partner_id"/><field name="note"/></sheet></form>`
	built, err := buildDevViewArch(base, "form", []DevViewColumn{{Field: "x_margin"}}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if built.Anchor != "/form/sheet/field[2]" || built.Position != "after" {
		t.Fatalf("unexpected anchor: %+v", built)
	}
}

func TestBuildDevViewArchKanbanInsertsInTheCardBeforeItsLastElement(t *testing.T) {
	base := `<kanban><templates><t t-name="card"><div class="o_kanban_record_body"><field name="name"/></div><footer><field name="user_id"/></footer></t></templates></kanban>`
	built, err := buildDevViewArch(base, "kanban", []DevViewColumn{{Field: "phone"}}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := `<data><xpath expr='/kanban/templates/t/footer' position="before"><div class="text-muted"><field name="phone"/></div></xpath></data>`
	if built.Arch != want {
		t.Fatalf("arch mismatch\n got: %s\nwant: %s", built.Arch, want)
	}
}

func TestBuildDevViewArchRefusesTheWrongViewType(t *testing.T) {
	form := `<form><sheet><group><field name="name"/></group></sheet></form>`
	if _, err := buildDevViewArch(form, "list", []DevViewColumn{{Field: "name"}}, ""); err == nil ||
		!strings.Contains(err.Error(), "not a list view") {
		t.Fatalf("a form arch as a list view must fail, got %v", err)
	}
	if _, err := buildDevViewArch(`<list/>`, "kanban", []DevViewColumn{{Field: "name"}}, ""); err == nil ||
		!strings.Contains(err.Error(), "not a kanban view") {
		t.Fatalf("a list arch as a kanban view must fail, got %v", err)
	}
	if _, err := buildDevViewArch(`<list/>`, "form", []DevViewColumn{{Field: "name"}}, ""); err == nil ||
		!strings.Contains(err.Error(), "not a form view") {
		t.Fatalf("a list arch as a form view must fail, got %v", err)
	}
}

func TestBuildDevViewArchWritesTheOrderOnTheList(t *testing.T) {
	base := `<list><field name="name"/></list>`
	built, err := buildDevViewArch(base, "list", []DevViewColumn{{Field: "partner_id"}}, "date_order desc")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(built.Arch, `position="attributes"><attribute name="default_order">date_order desc</attribute>`) {
		t.Fatalf("order not written into the list: %s", built.Arch)
	}
	if _, err := buildDevViewArch(base, "form", nil, "date_order desc"); err == nil ||
		!strings.Contains(err.Error(), "only applies to list views") {
		t.Fatalf("order on a form view must fail, got %v", err)
	}
	if _, err := buildDevViewArch(base, "list", []DevViewColumn{{Field: "name"}}, "date_order; drop table"); err == nil {
		t.Fatalf("a bogus order must fail")
	}
}

func TestBuildDevViewArchEscapesLabels(t *testing.T) {
	built, err := buildDevViewArch(`<list/>`, "list", []DevViewColumn{
		{Field: "x_note", Label: `A & B "total" <ok>`},
	}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"&amp;", "&quot;", "&lt;", "&gt;"} {
		if !strings.Contains(built.Arch, want) {
			t.Fatalf("label not escaped (%q missing): %s", want, built.Arch)
		}
	}
}

func TestBuildDevViewArchRequiresSomethingToDo(t *testing.T) {
	if _, err := buildDevViewArch(`<list/>`, "list", nil, ""); err == nil {
		t.Fatal("an empty request must fail")
	}
}
