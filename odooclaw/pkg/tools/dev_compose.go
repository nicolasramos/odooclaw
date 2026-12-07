package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// DevComposeTool builds a composite request as ONE module. A real customer
// request usually asks for several things at once ("add a margin field, show
// it in the form, notify when it changes and let the team edit it"). The
// single-purpose builders would produce four changes and four modules; the
// request is one feature, so it becomes one installable N2 module carrying
// the field, the inherited view, the automation and the access rights.
//
// Every artifact reuses the rendering the dedicated builders use, so the
// generated module is the same code a dev_automation or dev_acl would write,
// just together. Validation happens before anything reaches the ledger: an
// unknown model (no owner in the dependency map), an unknown field or a bogus
// target version is refused with a clear message and nothing is proposed.
type DevComposeTool struct{ client *DevClient }

func NewDevComposeTool(client *DevClient) *DevComposeTool { return &DevComposeTool{client: client} }

func (t *DevComposeTool) Name() string { return "dev_compose" }

func (t *DevComposeTool) Description() string {
	return "Build ONE module from a composite request that needs several artifacts at once: a new field, an inherited view that shows it, an automation and access rights. " +
		"Use it instead of calling dev_add_field/dev_view/dev_automation/dev_acl four times: one request is one feature and one installable module oc_<slug>. " +
		"Parameters: model, name, and any of field {name,ttype,label,help,comodel_name,selection,currency_field}, view {view_type,anchor}, automation {trigger,watch_fields,condition_domain,action}, acl {group,read,write,create,delete,rule}. " +
		"The field is created on the model and the view places it right after the requested anchor; without a field, the view adds an existing model field it does not show yet. A monetary field requires currency_field. The automation and the access follow the same rules as dev_automation and dev_acl. " +
		"A model whose owner module is unknown is refused with model_module guidance before anything is proposed; pass model_module to declare the owner of a third-party model. " +
		"target_version (e.g. \"17.0\") conditions the manifest version; without it the session's declared version is used."
}

func (t *DevComposeTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"model": map[string]any{"type": "string", "description": "Technical model name, e.g. sale.order"},
			"name":  map[string]any{"type": "string", "description": "Feature name, e.g. Margen en pedidos. Names the module and the automation."},
			"field": map[string]any{
				"type":        "object",
				"description": "New field to create: {name, ttype, label, help}. help is mandatory.",
				"properties": map[string]any{
					"name":           map[string]any{"type": "string", "description": "Field name, e.g. x_margin."},
					"ttype":          map[string]any{"type": "string", "description": "Field type: char, integer, float, monetary, boolean, date, datetime, selection, many2one, text."},
					"label":          map[string]any{"type": "string", "description": "Field label (field_description)."},
					"help":           map[string]any{"type": "string", "description": "What the field is for. Mandatory: the gate rejects a field without help."},
					"comodel_name":   map[string]any{"type": "string", "description": "many2one only: target model, e.g. res.partner."},
					"currency_field": map[string]any{"type": "string", "description": "monetary only: the model field that holds the currency, e.g. currency_id. Required: a monetary field without it does not install on a model that has no currency_id."},
					"selection": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "selection only: the options as \"value:label\" pairs, e.g. [\"draft:Borrador\", \"done:Hecho\"].",
					},
				},
				"required": []string{"name", "ttype", "help"},
			},
			"view": map[string]any{
				"type":        "object",
				"description": "Inherited view that shows the new field: {view_type, anchor}. anchor is an existing field in the base view.",
				"properties": map[string]any{
					"view_type": map[string]any{"type": "string", "enum": []string{"form", "list", "kanban"}, "description": "View type. Default form."},
					"anchor":    map[string]any{"type": "string", "description": "Existing field to insert after, e.g. partner_id."},
				},
			},
			"automation": map[string]any{
				"type":        "object",
				"description": "Automation on the model: {trigger, watch_fields, condition_domain, action}. action is {set_field:{field,value}}, {message:{body}} or {activity:{summary,note}}, like dev_automation.",
				"properties": map[string]any{
					"trigger":          map[string]any{"type": "string", "enum": []string{"create", "write"}},
					"watch_fields":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"condition_domain": map[string]any{"type": "string"},
					"action":           map[string]any{"type": "object"},
				},
			},
			"acl": map[string]any{
				"type":        "object",
				"description": "Access rights: {group, read, write, create, delete, rule}, like dev_acl. group defaults to base.group_user.",
				"properties": map[string]any{
					"group":  map[string]any{"type": "string"},
					"read":   map[string]any{"type": "boolean"},
					"write":  map[string]any{"type": "boolean"},
					"create": map[string]any{"type": "boolean"},
					"delete": map[string]any{"type": "boolean"},
					"rule":   map[string]any{"type": "object"},
				},
			},
			"model_module": map[string]any{
				"type":        "string",
				"description": "Owner module of a third-party model the dependency map does not know, e.g. fleet for fleet.vehicle. Without it an unknown model is refused.",
			},
			"target_version": map[string]any{
				"type":        "string",
				"description": "Odoo series to build for, e.g. 17.0. Overrides the session's declared version; the manifest version follows it.",
			},
			"depends": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional extra modules the feature needs. The owner of the model is always added.",
			},
			"apply": map[string]any{"type": "boolean", "description": "Apply the change after validating it. Default true."},
		},
		"required": []string{"model", "name"},
	}
}

// devComposeField is the new-field artifact.
type devComposeField struct {
	Name          string
	TType         string
	Label         string
	Help          string
	Comodel       string   // many2one only
	Selection     []string // selection only, as "value:label" pairs
	CurrencyField string   // monetary only: the model field holding the currency
}

// devComposeView is the inherited-view artifact.
type devComposeView struct {
	ViewType string
	Anchor   string
}

// devComposeACL is the access-rights artifact.
type devComposeACL struct {
	Group  string
	Read   bool
	Write  bool
	Create bool
	Delete bool
	Rule   *devACLRule
}

// devComposeFieldTTypes are the field types the generator renders. Anything
// else is refused instead of writing a broken models/ file.
var devComposeFieldTTypes = map[string]bool{
	"char": true, "text": true, "integer": true, "float": true, "monetary": true,
	"boolean": true, "date": true, "datetime": true, "selection": true, "many2one": true,
}

// devComposeFieldTTypePattern guards the class name fragment of the ttype.
var devComposeFieldTTypePattern = regexp.MustCompile(`^[a-z0-9_]+$`)

func (t *DevComposeTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	const toolName = "dev_compose"
	model, err := devModelArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	name := devStringArg(args, "name")
	if name == "" {
		return ErrorResult("name is required: it names the module and the automation")
	}
	// The target version is session data: the request can override it, the
	// session declares it, and the manifest follows whichever answers first.
	target, err := devTargetVersion(t.client, args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	// The owner module is resolved before anything else: a model the map does
	// not know must be refused before a single request reaches Odoo, so the
	// registry never sees a module that would ParseError on install.
	owner, err := devResolveModelModule(model, devStringArg(args, "model_module"))
	if err != nil {
		return ErrorResult(err.Error())
	}

	field, err := devComposeFieldArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	view, err := devComposeViewArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	acl, err := devComposeACLArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	var automation *DevAutomationAction
	var trigger, domain string
	var watch []string
	if raw := devMapArg(args, "automation"); raw != nil {
		built, err := devAutomationActionArg(raw)
		if err != nil {
			return ErrorResult(err.Error())
		}
		automation = &built
		trigger = strings.ToLower(devStringArg(raw, "trigger"))
		watch, err = devStringListArg(raw, "watch_fields")
		if err != nil {
			return ErrorResult(err.Error())
		}
		if trigger == "" {
			if len(watch) > 0 {
				trigger = "write"
			} else {
				trigger = "create"
			}
		}
		if trigger != "create" && trigger != "write" {
			return ErrorResult(fmt.Sprintf("automation.trigger must be create or write; got %q", trigger))
		}
		if trigger == "create" && len(watch) > 0 {
			return ErrorResult("automation.watch_fields only applies to trigger=write")
		}
		domain, err = devDomainArg(devStringArg(raw, "condition_domain"), "automation.condition_domain")
		if err != nil {
			return ErrorResult(err.Error())
		}
	}
	if field == nil && view == nil && automation == nil && acl == nil {
		return ErrorResult("nothing to build: pass at least one of field, view, automation or acl")
	}
	// A view without a field needs an anchor that already exists; a view with
	// a field places that field. Either way the anchor must be a real field.
	if view != nil && view.Anchor == "" && field == nil {
		return ErrorResult("view.anchor is required when the view shows an existing field")
	}

	depends, err := devDependsArg(args, model)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if automation != nil && (automation.Kind == "message" || automation.Kind == "activity") {
		depends = devUniqueSorted(append(depends, "mail"))
	}
	apply := true
	if value, ok := args["apply"].(bool); ok {
		apply = value
	}

	// The model fields gate every name the artifacts reference: the view
	// anchor, the watched fields and the field the automation writes. The new
	// field is allowed to be missing (it is created by this module).
	fields, err := devReadModelFields(ctx, t.client, model, toolName)
	if err != nil {
		return ErrorResult(err.Error())
	}
	var known []string
	if view != nil && view.Anchor != "" {
		known = append(known, view.Anchor)
	}
	if automation != nil {
		known = append(known, watch...)
		if automation.Kind == "set_field" {
			known = append(known, automation.Field)
		}
	}
	// A monetary field reads its currency from another field of the model, so
	// the currency field has to exist before the module can install.
	if field != nil && field.CurrencyField != "" {
		known = append(known, field.CurrencyField)
	}
	// The new field is created by this very module, so it is allowed to be
	// missing from the live model: drop it from the existence check.
	if field != nil {
		kept := known[:0]
		for _, name := range known {
			if name != field.Name {
				kept = append(kept, name)
			}
		}
		known = kept
	}
	if err := devRequireFields(toolName, model, known, fields); err != nil {
		return ErrorResult(err.Error())
	}
	if acl != nil {
		if err := devACLRequireGroups(ctx, t.client, acl.Group, acl.Rule, toolName); err != nil {
			return ErrorResult(err.Error())
		}
	}

	moduleName, err := devModuleName("oc_", name)
	if err != nil {
		return ErrorResult(err.Error())
	}
	module := newDevModule(moduleName, name, fmt.Sprintf("Composite feature on %s: field, view, automation and access", model), depends)
	module.Target = target

	// Field + automation share one models/ file: one class that inherits the
	// model, declares the new field and runs the automation.
	slug := strings.TrimPrefix(moduleName, "oc_")
	var modelPy strings.Builder
	hasModelFile := false
	if field != nil {
		hasModelFile = true
		modelPy.WriteString(devComposeFieldPython(model, field))
	}
	if automation != nil {
		if hasModelFile {
			// The automation renders its own class; two classes on one file
			// is normal Odoo and keeps each artifact readable.
			modelPy.WriteString("\n\n")
		}
		hasModelFile = true
		modelPy.WriteString(devAutomationPython(moduleName, slug, name, model, trigger, watch, domain, *automation))
	}
	if hasModelFile {
		module.Files["__init__.py"] = "from . import models\n"
		module.Files["models/__init__.py"] = "from . import oc_compose\n"
		module.Files["models/oc_compose.py"] = modelPy.String()
	}

	if view != nil {
		arch, xmlid, err := devComposeViewArch(ctx, t.client, model, view, field)
		if err != nil {
			return ErrorResult(err.Error())
		}
		viewPath := "views/oc_compose_views.xml"
		module.Data = append(module.Data, viewPath)
		module.Files[viewPath] = devComposeViewXML(moduleName, model, xmlid, arch)
	}

	if acl != nil {
		secPath := "security/oc_compose_access.xml"
		// Security loads before views in the manifest data order.
		module.Data = append([]string{secPath}, module.Data...)
		module.Files[secPath] = devACLXML(moduleName, model, acl.Group, acl.Read, acl.Write, acl.Create, acl.Delete, acl.Rule)
	}

	module.finish()
	change, err := devProposeModule(ctx, t.client, toolName, model, fmt.Sprintf("Build the feature %s", name), module, apply)
	if err != nil {
		return ErrorResult(err.Error())
	}
	result := devModuleResult(module, model, change, apply)
	result["name"] = name
	result["target_version"] = module.target()
	result["owner_module"] = owner
	artifacts := make([]string, 0, 4)
	if field != nil {
		artifacts = append(artifacts, "field")
	}
	if view != nil {
		artifacts = append(artifacts, "view")
	}
	if automation != nil {
		artifacts = append(artifacts, "automation")
	}
	if acl != nil {
		artifacts = append(artifacts, "acl")
	}
	result["artifacts"] = artifacts
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// devComposeFieldArg reads the optional new-field artifact.
func devComposeFieldArg(args map[string]any) (*devComposeField, error) {
	raw := devMapArg(args, "field")
	if raw == nil {
		return nil, nil
	}
	field := &devComposeField{
		Name:  devStringArg(raw, "name"),
		TType: devStringArg(raw, "ttype"),
		Label: devStringArg(raw, "label"),
		Help:  devStringArg(raw, "help"),
	}
	if field.Name == "" {
		return nil, fmt.Errorf("field.name is required, e.g. x_margin")
	}
	if !devViewFieldName.MatchString(field.Name) {
		return nil, fmt.Errorf("field.name %q is not a field name; pass the technical name", field.Name)
	}
	if field.TType == "" {
		return nil, fmt.Errorf("field.ttype is required, e.g. char, float or many2one")
	}
	if !devComposeFieldTTypePattern.MatchString(field.TType) {
		return nil, fmt.Errorf("field.ttype %q is not a field type", field.TType)
	}
	if !devComposeFieldTTypes[field.TType] {
		return nil, fmt.Errorf("field.ttype %q is not a type the generator writes; use one of char, text, integer, float, monetary, boolean, date, datetime, selection, many2one", field.TType)
	}
	if field.Help == "" {
		return nil, fmt.Errorf("field.help is required: the gate rejects a new field without help")
	}
	switch field.TType {
	case "many2one":
		field.Comodel = devStringArg(raw, "comodel_name")
		if field.Comodel == "" {
			return nil, fmt.Errorf("field.comodel_name is required for a many2one, e.g. res.partner")
		}
		if !devModelNamePattern.MatchString(field.Comodel) {
			return nil, fmt.Errorf("field.comodel_name %q is not a technical model name", field.Comodel)
		}
	case "selection":
		pairs, err := devStringListArg(raw, "selection")
		if err != nil {
			return nil, err
		}
		if len(pairs) == 0 {
			return nil, fmt.Errorf("field.selection is required for a selection field, e.g. [\"draft:Borrador\", \"done:Hecho\"]")
		}
		field.Selection = pairs
	case "monetary":
		// Odoo reads the currency from a model field. A monetary field
		// without currency_field only installs when the model happens to
		// have a currency_id, so the field is refused unless the currency
		// field is named explicitly.
		field.CurrencyField = devStringArg(raw, "currency_field")
		if field.CurrencyField == "" {
			return nil, fmt.Errorf("field.currency_field is required for a monetary field: name the model field that holds the currency, e.g. currency_id. Without it the module does not install on a model that has no currency_id")
		}
		if !devViewFieldName.MatchString(field.CurrencyField) {
			return nil, fmt.Errorf("field.currency_field %q is not a field name", field.CurrencyField)
		}
	}
	return field, nil
}

// devComposeViewArg reads the optional inherited-view artifact.
func devComposeViewArg(args map[string]any) (*devComposeView, error) {
	raw := devMapArg(args, "view")
	if raw == nil {
		return nil, nil
	}
	view := &devComposeView{ViewType: devStringArg(raw, "view_type"), Anchor: devStringArg(raw, "anchor")}
	if view.ViewType == "" {
		view.ViewType = "form"
	}
	switch view.ViewType {
	case "form", "list", "kanban":
	default:
		return nil, fmt.Errorf("view.view_type must be form, list or kanban; got %q", view.ViewType)
	}
	if view.Anchor != "" && !devViewFieldName.MatchString(view.Anchor) {
		return nil, fmt.Errorf("view.anchor %q is not a field name", view.Anchor)
	}
	return view, nil
}

// devComposeACLArg reads the optional access-rights artifact.
func devComposeACLArg(args map[string]any) (*devComposeACL, error) {
	raw := devMapArg(args, "acl")
	if raw == nil {
		return nil, nil
	}
	acl := &devComposeACL{Group: devStringArg(raw, "group")}
	if acl.Group == "" {
		acl.Group = "base.group_user"
	}
	if !devXMLIDPattern.MatchString(acl.Group) {
		return nil, fmt.Errorf("acl.group %q must be a full xmlid like base.group_user", acl.Group)
	}
	acl.Read = true
	if value, ok := raw["read"].(bool); ok {
		acl.Read = value
	}
	if value, ok := raw["write"].(bool); ok {
		acl.Write = value
	}
	if value, ok := raw["create"].(bool); ok {
		acl.Create = value
	}
	if value, ok := raw["delete"].(bool); ok {
		acl.Delete = value
	}
	if !acl.Read && !acl.Write && !acl.Create && !acl.Delete {
		return nil, fmt.Errorf("acl needs at least one of read, write, create or delete")
	}
	rule, err := devACLRuleArg(raw, acl.Group)
	if err != nil {
		return nil, err
	}
	acl.Rule = rule
	return acl, nil
}

// devUpperFirst capitalizes the first letter, e.g. many2one -> Many2one.
func devUpperFirst(value string) string {
	if value == "" {
		return value
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

// devComposeFieldPython renders the model class that adds the new field.
func devComposeFieldPython(model string, field *devComposeField) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by OdooClaw: field %s on %s.\n", devPyComment(field.Name), model)
	b.WriteString("from odoo import fields, models\n\n\n")
	fmt.Fprintf(&b, "class OcCompose%sField(models.Model):\n", devCamelCase(model))
	fmt.Fprintf(&b, "    _inherit = %s\n\n", devPyString(model))
	fmt.Fprintf(&b, "    %s = fields.%s(", field.Name, devUpperFirst(field.TType))
	fmt.Fprintf(&b, "%s", devPyString(field.Label))
	if field.TType == "many2one" {
		fmt.Fprintf(&b, ", comodel_name=%s", devPyString(field.Comodel))
	}
	if field.TType == "monetary" {
		fmt.Fprintf(&b, ", currency_field=%s", devPyString(field.CurrencyField))
	}
	if field.TType == "selection" {
		parts := make([]string, 0, len(field.Selection))
		for _, pair := range field.Selection {
			value, label, found := strings.Cut(pair, ":")
			if !found {
				label = value
			}
			parts = append(parts, fmt.Sprintf("(%s, %s)", devPyString(value), devPyString(label)))
		}
		fmt.Fprintf(&b, ", selection=[%s]", strings.Join(parts, ", "))
	}
	if field.Help != "" {
		fmt.Fprintf(&b, ", help=%s", devPyString(field.Help))
	}
	b.WriteString(")\n")
	return b.String()
}

// devComposeViewArch reads the base view and builds the inherited arch that
// places the new field after the requested anchor, or, for a view-only
// artifact, inserts the named existing field when the view does not show it.
func devComposeViewArch(ctx context.Context, client *DevClient, model string, view *devComposeView, field *devComposeField) (string, string, error) {
	result, err := client.Call(ctx, "/odooclaw_evolution/api/context", map[string]any{
		"model": model, "view_type": view.ViewType,
	})
	if err != nil {
		return "", "", err
	}
	xmlid, _ := result["view_xmlid"].(string)
	arch, _ := result["arch"].(string)
	if arch == "" {
		return "", "", fmt.Errorf("the %s view of %s returned no arch; read it with dev_inspect_view", view.ViewType, model)
	}
	if xmlid == "" {
		return "", "", fmt.Errorf("the %s view of %s has no xmlid to inherit from", view.ViewType, model)
	}
	columns := []DevViewColumn{}
	if field != nil {
		columns = append(columns, DevViewColumn{Field: field.Name, Label: field.Label})
	} else {
		// A view-only artifact can add a model field the view does not show
		// yet. Re-adding the anchor would duplicate the column, so a field
		// already in the arch is refused before anything is proposed.
		root, err := devParseViewArch(arch)
		if err != nil {
			return "", "", err
		}
		if devFindFieldNode(root, view.Anchor) != nil {
			return "", "", fmt.Errorf(
				"view.anchor %s is already in the %s view of %s; a view artifact without a field has nothing to add, so pass field to create one or pick an anchor the view does not show",
				view.Anchor, view.ViewType, model,
			)
		}
		columns = append(columns, DevViewColumn{Field: view.Anchor})
	}
	// With a new field the anchor is the place to insert it. Without one the
	// anchor is the field to add, and it is not in the arch by definition, so
	// the container's own insertion point applies.
	anchorField := ""
	if field != nil {
		anchorField = view.Anchor
	}
	built, err := buildDevViewArchAfter(arch, view.ViewType, columns, "", anchorField)
	if err != nil {
		return "", "", err
	}
	return built.Arch, xmlid, nil
}

// devComposeViewXML renders views/oc_compose_views.xml.
func devComposeViewXML(moduleName, model, inheritXMLID, arch string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString("<odoo>\n")
	fmt.Fprintf(&b, "    <record id=\"view_oc_compose_%s\" model=\"ir.ui.view\">\n", devViewSlug(model))
	fmt.Fprintf(&b, "        <field name=\"name\">%s</field>\n", devXMLText(moduleName))
	fmt.Fprintf(&b, "        <field name=\"model\">%s</field>\n", devXMLEscape(model))
	fmt.Fprintf(&b, "        <field name=\"inherit_id\" ref=\"%s\"/>\n", devXMLEscape(inheritXMLID))
	fmt.Fprintf(&b, "        <field name=\"arch\" type=\"xml\">%s</field>\n", arch)
	b.WriteString("    </record>\n")
	b.WriteString("</odoo>\n")
	return b.String()
}
