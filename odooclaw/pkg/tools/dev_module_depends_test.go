package tools

import (
	"context"
	"strings"
	"testing"
)

func TestDevModelModuleResolvesTheOwnerModule(t *testing.T) {
	cases := map[string]string{
		"sale.order":       "sale",
		"sale.order.line":  "sale",
		"res.partner":      "base",
		"res.users":        "base",
		"helpdesk.ticket":  "helpdesk_mgmt",
		"product.template": "product",
		"stock.picking":    "stock",
		"account.move":     "account",
		"crm.lead":         "crm",
		"hr.employee":      "hr",
		"project.task":     "project",
		"purchase.order":   "purchase",
		"mail.message":     "mail",
		"x_custom.thing":   "base",
		"unknown_model":    "base",
	}
	for model, want := range cases {
		if got := devModelModule(model); got != want {
			t.Errorf("devModelModule(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestDevDependsArgAlwaysCarriesTheModelModule(t *testing.T) {
	depends, err := devDependsArg(map[string]any{}, "sale.order")
	if err != nil {
		t.Fatalf("depends: %v", err)
	}
	if got := strings.Join(depends, ","); got != "base,sale" {
		t.Fatalf("depends = %s, want base,sale", got)
	}
}

func TestDevDependsArgKeepsTheUserEntries(t *testing.T) {
	// A manual depends entry is additive: it never replaces the resolved
	// dependencies, which are what keeps the registry buildable.
	depends, err := devDependsArg(
		map[string]any{"depends": []any{"web", "sale"}},
		"purchase.order",
	)
	if err != nil {
		t.Fatalf("depends: %v", err)
	}
	if got := strings.Join(depends, ","); got != "base,purchase,sale,web" {
		t.Fatalf("depends = %s, want base,purchase,sale,web", got)
	}
}

func TestDevDependsArgKeepsTheBuilderRequirement(t *testing.T) {
	depends, err := devDependsArg(map[string]any{"depends": "crm"}, "sale.order", "mail")
	if err != nil {
		t.Fatalf("depends: %v", err)
	}
	if got := strings.Join(depends, ","); got != "base,crm,mail,sale" {
		t.Fatalf("depends = %s, want base,crm,mail,sale", got)
	}
}

func TestDevAutomationOnSaleOrderDependsOnSaleAndMail(t *testing.T) {
	// The live failure: an automation inheriting sale.order declared base and
	// mail, and Odoo answered "Model sale.order does not exist in registry".
	client, recorder := newDevModuleServer(t)
	res := NewDevAutomationTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"name":  "Avisar al confirmar",
		"action": map[string]any{
			"message": map[string]any{"body": "Pedido confirmado"},
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest", "'depends': ['base', 'mail', 'sale']")
}
