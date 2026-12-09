package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// DevACLTool builds the access rights of a model for one group: the
// ir.model.access record with the four permissions and, when asked, a record
// rule with its domain. It never touches models, fields or views; the generated
// module only carries security data.
type DevACLTool struct{ client *DevClient }

func NewDevACLTool(client *DevClient) *DevACLTool { return &DevACLTool{client: client} }

func (t *DevACLTool) Name() string { return "dev_acl" }

func (t *DevACLTool) Description() string {
	return "Give a group access to an Odoo model from parameters, without writing XML: model, group xmlid (default base.group_user), the read/write/create/delete booleans and an optional record rule {name, domain, groups}. " +
		"It generates the module oc_acl_<slug> with security/oc_acl.xml: the ir.model.access row for the group and, when asked, the ir.rule with its domain and groups. " +
		"The model must exist: the tool reads its fields and refuses an unknown model before proposing anything. The group must be a full xmlid that exists in Odoo: the tool resolves it against ir.model.data and, when the xmlid is not there, refuses it and lists real groups. The module depends on the module that owns the model. " +
		"Use it instead of dev_propose_change for permissions."
}

func (t *DevACLTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"model":  map[string]any{"type": "string", "description": "Technical model name, e.g. sale.order"},
			"group":  map[string]any{"type": "string", "description": "Group xmlid, e.g. base.group_user or sales_team.group_sale_manager. Default base.group_user."},
			"read":   map[string]any{"type": "boolean", "description": "Read permission. Default true."},
			"write":  map[string]any{"type": "boolean", "description": "Write permission. Default false."},
			"create": map[string]any{"type": "boolean", "description": "Create permission. Default false."},
			"delete": map[string]any{"type": "boolean", "description": "Delete permission. Default false."},
			"rule": map[string]any{
				"type":        "object",
				"description": "Optional record rule: {name, domain, groups}. groups defaults to the access group.",
				"properties": map[string]any{
					"name":   map[string]any{"type": "string", "description": "Rule name, e.g. Solo los pedidos del comercial."},
					"domain": map[string]any{"type": "string", "description": "Domain the rule forces, e.g. [('user_id','=',user.id)]."},
					"groups": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional group xmlids. Default the access group."},
				},
				"required": []string{"name", "domain"},
			},
			"depends": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional extra modules the access module needs, e.g. [\"sale\"]. The module that owns the model is always added.",
			},
			"apply": map[string]any{"type": "boolean", "description": "Apply the change after validating it. Default true."},
		},
		"required": []string{"model"},
	}
}

// devACLRule is the optional record rule.
type devACLRule struct {
	Name   string
	Domain string
	Groups []string
}

// devXMLIDPattern is the shape of an Odoo external id.
var devXMLIDPattern = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

// devACLSuggestedGroups are the groups that cover the usual requests. They are
// listed when the xmlid the model used does not exist, so the retry names a
// real group instead of inventing another one.
var devACLSuggestedGroups = []string{
	"base.group_user",
	"base.group_system",
	"base.group_portal",
	"sales_team.group_sale_salesman",
	"stock.group_stock_user",
	"account.group_account_invoice",
	"project.group_project_user",
	"hr.group_hr_user",
}

func (t *DevACLTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	const toolName = "dev_acl"
	model, err := devModelArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	group := devStringArg(args, "group")
	if group == "" {
		group = "base.group_user"
	}
	if !devXMLIDPattern.MatchString(group) {
		return ErrorResult(fmt.Sprintf(
			"group %q must be a full xmlid like base.group_user; pass the technical id, not the group name", group))
	}
	read := true
	if value, ok := args["read"].(bool); ok {
		read = value
	}
	write := false
	if value, ok := args["write"].(bool); ok {
		write = value
	}
	create := false
	if value, ok := args["create"].(bool); ok {
		create = value
	}
	remove := false
	if value, ok := args["delete"].(bool); ok {
		remove = value
	}
	if !read && !write && !create && !remove {
		return ErrorResult("pass at least one of read, write, create or delete: an access row without permissions grants nothing")
	}
	rule, err := devACLRuleArg(args, group)
	if err != nil {
		return ErrorResult(err.Error())
	}
	depends, err := devDependsArg(args, model)
	if err != nil {
		return ErrorResult(err.Error())
	}
	apply := true
	if value, ok := args["apply"].(bool); ok {
		apply = value
	}

	// An unknown model is refused here: the generated record references
	// ir.model by search, and an empty search would leave model_id unset and
	// fail the install.
	if _, err := devReadModelFields(ctx, t.client, model, toolName); err != nil {
		return ErrorResult(err.Error())
	}

	// The group is refused here for the same reason: ref resolves at install
	// time, so an xmlid that is not in ir.model.data only breaks the install
	// with a ParseError after the ledger accepted the module.
	if err := devACLRequireGroups(ctx, t.client, group, rule, toolName); err != nil {
		return ErrorResult(err.Error())
	}

	moduleName, err := devModuleName("oc_acl_", model+" "+group)
	if err != nil {
		return ErrorResult(err.Error())
	}
	module := newDevModule(moduleName, "Access: "+model, fmt.Sprintf("Access rights of %s for %s", model, group), depends)
	module.Data = []string{"security/oc_acl.xml"}
	module.Files["security/oc_acl.xml"] = devACLXML(moduleName, model, group, read, write, create, remove, rule)
	module.finish()

	change, err := devProposeModule(ctx, t.client, toolName, model, fmt.Sprintf("Give %s access to %s", group, model), module, apply)
	if err != nil {
		return ErrorResult(err.Error())
	}
	result := devModuleResult(module, model, change, apply)
	result["group"] = group
	result["permissions"] = map[string]any{"read": read, "write": write, "create": create, "delete": remove}
	if rule != nil {
		result["rule"] = rule.Name
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// devACLRuleArg reads the optional record rule and defaults its groups to the
// group that gets the access.
func devACLRuleArg(args map[string]any, group string) (*devACLRule, error) {
	raw := devMapArg(args, "rule")
	if raw == nil {
		return nil, nil
	}
	rule := &devACLRule{Name: devStringArg(raw, "name")}
	if rule.Name == "" {
		return nil, fmt.Errorf("rule.name is required, e.g. Solo los pedidos del comercial")
	}
	domain, err := devDomainArg(devStringArg(raw, "domain"), "rule.domain")
	if err != nil {
		return nil, err
	}
	if domain == "" {
		return nil, fmt.Errorf("rule.domain is required when a rule is passed, e.g. [('user_id','=',user.id)]")
	}
	rule.Domain = domain
	groups, err := devStringListArg(raw, "groups")
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		groups = []string{group}
	}
	for _, value := range groups {
		if !devXMLIDPattern.MatchString(value) {
			return nil, fmt.Errorf("rule.groups entry %q must be a full xmlid like base.group_user", value)
		}
	}
	rule.Groups = devUniqueSorted(groups)
	return rule, nil
}

// devACLXML renders security/oc_acl.xml.
func devACLXML(moduleName, model, group string, read, write, create, remove bool, rule *devACLRule) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString("<odoo>\n")
	b.WriteString(fmt.Sprintf("    <record id=\"access_%s\" model=\"ir.model.access\">\n", moduleName))
	b.WriteString(fmt.Sprintf("        <field name=\"name\">%s %s</field>\n", devXMLText(moduleName), devXMLText(group)))
	b.WriteString(fmt.Sprintf("        <field name=\"model_id\" search=\"[('model','=','%s')]\"/>\n", devXMLEscape(model)))
	b.WriteString(fmt.Sprintf("        <field name=\"group_id\" ref=\"%s\"/>\n", devXMLEscape(group)))
	b.WriteString(fmt.Sprintf("        <field name=\"perm_read\" eval=\"%s\"/>\n", devPyBool(read)))
	b.WriteString(fmt.Sprintf("        <field name=\"perm_write\" eval=\"%s\"/>\n", devPyBool(write)))
	b.WriteString(fmt.Sprintf("        <field name=\"perm_create\" eval=\"%s\"/>\n", devPyBool(create)))
	b.WriteString(fmt.Sprintf("        <field name=\"perm_unlink\" eval=\"%s\"/>\n", devPyBool(remove)))
	b.WriteString("    </record>\n")

	if rule != nil {
		refs := make([]string, 0, len(rule.Groups))
		for _, value := range rule.Groups {
			refs = append(refs, fmt.Sprintf("ref('%s')", value))
		}
		b.WriteString("\n")
		b.WriteString(fmt.Sprintf("    <record id=\"rule_%s\" model=\"ir.rule\">\n", moduleName))
		b.WriteString(fmt.Sprintf("        <field name=\"name\">%s</field>\n", devXMLText(rule.Name)))
		b.WriteString(fmt.Sprintf("        <field name=\"model_id\" search=\"[('model','=','%s')]\"/>\n", devXMLEscape(model)))
		b.WriteString(fmt.Sprintf("        <field name=\"domain_force\">%s</field>\n", devXMLText(rule.Domain)))
		b.WriteString(fmt.Sprintf("        <field name=\"groups\" eval=\"[Command.set([%s])]\"/>\n", strings.Join(refs, ", ")))
		b.WriteString(fmt.Sprintf("        <field name=\"perm_read\" eval=\"%s\"/>\n", devPyBool(read)))
		b.WriteString(fmt.Sprintf("        <field name=\"perm_write\" eval=\"%s\"/>\n", devPyBool(write)))
		b.WriteString(fmt.Sprintf("        <field name=\"perm_create\" eval=\"%s\"/>\n", devPyBool(create)))
		b.WriteString(fmt.Sprintf("        <field name=\"perm_unlink\" eval=\"%s\"/>\n", devPyBool(remove)))
		b.WriteString("    </record>\n")
	}
	b.WriteString("</odoo>\n")
	return b.String()
}

// devPyBool renders a Go bool as the Python literal an eval attribute expects.
func devPyBool(value bool) string {
	if value {
		return "True"
	}
	return "False"
}

// devACLRequireGroups refuses an xmlid that ir.model.data does not map to a
// res.groups record, for the access group and for every rule group. The
// suggestion list is the retry the model needs: inventing base.group_internal_users
// passed the pattern check and only failed when the module was installed.
func devACLRequireGroups(ctx context.Context, client *DevClient, group string, rule *devACLRule, toolName string) error {
	checked := map[string]bool{group: true}
	groups := []string{group}
	if rule != nil {
		for _, ref := range rule.Groups {
			if !checked[ref] {
				checked[ref] = true
				groups = append(groups, ref)
			}
		}
	}
	for _, ref := range groups {
		exists, err := devACLGroupExists(ctx, client, ref)
		if err != nil {
			return fmt.Errorf(
				"%s could not resolve group %q against Odoo: %v. Nothing was proposed; retry, or pass one of: %s",
				toolName, ref, err, strings.Join(devACLSuggestedGroups, ", "))
		}
		if !exists {
			return fmt.Errorf(
				"group %q does not exist in Odoo: no ir.model.data record maps that xmlid to a res.groups. Use one of: %s",
				ref, strings.Join(devACLSuggestedGroups, ", "))
		}
	}
	return nil
}

// devACLGroupExists asks ir.model.data whether the xmlid is a real group.
// A group xmlid resolves the reference when the module is installed, so only
// Odoo can answer this before the ledger accepts the proposal.
func devACLGroupExists(ctx context.Context, client *DevClient, xmlid string) (bool, error) {
	module, name, found := strings.Cut(xmlid, ".")
	if !found {
		return false, nil
	}
	result, err := client.Call(ctx, "/odooclaw_evolution/api/records", map[string]any{
		"action": "search",
		"model":  "ir.model.data",
		"domain": []any{
			[]any{"module", "=", module},
			[]any{"name", "=", name},
			[]any{"model", "=", "res.groups"},
		},
		"fields": []string{"module", "name", "model"},
		"limit":  1,
	})
	if err != nil {
		return false, err
	}
	count, ok := devRecordsMatchCount(result)
	if !ok {
		return false, fmt.Errorf("the records endpoint returned no match count")
	}
	return count > 0, nil
}

// devRecordsMatchCount reads the number of matching records from a records
// answer: the count field, or the length of the list the endpoint returned.
func devRecordsMatchCount(result map[string]any) (int, bool) {
	switch count := result["count"].(type) {
	case float64:
		return int(count), true
	case int:
		return count, true
	case int64:
		return int(count), true
	}
	for _, key := range []string{"records", "ids", "data"} {
		if list, ok := result[key].([]any); ok {
			return len(list), true
		}
	}
	return 0, false
}
