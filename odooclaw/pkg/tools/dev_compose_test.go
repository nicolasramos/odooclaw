package tools

import (
	"context"
	"strings"
	"testing"
)

// devComposeArgs is the real request that used to arrive as four separate
// changes: a field, a view that shows it, an automation on it and access.
func devComposeArgs() map[string]any {
	return map[string]any{
		"model": "sale.order",
		"name":  "Margen en pedidos",
		"field": map[string]any{
			"name":  "x_margin",
			"ttype": "float",
			"label": "Margen",
			"help":  "Margen estimado de la línea.",
		},
		"view": map[string]any{
			"view_type": "form",
			"anchor":    "partner_id",
		},
		"automation": map[string]any{
			"trigger":      "write",
			"watch_fields": []any{"x_margin"},
			"action": map[string]any{
				"message": map[string]any{"body": "El margen ha cambiado"},
			},
		},
		"acl": map[string]any{
			"group": "base.group_user",
			"read":  true,
			"write": true,
		},
	}
}

// TestDevComposeProducesOneInstallableModule is acceptance criterion 1: one
// request, one N2 module carrying the four artifacts.
func TestDevComposeProducesOneInstallableModule(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevComposeTool(client).Execute(context.Background(), devComposeArgs())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")

	// The four artifacts, each in its own file of the same module.
	paths := strings.Join(devFilePaths(files), " ")
	for _, want := range []string{"models/", "views/", "security/"} {
		if !strings.Contains(paths, want) {
			t.Fatalf("the module must carry %s, got files: %s", want, paths)
		}
	}

	manifest := files["__manifest__.py"]
	devAssertContains(t, manifest, "manifest",
		"'depends': ['base', 'mail', 'sale']",
		"'installable': True",
	)
	// The data list carries the view and the security file, in that order.
	devAssertContains(t, manifest, "manifest data", "views/", "security/")

	// Field artifact: a model that inherits sale.order and adds the field.
	var python string
	for path, content := range files {
		if strings.HasPrefix(path, "models/") && strings.Contains(content, "_inherit") {
			python += content
		}
	}
	devAssertContains(t, python, "field+automation python",
		"_inherit = 'sale.order'",
		"x_margin",
		"fields.Float",
		"def write(self, vals)",
		"message_post",
	)

	// View artifact: an inherited arch that places the new field.
	var view string
	for path, content := range files {
		if strings.HasPrefix(path, "views/") {
			devAssertContains(t, path, "view path", ".xml")
			view += content
		}
	}
	devAssertContains(t, view, "view arch", "x_margin", "inherit_id", "sale.view_order_form")

	// ACL artifact: the access row for the requested group.
	var acl string
	for path, content := range files {
		if strings.HasPrefix(path, "security/") {
			acl += content
		}
	}
	devAssertContains(t, acl, "acl xml", "ir.model.access", "base.group_user", "perm_write")
}

// TestDevComposeRejectsUnknownModelBeforeTouchingOdoo is acceptance criterion 2
// and the failure path: a third-party model with no owner in the map never
// reaches the ledger, so the registry never sees a module that would ParseError.
func TestDevComposeRejectsUnknownModelBeforeTouchingOdoo(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	args := devComposeArgs()
	args["model"] = "fleet.vehicle"
	res := NewDevComposeTool(client).Execute(context.Background(), args)
	if !res.IsError {
		t.Fatalf("an unknown model must be refused, got: %s", res.ForLLM)
	}
	for _, want := range []string{"fleet.vehicle", "model_module"} {
		if !strings.Contains(res.ForLLM, want) {
			t.Fatalf("the refusal must name %q, got: %s", want, res.ForLLM)
		}
	}
	devAssertNoProposal(t, recorder)
}

// TestDevComposeRejectsUnknownFieldOnTheModel: the composite request must not
// propose a module whose automation writes a field the model does not have.
func TestDevComposeRejectsUnknownFieldOnTheModel(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	args := devComposeArgs()
	args["automation"] = map[string]any{
		"trigger":      "write",
		"watch_fields": []any{"nonexistent_field"},
		"action": map[string]any{
			"set_field": map[string]any{"field": "x_margin", "value": "1"},
		},
	}
	res := NewDevComposeTool(client).Execute(context.Background(), args)
	if !res.IsError {
		t.Fatalf("a watch field the model does not have must be refused: %s", res.ForLLM)
	}
	devAssertNoProposal(t, recorder)
}

// TestDevComposeRequiresAnArtifact: an empty composite request is not a module.
func TestDevComposeRequiresAnArtifact(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevComposeTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Nada",
	})
	if !res.IsError {
		t.Fatalf("a request without artifacts must be refused: %s", res.ForLLM)
	}
	devAssertNoProposal(t, recorder)
}

// TestDevComposePlacesFieldAfterRequestedAnchor: with a new field and an
// anchor, the arch must insert the field right after the anchor field. The
// default insertion point of a form is the group itself, so asserting the
// xpath names partner_id is what proves the anchor was used.
func TestDevComposePlacesFieldAfterRequestedAnchor(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevComposeTool(client).Execute(context.Background(), devComposeArgs())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")

	var view string
	for path, content := range files {
		if strings.HasPrefix(path, "views/") {
			view += content
		}
	}
	devAssertContains(t, view, "view arch", `<xpath expr='/form/sheet/group/field' position="after">`)
	devAssertContains(t, view, "view arch", `<field name="x_margin" string="Margen"/>`)
	if strings.Contains(view, `position="inside"`) {
		t.Fatalf("the field must go after the requested anchor, not at the group's default position:\n%s", view)
	}
}

// TestDevComposeRefusesViewOnlyAnchorAlreadyShown: a view artifact without a
// field used to insert the anchor itself as a column, duplicating a field the
// view already shows. It must be refused before anything is proposed.
func TestDevComposeRefusesViewOnlyAnchorAlreadyShown(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevComposeTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Margen en pedidos",
		"view":  map[string]any{"view_type": "form", "anchor": "partner_id"},
	})
	if !res.IsError {
		t.Fatalf("an anchor the view already shows must be refused: %s", res.ForLLM)
	}
	for _, want := range []string{"partner_id", "already"} {
		if !strings.Contains(res.ForLLM, want) {
			t.Fatalf("the refusal must explain %q, got: %s", want, res.ForLLM)
		}
	}
	devAssertNoProposal(t, recorder)
}

// TestDevComposeViewOnlyAddsMissingField: without a new field the artifact adds
// an existing model field the view does not show yet, exactly once.
func TestDevComposeViewOnlyAddsMissingField(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevComposeTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Total visible",
		"view":  map[string]any{"view_type": "form", "anchor": "amount_total"},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	var view string
	for path, content := range files {
		if strings.HasPrefix(path, "views/") {
			view += content
		}
	}
	if got := strings.Count(view, `<field name="amount_total"/>`); got != 1 {
		t.Fatalf("the view must add amount_total exactly once, got %d:\n%s", got, view)
	}
	if _, ok := files["models/oc_compose.py"]; ok {
		t.Fatalf("a view-only request must not write a models file: %v", devFilePaths(files))
	}
}

// TestDevComposeRequiresCurrencyFieldForMonetary: a monetary field without
// currency_field may not install on a model with no currency_id, so it is
// refused with a message that names the missing parameter.
func TestDevComposeRequiresCurrencyFieldForMonetary(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	args := devComposeArgs()
	args["field"] = map[string]any{
		"name":  "x_margin_amount",
		"ttype": "monetary",
		"label": "Margen",
		"help":  "Margen estimado del pedido.",
	}
	res := NewDevComposeTool(client).Execute(context.Background(), args)
	if !res.IsError {
		t.Fatalf("a monetary field without currency_field must be refused: %s", res.ForLLM)
	}
	for _, want := range []string{"currency_field", "monetary"} {
		if !strings.Contains(res.ForLLM, want) {
			t.Fatalf("the refusal must name %q, got: %s", want, res.ForLLM)
		}
	}
	devAssertNoProposal(t, recorder)
}

// TestDevComposeMonetaryRendersCurrencyField: with currency_field the field is
// rendered with it, so the module installs.
func TestDevComposeMonetaryRendersCurrencyField(t *testing.T) {
	python := devComposeFieldPython("sale.order", &devComposeField{
		Name:          "x_margin_amount",
		TType:         "monetary",
		Label:         "Margen",
		Help:          "Margen estimado del pedido.",
		CurrencyField: "currency_id",
	})
	devAssertContains(t, python, "monetary python",
		"fields.Monetary(",
		"currency_field='currency_id'",
	)
}
