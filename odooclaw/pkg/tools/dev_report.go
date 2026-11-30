package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// DevReportTool builds a printable QWeb report from parameters: the model, a
// title, the columns, an optional domain and menu. The model never writes XML:
// it names the fields it wants and the tool renders a self-contained module
// (paperformat, template, report action, menu) and proposes it to the ledger.
type DevReportTool struct{ client *DevClient }

func NewDevReportTool(client *DevClient) *DevReportTool { return &DevReportTool{client: client} }

func (t *DevReportTool) Name() string { return "dev_report" }

func (t *DevReportTool) Description() string {
	return "Build a printable PDF report for an Odoo model from parameters, without writing XML: model, title, columns [{field, label, width}], optional domain, orientation (portrait or landscape), header_text, footer_text and an optional menu entry. " +
		"Every column must be a field the model already has: the tool reads the model fields and refuses an unknown name with the closest real ones, proposing nothing. " +
		"It generates the module oc_report_<slug> (manifest, QWeb template with a header row and one row per document, A4 paperformat with the requested orientation, the ir.actions.report and the menu when asked) and proposes it with kind=module. " +
		"Use it instead of dev_propose_change for a report. The module depends on web, which owns the QWeb html container, and on the module that owns the model."
}

func (t *DevReportTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"model": map[string]any{"type": "string", "description": "Technical model name, e.g. sale.order"},
			"title": map[string]any{"type": "string", "description": "Report title, e.g. Pedidos por cliente"},
			"columns": map[string]any{
				"type":        "array",
				"description": "Columns of the table in order: {field, label, width}. field must exist on the model.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"field": map[string]any{"type": "string", "description": "Technical field name, e.g. partner_id"},
						"label": map[string]any{"type": "string", "description": "Column header. Default the field name."},
						"width": map[string]any{"type": "string", "description": "Optional column width, e.g. 20% or 20."},
					},
					"required": []string{"field"},
				},
			},
			"domain":      map[string]any{"type": "string", "description": "Optional Odoo domain for the report action, e.g. [('state','=','sale')]."},
			"orientation": map[string]any{"type": "string", "enum": []string{"portrait", "landscape"}, "description": "Paper orientation. Default portrait."},
			"header_text": map[string]any{"type": "string", "description": "Optional text printed at the top of every page."},
			"footer_text": map[string]any{"type": "string", "description": "Optional text printed at the bottom of every page."},
			"menu":        map[string]any{"type": "string", "description": "Optional menu entry label. Adds the menuitem that opens the report."},
			"parent_menu_xmlid": map[string]any{
				"type":        "string",
				"description": "Optional parent menu xmlid, e.g. sale.menu_sale_order. Empty puts the entry at the top level.",
			},
			"depends": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional extra modules the report needs, e.g. [\"sale\"].",
			},
			"apply": map[string]any{"type": "boolean", "description": "Apply the change after validating it. Default true."},
		},
		"required": []string{"model", "title", "columns"},
	}
}

// DevReportColumn is one column of the generated table.
type DevReportColumn struct {
	Field string
	Label string
	Width string
}

func (t *DevReportTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	const toolName = "dev_report"
	model, err := devModelArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	title := devStringArg(args, "title")
	if title == "" {
		return ErrorResult("title is required: it is the report name the user sees")
	}
	columns, err := devReportColumnsArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if len(columns) == 0 {
		return ErrorResult("columns is required: pass at least one {field: ...} entry")
	}
	orientation, err := devReportOrientation(devStringArg(args, "orientation"))
	if err != nil {
		return ErrorResult(err.Error())
	}
	domain, err := devDomainArg(devStringArg(args, "domain"), "domain")
	if err != nil {
		return ErrorResult(err.Error())
	}
	depends, err := devDependsArg(args, model, "web")
	if err != nil {
		return ErrorResult(err.Error())
	}
	menu := devStringArg(args, "menu")
	parentMenu := devStringArg(args, "parent_menu_xmlid")
	if parentMenu != "" && menu == "" {
		return ErrorResult("parent_menu_xmlid only applies with menu: pass the menu label too")
	}
	if parentMenu != "" && !strings.Contains(parentMenu, ".") {
		return ErrorResult(fmt.Sprintf("parent_menu_xmlid %q must be a full xmlid, e.g. sale.menu_sale_order", parentMenu))
	}
	apply := true
	if value, ok := args["apply"].(bool); ok {
		apply = value
	}

	// The model fields come first: a column that names a field the model does
	// not have would reach the ledger as a valid payload and Odoo would fail
	// when it renders the report, long after the agent reported success.
	fields, err := devReadModelFields(ctx, t.client, model, toolName)
	if err != nil {
		return ErrorResult(err.Error())
	}
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		names = append(names, column.Field)
	}
	if err := devRequireFields(toolName, model, names, fields); err != nil {
		return ErrorResult(err.Error())
	}

	// The module name is the slug of the title, so two reports of the same
	// model do not overwrite each other.
	moduleName, err := devModuleName("oc_report_", title)
	if err != nil {
		return ErrorResult(err.Error())
	}
	module := newDevModule(moduleName, "Report: "+title, fmt.Sprintf("Printable report of %s", model), depends)
	module.Data = []string{"report/oc_report.xml"}
	module.Files["report/oc_report.xml"] = devReportXML(
		moduleName, title, model, columns, orientation, domain,
		devStringArg(args, "header_text"), devStringArg(args, "footer_text"), menu, parentMenu,
	)
	module.finish()

	change, err := devProposeModule(ctx, t.client, toolName, model, fmt.Sprintf("Add the report %s", title), module, apply)
	if err != nil {
		return ErrorResult(err.Error())
	}
	result := devModuleResult(module, model, change, apply)
	result["title"] = title
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// devReportColumnsArg reads the typed columns and normalizes every width to a
// percentage, so the template carries a valid style value.
func devReportColumnsArg(args map[string]any) ([]DevReportColumn, error) {
	raw, ok := args["columns"]
	if !ok || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("columns must be a list of objects like {field: name}")
	}
	seen := make(map[string]bool, len(items))
	columns := make([]DevReportColumn, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("column %d must be an object like {field: name}", i+1)
		}
		column := DevReportColumn{
			Field: devStringArg(entry, "field"),
			Label: devStringArg(entry, "label"),
		}
		if column.Field == "" {
			return nil, fmt.Errorf("column %d has no field", i+1)
		}
		if !devViewFieldName.MatchString(column.Field) {
			return nil, fmt.Errorf("column %d: %q is not a field name; pass the technical name, e.g. partner_id", i+1, column.Field)
		}
		if seen[column.Field] {
			return nil, fmt.Errorf("column %s is repeated; each field appears once per report", column.Field)
		}
		seen[column.Field] = true
		width, err := devReportWidth(entry["width"])
		if err != nil {
			return nil, fmt.Errorf("column %s: %w", column.Field, err)
		}
		column.Width = width
		columns = append(columns, column)
	}
	return columns, nil
}

// devReportWidth accepts 20, "20" or "20%" and returns "20%".
func devReportWidth(value any) (string, error) {
	var text string
	switch v := value.(type) {
	case nil:
		return "", nil
	case float64:
		text = strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		text = strconv.Itoa(v)
	case string:
		text = strings.TrimSpace(v)
	default:
		return "", fmt.Errorf("width must be a percentage like 20%% or a number")
	}
	if text == "" {
		return "", nil
	}
	text = strings.TrimSuffix(text, "%")
	number, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || number <= 0 || number > 100 {
		return "", fmt.Errorf("width must be a percentage between 1 and 100, e.g. 20%%; got %q", text)
	}
	return strconv.Itoa(number) + "%", nil
}

// devReportOrientation maps the tool argument to the paperformat selection.
func devReportOrientation(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "portrait":
		return "Portrait", nil
	case "landscape":
		return "Landscape", nil
	default:
		return "", fmt.Errorf("orientation must be portrait or landscape; got %q", value)
	}
}

// devReportXML renders the whole report data file: the paperformat, the QWeb
// template, the report action and, when asked, the menu entry.
func devReportXML(moduleName, title, model string, columns []DevReportColumn, orientation, domain, headerText, footerText, menu, parentMenu string) string {
	slug := strings.TrimPrefix(moduleName, "oc_report_")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString("<odoo>\n")

	// The paperformat is what gives the PDF its A4 page and its orientation;
	// without it the report would use the company default.
	b.WriteString(fmt.Sprintf("    <record id=\"paperformat_%s\" model=\"report.paperformat\">\n", slug))
	b.WriteString(fmt.Sprintf("        <field name=\"name\">%s</field>\n", devXMLEscape(moduleName)))
	b.WriteString("        <field name=\"default\" eval=\"False\"/>\n")
	b.WriteString("        <field name=\"format\">A4</field>\n")
	b.WriteString(fmt.Sprintf("        <field name=\"orientation\">%s</field>\n", orientation))
	b.WriteString("        <field name=\"margin_top\">15</field>\n")
	b.WriteString("        <field name=\"margin_bottom\">15</field>\n")
	b.WriteString("        <field name=\"margin_left\">7</field>\n")
	b.WriteString("        <field name=\"margin_right\">7</field>\n")
	b.WriteString("        <field name=\"header_spacing\">10</field>\n")
	b.WriteString("        <field name=\"dpi\">90</field>\n")
	b.WriteString("    </record>\n\n")

	// One page per document: the table header is repeated and every column is
	// a t-field on the document the loop is visiting.
	b.WriteString(fmt.Sprintf("    <template id=\"%s_document\">\n", moduleName))
	b.WriteString("        <t t-call=\"web.html_container\">\n")
	b.WriteString("            <t t-foreach=\"docs\" t-as=\"o\">\n")
	b.WriteString("                <div class=\"page\">\n")
	if headerText != "" {
		b.WriteString(fmt.Sprintf("                    <div class=\"oc-report-header\">%s</div>\n", devXMLText(headerText)))
	}
	b.WriteString(fmt.Sprintf("                    <h3>%s</h3>\n", devXMLText(title)))
	b.WriteString("                    <table class=\"table table-sm\">\n")
	b.WriteString("                        <thead>\n")
	b.WriteString("                            <tr>\n")
	for _, column := range columns {
		label := column.Label
		if label == "" {
			label = column.Field
		}
		if column.Width != "" {
			b.WriteString(fmt.Sprintf("                                <th style=\"width:%s\">%s</th>\n", column.Width, devXMLEscape(label)))
			continue
		}
		b.WriteString(fmt.Sprintf("                                <th>%s</th>\n", devXMLEscape(label)))
	}
	b.WriteString("                            </tr>\n")
	b.WriteString("                        </thead>\n")
	b.WriteString("                        <tbody>\n")
	b.WriteString("                            <tr>\n")
	for _, column := range columns {
		b.WriteString(fmt.Sprintf("                                <td><span t-field=\"o.%s\"/></td>\n", column.Field))
	}
	b.WriteString("                            </tr>\n")
	b.WriteString("                        </tbody>\n")
	b.WriteString("                    </table>\n")
	if footerText != "" {
		b.WriteString(fmt.Sprintf("                    <div class=\"oc-report-footer\">%s</div>\n", devXMLText(footerText)))
	}
	b.WriteString("                </div>\n")
	b.WriteString("            </t>\n")
	b.WriteString("        </t>\n")
	b.WriteString("    </template>\n\n")

	b.WriteString(fmt.Sprintf("    <record id=\"action_report_%s\" model=\"ir.actions.report\">\n", slug))
	b.WriteString(fmt.Sprintf("        <field name=\"name\">%s</field>\n", devXMLText(title)))
	b.WriteString(fmt.Sprintf("        <field name=\"model\">%s</field>\n", devXMLText(model)))
	b.WriteString("        <field name=\"report_type\">qweb-pdf</field>\n")
	b.WriteString(fmt.Sprintf("        <field name=\"report_name\">%s.%s_document</field>\n", moduleName, moduleName))
	b.WriteString(fmt.Sprintf("        <field name=\"report_file\">%s.%s_document</field>\n", moduleName, moduleName))
	b.WriteString(fmt.Sprintf("        <field name=\"paperformat_id\" ref=\"paperformat_%s\"/>\n", slug))
	// Binding the action to the model puts the report in the Print menu of
	// every record without an extra menu entry.
	b.WriteString(fmt.Sprintf("        <field name=\"binding_model_id\" search=\"[('model','=','%s')]\"/>\n", devXMLEscape(model)))
	b.WriteString("        <field name=\"binding_type\">report</field>\n")
	if domain != "" {
		b.WriteString(fmt.Sprintf("        <field name=\"domain\">%s</field>\n", devXMLText(domain)))
	}
	b.WriteString("    </record>\n")

	if menu != "" {
		b.WriteString("\n")
		if parentMenu != "" {
			b.WriteString(fmt.Sprintf(
				"    <menuitem id=\"menu_%s\" name=\"%s\" parent=\"%s\" action=\"action_report_%s\"/>\n",
				moduleName, devXMLEscape(menu), devXMLEscape(parentMenu), slug))
		} else {
			b.WriteString(fmt.Sprintf(
				"    <menuitem id=\"menu_%s\" name=\"%s\" action=\"action_report_%s\"/>\n",
				moduleName, devXMLEscape(menu), slug))
		}
	}
	b.WriteString("</odoo>\n")
	return b.String()
}
