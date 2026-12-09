package agent

import (
	"os"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
)

// newAgentLoopWith builds a loop from a config the caller has already shaped,
// so switches that are read during registration can be tested.
func newAgentLoopWith(t *testing.T, shape func(*config.Config)) (*AgentLoop, func()) {
	t.Helper()

	tmpDir, err := os.MkdirTemp("", "agent-wiring-*")
	if err != nil {
		t.Fatalf("create temp workspace: %v", err)
	}

	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         tmpDir,
				Model:             "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
	if shape != nil {
		shape(cfg)
	}

	al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})
	return al, func() { os.RemoveAll(tmpDir) }
}

// NRA-6015: the close path has to be reachable by the model, so both halves of
// it must be registered on every agent: skill_archive (the only retirement a
// learned skill has) and session_close (the record a proposal comes from).
func TestSessionCloseAndSkillArchiveToolsAreRegistered(t *testing.T) {
	al, cleanup := newAgentLoopWith(t, nil)
	defer cleanup()

	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("no default agent to inspect")
	}

	for _, name := range []string{"session_close", "skill_archive", "skill_restore", "skill_write", "skill_patch"} {
		if _, ok := agent.Tools.Get(name); !ok {
			t.Fatalf("%s must be registered on every agent", name)
		}
	}
}

// With self-improvement switched off there is no skill store, so the skill tools
// disappear — but closing a session is independent from promoting it, so
// session_close must stay.
func TestSessionCloseToolRegisteredWithoutSelfImprovement(t *testing.T) {
	al, cleanup := newAgentLoopWith(t, func(cfg *config.Config) {
		off := false
		cfg.Tools.Skills.SelfImprovement.Enabled = &off
	})
	defer cleanup()

	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("no default agent to inspect")
	}
	if _, ok := agent.Tools.Get("session_close"); !ok {
		t.Fatal("session_close must exist even when self-improvement is off")
	}
	if _, ok := agent.Tools.Get("skill_archive"); ok {
		t.Fatal("skill_archive must not be registered without a skill store")
	}
	if _, ok := agent.Tools.Get("skill_restore"); ok {
		t.Fatal("skill_restore must not be registered without a skill store")
	}
}
