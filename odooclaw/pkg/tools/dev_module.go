package tools

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The generic dev_* builders (dev_report, dev_automation, dev_acl, dev_import)
// all follow the same shape as dev_view: the model passes parameters, the tool
// renders a self-contained Odoo module and proposes it to the evolution ledger
// with kind=module. Nothing in this file writes business code per customer,
// and nothing here evaluates code: the generated files are templates with the
// parameters substituted.

// devModuleNamePattern is the technical module name the ledger accepts for a
// generated module. The oc_ prefix keeps customer modules apart from Odoo core
// and from each other.
var devModuleNamePattern = regexp.MustCompile(`^oc_[a-z0-9_]{2,40}$`)

// devModuleMaxName is the cap on the generated module name. The pattern allows
// 43 characters; a shorter directory name keeps the payload readable.
const devModuleMaxName = 40

// devModuleTargetDefault is the Odoo series a generated module targets when
// the session declares nothing else. The manifest version is this series plus
// a fresh module version (18.0.1.0.0), and the session can override the series
// with DevClient.TargetVersion or a single request with target_version.
const devModuleTargetDefault = "18.0"

// devTargetVersionPattern is a declared Odoo series: major.minor, e.g. 16.0.
var devTargetVersionPattern = regexp.MustCompile(`^\d+\.\d+$`)

// devTargetVersion resolves the target series for a request: the request's
// own target_version, then the session's declared version, then the default.
// A declared value that is not a series is refused before anything is built.
func devTargetVersion(client *DevClient, args map[string]any) (string, error) {
	declared := devStringArg(args, "target_version")
	if declared == "" && client != nil {
		declared = strings.TrimSpace(client.TargetVersion)
	}
	if declared == "" {
		return devModuleTargetDefault, nil
	}
	if !devTargetVersionPattern.MatchString(declared) {
		return "", fmt.Errorf(
			"target_version %q is not an Odoo series; pass major.minor, e.g. 16.0, 17.0 or 18.0", declared)
	}
	return declared, nil
}

// devModuleVersion renders the manifest version for a target series.
func devModuleVersion(target string) string {
	return target + ".1.0.0"
}

// devModuleLicense is the manifest license of every generated module.
const devModuleLicense = "LGPL-3"

// devDependencyPattern is the technical name of a module a generated module can
// depend on.
var devDependencyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// devModelNamePattern is the technical name of an Odoo model. Every builder
// writes the model into a data file, so a value with a space or a label is
// reported before the payload is built.
var devModelNamePattern = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_.]+$`)

// devModelArg reads and validates the model argument.
func devModelArg(args map[string]any) (string, error) {
	model := devStringArg(args, "model")
	if model == "" {
		return "", fmt.Errorf("model is required, e.g. sale.order")
	}
	if !devModelNamePattern.MatchString(model) {
		return "", fmt.Errorf("model %q is not a technical model name, e.g. sale.order", model)
	}
	return model, nil
}

// devModuleName turns a title or a label into the module name oc_<prefix>_<slug>.
// The slug is truncated so the whole name stays inside devModuleMaxName, and the
// result is checked against the ledger pattern before anything is proposed.
func devModuleName(prefix, value string) (string, error) {
	slug := devViewSlug(value)
	budget := devModuleMaxName - len(prefix)
	if len(slug) > budget {
		slug = strings.Trim(slug[:budget], "_")
	}
	name := prefix + slug
	if !devModuleNamePattern.MatchString(name) {
		return "", fmt.Errorf(
			"cannot build a module name from %q: %q must match %s, e.g. oc_report_sales",
			value, name, devModuleNamePattern.String(),
		)
	}
	return name, nil
}

// devPyString renders a Python string literal. Customer text reaches a manifest
// and a QWeb template, so quotes and backslashes are escaped instead of relying
// on the text being simple.
func devPyString(value string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`'`, `\'`,
		"\n", `\n`,
		"\r", `\r`,
	)
	return "'" + replacer.Replace(value) + "'"
}

// devPyList renders a Python list of strings, sorted and deduplicated by the
// caller.
func devPyList(values []string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, devPyString(value))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// devPyLiteral renders a tool argument as a Python literal for the generated
// automation. Only the JSON shapes that reach it are handled; anything else is
// written as a string.
func devPyLiteral(value any) string {
	switch v := value.(type) {
	case nil:
		return "False"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		if v == math.Trunc(v) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		return devPyString(v)
	default:
		return devPyString(fmt.Sprint(v))
	}
}

// devModuleManifest renders __manifest__.py for a generated module. Extra lines
// are manifest entries a builder needs besides depends and data, such as the
// post_init_hook of an import.
func devModuleManifest(displayName, summary, version string, depends, data, extra []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Generated by OdooClaw: %s\n", devPyComment(summary))
	b.WriteString("{\n")
	fmt.Fprintf(&b, "    'name': %s,\n", devPyString(displayName))
	fmt.Fprintf(&b, "    'version': %s,\n", devPyString(version))
	fmt.Fprintf(&b, "    'summary': %s,\n", devPyString(summary))
	fmt.Fprintf(&b, "    'license': %s,\n", devPyString(devModuleLicense))
	fmt.Fprintf(&b, "    'depends': %s,\n", devPyList(depends))
	if len(data) == 0 {
		b.WriteString("    'data': [],\n")
	} else {
		b.WriteString("    'data': [\n")
		for _, path := range data {
			fmt.Fprintf(&b, "        %s,\n", devPyString(path))
		}
		b.WriteString("    ],\n")
	}
	for _, line := range extra {
		b.WriteString(line)
	}
	b.WriteString("    'installable': True,\n")
	b.WriteString("    'application': False,\n")
	b.WriteString("}\n")
	return b.String()
}

// devPyComment keeps a generated comment on one line: a newline inside the
// summary would break the file header.
func devPyComment(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// devXMLText escapes the characters that break XML text content. Element text
// does not need an escaped apostrophe, so a domain keeps its readable form.
func devXMLText(value string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	return replacer.Replace(value)
}

// devModuleFiles is the module a builder produced: its name, the manifest data
// and every file the ledger writes.
type devModule struct {
	Name    string
	Display string
	Summary string
	Depends []string
	Data    []string
	// Extra holds manifest entries besides depends and data.
	Extra []string
	Files map[string]string
	// Target is the Odoo series the module was built for. devProposeModule
	// stamps it from the session data when the builder leaves it empty, and
	// Version is the manifest version derived from it.
	Target  string
	Version string
}

// newDevModule starts a module with its two package files. Every generated
// module needs both, and the manifest is rendered once the depends and data
// lists are final.
func newDevModule(name, display, summary string, depends []string) *devModule {
	module := &devModule{
		Name:    name,
		Display: display,
		Summary: summary,
		Depends: depends,
		Files:   map[string]string{},
	}
	module.Files["__init__.py"] = "# Generated by OdooClaw.\n"
	return module
}

// finish writes the manifest. It is called after the data list is complete, so
// the manifest never lists a file the module does not carry. devProposeModule
// re-renders it once the session's target version is stamped.
func (m *devModule) finish() map[string]string {
	m.Files["__manifest__.py"] = devModuleManifest(m.Display, m.Summary, devModuleVersion(m.target()), m.Depends, m.Data, m.Extra)
	return m.Files
}

// target is the Odoo series the module targets, defaulting to the engine's.
func (m *devModule) target() string {
	if m.Target == "" {
		return devModuleTargetDefault
	}
	return m.Target
}

// devModelModulePrefixes maps the first segment of an Odoo model to the module
// that owns it. A module that inherits or references a model must depend on
// that model's module, or Odoo fails to build the registry at install time
// (sale.order does not exist in registry when only base and mail are loaded).
// The map is deterministic on purpose: a generated manifest must look the same
// on every run. A prefix that is not here is refused, not guessed: a wrong
// guess installs a module whose model is missing from the registry.
var devModelModulePrefixes = map[string]string{
	"account":     "account",
	"base":        "base",
	"bus":         "bus",
	"calendar":    "calendar",
	"crm":         "crm",
	"digest":      "digest",
	"helpdesk":    "helpdesk_mgmt",
	"hr":          "hr",
	"iap":         "iap",
	"mail":        "mail",
	"maintenance": "maintenance",
	"note":        "note",
	"portal":      "portal",
	"product":     "product",
	"project":     "project",
	"purchase":    "purchase",
	"res":         "base",
	"sale":        "sale",
	"sms":         "sms",
	"stock":       "stock",
	"survey":      "survey",
	"uom":         "uom",
	"web":         "web",
	"website":     "website",
}

// devExtraModelModules holds the entries added at runtime through
// RegisterDevModelModule, so a deployment can teach the engine the owner
// module of its third-party models without a code change.
var devExtraModelModules = map[string]string{}

// RegisterDevModelModule teaches the engine that every model whose first
// segment is prefix is owned by module. It is the extension point of the map;
// a single request can instead declare the owner with model_module.
func RegisterDevModelModule(prefix, module string) {
	devExtraModelModules[prefix] = module
}

// devModelModule returns the module that owns a well-formed model, base as
// the fallback. Builders that validate a request use devResolveModelModule,
// which refuses a model with no known owner instead of guessing base.
func devModelModule(model string) string {
	module, err := devResolveModelModule(model, "")
	if err != nil {
		return "base"
	}
	return module
}

// devResolveModelModule returns the module that owns the model. A model whose
// prefix is not in the map is refused with a clear message before anything
// reaches Odoo, instead of silently depending on base and failing later with a
// ParseError in the registry. The request can declare the owner of a
// third-party model with declared (the model_module argument), which is how
// the map is extended per request.
func devResolveModelModule(model, declared string) (string, error) {
	if declared != "" {
		if !devDependencyPattern.MatchString(declared) {
			return "", fmt.Errorf(
				"model_module %q is not a module name; pass the technical name, e.g. fleet or helpdesk_mgmt", declared)
		}
		return declared, nil
	}
	prefix := model
	if i := strings.IndexByte(model, '.'); i >= 0 {
		prefix = model[:i]
	} else {
		// Not a technical model name at all (devModelArg refuses it at the
		// tool boundary); base keeps the old behaviour for callers that only
		// need the owner of a well-formed model.
		return "base", nil
	}
	// x_ and custom models are the ones the engine itself creates; they live
	// in whatever module created them, so base is the safe owner.
	if prefix == "x_custom" || strings.HasPrefix(prefix, "x_") {
		return "base", nil
	}
	if module, ok := devExtraModelModules[prefix]; ok {
		return module, nil
	}
	if module, ok := devModelModulePrefixes[prefix]; ok {
		return module, nil
	}
	return "", fmt.Errorf(
		"model %q belongs to a module the dependency map does not know, so nothing was proposed: "+
			"installing a module that references it would fail with a ParseError in the registry. "+
			"Pass model_module with the technical name of the module that owns %s (for example the addon that adds it)",
		model, model)
}

// devDependsArg reads the depends argument and always adds the modules the
// generated file needs: base, the module that owns the model and whatever the
// builder requires (web for a QWeb report, mail for a chatter action). The
// user's depends entries are additive: they are summed to the resolved ones,
// never a replacement. An unknown dependency name is refused before the ledger
// sees the payload.
func devDependsArg(args map[string]any, model string, required ...string) ([]string, error) {
	values, err := devStringListArg(args, "depends")
	if err != nil {
		return nil, err
	}
	for _, value := range values {
		if !devDependencyPattern.MatchString(value) {
			return nil, fmt.Errorf(
				"depends entry %q is not a module name; pass technical names like base, sale or web", value)
		}
	}
	owner, err := devResolveModelModule(model, devStringArg(args, "model_module"))
	if err != nil {
		return nil, err
	}
	all := []string{"base", owner}
	all = append(all, values...)
	all = append(all, required...)
	return devUniqueSorted(all), nil
}

// devStringListArg reads a list of strings, accepting either the JSON array the
// schema declares or a comma-separated string a small model tends to send.
func devStringListArg(args map[string]any, key string) ([]string, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil, nil
	}
	switch value := raw.(type) {
	case []any:
		out := make([]string, 0, len(value))
		for i, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s entry %d must be a string, e.g. \"sale\"", key, i+1)
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			out = append(out, text)
		}
		return out, nil
	case []string:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out, nil
	case string:
		parts := strings.Split(value, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s must be a list of strings, e.g. [\"sale\"]", key)
	}
}

// devUniqueSorted deduplicates and sorts a string list, so a manifest is stable
// across runs.
func devUniqueSorted(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// devReadModelFields reads the model fields once per request. Every field name
// the tools take from the model is checked against this map, so a payload that
// names a field the model does not have never reaches the ledger.
func devReadModelFields(ctx context.Context, client *DevClient, model, tool string) (map[string]any, error) {
	known, err := client.Call(ctx, "/odooclaw_evolution/api/fields", map[string]any{
		"model": model, "view_type": "form", "filter": "", "limit": devViewFieldLimit,
	})
	if err != nil {
		return nil, err
	}
	fields, _ := known["fields"].(map[string]any)
	if len(fields) == 0 {
		return nil, fmt.Errorf(
			"the fields endpoint returned no fields for %s, so %s cannot check the request; "+
				"check the model name with dev_get_fields. Nothing was proposed",
			model, tool,
		)
	}
	return fields, nil
}

// devRequireFields refuses a request that names a field the model does not
// have, and reports every missing name in one turn with the closest real ones.
func devRequireFields(tool, model string, names []string, fields map[string]any) error {
	var missing []string
	for _, name := range names {
		if _, ok := fields[name]; ok {
			continue
		}
		missing = append(missing, devMissingFieldMessage(model, name, fields))
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%s refused the request and proposed nothing:\n- %s", tool, strings.Join(missing, "\n- "))
}

// devMissingFieldMessage names the field, the model and up to three real fields
// close to the requested name.
func devMissingFieldMessage(model, field string, fields map[string]any) string {
	suggestions := devViewFieldSuggestions(field, fields)
	if len(suggestions) == 0 {
		return fmt.Sprintf("field %s does not exist on %s; call dev_get_fields to list the model fields", field, model)
	}
	return fmt.Sprintf(
		"field %s does not exist on %s; did you mean %s?",
		field, model, strings.Join(suggestions, ", "))
}

// devProposeModule proposes one generated module to the evolution ledger and
// applies it when asked. The payload is {module, files}: the ledger owns writing
// the files, installing the module and recording the change.
func devProposeModule(ctx context.Context, client *DevClient, tool, model, title string, module *devModule, apply bool) (map[string]any, error) {
	if !devModuleNamePattern.MatchString(module.Name) {
		return nil, fmt.Errorf("module name %q does not match %s", module.Name, devModuleNamePattern.String())
	}
	if len(module.Files) == 0 {
		return nil, fmt.Errorf("the module %s carries no files", module.Name)
	}
	// The session's target version is the last word: a builder that did not
	// declare one gets the session's series, and the manifest is re-rendered
	// so the version the ledger sees matches the session it was built for.
	if module.Target == "" && client != nil {
		if target, err := devTargetVersion(client, map[string]any{}); err == nil {
			module.Target = target
		}
	}
	module.finish()
	proposal, err := client.Call(ctx, "/odooclaw_evolution/api/change", map[string]any{
		"action":        "propose",
		"name":          title,
		"request_text":  fmt.Sprintf("%s built the module %s for %s.", tool, module.Name, model),
		"kind":          "module",
		"level":         "n2",
		"target_model":  model,
		"target_module": "",
		"payload": map[string]any{
			"module": module.Name,
			"files":  module.Files,
		},
	})
	if err != nil {
		return nil, err
	}
	if reason, _ := proposal["validation_error"].(string); reason != "" {
		message, _ := proposal["message"].(string)
		if message == "" {
			message = reason
		}
		return nil, fmt.Errorf("the ledger rejected the module %s: %s", module.Name, message)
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
	applied, err := client.Call(ctx, "/odooclaw_evolution/api/change", map[string]any{
		"action": "apply", "change_id": change["change_id"],
	})
	if err != nil {
		return nil, err
	}
	change["status"] = applied["status"]
	change["applied"] = true
	return change, nil
}

// devModuleResult is what every builder returns: the module it generated, the
// files it carries and the ledger change. The file contents stay out of the
// result so a large module does not fill the agent context.
func devModuleResult(module *devModule, model string, change map[string]any, apply bool) map[string]any {
	paths := make([]string, 0, len(module.Files))
	for path := range module.Files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	result := map[string]any{
		"module":     module.Name,
		"model":      model,
		"depends":    module.Depends,
		"files":      paths,
		"file_count": len(paths),
		"change_id":  change["change_id"],
		"reference":  change["reference"],
		"status":     change["status"],
		"applied":    change["applied"],
	}
	if !apply {
		result["next"] = "dev_apply_change"
	}
	return result
}

// devCamelCase turns a model name into the class-name fragment of a generated
// Python file, e.g. sale.order -> SaleOrder.
func devCamelCase(value string) string {
	var b strings.Builder
	upper := true
	for _, r := range value {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			if upper {
				b.WriteString(strings.ToUpper(string(r)))
				upper = false
			} else {
				b.WriteRune(r)
			}
		default:
			upper = true
		}
	}
	if b.Len() == 0 {
		return "Record"
	}
	return b.String()
}

// devDomainArg validates the shape of an Odoo domain the model passed as text.
// The domain itself is written verbatim into a data file or a Python file, so
// only a bracketed literal is accepted.
func devDomainArg(value, what string) (string, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return "", nil
	}
	if !strings.HasPrefix(text, "[") || !strings.HasSuffix(text, "]") {
		return "", fmt.Errorf("%s must be an Odoo domain list, e.g. [('state','=','sale')]; got %q", what, value)
	}
	if strings.Contains(text, "`") {
		return "", fmt.Errorf("%s must not contain backticks; got %q", what, value)
	}
	return text, nil
}
