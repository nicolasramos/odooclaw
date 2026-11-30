package agent

import (
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

// recentToolsWindow is how many recently used tool names get a recency bonus.
const recentToolsWindow = 4

// resolveToolSelection normalizes the tools.selection config block. An empty
// mode is dynamic (the documented default); max_tools 0 is the built-in cap;
// an empty always list falls back to the fixed core.
func resolveToolSelection(cfg *config.Config) config.ToolsSelectionConfig {
	sel := config.ToolsSelectionConfig{}
	if cfg != nil {
		sel = cfg.Tools.Selection
	}
	sel.Mode = strings.ToLower(strings.TrimSpace(sel.Mode))
	if sel.Mode == "" {
		sel.Mode = selection.ModeDynamic
	}
	if sel.Mode != selection.ModeAll {
		sel.Mode = selection.ModeDynamic
	}
	if sel.MaxTools <= 0 {
		sel.MaxTools = selection.DefaultMaxTools
	}
	if len(sel.Always) == 0 {
		// Fixed core: dev_view, its field reader and the generic Odoo
		// read/write pair. find_tools is added by the selector itself, so
		// the core costs five slots.
		sel.Always = append([]string(nil), selection.DefaultAlways...)
	}
	return sel
}

// applyToolSelection narrows the catalogue to this turn's short list and logs
// the telemetry line. The full catalogue stays in the registry: a tool left
// out of the list can still be called by name, and find_tools searches it.
func applyToolSelection(agent *AgentInstance, defs []providers.ToolDefinition, messages []providers.Message, logTurn bool) []providers.ToolDefinition {
	all := selection.FromDefinitions(defs, toolAreaForName)
	cfg := selection.Config{
		Mode:     agent.ToolSelectionMode,
		MaxTools: agent.ToolSelectionMaxTools,
		Always:   agent.ToolSelectionAlways,
		Recent:   recentToolNames(messages, recentToolsWindow),
		Areas:    agent.ToolSelectionAreas,
	}
	picked, stats := selection.Select(lastUserMessageText(messages), all, cfg)

	if logTurn {
		logger.InfoCF("agent", "tool selection", map[string]any{
			"agent_id":           agent.ID,
			"mode":               stats.Mode,
			"offered":            stats.Offered,
			"total":              stats.Total,
			"saved_schema_chars": stats.SavedChars,
			"tools":              stats.Selected,
			"recent_tools":       cfg.Recent,
			"active_areas":       cfg.Areas,
			"max_tools":          cfg.MaxTools,
		})
	}

	return selection.Definitions(picked)
}

// recentToolNames returns the distinct tool names the assistant called in the
// last turns, newest first, capped at limit.
func recentToolNames(messages []providers.Message, limit int) []string {
	if limit <= 0 {
		return nil
	}
	out := make([]string, 0, limit)
	seen := make(map[string]bool, limit)
	for i := len(messages) - 1; i >= 0 && len(out) < limit; i-- {
		for j := len(messages[i].ToolCalls) - 1; j >= 0 && len(out) < limit; j-- {
			call := messages[i].ToolCalls[j]
			name := call.Name
			if name == "" && call.Function != nil {
				name = call.Function.Name
			}
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// toolAreaForName maps a runtime tool name to a functional Odoo area. It is
// best-effort: tools with no recognizable area stay unfiltered.
func toolAreaForName(name string) string {
	model := toolModelForName(name)
	switch {
	case strings.HasPrefix(model, "account."):
		return "accounting"
	case strings.HasPrefix(model, "sale."):
		return "sales"
	case strings.HasPrefix(model, "purchase."):
		return "purchases"
	case strings.HasPrefix(model, "stock."):
		return "inventory"
	case strings.HasPrefix(model, "crm."):
		return "crm"
	case strings.HasPrefix(model, "project."):
		return "project"
	case strings.HasPrefix(model, "hr."):
		return "hr"
	case strings.HasPrefix(model, "helpdesk."):
		return "helpdesk"
	}

	lower := strings.ToLower(normalizeToolName(name))
	switch {
	case strings.Contains(lower, "invoice"), strings.Contains(lower, "journal"),
		strings.Contains(lower, "aging"), strings.Contains(lower, "tax"),
		strings.Contains(lower, "reconcile"), strings.Contains(lower, "account"):
		return "accounting"
	case strings.Contains(lower, "sale"), strings.Contains(lower, "quotation"):
		return "sales"
	case strings.Contains(lower, "purchase"):
		return "purchases"
	case strings.Contains(lower, "stock"), strings.Contains(lower, "product"),
		strings.Contains(lower, "inventory"):
		return "inventory"
	case strings.Contains(lower, "crm"), strings.Contains(lower, "lead"):
		return "crm"
	case strings.Contains(lower, "task"), strings.Contains(lower, "project"):
		return "project"
	case strings.Contains(lower, "timesheet"), strings.Contains(lower, "attendance"),
		strings.Contains(lower, "expense"), strings.Contains(lower, "holiday"):
		return "hr"
	case strings.Contains(lower, "helpdesk"), strings.Contains(lower, "ticket"):
		return "helpdesk"
	}
	return ""
}
