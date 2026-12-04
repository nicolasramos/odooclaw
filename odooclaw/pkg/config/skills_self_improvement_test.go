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
	if !settings.SteeringEnabled() {
		t.Fatal("steering must be enabled by default")
	}
}

func TestSkillsSelfImprovementSteeringSwitch(t *testing.T) {
	var zero SkillsSelfImprovementConfig
	if !zero.SteeringEnabled() {
		t.Fatal("unset steering must mean on")
	}

	off := false
	settings := SkillsSelfImprovementConfig{Steering: &off}
	if settings.SteeringEnabled() {
		t.Fatal("explicit false must turn steering off")
	}

	var parsed SkillsSelfImprovementConfig
	if err := json.Unmarshal([]byte(`{"steering": false}`), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.SteeringEnabled() {
		t.Fatal("steering=false in JSON must turn steering off")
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
