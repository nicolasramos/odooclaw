package tools

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// DevImportTool turns a CSV the user already has into a module that loads it:
// the file, a mapping from column to field and a post_init_hook that creates or
// updates the records once, reporting in the log. The model never writes
// Python: it names the columns and the fields, and the tool checks every field
// against the model before proposing the module.
type DevImportTool struct{ client *DevClient }

func NewDevImportTool(client *DevClient) *DevImportTool { return &DevImportTool{client: client} }

func (t *DevImportTool) Name() string { return "dev_import" }

func (t *DevImportTool) Description() string {
	return "Load a CSV of records into an Odoo model from parameters, without writing Python: model, csv (the file content as text), mapping {column: field}, mode (create, update or upsert) and key_field for update and upsert. " +
		"It generates the module oc_import_<slug> with models/oc_import.py: the parsed rows as a Python list, the column to field mapping and a post_init_hook that maps each row, creates or updates the records and writes the counts to the log. " +
		"The CSV is parsed here, so the module carries no csv file and imports no file-reading module. " +
		"update finds each record by key_field and never creates one, so installing the module again is idempotent. " +
		"Every mapped field must exist on the model and every mapped column must be in the CSV header; the tool refuses an unknown field with the closest real ones and a malformed CSV, proposing nothing. " +
		"Use it instead of dev_propose_change for a data load."
}

func (t *DevImportTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"model": map[string]any{"type": "string", "description": "Technical model name, e.g. res.partner"},
			"csv":   map[string]any{"type": "string", "description": "CSV content as text, header on the first row, e.g. \"Name,Phone\\nAcme,+34600000000\"."},
			"mapping": map[string]any{
				"type":        "object",
				"description": "Column to field: {\"Name\": \"name\", \"Phone\": \"phone\"}. Keys are the CSV header names.",
			},
			"mode":      map[string]any{"type": "string", "enum": []string{"create", "update", "upsert"}, "description": "create only creates, update only updates, upsert does both. Default create."},
			"key_field": map[string]any{"type": "string", "description": "Field that identifies the record in update and upsert mode, e.g. ref or name. It must be mapped."},
			"depends": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional extra modules the import needs, e.g. [\"sale\"].",
			},
			"apply": map[string]any{"type": "boolean", "description": "Apply the change after validating it. Default true."},
		},
		"required": []string{"model", "csv", "mapping"},
	}
}

// devImportMaxChars caps the CSV a module carries: the content travels inside
// the change payload, and a bigger file belongs in a real import.
const devImportMaxChars = 200000

func (t *DevImportTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	const toolName = "dev_import"
	model, err := devModelArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	text := devImportNormalizeCSV(strings.TrimPrefix(devStringArg(args, "csv"), "\ufeff"))
	if text == "" {
		return ErrorResult("csv is required: pass the file content as text, with the header on the first row")
	}
	if len(text) > devImportMaxChars {
		return ErrorResult(fmt.Sprintf(
			"csv is %d characters; the module carries at most %d. Split the file or load it with the Odoo import", len(text), devImportMaxChars))
	}
	mapping, err := devImportMappingArg(args)
	if err != nil {
		return ErrorResult(err.Error())
	}
	mode := strings.ToLower(devStringArg(args, "mode"))
	if mode == "" {
		mode = "create"
	}
	switch mode {
	case "create", "update", "upsert":
	default:
		return ErrorResult(fmt.Sprintf("mode must be create, update or upsert; got %q", mode))
	}
	keyField := devStringArg(args, "key_field")
	if mode == "create" && keyField != "" {
		return ErrorResult("key_field only applies to mode update or upsert: a created record needs no key")
	}
	if mode != "create" && keyField == "" {
		return ErrorResult(fmt.Sprintf("mode %s needs key_field: the field that identifies the record, e.g. ref", mode))
	}
	if keyField != "" && !devViewFieldName.MatchString(keyField) {
		return ErrorResult(fmt.Sprintf("key_field %q is not a field name; pass the technical name, e.g. ref", keyField))
	}

	header, rows, err := devImportParseCSV(text)
	if err != nil {
		return ErrorResult(err.Error())
	}
	for column := range mapping {
		if !devImportHasColumn(header, column) {
			return ErrorResult(fmt.Sprintf(
				"mapping column %q is not in the CSV header (%s); use one of those names",
				column, strings.Join(header, ", ")))
		}
	}
	if len(rows) == 0 {
		return ErrorResult("csv has a header but no data rows; nothing would be imported")
	}
	if keyField != "" {
		mapped := false
		for _, field := range mapping {
			if field == keyField {
				mapped = true
			}
		}
		if !mapped {
			return ErrorResult(fmt.Sprintf(
				"key_field %s is not mapped: add the CSV column that holds it to mapping, e.g. {\"Ref\": \"%s\"}",
				keyField, keyField))
		}
	}

	fields, err := devReadModelFields(ctx, t.client, model, toolName)
	if err != nil {
		return ErrorResult(err.Error())
	}
	targets := make([]string, 0, len(mapping))
	for _, field := range mapping {
		targets = append(targets, field)
	}
	if err := devRequireFields(toolName, model, targets, fields); err != nil {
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
	moduleName, err := devImportModuleName(model, mapping, header, rows)
	if err != nil {
		return ErrorResult(err.Error())
	}
	slug := strings.TrimPrefix(moduleName, "oc_import_")
	module := newDevModule(moduleName, "Import: "+model, fmt.Sprintf("Load a CSV into %s", model), depends)
	module.Files["__init__.py"] = "from . import models\nfrom .models.oc_import import post_init_hook\n\n__all__ = ['post_init_hook']\n"
	module.Files["models/__init__.py"] = "from . import oc_import\n"
	module.Files["models/oc_import.py"] = devImportPython(slug, model, mode, keyField, header, mapping, rows)
	module.Extra = []string{"    'post_init_hook': 'post_init_hook',\n"}
	module.finish()

	change, err := devProposeModule(ctx, t.client, toolName, model, fmt.Sprintf("Load %d rows into %s", len(rows), model), module, apply)
	if err != nil {
		return ErrorResult(err.Error())
	}
	result := devModuleResult(module, model, change, apply)
	result["mode"] = mode
	result["rows"] = len(rows)
	result["columns"] = len(mapping)
	if keyField != "" {
		result["key_field"] = keyField
	}
	if apply {
		field, values := devImportKeys(header, mapping, rows, keyField)
		if len(values) > 0 {
			found, err := devImportCountRows(ctx, t.client, model, field, values)
			if err != nil {
				return ErrorResult(fmt.Sprintf(
					"The module was applied but its rows could not be verified: %v", err))
			}
			if found == 0 {
				return ErrorResult("The module was applied but no rows were found for the import keys; the data was not created.")
			}
			result["rows_found"] = found
		} else {
			return ErrorResult("The module was applied but no rows were found for the import keys; the data was not created.")
		}
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// devImportModuleName builds oc_import_<model>_<hash8>. The hash covers the
// model, the canonical mapping and the normalized rows, so two different
// imports into the same model get different modules and each runs its
// post_init_hook. The same content keeps the same name and is installed once.
func devImportModuleName(model string, mapping map[string]string, header []string, rows [][]string) (string, error) {
	columns := make([]string, 0, len(mapping))
	for column := range mapping {
		columns = append(columns, column)
	}
	sort.Strings(columns)
	index := make(map[string]int, len(header))
	for i, name := range header {
		index[name] = i
	}
	h := sha256.New()
	h.Write([]byte(model))
	h.Write([]byte{0x1e})
	for _, column := range columns {
		h.Write([]byte(column))
		h.Write([]byte{'='})
		h.Write([]byte(mapping[column]))
		h.Write([]byte{0x1e})
	}
	h.Write([]byte{0x1d})
	for _, row := range rows {
		for _, column := range columns {
			cell := ""
			if i, ok := index[column]; ok && i < len(row) {
				cell = strings.TrimSpace(row[i])
			}
			h.Write([]byte(cell))
			h.Write([]byte{0x1f})
		}
		h.Write([]byte{0x1e})
	}
	hash := fmt.Sprintf("%x", h.Sum(nil))[:8]
	slug := devViewSlug(model)
	budget := devModuleMaxName - len("oc_import_") - 1 - len(hash)
	if budget < 2 {
		return "", fmt.Errorf("cannot build a module name from %q", model)
	}
	if len(slug) > budget {
		slug = strings.Trim(slug[:budget], "_")
	}
	name := "oc_import_" + slug + "_" + hash
	if !devModuleNamePattern.MatchString(name) {
		return "", fmt.Errorf(
			"cannot build a module name from %q: %q must match %s", model, name, devModuleNamePattern.String())
	}
	return name, nil
}

// devImportKeys returns the field and the normalized values the verification
// queries: the key field, or the first mapped column when the import creates
// rows and has no key.
func devImportKeys(header []string, mapping map[string]string, rows [][]string, keyField string) (string, []string) {
	field := keyField
	column := ""
	if field != "" {
		for name, mapped := range mapping {
			if mapped == field {
				column = name
				break
			}
		}
	} else {
		for _, name := range header {
			if mapped, ok := mapping[name]; ok {
				field, column = mapped, name
				break
			}
		}
	}
	if column == "" {
		return "", nil
	}
	index := -1
	for i, name := range header {
		if name == column {
			index = i
			break
		}
	}
	if index < 0 {
		return "", nil
	}
	seen := make(map[string]bool, len(rows))
	values := make([]string, 0, len(rows))
	for _, row := range rows {
		if index >= len(row) {
			continue
		}
		cell := strings.TrimSpace(row[index])
		if cell == "" || seen[cell] {
			continue
		}
		seen[cell] = true
		values = append(values, cell)
	}
	return field, values
}

// devImportCountRows asks Odoo how many records match the imported values. The
// count is the evidence the install created data: the ledger can report the
// module as applied while the hook did nothing.
func devImportCountRows(ctx context.Context, client *DevClient, model, field string, values []string) (int, error) {
	result, err := client.Call(ctx, "/odooclaw_evolution/api/records", map[string]any{
		"action": "count",
		"model":  model,
		"field":  field,
		"values": values,
		"domain": []any{[]any{field, "in", values}},
	})
	if err != nil {
		return 0, err
	}
	switch count := result["count"].(type) {
	case float64:
		return int(count), nil
	case int:
		return count, nil
	case int64:
		return int(count), nil
	}
	return 0, fmt.Errorf("the records endpoint returned no count")
}

// devImportMappingArg reads the column to field map.
func devImportMappingArg(args map[string]any) (map[string]string, error) {
	raw := devMapArg(args, "mapping")
	if raw == nil {
		return nil, fmt.Errorf("mapping is required: {\"<csv column>\": \"<field>\"}")
	}
	mapping := make(map[string]string, len(raw))
	seen := make(map[string]string, len(raw))
	for column, value := range raw {
		column = strings.TrimSpace(column)
		field, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("mapping.%s must be a field name", column)
		}
		field = strings.TrimSpace(field)
		if column == "" || field == "" {
			return nil, fmt.Errorf("mapping entries need a column and a field, e.g. {\"Name\": \"name\"}")
		}
		if !devViewFieldName.MatchString(field) {
			return nil, fmt.Errorf("mapping.%s: %q is not a field name; pass the technical name, e.g. name", column, field)
		}
		if other, ok := seen[field]; ok {
			return nil, fmt.Errorf("mapping sends both %q and %q to %s; each field takes one column", other, column, field)
		}
		seen[field] = column
		mapping[column] = field
	}
	if len(mapping) == 0 {
		return nil, fmt.Errorf("mapping is empty: map at least one CSV column to a field")
	}
	return mapping, nil
}

// devImportNormalizeCSV turns the escaped line breaks a JSON or prompt payload
// carries into real ones. A model that sends "Name,Email\nAcme" as two literal
// characters per break writes a one-row CSV with an email\nCliente header, and
// the mapping fails on a header the user can see in the file.
func devImportNormalizeCSV(text string) string {
	if !strings.ContainsAny(text, "\r\n") && strings.Contains(text, `\n`) {
		text = strings.ReplaceAll(text, `\r\n`, "\n")
		text = strings.ReplaceAll(text, `\r`, "\n")
		text = strings.ReplaceAll(text, `\n`, "\n")
	}
	return strings.TrimSpace(text)
}

// devImportParseCSV reads the header and the data rows, and reports a ragged
// or unreadable file before it reaches the module.
func devImportParseCSV(text string) ([]string, [][]string, error) {
	reader := csv.NewReader(strings.NewReader(text))
	reader.TrimLeadingSpace = true
	records, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("csv is not valid: %v. Each row needs the same number of columns as the header", err)
	}
	if len(records) == 0 {
		return nil, nil, fmt.Errorf("csv is empty: the first row must be the header")
	}
	header := make([]string, 0, len(records[0]))
	for _, column := range records[0] {
		header = append(header, strings.TrimSpace(column))
	}
	if len(header) == 0 {
		return nil, nil, fmt.Errorf("csv header is empty")
	}
	rows := make([][]string, 0, len(records)-1)
	for _, record := range records[1:] {
		if len(record) == 0 {
			continue
		}
		empty := true
		for _, cell := range record {
			if strings.TrimSpace(cell) != "" {
				empty = false
				break
			}
		}
		if empty {
			continue
		}
		rows = append(rows, record)
	}
	return header, rows, nil
}

// devImportHasColumn reports whether the header carries the column, ignoring
// the whitespace around it.
func devImportHasColumn(header []string, column string) bool {
	for _, name := range header {
		if name == column {
			return true
		}
	}
	return false
}

// devImportRows renders the parsed CSV as the Python list of dicts the hook
// loops over. The CSV is parsed in Go on purpose: the generated module then
// needs no csv file, no filesystem access and no import the code gate refuses.
func devImportRows(header []string, rows [][]string, columns []string) string {
	index := make(map[string]int, len(header))
	for i, name := range header {
		index[name] = i
	}
	var b strings.Builder
	b.WriteString("_ROWS = [\n")
	for _, row := range rows {
		parts := make([]string, 0, len(columns))
		for _, column := range columns {
			cell := ""
			if i, ok := index[column]; ok && i < len(row) {
				cell = strings.TrimSpace(row[i])
			}
			parts = append(parts, devPyString(column)+": "+devPyString(cell))
		}
		fmt.Fprintf(&b, "    {%s},\n", strings.Join(parts, ", "))
	}
	b.WriteString("]\n\n\n")
	return b.String()
}

// devImportPython renders models/oc_import.py: the rows, the mapping and the
// hook that loads them once, with the counts in the log.
func devImportPython(slug, model, mode, keyField string, header []string, mapping map[string]string, rows [][]string) string {
	// The mapping keeps the CSV column order, so the generated file reads like
	// the file it was imported from.
	columns := make([]string, 0, len(mapping))
	for _, column := range header {
		if _, ok := mapping[column]; ok {
			columns = append(columns, column)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by OdooClaw: import the CSV into %s.\n", model)
	b.WriteString("import logging\n\n")
	b.WriteString("_logger = logging.getLogger(__name__)\n\n")
	fmt.Fprintf(&b, "_MODEL = %s\n", devPyString(model))
	fmt.Fprintf(&b, "_MODE = %s\n", devPyString(mode))
	fmt.Fprintf(&b, "_KEY_FIELD = %s\n", devPyString(keyField))
	b.WriteString("_MAPPING = {\n")
	for _, column := range columns {
		fmt.Fprintf(&b, "    %s: %s,\n", devPyString(column), devPyString(mapping[column]))
	}
	b.WriteString("}\n\n")
	b.WriteString(devImportRows(header, rows, columns))
	b.WriteString("def _value(env, field_name, raw):\n")
	b.WriteString("    \"\"\"Convert one CSV cell to the value the field expects.\"\"\"\n")
	b.WriteString("    field = env[_MODEL]._fields.get(field_name)\n")
	b.WriteString("    text = (raw or '').strip()\n")
	b.WriteString("    if not text:\n")
	b.WriteString("        return False\n")
	b.WriteString("    if field is None:\n")
	b.WriteString("        return text\n")
	b.WriteString("    if field.type == 'integer':\n")
	b.WriteString("        return int(text)\n")
	b.WriteString("    if field.type in ('float', 'monetary'):\n")
	b.WriteString("        return float(text.replace(',', '.'))\n")
	b.WriteString("    if field.type == 'boolean':\n")
	b.WriteString("        return text.lower() in ('1', 'true', 'yes', 'y', 'si', 'sí')\n")
	b.WriteString("    if field.type == 'many2one':\n")
	b.WriteString("        return int(text)\n")
	b.WriteString("    return text\n\n\n")
	b.WriteString("def post_init_hook(env):\n")
	b.WriteString("    \"\"\"Load the rows once, on install, and report the counts in the log.\"\"\"\n")
	b.WriteString("    model = env[_MODEL]\n")
	b.WriteString("    created = updated = skipped = 0\n")
	b.WriteString("    errors = []\n")
	b.WriteString("    for number, row in enumerate(_ROWS, start=2):\n")
	b.WriteString("        values = {}\n")
	b.WriteString("        try:\n")
	b.WriteString("            for column, field_name in _MAPPING.items():\n")
	b.WriteString("                values[field_name] = _value(env, field_name, row.get(column))\n")
	b.WriteString("        except (TypeError, ValueError) as error:\n")
	b.WriteString("            errors.append((number, str(error)))\n")
	b.WriteString("            continue\n")
	b.WriteString("        if not any(values.values()):\n")
	b.WriteString("            skipped += 1\n")
	b.WriteString("            continue\n")
	b.WriteString("        record = model.browse()\n")
	b.WriteString("        if _MODE in ('update', 'upsert'):\n")
	b.WriteString("            key = values.get(_KEY_FIELD)\n")
	b.WriteString("            if not key:\n")
	b.WriteString("                skipped += 1\n")
	b.WriteString("                continue\n")
	b.WriteString("            record = model.search([(_KEY_FIELD, '=', key)], limit=1)\n")
	b.WriteString("        # One bad row is logged and skipped, never aborting the install.\n")
	b.WriteString("        try:\n")
	b.WriteString("            with env.cr.savepoint():\n")
	b.WriteString("                if record:\n")
	b.WriteString("                    record.write(values)\n")
	b.WriteString("                    updated += 1\n")
	b.WriteString("                elif _MODE == 'update':\n")
	b.WriteString("                    skipped += 1\n")
	b.WriteString("                else:\n")
	b.WriteString("                    model.create(values)\n")
	b.WriteString("                    created += 1\n")
	b.WriteString("        except Exception as error:\n")
	b.WriteString("            errors.append((number, str(error)))\n")
	fmt.Fprintf(&b, "    _logger.info(\n")
	fmt.Fprintf(&b, "        'OdooClaw import %%s (%%s): %%s created, %%s updated, %%s skipped, %%s errors',\n")
	fmt.Fprintf(&b, "        _MODEL, _MODE, created, updated, skipped, len(errors),\n")
	fmt.Fprintf(&b, "    )\n")
	b.WriteString("    for number, message in errors:\n")
	fmt.Fprintf(&b, "        _logger.warning('OdooClaw import %%s: row %%s skipped: %%s', _MODEL, number, message)\n")
	return b.String()
}
