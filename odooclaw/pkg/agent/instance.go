package agent

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/routing"
	"github.com/nicolasramos/odooclaw/pkg/session"
	"github.com/nicolasramos/odooclaw/pkg/tools"
	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

// AgentInstance represents a fully configured agent with its own workspace,
// session manager, context builder, and tool registry.
type AgentInstance struct {
	ID             string
	Name           string
	Model          string
	Fallbacks      []string
	Workspace      string
	MaxIterations  int
	MaxTokens      int
	Temperature    float64
	ContextWindow  int
	Provider       providers.LLMProvider
	Sessions       *session.SessionManager
	// Registry is the inspectable session registry (NRA-6014): stable ids,
	// cross-channel continuity and isolation per user + workspace. Nil when
	// not wired; every touch degrades to a no-op in that case.
	Registry       *session.Registry
	ContextBuilder *ContextBuilder
	Tools          *tools.ToolRegistry
	Subagents      *config.SubagentsConfig
	SkillsFilter   []string
	Candidates     []providers.FallbackCandidate

	// PromptToolsInText, when non-nil, overrides the isLocalSmallModel
	// heuristic in the agent loop: true forces text injection of tools,
	// false sends the native OpenAI "tools" array. Nil keeps the heuristic.
	PromptToolsInText *bool

	// MaxCloudToolsInPrompt, when non-nil, overrides the default cap on how
	// many tools are sent to non-local (cloud) models. Local models keep a
	// fixed cap of 5 regardless of this value.
	MaxCloudToolsInPrompt *int

	// MaxTools, when non-nil, overrides every other cap (including the fixed
	// cap of 5 for local models). 0 means no cap at all: the whole catalogue
	// reaches the model.
	MaxTools *int

	// ToolMode, when set, overrides the name-based heuristic for how tool
	// definitions are delivered: "native" (OpenAI tools array) or "text".
	ToolMode string

	// Tool selection (tools.selection in config). Mode is "dynamic" (short
	// list per turn, default) or "all" (whole catalogue, legacy).
	ToolSelectionMode     string
	ToolSelectionMaxTools int
	ToolSelectionAlways   []string
	ToolSelectionAreas    []string

	// SkillSteering keeps skill_list/skill_view (and skill_write on learning
	// intent) in the short list regardless of per-turn scoring. Resolved from
	// tools.skills.steering, default true.
	SkillSteering bool
}

// NewAgentInstance creates an agent instance from config.
func NewAgentInstance(
	agentCfg *config.AgentConfig,
	defaults *config.AgentDefaults,
	cfg *config.Config,
	provider providers.LLMProvider,
) *AgentInstance {
	workspace := resolveAgentWorkspace(agentCfg, defaults)
	os.MkdirAll(workspace, 0o755)

	model := resolveAgentModel(agentCfg, defaults)
	fallbacks := resolveAgentFallbacks(agentCfg, defaults)

	restrict := defaults.RestrictToWorkspace
	readRestrict := restrict && !defaults.AllowReadOutsideWorkspace

	// Compile path whitelist patterns from config.
	allowReadPaths := compilePatterns(cfg.Tools.AllowReadPaths)
	allowWritePaths := compilePatterns(cfg.Tools.AllowWritePaths)

	toolsRegistry := tools.NewToolRegistry()
	toolsRegistry.Register(tools.NewReadFileTool(workspace, readRestrict, allowReadPaths))
	toolsRegistry.Register(tools.NewWriteFileTool(workspace, restrict, allowWritePaths))
	toolsRegistry.Register(tools.NewListDirTool(workspace, readRestrict, allowReadPaths))
	execTool, err := tools.NewExecToolWithConfig(workspace, restrict, cfg)
	if err != nil {
		log.Fatalf("Critical error: unable to initialize exec tool: %v", err)
	}
	toolsRegistry.Register(execTool)

	toolsRegistry.Register(tools.NewEditFileTool(workspace, restrict, allowWritePaths))
	toolsRegistry.Register(tools.NewAppendFileTool(workspace, restrict, allowWritePaths))

	// find_tools searches the whole catalogue and is the escape hatch for the
	// dynamic short list, so it is only registered when selection is enabled.
	toolSelection := resolveToolSelection(cfg)
	if toolSelection.Mode == selection.ModeDynamic {
		toolsRegistry.Register(tools.NewFindToolsTool(toolsRegistry))
	}

	sessionsDir := filepath.Join(workspace, "sessions")
	sessionsManager := session.NewSessionManager(sessionsDir)
	// NRA-6014: inspectable session registry (SQLite) beside the JSON files.
	// A failure here degrades to a nil registry: message processing must not
	// depend on the index.
	sessionRegistry, registryErr := session.OpenRegistry(filepath.Join(sessionsDir, "sessions.sqlite"))
	if registryErr != nil {
		logger.WarnCF("agent", "session registry unavailable", map[string]any{
			"workspace": workspace,
			"error":     registryErr.Error(),
		})
	}

	contextWindowTokens := 800000 // default
	if defaults.ContextWindowTokens != nil {
		contextWindowTokens = *defaults.ContextWindowTokens
	}
	toolResultMaxChars := 4000 // default
	if defaults.ToolResultMaxChars != nil {
		toolResultMaxChars = *defaults.ToolResultMaxChars
	}
	contextBuilder := NewContextBuilder(workspace, contextWindowTokens, toolResultMaxChars)
	contextBuilder.SetMaxHistoryMessages(cfg.Tools.History.GetMaxMessages())
	// Local small models need a minimal system prompt. Wire the resolved model
	// so BuildSystemPrompt can switch to the compact prompt for them.
	contextBuilder.SetModel(model)
	contextBuilder.SetToolMode(modelToolMode(cfg, model))
	// NRA-6017: one narrative per session. The steering block appears once
	// the session has ledger activity; tools.claims.steering turns it off.
	contextBuilder.SetNarrativeSteering(cfg.Tools.Claims.SteeringEnabled())
	contextBuilder.InvalidateCache()

	// NRA-3845: the knowledge base must live in the process that serves the
	// user. Register knowledge_add as a core tool and attach the retrieval
	// engine to the registry so tool selection can use KB-driven relevance.
	toolsRegistry.Register(tools.NewKnowledgeAddTool(contextBuilder.Knowledge()))

	// Self-improvement: the agent writes its own skills during work. The
	// store is shared with the context builder so the prompt index and the
	// skill_* tools always see the same rows.
	if cfg.Tools.Skills.SelfImprovement.IsEnabled() {
		skillStore := corememory.NewSkillStore(workspace)
		contextBuilder.SetSkillStore(skillStore)
		contextBuilder.SetSkillSteering(cfg.Tools.Skills.SelfImprovement.SteeringEnabled())
		skillMode := cfg.Tools.Skills.SelfImprovement.EffectiveMode()
		toolsRegistry.Register(tools.NewSkillWriteTool(skillStore, skillMode))
		toolsRegistry.Register(tools.NewSkillPatchTool(skillStore, skillMode))
		toolsRegistry.Register(tools.NewSkillViewTool(skillStore))
		toolsRegistry.Register(tools.NewSkillListTool(skillStore))
		toolsRegistry.Register(tools.NewSkillRollbackTool(skillStore))
		// Archiving is the only retirement a learned skill has, and it is not a
		// delete: the row, its versions and the mirror stay.
		toolsRegistry.Register(tools.NewSkillArchiveTool(skillStore))
	}
	// OdooClaw Live: dev_* tools act on the Odoo instance bound to this channel.
	// The Odoo module owns validation, permissions and the change ledger.
	if cfg != nil && cfg.Channels.Odoo.Enabled {
		odooURL := os.Getenv("ODOO_URL")
		if odooURL == "" {
			odooURL = "http://odoo:8069"
		}
		devClient := tools.NewDevClient(odooURL, cfg.Channels.Odoo.WebhookToken)
		// The target Odoo series is session data: the generated modules'
		// manifest version follows it unless a request overrides it.
		devClient.TargetVersion = os.Getenv("ODOOCLAW_ODOO_VERSION")
		// The proof of an applied change is recorded as an artifact in the same
		// place the rest of them live (NRA-5685). Same base URL and credential
		// the ledger is already called with.
		devClient.ArtifactURL = odooURL
		toolsRegistry.Register(tools.NewDevGetContextTool(devClient))
		toolsRegistry.Register(tools.NewDevGetFieldsTool(devClient))
		toolsRegistry.Register(tools.NewDevInspectViewTool(devClient))
		toolsRegistry.Register(tools.NewDevAddFieldToViewTool(devClient))
		toolsRegistry.Register(tools.NewDevSetViewFieldVisibilityTool(devClient))
		toolsRegistry.Register(tools.NewDevViewTool(devClient))
		toolsRegistry.Register(tools.NewDevReportTool(devClient))
		toolsRegistry.Register(tools.NewDevAutomationTool(devClient))
		toolsRegistry.Register(tools.NewDevACLTool(devClient))
		toolsRegistry.Register(tools.NewDevComposeTool(devClient))
		toolsRegistry.Register(tools.NewDevImportTool(devClient))
		toolsRegistry.Register(tools.NewDevProposeChangeTool(devClient))
		toolsRegistry.Register(tools.NewDevApplyChangeTool(devClient))
		toolsRegistry.Register(tools.NewDevDiffTool(devClient))
		toolsRegistry.Register(tools.NewDevRollbackTool(devClient))
		// NRA-6016: batch programming. The session accumulates the proposed
		// changes, applies them as one unit with one rollback, and remembers
		// a module that broke the registry so the retry is refused locally.
		// Same store path the memory_* tools use, so the session state lives
		// in one place.
		devSessionStore := corememory.NewSessionMemoryStore(filepath.Join(workspace, "memory"))
		toolsRegistry.Register(tools.NewDevBatchAddTool(devClient, devSessionStore))
		toolsRegistry.Register(tools.NewDevBatchApplyTool(devClient, devSessionStore))
		toolsRegistry.Register(tools.NewDevBatchRollbackTool(devClient, devSessionStore))
		toolsRegistry.Register(tools.NewDevBatchDiscardTool(devClient, devSessionStore))
		toolsRegistry.Register(tools.NewDevForgetFailureTool(devClient, devSessionStore))
	}
	if engine, err := tools.NewRetrievalEngine(tools.NewSynonymRewriter()); err == nil {
		if err := engine.IndexTools(toolsRegistry); err != nil {
			logger.WarnCF("agent", "Failed to index tools for retrieval", map[string]any{"error": err.Error()})
		}
		toolsRegistry.SetRetrievalEngine(engine)
	} else {
		logger.WarnCF("agent", "Failed to create retrieval engine", map[string]any{"error": err.Error()})
	}

	agentID := routing.DefaultAgentID
	agentName := ""
	var subagents *config.SubagentsConfig
	var skillsFilter []string

	if agentCfg != nil {
		agentID = routing.NormalizeAgentID(agentCfg.ID)
		agentName = agentCfg.Name
		subagents = agentCfg.Subagents
		skillsFilter = agentCfg.Skills
	}

	maxIter := defaults.MaxToolIterations
	if maxIter == 0 {
		maxIter = 120
	}

	maxTokens := defaults.MaxTokens
	if maxTokens == 0 {
		maxTokens = 8192
	}

	temperature := 0.7
	if defaults.Temperature != nil {
		temperature = *defaults.Temperature
	}

	// Resolve fallback candidates
	modelCfg := providers.ModelConfig{
		Primary:   model,
		Fallbacks: fallbacks,
	}
	resolveFromModelList := func(raw string) (string, bool) {
		ensureProtocol := func(model string) string {
			model = strings.TrimSpace(model)
			if model == "" {
				return ""
			}
			if strings.Contains(model, "/") {
				return model
			}
			return "openai/" + model
		}

		raw = strings.TrimSpace(raw)
		if raw == "" {
			return "", false
		}

		if cfg != nil {
			if mc, err := cfg.GetModelConfig(raw); err == nil && mc != nil && strings.TrimSpace(mc.Model) != "" {
				return ensureProtocol(mc.Model), true
			}

			for i := range cfg.ModelList {
				fullModel := strings.TrimSpace(cfg.ModelList[i].Model)
				if fullModel == "" {
					continue
				}
				if fullModel == raw {
					return ensureProtocol(fullModel), true
				}
				_, modelID := providers.ExtractProtocol(fullModel)
				if modelID == raw {
					return ensureProtocol(fullModel), true
				}
			}
		}

		return "", false
	}

	candidates := providers.ResolveCandidatesWithLookup(modelCfg, defaults.Provider, resolveFromModelList)

	// Per-model prompt_tools_in_text override: when the primary model's
	// ModelConfig pins the flag, it wins over the isLocalSmallModel heuristic
	// in the agent loop (native-tool-calling fine-tunes like v26-native need
	// the native "tools" array; text-injected v25e needs the opposite).
	var promptToolsInText *bool
	if cfg != nil {
		if mc, err := cfg.GetModelConfig(model); err == nil && mc != nil && mc.PromptToolsInText != nil {
			v := *mc.PromptToolsInText
			promptToolsInText = &v
		}
	}

	// Per-model max_cloud_tools_in_prompt override: when the primary model's
	// ModelConfig pins a value, it overrides the built-in default cap on tools
	// sent to cloud providers. Local small models are unaffected.
	var maxCloudToolsInPrompt *int
	if cfg != nil {
		if mc, err := cfg.GetModelConfig(model); err == nil && mc != nil && mc.MaxCloudToolsInPrompt != nil {
			v := *mc.MaxCloudToolsInPrompt
			maxCloudToolsInPrompt = &v
		}
	}

	// Per-model max_tools override: takes precedence over every other cap,
	// including the fixed cap of 5 for local models. 0 = send everything.
	var maxTools *int
	var toolMode string
	if cfg != nil {
		if mc, err := cfg.GetModelConfig(model); err == nil && mc != nil {
			if mc.MaxTools != nil {
				v := *mc.MaxTools
				maxTools = &v
			}
			toolMode = mc.ToolMode
		}
	}

	return &AgentInstance{
		ID:                    agentID,
		Name:                  agentName,
		Model:                 model,
		Fallbacks:             fallbacks,
		Workspace:             workspace,
		MaxIterations:         maxIter,
		MaxTokens:             maxTokens,
		Temperature:           temperature,
		ContextWindow:         maxTokens,
		Provider:              provider,
		Sessions:              sessionsManager,
		Registry:              sessionRegistry,
		ContextBuilder:        contextBuilder,
		Tools:                 toolsRegistry,
		Subagents:             subagents,
		SkillsFilter:          skillsFilter,
		Candidates:            candidates,
		PromptToolsInText:     promptToolsInText,
		MaxCloudToolsInPrompt: maxCloudToolsInPrompt,
		MaxTools:              maxTools,
		ToolMode:              toolMode,
		ToolSelectionMode:     toolSelection.Mode,
		ToolSelectionMaxTools: toolSelection.MaxTools,
		ToolSelectionAlways:   toolSelection.Always,
		ToolSelectionAreas:    toolSelection.Areas,
		SkillSteering:         cfg.Tools.Skills.SelfImprovement.SteeringEnabled(),
	}
}

// modelToolMode returns the tool_mode declared for a model, or "" when unset.
func modelToolMode(cfg *config.Config, model string) string {
	if cfg == nil {
		return ""
	}
	if mc, err := cfg.GetModelConfig(model); err == nil && mc != nil {
		return mc.ToolMode
	}
	return ""
}

// resolveAgentWorkspace determines the workspace directory for an agent.
func resolveAgentWorkspace(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) string {
	if agentCfg != nil && strings.TrimSpace(agentCfg.Workspace) != "" {
		return expandHome(strings.TrimSpace(agentCfg.Workspace))
	}
	if agentCfg == nil || agentCfg.Default || agentCfg.ID == "" || routing.NormalizeAgentID(agentCfg.ID) == "main" {
		return expandHome(defaults.Workspace)
	}
	home, _ := os.UserHomeDir()
	id := routing.NormalizeAgentID(agentCfg.ID)
	return filepath.Join(home, ".odooclaw", "workspace-"+id)
}

// resolveAgentModel resolves the primary model for an agent.
func resolveAgentModel(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) string {
	if agentCfg != nil && agentCfg.Model != nil && strings.TrimSpace(agentCfg.Model.Primary) != "" {
		return strings.TrimSpace(agentCfg.Model.Primary)
	}
	return defaults.GetModelName()
}

// resolveAgentFallbacks resolves the fallback models for an agent.
func resolveAgentFallbacks(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) []string {
	if agentCfg != nil && agentCfg.Model != nil && agentCfg.Model.Fallbacks != nil {
		return agentCfg.Model.Fallbacks
	}
	return defaults.ModelFallbacks
}

func compilePatterns(patterns []string) []*regexp.Regexp {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			fmt.Printf("Warning: invalid path pattern %q: %v\n", p, err)
			continue
		}
		compiled = append(compiled, re)
	}
	return compiled
}

func expandHome(path string) string {
	if path == "" {
		return path
	}
	if path[0] == '~' {
		home, _ := os.UserHomeDir()
		if len(path) > 1 && path[1] == '/' {
			return home + path[1:]
		}
		return home
	}
	return path
}
