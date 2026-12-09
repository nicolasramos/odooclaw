package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// devACLPayload is the JSON the tool returns.
type devACLPayload struct {
	Module  string         `json:"module"`
	Model   string         `json:"model"`
	Group   string         `json:"group"`
	Rule    string         `json:"rule"`
	Applied bool           `json:"applied"`
	Perms   map[string]any `json:"permissions"`
}

func TestDevACLBuildsTheAccessAndTheRule(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{
		"model":  "sale.order",
		"group":  "base.group_user",
		"read":   true,
		"write":  true,
		"create": false,
		"delete": false,
		"rule": map[string]any{
			"name":   "Solo los pedidos del comercial",
			"domain": "[('user_id','=',user.id)]",
		},
	})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	var out devACLPayload
	if err := json.Unmarshal([]byte(res.ForLLM), &out); err != nil {
		t.Fatalf("result is not JSON: %v\n%s", err, res.ForLLM)
	}
	if out.Module != "oc_acl_sale_order_base_group_user" || out.Group != "base.group_user" || !out.Applied {
		t.Fatalf("unexpected result: %+v", out)
	}
	if out.Perms["write"] != true || out.Perms["create"] != false {
		t.Fatalf("unexpected permissions: %+v", out.Perms)
	}

	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest",
		"'depends': ['base', 'sale']",
		"'security/oc_acl.xml'",
	)
	devAssertContains(t, files["security/oc_acl.xml"], "acl xml",
		`<record id="access_oc_acl_sale_order_base_group_user" model="ir.model.access">`,
		`<field name="model_id" search="[('model','=','sale.order')]"/>`,
		`<field name="group_id" ref="base.group_user"/>`,
		`<field name="perm_read" eval="True"/>`,
		`<field name="perm_write" eval="True"/>`,
		`<field name="perm_create" eval="False"/>`,
		`<field name="perm_unlink" eval="False"/>`,
		`<record id="rule_oc_acl_sale_order_base_group_user" model="ir.rule">`,
		`<field name="domain_force">[('user_id','=',user.id)]</field>`,
		`<field name="groups" eval="[Command.set([ref('base.group_user')])]"/>`,
	)
}

func TestDevACLUsesTheDefaultGroupAndPermissions(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{"model": "crm.lead"})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "crm.lead")
	devAssertContains(t, files["security/oc_acl.xml"], "acl xml",
		`<field name="group_id" ref="base.group_user"/>`,
		`<field name="perm_read" eval="True"/>`,
		`<field name="perm_write" eval="False"/>`,
	)
	if strings.Contains(files["security/oc_acl.xml"], "ir.rule") {
		t.Fatalf("no rule was asked, so none may be written:\n%s", files["security/oc_acl.xml"])
	}
}

func TestDevACLRefusesAnUnknownModel(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{"model": "sale.unknown_model"})
	if !res.IsError || !strings.Contains(res.ForLLM, "returned no fields for sale.unknown_model") {
		t.Fatalf("an unknown model must be refused: %s", res.ForLLM)
	}
	devAssertNoProposal(t, recorder)
}

func TestDevACLRefusesABadGroup(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"group": "Sales / Administrator",
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "must be a full xmlid") {
		t.Fatalf("a group name is not an xmlid: %s", res.ForLLM)
	}
	devAssertNoCalls(t, recorder)
}

// An invented xmlid matches the pattern, so only ir.model.data can refuse it.
// Without this check the ledger accepts the module and the install dies with a
// ParseError on security/oc_acl.xml.
func TestDevACLRefusesAGroupThatDoesNotExist(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{
		"model": "res.partner",
		"group": "base.group_internal_users",
	})
	if !res.IsError {
		t.Fatalf("a group that does not exist must be refused: %s", res.ForLLM)
	}
	devAssertContains(t, res.ForLLM, "unknown group",
		`group "base.group_internal_users" does not exist in Odoo`,
		"base.group_user",
		"base.group_system",
		"base.group_portal",
		"sales_team.group_sale_salesman",
		"stock.group_stock_user",
		"account.group_account_invoice",
		"project.group_project_user",
		"hr.group_hr_user",
	)
	devAssertNoProposal(t, recorder)
}

func TestDevACLAcceptsAGroupThatExists(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"group": "sales_team.group_sale_salesman",
	})
	if res.IsError {
		t.Fatalf("a real group must be accepted: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["security/oc_acl.xml"], "acl xml",
		`<field name="group_id" ref="sales_team.group_sale_salesman"/>`,
	)
}

func TestDevACLRefusesARuleGroupThatDoesNotExist(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevACLTool(client).Execute(context.Background(), map[string]any{
		"model": "sale.order",
		"group": "base.group_user",
		"rule": map[string]any{
			"name":   "Solo los mios",
			"domain": "[('user_id','=',user.id)]",
			"groups": []any{"base.group_manager"},
		},
	})
	if !res.IsError || !strings.Contains(res.ForLLM, `group "base.group_manager" does not exist`) {
		t.Fatalf("a rule group that does not exist must be refused: %s", res.ForLLM)
	}
	devAssertNoProposal(t, recorder)
}

func TestDevACLValidatesParameters(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "no model",
			args: map[string]any{"group": "base.group_user"},
			want: "model is required",
		},
		{
			name: "no permission",
			args: map[string]any{
				"model":  "sale.order",
				"read":   false,
				"write":  false,
				"create": false,
				"delete": false,
			},
			want: "pass at least one of read, write, create or delete",
		},
		{
			name: "rule without domain",
			args: map[string]any{
				"model": "sale.order",
				"rule":  map[string]any{"name": "Solo los mios"},
			},
			want: "rule.domain is required",
		},
		{
			name: "rule without name",
			args: map[string]any{
				"model": "sale.order",
				"rule":  map[string]any{"domain": "[('user_id','=',user.id)]"},
			},
			want: "rule.name is required",
		},
		{
			name: "bad rule group",
			args: map[string]any{
				"model": "sale.order",
				"rule": map[string]any{
					"name":   "Solo los mios",
					"domain": "[('user_id','=',user.id)]",
					"groups": []any{"Ventas"},
				},
			},
			want: "must be a full xmlid",
		},
		{
			name: "bogus rule domain",
			args: map[string]any{
				"model": "sale.order",
				"rule":  map[string]any{"name": "Solo los mios", "domain": "user_id = user.id"},
			},
			want: "rule.domain must be an Odoo domain list",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, recorder := newDevModuleServer(t)
			res := NewDevACLTool(client).Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.ForLLM, tc.want) {
				t.Fatalf("expected %q, got %s", tc.want, res.ForLLM)
			}
			devAssertNoCalls(t, recorder)
		})
	}
}
