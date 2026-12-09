package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// DevViewTool builds a whole inherited view from parameters: columns (existing
// or new fields with help), an optional default order, and, when asked, the
// window action and the menu entry that open it. The model never writes XML:
// it names the model, the view type and what it wants to see, and the tool
// reads the base view, validates every anchor and proposes the change to the
// Odoo ledger.
type DevViewTool struct{ client *DevClient }

func NewDevViewTool(client *DevClient) *DevViewTool { return &DevViewTool{client: client} }

func (t *DevViewTool) Name() string { return "dev_view" }

func (t *DevViewTool) Description() string {
	return "Build an Odoo view from parameters, without writing XML yourself: model, view_type (list, form or kanban), columns, and optionally order, domain, group_by and a menu entry. " +
		"Each column is {field, label} or {field, new: {ttype, label, help}}; a new field needs help and is created on the model before the view is proposed. " +
		"A column without new must be a field the model already has: the tool reads the model fields and refuses an unknown name with the closest real ones, proposing nothing. " +
		"With menu, or with domain or group_by, it also proposes the window action that opens the model and the menu entry. " +
		"It reads the base view, refuses a missing anchor, proposes the change and applies it unless apply=false. Use it instead of dev_propose_change for a view."
}

func (t *DevViewTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"model":     map[string]any{"type": "string", "description": "Technical model name, e.g. sale.order"},
			"view_type": map[string]any{"type": "string", "enum": []string{"list", "form", "kanban"}, "description": "View type. Default list."},
			"view_xmlid": map[string]any{
				"type":        "string",
				"description": "Optional base view xmlid. Omit it to change the default view of the model and type.",
			},
			"columns": map[string]any{
				"type":        "array",
				"description": "Columns in order: {field, label} for a field that exists, {field, new: {ttype, label, help}} for a field the model does not have yet.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"field": map[string]any{"type": "string", "description": "Technical field name, e.g. partner_id"},
						"label": map[string]any{"type": "string", "description": "Optional column label."},
						"new": map[string]any{
							"type":        "object",
							"description": "Create the field first. help is mandatory: the gate rejects a field without help.",
							"properties": map[string]any{
								"ttype": map[string]any{"type": "string", "description": "Field type, e.g. char, integer, float, date, selection, many2one"},
								"label": map[string]any{"type": "string", "description": "Field label (field_description)."},
								"help":  map[string]any{"type": "string", "description": "What the field is for, in the user's words. Mandatory."},
							},
							"required": []string{"ttype", "help"},
						},
					},
					"required": []string{"field"},
				},
			},
			"order":    map[string]any{"type": "string", "description": "List only: default order, e.g. date_order desc."},
			"domain":   map[string]any{"type": "string", "description": "Optional Odoo domain for the action, e.g. [('state','=','sale')]."},
			"group_by": map[string]any{"type": "string", "description": "Optional field to group by in the action context, e.g. partner_id."},
			"menu":     map[string]any{"type": "string", "description": "Optional menu entry label. Creates the action and the menu entry."},
			"menu_parent": map[string]any{
				"type":        "string",
				"description": "Optional parent menu xmlid, e.g. sale.menu_sale_order. Empty puts the entry at the top level.",
			},
			"title": map[string]any{"type": "string", "description": "Optional action and menu title. Default '<model> <view_type>'."},
			"apply": map[string]any{"type": "boolean", "description": "Apply after validating. Default true."},
		},
		"required": []string{"model", "columns"},
	}
}

func (t *DevViewTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	model := devStringArg(args, "model")
	if model == "" {
		return ErrorResult("model is required, e.g. sale.order")
	}
	viewType := devStringArg(args, "view_type")
	if viewType == "" {
		viewType = "list"
	}
	switch viewType {
	case "list", "form", "kanban":
	default:
		return ErrorResult(fmt.Sprintf("view_type must be list, form or kanban; got %q", viewType))
	}
	columns, err := devViewColumnsArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	order := devStringArg(args, "order")
	if len(columns) == 0 && order == "" {
		return ErrorResult("columns is required: pass at least one {field: ...} entry")
	}
	domain := devStringArg(args, "domain")
	if domain != "" && (!strings.HasPrefix(domain, "[") || !strings.HasSuffix(domain, "]")) {
		return ErrorResult(fmt.Sprintf("domain must be an Odoo domain list, e.g. [('state','=','sale')]; got %q", domain))
	}
	groupBy := devStringArg(args, "group_by")
	if groupBy != "" && !devViewFieldName.MatchString(groupBy) {
		return ErrorResult(fmt.Sprintf("group_by must be a field name, e.g. partner_id; got %q", groupBy))
	}
	apply := true
	if value, ok := args["apply"].(bool); ok {
		apply = value
	}

	viewXMLID := devStringArg(args, "view_xmlid")
	params := map[string]any{"model": model, "view_type": viewType}
	if viewXMLID != "" {
		params["view_xmlid"] = viewXMLID
	}
	// The model fields come first: a column that names a field the model does
	// not have would reach the ledger as a valid payload and Odoo would fail
	// when it renders the view, long after the agent reported success.
	var fields map[string]any
	if len(columns) > 0 {
		fields, err = t.modelFields(ctx, model, viewType)
		if err != nil {
			return ErrorResult(err.Error())
		}
		if err := devViewCheckColumns(model, columns, fields); err != nil {
			return ErrorResult(err.Error())
		}
	}
	view, err := t.client.Call(ctx, "/odooclaw_evolution/api/context", params)
	if err != nil {
		return ErrorResult(err.Error())
	}
	baseXMLID, _ := view["view_xmlid"].(string)
	baseArch, _ := view["arch"].(string)
	if baseArch == "" {
		return ErrorResult(fmt.Sprintf("the %s view of %s returned no arch; read it with dev_inspect_view", viewType, model))
	}
	if baseXMLID == "" {
		return ErrorResult(fmt.Sprintf("the %s view of %s has no xmlid to inherit from; pick another view with view_xmlid", viewType, model))
	}
	if viewXMLID != "" && baseXMLID != viewXMLID {
		return ErrorResult(fmt.Sprintf(
			"the engine resolved the %s view %q of %s instead of %q; omit view_xmlid to change the model default view, or pass the xmlid of the view the engine actually reads",
			viewType, baseXMLID, model, viewXMLID,
		))
	}

	built, err := buildDevViewArch(baseArch, viewType, columns, order)
	if err != nil {
		return ErrorResult(err.Error())
	}

	title := devStringArg(args, "title")
	if title == "" {
		title = fmt.Sprintf("%s %s", model, viewType)
	}
	menu := devStringArg(args, "menu")

	changes := make([]int, 0, len(columns)+3)
	result := map[string]any{
		"model":      model,
		"view_type":  viewType,
		"view_xmlid": baseXMLID,
		"arch":       built.Arch,
		"anchor":     built.Anchor,
		"position":   built.Position,
	}

	// New fields first: the ledger rejects a view that names a field the model
	// does not have yet. The field map read above answers whether it exists.
	fieldChanges := make([]map[string]any, 0, len(columns))
	for _, column := range columns {
		if column.New == nil {
			continue
		}
		_, exists := fields[column.Field]
		entry := map[string]any{"field": column.Field, "created": !exists}
		if !exists {
			label := column.labelText()
			payload := map[string]any{
				"model":             model,
				"name":              column.Field,
				"ttype":             column.New.TType,
				"field_description": label,
				"help":              column.New.Help,
			}
			change, err := t.propose(ctx, "field",
				fmt.Sprintf("Add the field %s to %s", column.Field, model),
				fmt.Sprintf("Add the field %s (%s) to %s for the %s view.", column.Field, label, model, viewType),
				model, payload, apply)
			if err != nil {
				return ErrorResult(err.Error())
			}
			changes = append(changes, devIntArg(change, "change_id"))
			for key, value := range change {
				entry[key] = value
			}
		}
		fieldChanges = append(fieldChanges, entry)
	}
	if len(fieldChanges) > 0 {
		result["field_changes"] = fieldChanges
	}

	viewChange, err := t.propose(ctx, "view",
		fmt.Sprintf("Change the %s view of %s", viewType, model),
		fmt.Sprintf("Build the %s view of %s with the columns %s.", viewType, model, devViewColumnList(columns)),
		model, map[string]any{
			"model":         model,
			"inherit_xmlid": baseXMLID,
			"arch":          built.Arch,
		}, apply)
	if err != nil {
		return ErrorResult(err.Error())
	}
	changes = append(changes, devIntArg(viewChange, "change_id"))
	result["view_change"] = viewChange

	// domain and group_by only exist on a window action; order was written into
	// the list arch as default_order.
	if domain != "" || groupBy != "" || menu != "" {
		actionCode := fmt.Sprintf("action_oc_%s_%s", devViewSlug(model), devViewSlug(title))
		payload := map[string]any{
			"model":     model,
			"code":      actionCode,
			"name":      title,
			"view_mode": devViewMode(viewType),
		}
		if domain != "" {
			payload["domain"] = domain
		}
		if groupBy != "" {
			payload["context"] = fmt.Sprintf("{'group_by': '%s'}", groupBy)
		}
		actionChange, err := t.propose(ctx, "action",
			fmt.Sprintf("Open %s from an action", model),
			fmt.Sprintf("Create the window action %s that opens %s in %s.", title, model, devViewMode(viewType)),
			model, payload, apply)
		if err != nil {
			return ErrorResult(err.Error())
		}
		changes = append(changes, devIntArg(actionChange, "change_id"))
		result["action_change"] = actionChange

		if menu != "" {
			menuChange, err := t.propose(ctx, "menu",
				fmt.Sprintf("Add the menu %s", menu),
				fmt.Sprintf("Add the menu entry %q that opens the action %s.", menu, actionCode),
				model, map[string]any{
					"name":         menu,
					"parent_xmlid": devStringArg(args, "menu_parent"),
					"action_xmlid": actionCode,
				}, apply)
			if err != nil {
				return ErrorResult(err.Error())
			}
			changes = append(changes, devIntArg(menuChange, "change_id"))
			result["menu_change"] = menuChange
		}
	}

	result["applied"] = apply
	if !apply {
		result["next"] = "dev_apply_change"
		result["apply_order"] = changes
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// propose writes one change in the ledger and applies it when asked.
func (t *DevViewTool) propose(ctx context.Context, kind, name, requestText, model string, payload map[string]any, apply bool) (map[string]any, error) {
	proposal, err := t.client.Call(ctx, "/odooclaw_evolution/api/change", map[string]any{
		"action":        "propose",
		"name":          name,
		"request_text":  requestText,
		"kind":          kind,
		"level":         "n1",
		"target_model":  model,
		"target_module": "",
		"payload":       payload,
	})
	if err != nil {
		return nil, err
	}
	if reason, _ := proposal["validation_error"].(string); reason != "" {
		message, _ := proposal["message"].(string)
		if message == "" {
			message = reason
		}
		return nil, fmt.Errorf("the ledger rejected the %s change: %s", kind, message)
	}
	change := map[string]any{
		"change_id": devIntArg(proposal, "id"),
		"reference": proposal["reference"],
		"status":    proposal["status"],
		"applied":   false,
	}
	if !apply {
		return change, nil
	}
	applied, err := t.client.Call(ctx, "/odooclaw_evolution/api/change", map[string]any{
		"action": "apply", "change_id": change["change_id"],
	})
	if err != nil {
		return nil, err
	}
	change["status"] = applied["status"]
	change["applied"] = true
	return change, nil
}

func devViewMode(viewType string) string {
	switch viewType {
	case "form":
		return "form"
	case "kanban":
		return "kanban,form"
	default:
		return "list,form"
	}
}

func devViewColumnList(columns []DevViewColumn) string {
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		names = append(names, column.Field)
	}
	return strings.Join(names, ", ")
}

// devViewColumnsArg reads the typed columns from the tool arguments.
func devViewColumnsArg(args map[string]any) ([]DevViewColumn, error) {
	raw, ok := args["columns"]
	if !ok || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("columns must be a list of objects like {field: phone}")
	}
	seen := make(map[string]bool, len(items))
	columns := make([]DevViewColumn, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("column %d must be an object like {field: phone}", i+1)
		}
		column := DevViewColumn{Field: devStringArg(entry, "field"), Label: devStringArg(entry, "label")}
		if column.Field == "" {
			return nil, fmt.Errorf("column %d has no field", i+1)
		}
		if !devViewFieldName.MatchString(column.Field) {
			return nil, fmt.Errorf("column %d: %q is not a field name; pass the technical name, e.g. partner_id", i+1, column.Field)
		}
		if seen[column.Field] {
			return nil, fmt.Errorf("column %s is repeated; each field appears once per view", column.Field)
		}
		seen[column.Field] = true
		if value, ok := entry["new"].(map[string]any); ok && value != nil {
			created := &DevNewField{
				TType: devStringArg(value, "ttype"),
				Label: devStringArg(value, "label"),
				Help:  devStringArg(value, "help"),
			}
			if created.TType == "" {
				return nil, fmt.Errorf("column %s: new.ttype is required, e.g. char, integer, float or date", column.Field)
			}
			if created.Help == "" {
				return nil, fmt.Errorf("column %s: a new field needs new.help; the gate rejects a field without help", column.Field)
			}
			column.New = created
		}
		columns = append(columns, column)
	}
	return columns, nil
}
