package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// devViewFieldLimit is the field window dev_view reads for a model. A window
// smaller than the model would report a real field as missing, and Odoo models
// stay far below this.
const devViewFieldLimit = 1000

// devViewSuggestionLimit caps the field names offered for a column that does
// not exist, so the error stays readable for a small model.
const devViewSuggestionLimit = 3

// devViewModelFields reads the model fields once. Every column is checked
// against this map, so a view that names a field the model does not have is
// refused before any change reaches the ledger.
func (t *DevViewTool) modelFields(ctx context.Context, model, viewType string) (map[string]any, error) {
	known, err := t.client.Call(ctx, "/odooclaw_evolution/api/fields", map[string]any{
		"model": model, "view_type": viewType, "filter": "", "limit": devViewFieldLimit,
	})
	if err != nil {
		return nil, err
	}
	fields, _ := known["fields"].(map[string]any)
	if len(fields) == 0 {
		return nil, fmt.Errorf(
			"the fields endpoint returned no fields for %s, so the columns cannot be checked; call dev_get_fields first. Nothing was proposed",
			model,
		)
	}
	return fields, nil
}

// devViewCheckColumns refuses a request whose column names a field the model
// does not have, unless the column declares it new. It reports every missing
// column in one turn with the closest real names, so the model fixes the
// request instead of proposing a view Odoo cannot render.
func devViewCheckColumns(model string, columns []DevViewColumn, fields map[string]any) error {
	var missing []string
	for _, column := range columns {
		if column.New != nil {
			continue
		}
		if _, ok := fields[column.Field]; ok {
			continue
		}
		missing = append(missing, devViewMissingColumnMessage(model, column.Field, fields))
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("dev_view refused the request and proposed nothing:\n- %s", strings.Join(missing, "\n- "))
}

// devViewMissingColumnMessage names the column, the model and up to three real
// fields close to the requested name.
func devViewMissingColumnMessage(model, field string, fields map[string]any) string {
	suggestions := devViewFieldSuggestions(field, fields)
	if len(suggestions) == 0 {
		return fmt.Sprintf(
			"column %s does not exist on %s; call dev_get_fields to list the model fields, or pass new {ttype, help} to create it",
			field, model)
	}
	return fmt.Sprintf(
		"column %s does not exist on %s; did you mean %s? Use one of those names, or pass new {ttype, help} to create it",
		field, model, strings.Join(suggestions, ", "))
}

// devViewFieldSuggestions returns up to three field names close to the missing
// one: a shared prefix or substring first, then the smallest edit distance. The
// order is deterministic, so the same request always gets the same error text.
func devViewFieldSuggestions(field string, fields map[string]any) []string {
	type candidate struct {
		name     string
		related  bool
		distance int
	}
	lowered := strings.ToLower(field)
	threshold := len(lowered) / 3
	if threshold < 2 {
		threshold = 2
	}
	candidates := make([]candidate, 0, len(fields))
	for name := range fields {
		other := strings.ToLower(name)
		related := strings.HasPrefix(other, lowered) || strings.HasPrefix(lowered, other) ||
			strings.Contains(other, lowered) || strings.Contains(lowered, other)
		distance := devViewEditDistance(lowered, other)
		if !related && distance > threshold {
			continue
		}
		if !related && len(other) < 3 {
			continue
		}
		candidates = append(candidates, candidate{name: name, related: related, distance: distance})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].related != candidates[j].related {
			return candidates[i].related
		}
		if candidates[i].distance != candidates[j].distance {
			return candidates[i].distance < candidates[j].distance
		}
		return candidates[i].name < candidates[j].name
	})
	names := make([]string, 0, devViewSuggestionLimit)
	for _, item := range candidates {
		names = append(names, item.name)
		if len(names) == devViewSuggestionLimit {
			break
		}
	}
	return names
}

// devViewEditDistance is the Levenshtein distance between two lowercased
// field names. Odoo names are ASCII, so one byte is one character.
func devViewEditDistance(a, b string) int {
	if a == b {
		return 0
	}
	previous := make([]int, len(b)+1)
	current := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}
	return previous[len(b)]
}
