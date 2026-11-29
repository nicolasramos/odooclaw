package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

type ToolRegistry struct {
	tools           map[string]Tool
	mu              sync.RWMutex
	retrievalEngine *RetrievalEngine
}

func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		tools: make(map[string]Tool),
	}
}

func (r *ToolRegistry) Register(tool Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := tool.Name()
	if _, exists := r.tools[name]; exists {
		logger.WarnCF("tools", "Tool registration overwrites existing tool",
			map[string]any{"name": name})
	}
	r.tools[name] = tool
}

func (r *ToolRegistry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, ok := r.tools[name]
	if ok {
		return tool, true
	}

	lookupKey := canonicalToolLookupKey(name)
	if lookupKey == "" {
		return nil, false
	}

	for registeredName, registeredTool := range r.tools {
		if canonicalToolLookupKey(registeredName) == lookupKey {
			return registeredTool, true
		}
	}

	return nil, false
}

func canonicalToolLookupKey(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (r *ToolRegistry) Execute(ctx context.Context, name string, args map[string]any) *ToolResult {
	return r.ExecuteWithContext(ctx, name, args, "", "", "", nil, nil)
}

// ExecuteWithContext executes a tool with channel/chatID context and optional async callback.
// If the tool implements AsyncTool and a non-nil callback is provided,
// the callback will be set on the tool before execution.
func (r *ToolRegistry) ExecuteWithContext(
	ctx context.Context,
	name string,
	args map[string]any,
	channel, chatID string,
	senderID string,
	metadata map[string]string,
	asyncCallback AsyncCallback,
) *ToolResult {
	logger.InfoCF("tool", "Tool execution started",
		map[string]any{
			"tool": name,
			"args": args,
		})

	tool, ok := r.Get(name)
	if !ok {
		logger.ErrorCF("tool", "Tool not found",
			map[string]any{
				"tool": name,
			})
		message := fmt.Sprintf("tool %q not found", name)
		if suggestions := selection.SuggestFromNames(name, r.List(), 3); len(suggestions) > 0 {
			message = fmt.Sprintf("%s. Closest matches: %s", message, strings.Join(suggestions, ", "))
		}
		return ErrorResult(message).WithError(fmt.Errorf("tool not found"))
	}

	// If tool implements MessageContextualTool, provide full message context
	if msgCtxTool, ok := tool.(MessageContextualTool); ok && channel != "" && chatID != "" {
		msgCtxTool.SetMessageContext(channel, chatID, senderID, metadata)
	} else if contextualTool, ok := tool.(ContextualTool); ok && channel != "" && chatID != "" {
		// Backward-compatible context injection for tools that only need channel/chatID
		contextualTool.SetContext(channel, chatID)
	}

	// If tool implements AsyncTool and callback is provided, set callback
	if asyncTool, ok := tool.(AsyncTool); ok && asyncCallback != nil {
		asyncTool.SetCallback(asyncCallback)
		logger.DebugCF("tool", "Async callback injected",
			map[string]any{
				"tool": name,
			})
	}

	start := time.Now()
	result := tool.Execute(ctx, args)
	duration := time.Since(start)

	// Log based on result type
	if result.IsError {
		logger.ErrorCF("tool", "Tool execution failed",
			map[string]any{
				"tool":     name,
				"duration": duration.Milliseconds(),
				"error":    result.ForLLM,
			})
	} else if result.Async {
		logger.InfoCF("tool", "Tool started (async)",
			map[string]any{
				"tool":     name,
				"duration": duration.Milliseconds(),
			})
	} else {
		logger.InfoCF("tool", "Tool execution completed",
			map[string]any{
				"tool":          name,
				"duration_ms":   duration.Milliseconds(),
				"result_length": len(result.ForLLM),
			})
	}

	return result
}

// sortedToolNames returns tool names in sorted order for deterministic iteration.
// This is critical for KV cache stability: non-deterministic map iteration would
// produce different system prompts and tool definitions on each call, invalidating
// the LLM's prefix cache even when no tools have changed.
func (r *ToolRegistry) sortedToolNames() []string {
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *ToolRegistry) GetDefinitions() []map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()

	sorted := r.sortedToolNames()
	definitions := make([]map[string]any, 0, len(sorted))
	for _, name := range sorted {
		definitions = append(definitions, ToolToSchema(r.tools[name]))
	}
	return definitions
}

// ToProviderDefs converts tool definitions to provider-compatible format.
// This is the format expected by LLM provider APIs.
func (r *ToolRegistry) ToProviderDefs() []providers.ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()

	sorted := r.sortedToolNames()
	definitions := make([]providers.ToolDefinition, 0, len(sorted))
	for _, name := range sorted {
		tool := r.tools[name]
		schema := ToolToSchema(tool)

		// Safely extract nested values with type checks
		fn, ok := schema["function"].(map[string]any)
		if !ok {
			continue
		}

		name, _ := fn["name"].(string)
		desc, _ := fn["description"].(string)
		params, _ := fn["parameters"].(map[string]any)

		definitions = append(definitions, providers.ToolDefinition{
			Type: "function",
			Function: providers.ToolFunctionDefinition{
				Name:        name,
				Description: desc,
				Parameters:  params,
			},
		})
	}
	return definitions
}

// List returns a list of all registered tool names.
func (r *ToolRegistry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.sortedToolNames()
}

// Count returns the number of registered tools.
func (r *ToolRegistry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}

// GetSummaries returns human-readable summaries of all registered tools.
// Returns a slice of "name - description" strings.
func (r *ToolRegistry) GetSummaries() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	sorted := r.sortedToolNames()
	summaries := make([]string, 0, len(sorted))
	for _, name := range sorted {
		tool := r.tools[name]
		summaries = append(summaries, fmt.Sprintf("- `%s` - %s", tool.Name(), tool.Description()))
	}
	return summaries
}

// SetRetrievalEngine attaches a retrieval engine to this registry.
// The engine will be used by RetrieveRelevant and ToProviderDefsWithRetrieval.
func (r *ToolRegistry) SetRetrievalEngine(engine *RetrievalEngine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retrievalEngine = engine
}

// GetRetrievalEngine returns the attached retrieval engine, if any.
func (r *ToolRegistry) GetRetrievalEngine() *RetrievalEngine {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.retrievalEngine
}

// ClearRetrievalEngine removes the attached retrieval engine.
func (r *ToolRegistry) ClearRetrievalEngine() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retrievalEngine = nil
}

// isCoreTool determines if a tool is a "core" tool that should always be included.
func isCoreTool(name string) bool {
	corePrefixes := []string{
		"memory", "session", "knowledge", "web_search", "web_extract",
		"navigate", "read_note", "write_note", "search_notes",
		"skill_view", "skills_list", "skill_manage",
	}
	for _, prefix := range corePrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// RetrieveRelevant finds the most relevant tools for a query using the retrieval engine.
// Returns tool names ordered by relevance. Falls back to all tools if no engine is set.
func (r *ToolRegistry) RetrieveRelevant(query string, module string, limit int) []string {
	r.mu.RLock()
	engine := r.retrievalEngine
	r.mu.RUnlock()

	if engine == nil {
		return nil
	}

	results, err := engine.Retrieve(query, module, limit)
	if err != nil {
		logger.WarnCF("tools", "Retrieval failed, returning all tools",
			map[string]any{"error": err.Error(), "query": query})
		return r.List()
	}

	if len(results) == 0 {
		return nil
	}

	return results
}

// ToProviderDefsWithRetrieval converts tool definitions to provider format,
// but only includes tools relevant to the given query (via retrieval engine).
// Always includes core tools (memory_search, exec) regardless of relevance.
func (r *ToolRegistry) ToProviderDefsWithRetrieval(query string, module string, limit int) []providers.ToolDefinition {
	r.mu.RLock()
	engine := r.retrievalEngine
	allDefs := make([]providers.ToolDefinition, 0)
	for _, name := range r.sortedToolNames() {
		tool := r.tools[name]
		schema := ToolToSchema(tool)
		fn, ok := schema["function"].(map[string]any)
		if !ok {
			continue
		}
		nameStr, _ := fn["name"].(string)
		desc, _ := fn["description"].(string)
		params, _ := fn["parameters"].(map[string]any)
		allDefs = append(allDefs, providers.ToolDefinition{
			Type: "function",
			Function: providers.ToolFunctionDefinition{
				Name:        nameStr,
				Description: desc,
				Parameters:  params,
			},
		})
	}
	r.mu.RUnlock()

	if engine == nil {
		return allDefs
	}

	relevantNames := r.RetrieveRelevant(query, module, limit)
	if len(relevantNames) == 0 {
		return allDefs // fallback: return all tools
	}

	// Build set of relevant tool names
	relevantSet := make(map[string]bool, len(relevantNames))
	for _, name := range relevantNames {
		relevantSet[name] = true
	}

	// Always include core tools regardless of relevance
	coreTools := map[string]bool{
		"memory_search": true,
		"exec":          true,
	}

	var defs []providers.ToolDefinition
	for _, def := range allDefs {
		if relevantSet[def.Function.Name] || coreTools[def.Function.Name] {
			defs = append(defs, def)
		}
	}

	return defs
}
