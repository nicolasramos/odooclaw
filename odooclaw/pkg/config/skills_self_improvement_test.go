package config

import (
	"encoding/json"
	"testing"
)

func TestSkillsSelfImprovementDefaults(t *testing.T) {
	cfg := DefaultConfig()
	settings := cfg.Tools.Skills.SelfImprovement

	if !settings.IsEnabled() {
		t.Fatal("self-improvement must be enabled by default")
	}
	if got := settings.EffectiveMode(); got != "auto" {
		t.Fatalf("default mode = %q, want auto", got)
	}
}

func TestSkillsSelfImprovementZeroValueIsEnabled(t *testing.T) {
	var settings SkillsSelfImprovementConfig
	if !settings.IsEnabled() {
		t.Fatal("unset enabled must mean enabled")
	}
	if got := settings.EffectiveMode(); got != "auto" {
		t.Fatalf("empty mode = %q, want auto", got)
	}
}

func TestSkillsSelfImprovementJSON(t *testing.T) {
	raw := []byte(`{"enabled": false, "mode": "propose"}`)
	var settings SkillsSelfImprovementConfig
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if settings.IsEnabled() {
		t.Fatal("explicit false must disable self-improvement")
	}
	if got := settings.EffectiveMode(); got != "propose" {
		t.Fatalf("mode = %q, want propose", got)
	}

	raw = []byte(`{"enabled": true, "mode": "PROPOSE "}`)
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !settings.IsEnabled() {
		t.Fatal("explicit true must enable self-improvement")
	}
	if got := settings.EffectiveMode(); got != "propose" {
		t.Fatalf("mode should be normalized, got %q", got)
	}
}

func TestSkillsSelfImprovementUnknownModeFallsBackToAuto(t *testing.T) {
	settings := SkillsSelfImprovementConfig{Mode: "sometimes"}
	if got := settings.EffectiveMode(); got != "auto" {
		t.Fatalf("mode = %q, want auto fallback", got)
	}
}
