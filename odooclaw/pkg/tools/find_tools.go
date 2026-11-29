package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

// FindToolsTool is the find_tools meta-tool. It searches the whole tool
// catalogue, not the short per-turn list, and returns up to MaxResults tool
// schemas so the model can call a tool that was not offered this turn.
//
// The catalogue is read live from the registry: MCP tools registered after
// the agent was created are searchable immediately.
type FindToolsTool struct {
	registry   *ToolRegistry
	maxResults int
}

// NewFindToolsTool creates the meta-tool bound to a registry.
func NewFindToolsTool(registry *ToolRegistry) *FindToolsTool {
	return &FindToolsTool{registry: registry, maxResults: 5}
}

func (t *FindToolsTool) Name() string { return selection.FindToolsName }

func (t *FindToolsTool) Description() string {
	return "Search the full tool catalogue by keyword when the tool you need is not in the current list. " +
		"Returns up to 5 matching tools with their full parameter schema. Call the returned tool directly afterwards."
}

func (t *FindToolsTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "What you want to do, in a few words (for example: create invoice, read sale order, update view).",
			},
		},
		"required": []string{"query"},
	}
}

// foundTool is the wire shape returned to the model: name, description and
// the parameter schema, same fields the provider tool definition uses.
type foundTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

func (t *FindToolsTool) Execute(_ context.Context, args map[string]any) *ToolResult {
	query, _ := args["query"].(string)
	query = strings.TrimSpace(query)
	if query == "" {
		return ErrorResult("find_tools requires a non-empty query")
	}
	if t.registry == nil {
		return ErrorResult("find_tools has no tool catalogue")
	}

	catalogue := selection.FromDefinitions(t.registry.ToProviderDefs(), nil)
	found := selection.Search(query, catalogue, t.maxResults)

	out := struct {
		Query string      `json:"query"`
		Tools []foundTool `json:"tools"`
		Note  string      `json:"note,omitempty"`
	}{Query: query, Tools: make([]foundTool, 0, len(found))}

	for _, tool := range found {
		out.Tools = append(out.Tools, foundTool{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  tool.Definition.Function.Parameters,
		})
	}
	if len(out.Tools) == 0 {
		out.Note = fmt.Sprintf("no tools matched %q; try different words", query)
	}

	payload, err := json.Marshal(out)
	if err != nil {
		return ErrorResult("find_tools could not encode the results: " + err.Error())
	}
	return SilentResult(string(payload))
}

// compile-time check that the meta-tool satisfies the Tool interface.
var _ Tool = (*FindToolsTool)(nil)
