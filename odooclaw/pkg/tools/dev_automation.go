package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// DevAutomationTool builds a small automation module from parameters: on a
// model, when a record is created or when one of the watched fields is written
// and the record matches a domain, run one action (write a field, post a
// message or schedule an activity). The generated Python overrides create or
// write, checks the domain with filtered_domain and never uses eval or sudo.
type DevAutomationTool struct{ client *DevClient }

func NewDevAutomationTool(client *DevClient) *DevAutomationTool {
	return &DevAutomationTool{client: client}
}

func (t *DevAutomationTool) Name() string { return "dev_automation" }

func (t *DevAutomationTool) Description() string {
	return "Build an automation on an Odoo model from parameters, without writing Python: model, name, trigger (create or write), watch_fields for write, an optional condition_domain, and one action: {set_field: {field, value}}, {message: {body}} or {activity: {summary, note}}. " +
		"It generates the module oc_automation_<slug> with a model that inherits the target, overrides create or write, filters the records with the domain and runs the action without sudo and without eval. " +
		"model, watch_fields and the action field must exist on the model: the tool reads the fields and refuses an unknown name with the closest real ones, proposing nothing. " +
		"message and activity need a model with chatter, and the module then depends on mail. The module always depends on the module that owns the model. Use it instead of dev_propose_change for an automation."
}

func (t *DevAutomationTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"model":        map[string]any{"type": "string", "description": "Technical model name, e.g. crm.lead"},
			"name":         map[string]any{"type": "string", "description": "Automation name, e.g. Avisar al responsable"},
			"trigger":      map[string]any{"type": "string", "enum": []string{"create", "write"}, "description": "When it runs. Default create."},
			"watch_fields": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "write only: run when one of these fields changed, e.g. [\"state\"]."},
			"condition_domain": map[string]any{
				"type":        "string",
				"description": "Optional Odoo domain the record must match, e.g. [('state','=','sale')].",
			},
			"action": map[string]any{
				"type":        "object",
				"description": "Exactly one of set_field {field, value}, message {body} or activity {summary, note}.",
				"properties": map[string]any{
					"set_field": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"field": map[string]any{"type": "string", "description": "Field to write, e.g. x_checked"},
							"value": map[string]any{"description": "Value to write: text, number or boolean."},
						},
						"required": []string{"field", "value"},
					},
					"message": map[string]any{
						"type":       "object",
						"properties": map[string]any{"body": map[string]any{"type": "string", "description": "Message body posted on the record."}},
						"required":   []string{"body"},
					},
					"activity": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"summary": map[string]any{"type": "string", "description": "Activity summary."},
							"note":    map[string]any{"type": "string", "description": "Optional activity note."},
						},
						"required": []string{"summary"},
					},
				},
			},
			"depends": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional extra modules the automation needs, e.g. [\"sale\"].",
			},
			"apply": map[string]any{"type": "boolean", "description": "Apply the change after validating it. Default true."},
		},
		"required": []string{"model", "name", "action"},
	}
}

// DevAutomationAction is the action the generated module runs.
type DevAutomationAction struct {
	Kind    string // set_field, message or activity
	Field   string
	Value   any
	Body    string
	Summary string
	Note    string
}

func (t *DevAutomationTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	const toolName = "dev_automation"
	model, err := devModelArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	name := devStringArg(args, "name")
	if name == "" {
		return ErrorResult("name is required: it is the automation the user sees")
	}
	trigger := strings.ToLower(devStringArg(args, "trigger"))
	watch, err := devStringListArg(args, "watch_fields")
	if err != nil {
		return ErrorResult(err.Error())
	}
	if trigger == "" {
		// Watching fields only makes sense on write, so naming them picks
		// the trigger. Without them the automation runs when the record is
		// created, the smallest useful default.
		if len(watch) > 0 {
			trigger = "write"
		} else {
			trigger = "create"
		}
	}
	if trigger != "create" && trigger != "write" {
		return ErrorResult(fmt.Sprintf("trigger must be create or write; got %q", trigger))
	}
	if trigger == "create" && len(watch) > 0 {
		return ErrorResult("watch_fields only applies to trigger=write: a created record has no changed fields")
	}
	action, err := devAutomationActionArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	domain, err := devDomainArg(devStringArg(args, "condition_domain"), "condition_domain")
	if err != nil {
		return ErrorResult(err.Error())
	}
	mail := action.Kind == "message" || action.Kind == "activity"
	var depends []string
	if mail {
		depends, err = devDependsArg(args, model, "mail")
	} else {
		depends, err = devDependsArg(args, model)
	}
	if err != nil {
		return ErrorResult(err.Error())
	}
	apply := true
	if value, ok := args["apply"].(bool); ok {
		apply = value
	}

	fields, err := devReadModelFields(ctx, t.client, model, toolName)
	if err != nil {
		return ErrorResult(err.Error())
	}
	names := append([]string{}, watch...)
	if action.Kind == "set_field" {
		names = append(names, action.Field)
	}
	if err := devRequireFields(toolName, model, names, fields); err != nil {
		return ErrorResult(err.Error())
	}

	moduleName, err := devModuleName("oc_automation_", name)
	if err != nil {
		return ErrorResult(err.Error())
	}
	slug := strings.TrimPrefix(moduleName, "oc_automation_")
	module := newDevModule(moduleName, "Automation: "+name, fmt.Sprintf("%s automation on %s", trigger, model), depends)
	module.Files["__init__.py"] = "from . import models\n"
	module.Files["models/__init__.py"] = "from . import oc_automation\n"
	module.Files["models/oc_automation.py"] = devAutomationPython(moduleName, slug, name, model, trigger, watch, domain, action)
	module.finish()

	change, err := devProposeModule(ctx, t.client, toolName, model, fmt.Sprintf("Add the automation %s", name), module, apply)
	if err != nil {
		return ErrorResult(err.Error())
	}
	result := devModuleResult(module, model, change, apply)
	result["name"] = name
	result["trigger"] = trigger
	result["action"] = action.Kind
	if len(watch) > 0 {
		result["watch_fields"] = watch
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// devAutomationActionArg reads exactly one action from the request.
func devAutomationActionArg(args map[string]any) (DevAutomationAction, error) {
	action := DevAutomationAction{}
	raw := devMapArg(args, "action")
	if raw == nil {
		return action, fmt.Errorf("action is required: pass set_field, message or activity")
	}
	if entry := devMapArg(raw, "set_field"); entry != nil {
		action.Kind = "set_field"
		action.Field = devStringArg(entry, "field")
		if action.Field == "" {
			return action, fmt.Errorf("action.set_field.field is required, e.g. x_checked")
		}
		if !devViewFieldName.MatchString(action.Field) {
			return action, fmt.Errorf("action.set_field.field %q is not a field name; pass the technical name", action.Field)
		}
		value, ok := entry["value"]
		if !ok {
			return action, fmt.Errorf("action.set_field.value is required, e.g. true or \"done\"")
		}
		action.Value = value
	}
	if entry := devMapArg(raw, "message"); entry != nil {
		if action.Kind != "" {
			return action, fmt.Errorf("pass only one action; got %s and message", action.Kind)
		}
		action.Kind = "message"
		action.Body = devStringArg(entry, "body")
		if action.Body == "" {
			return action, fmt.Errorf("action.message.body is required")
		}
	}
	if entry := devMapArg(raw, "activity"); entry != nil {
		if action.Kind != "" {
			return action, fmt.Errorf("pass only one action; got %s and activity", action.Kind)
		}
		action.Kind = "activity"
		action.Summary = devStringArg(entry, "summary")
		if action.Summary == "" {
			return action, fmt.Errorf("action.activity.summary is required")
		}
		action.Note = devStringArg(entry, "note")
	}
	if action.Kind == "" {
		return action, fmt.Errorf("action must be set_field, message or activity")
	}
	return action, nil
}

// devAutomationPython renders models/oc_automation.py. The names carry the
// module slug, so two automations on the same model do not overwrite each
// other's watch list or helper.
func devAutomationPython(moduleName, slug, name, model, trigger string, watch []string, domain string, action DevAutomationAction) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by OdooClaw: %s.\n", devPyComment(name))
	b.WriteString("from odoo import api, models\n\n\n")
	fmt.Fprintf(&b, "class OcAutomation%s%s(models.Model):\n", devCamelCase(model), devCamelCase(slug))
	fmt.Fprintf(&b, "    _inherit = %s\n\n", devPyString(model))
	if len(watch) > 0 {
		fmt.Fprintf(&b, "    _oc_%s_watch_fields = %s\n\n", slug, devPyList(watch))
	}

	if trigger == "create" {
		b.WriteString("    @api.model_create_multi\n")
		b.WriteString("    def create(self, vals_list):\n")
		b.WriteString("        records = super().create(vals_list)\n")
		fmt.Fprintf(&b, "        records._oc_%s_run()\n", slug)
		b.WriteString("        return records\n\n")
	} else {
		b.WriteString("    def write(self, vals):\n")
		b.WriteString("        result = super().write(vals)\n")
		if len(watch) > 0 {
			fmt.Fprintf(&b, "        if not any(name in vals for name in self._oc_%s_watch_fields):\n", slug)
			b.WriteString("            return result\n")
		}
		fmt.Fprintf(&b, "        self._oc_%s_run()\n", slug)
		b.WriteString("        return result\n\n")
	}

	fmt.Fprintf(&b, "    def _oc_%s_run(self):\n", slug)
	b.WriteString("        # The guard stops the action's own write from running the automation again.\n")
	fmt.Fprintf(&b, "        if self.env.context.get(%s):\n", devPyString("oc_"+slug+"_guard"))
	b.WriteString("            return\n")
	fmt.Fprintf(&b, "        records = self.with_context(**{%s: True})\n", devPyString("oc_"+slug+"_guard"))
	if domain == "" {
		b.WriteString("        matched = records\n")
	} else {
		fmt.Fprintf(&b, "        matched = records.filtered_domain(%s)\n", domain)
	}
	b.WriteString("        if not matched:\n")
	b.WriteString("            return\n")
	switch action.Kind {
	case "set_field":
		fmt.Fprintf(&b, "        matched.write({%s: %s})\n",
			devPyString(action.Field), devPyLiteral(action.Value))
	case "message":
		fmt.Fprintf(&b, "        matched.message_post(body=%s)\n", devPyString(action.Body))
	case "activity":
		if action.Note != "" {
			fmt.Fprintf(&b, "        matched.activity_schedule(summary=%s, note=%s)\n",
				devPyString(action.Summary), devPyString(action.Note))
		} else {
			fmt.Fprintf(&b, "        matched.activity_schedule(summary=%s)\n", devPyString(action.Summary))
		}
	}
	return b.String()
}
