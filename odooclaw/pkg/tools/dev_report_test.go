package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// devReportPayload is the JSON the tool returns.
type devReportPayload struct {
	Module  string `json:"module"`
	Model   string `json:"model"`
	Title   string `json:"title"`
	Files   []string
	Status  string `json:"status"`
	Applied bool   `json:"applied"`
	Next    string `json:"next"`
}

func TestDevReportBuildsAModuleWithTheReport(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevReportTool(client).Execute(context.Background(), map[string]any{
		"model":             "sale.order",
		"title":             "Pedidos por cliente",
		"orientation":       "landscape",
		"domain":            "[('state','=','sale')]",
		"header_text":       "OdooClaw",
		"footer_text":       "Pagina",
		"menu":              "Pedidos",
		"parent_menu_xmlid": "sale.menu_sale_order",
		"columns": []any{
			map[string]any{"field": "name", "label": "Referencia", "width": 25},
			map[string]any{"field": "partner_id", "label": "Cliente"},
			map[string]any{"field": "amount_total"},
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devReportPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v\n%s", err, res.ForLLM)
	}
	if out.Module != "oc_report_pedidos_por_cliente" || out.Model != "sale.order" || !out.Applied {
		t.Fatalf("unexpected result: %+v", out)
	}
	if out.Status != "applied" {
		t.Fatalf("the change must be applied: %+v", out)
	}

	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest",
		"'version': '18.0.1.0.0'",
		"'license': 'LGPL-3'",
		"'depends': ['base', 'sale', 'web']",
		"'report/oc_report.xml'",
	)
	devAssertContains(t, files["report/oc_report.xml"], "report xml",
		`<template id="oc_report_pedidos_por_cliente_document">`,
		`<t t-foreach="docs" t-as="o">`,
		`<span t-field="o.partner_id"/>`,
		`<th style="width:25%">Referencia</th>`,
		`<th>Cliente</th>`,
		`<th>amount_total</th>`,
		`<field name="orientation">Landscape</field>`,
		`<field name="format">A4</field>`,
		`<field name="report_type">qweb-pdf</field>`,
		`<field name="report_name">oc_report_pedidos_por_cliente.oc_report_pedidos_por_cliente_document</field>`,
		`<field name="domain">[('state','=','sale')]</field>`,
		`OdooClaw`,
		`Pagina`,
		`<menuitem id="menu_oc_report_pedidos_por_cliente" name="Pedidos" parent="sale.menu_sale_order" action="action_report_pedidos_por_cliente"/>`,
	)
}

func TestDevReportRefusesAColumnTheModelDoesNotHave(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevReportTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"title": "Margenes",
		"columns": []any{
			map[string]any{"field": "name"},
			map[string]any{"field": "qty_available_today"},
		},
	})
	if !res.IsError {
		t.Fatalf("an unknown column must be refused: %s", res.ForLLM)
	}
	for _, want := range []string{
		"dev_report refused the request and proposed nothing",
		"field qty_available_today does not exist on sale.order",
		"did you mean qty_available",
	} {
		if !strings.Contains(res.ForLLM, want) {
			t.Fatalf("error missing %q:\n%s", want, res.ForLLM)
		}
	}
	devAssertNoProposal(t, recorder)
}

func TestDevReportValidatesParameters(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "no title",
			args: map[string]any{
				"model":   "sale.order",
				"columns": []any{map[string]any{"field": "name"}},
			},
			want: "title is required",
		},
		{
			name: "no columns",
			args: map[string]any{
				"model": "sale.order",
				"title": "Pedidos",
			},
			want: "columns is required",
		},
		{
			name: "bad orientation",
			args: map[string]any{
				"model":       "sale.order",
				"title":       "Pedidos",
				"orientation": "diagonal",
				"columns":     []any{map[string]any{"field": "name"}},
			},
			want: "orientation must be portrait or landscape",
		},
		{
			name: "bogus domain",
			args: map[string]any{
				"model":   "sale.order",
				"title":   "Pedidos",
				"domain":  "state = sale",
				"columns": []any{map[string]any{"field": "name"}},
			},
			want: "domain must be an Odoo domain list",
		},
		{
			name: "parent menu without menu",
			args: map[string]any{
				"model":             "sale.order",
				"title":             "Pedidos",
				"parent_menu_xmlid": "sale.menu_sale_order",
				"columns":           []any{map[string]any{"field": "name"}},
			},
			want: "parent_menu_xmlid only applies with menu",
		},
		{
			name: "repeated column",
			args: map[string]any{
				"model":   "sale.order",
				"title":   "Pedidos",
				"columns": []any{map[string]any{"field": "name"}, map[string]any{"field": "name"}},
			},
			want: "is repeated",
		},
		{
			name: "bad width",
			args: map[string]any{
				"model":   "sale.order",
				"title":   "Pedidos",
				"columns": []any{map[string]any{"field": "name", "width": "140%"}},
			},
			want: "width must be a percentage",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, recorder := newDevModuleServer(t)
			res := NewDevReportTool(client).Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.ForLLM, tc.want) {
				t.Fatalf("expected %q, got %s", tc.want, res.ForLLM)
			}
			devAssertNoCalls(t, recorder)
		})
	}
}

func TestDevReportWithoutMenuHasNoMenuitem(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevReportTool(client).Execute(context.Background(), map[string]any{
		"model":   "sale.order",
		"title":   "Pedidos",
		"columns": []any{map[string]any{"field": "name"}},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	if strings.Contains(files["report/oc_report.xml"], "<menuitem") {
		t.Fatalf("no menu was asked, so no menuitem may be written:\n%s", files["report/oc_report.xml"])
	}
}
