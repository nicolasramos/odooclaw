package agent

import (
	"testing"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools/selection"
)

// newSkillSelectionAgent builds a dynamic-mode agent whose workspace already
// carries the given learned skills.
func newSkillSelectionAgent(t *testing.T, slugs ...string) *AgentInstance {
	t.Helper()
	cfg := selectionTestConfig(t, selection.ModeDynamic)
	agent := NewAgentInstance(nil, &cfg.Agents.Defaults, cfg, &mockProvider{})
	store := agent.ContextBuilder.SkillStore()
	if store == nil {
		t.Fatal("self-improvement must be on by default")
	}
	for _, slug := range slugs {
		if _, err := store.Create(slug, slug, "learned "+slug, "body", corememory.SkillStatusActive); err != nil {
			t.Fatalf("create skill %q: %v", slug, err)
		}
	}
	return agent
}

func TestSkillListIsPinnedWithAnEmptyStore(t *testing.T) {
	agent := newSkillSelectionAgent(t)

	defs := append(agent.Tools.ToProviderDefs(), agentDef("dev_view", "Build a view"))
	defs = append(defs, agentDef("odoo_create_invoice", "Create an invoice"))
	for i := 0; i < 20; i++ {
		defs = append(defs, agentDef("odoo_extra_"+string(rune('a'+i)), "Extra helper"))
	}

	picked := applyToolSelection(agent, defs,
		[]providers.Message{{Role: "user", Content: "muéstrame las facturas pendientes"}}, true, 0)
	names := skillToolNames(picked)

	if !names["skill_list"] {
		t.Fatalf("skill_list must always be offered while the store is wired: %v", names)
	}
	if names["skill_view"] || names["skill_write"] {
		t.Fatalf("no skill exists and there is no learning intent: %v", names)
	}
}

func TestSkillViewIsPinnedWhenActiveSkillsExist(t *testing.T) {
	agent := newSkillSelectionAgent(t, "informe-itv")

	defs := append(agent.Tools.ToProviderDefs(), agentDef("dev_view", "Build a view"))
	for i := 0; i < 20; i++ {
		defs = append(defs, agentDef("odoo_extra_"+string(rune('a'+i)), "Extra helper"))
	}

	picked := applyToolSelection(agent, defs,
		[]providers.Message{{Role: "user", Content: "muéstrame las facturas pendientes"}}, true, 0)
	names := skillToolNames(picked)

	if !names["skill_list"] || !names["skill_view"] {
		t.Fatalf("an active index must pin skill_list and skill_view: %v", names)
	}
	if names["skill_write"] {
		t.Fatalf("skill_write must not be pinned without learning intent: %v", names)
	}
}

func TestLearningIntentPinsSkillWrite(t *testing.T) {
	agent := newSkillSelectionAgent(t)

	defs := append(agent.Tools.ToProviderDefs(), agentDef("dev_view", "Build a view"))
	for i := 0; i < 20; i++ {
		defs = append(defs, agentDef("odoo_extra_"+string(rune('a'+i)), "Extra helper"))
	}

	picked := applyToolSelection(agent, defs,
		[]providers.Message{{Role: "user", Content: "Aprende este procedimiento y guárdalo"}}, true, 0)
	names := skillToolNames(picked)

	if !names["skill_write"] {
		t.Fatalf("learning intent must pin skill_write: %v", names)
	}
	if !names["skill_list"] {
		t.Fatalf("skill_list must stay pinned alongside skill_write: %v", names)
	}
}

func TestSteeringOffLeavesSelectionAlone(t *testing.T) {
	agent := newSkillSelectionAgent(t, "informe-itv")
	agent.SkillSteering = false

	defs := append(agent.Tools.ToProviderDefs(), agentDef("dev_view", "Build a view"))
	for i := 0; i < 20; i++ {
		defs = append(defs, agentDef("odoo_extra_"+string(rune('a'+i)), "Extra helper"))
	}

	picked := applyToolSelection(agent, defs,
		[]providers.Message{{Role: "user", Content: "muéstrame las facturas pendientes"}}, true, 0)
	names := skillToolNames(picked)

	if names["skill_list"] || names["skill_view"] || names["skill_write"] {
		t.Fatalf("steering=false must not pin any skill tool: %v", names)
	}
}

func TestPinnedSkillToolsSurviveTheCap(t *testing.T) {
	agent := newSkillSelectionAgent(t)
	agent.ToolSelectionMaxTools = 3

	defs := []providers.ToolDefinition{
		agentDef("read_file", "Read a file"),
		agentDef("odoo_create_invoice", "Create an invoice"),
		agentDef("odoo_create_sale_order", "Create a sale order"),
		agentDef("dev_view", "Build a view"),
		agentDef("skill_list", "List learned skills"),
		agentDef("skill_write", "Create a learned skill"),
	}

	picked := applyToolSelection(agent, defs,
		[]providers.Message{{Role: "user", Content: "aprende este procedimiento"}}, true, 0)
	names := skillToolNames(picked)

	if !names["skill_write"] || !names["skill_list"] {
		t.Fatalf("the core is never dropped by the cap: %v", names)
	}
}
