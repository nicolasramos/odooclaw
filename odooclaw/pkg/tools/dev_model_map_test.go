package tools

import (
	"strings"
	"testing"
)

// TestDevResolveModelModuleKnownPrefixes covers the map: a model whose first
// segment is in the map resolves to its owner module.
func TestDevResolveModelModuleKnownPrefixes(t *testing.T) {
	cases := map[string]string{
		"sale.order":      "sale",
		"helpdesk.ticket": "helpdesk_mgmt",
		"res.partner":     "base",
		"account.move":    "account",
		"uom.uom":         "uom",
		"calendar.event":  "calendar",
		"x_custom.thing":  "base",
	}
	for model, want := range cases {
		got, err := devResolveModelModule(model, "")
		if err != nil {
			t.Errorf("devResolveModelModule(%q) error: %v", model, err)
			continue
		}
		if got != want {
			t.Errorf("devResolveModelModule(%q) = %q, want %q", model, got, want)
		}
	}
}

// TestDevResolveModelModuleUnknownIsRefused is the acceptance criterion: a
// third-party model with no owner in the map is refused with a clear message
// instead of silently depending on base and blowing up the registry.
func TestDevResolveModelModuleUnknownIsRefused(t *testing.T) {
	got, err := devResolveModelModule("fleet.vehicle", "")
	if err == nil {
		t.Fatalf("an unknown owner must be refused, got module %q", got)
	}
	msg := err.Error()
	for _, want := range []string{"fleet.vehicle", "model_module"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal must name %q, got: %s", want, msg)
		}
	}
}

// TestDevResolveModelModuleDeclaredOwnerIsTheExtensionHatch: the request can
// declare the owner module of a third-party model, which is how the map is
// extended per request without a code change.
func TestDevResolveModelModuleDeclaredOwnerIsTheExtensionHatch(t *testing.T) {
	got, err := devResolveModelModule("fleet.vehicle", "fleet")
	if err != nil {
		t.Fatalf("declared owner must be accepted: %v", err)
	}
	if got != "fleet" {
		t.Fatalf("module = %q, want fleet", got)
	}
	if _, err := devResolveModelModule("fleet.vehicle", "Not A Module"); err == nil {
		t.Fatal("a declared owner that is not a module name must be refused")
	}
}

// TestDevRegisterModelModuleExtendsTheMap: the map is extensible at runtime,
// which is what "mapa ampliable" means for third-party modules.
func TestDevRegisterModelModuleExtendsTheMap(t *testing.T) {
	if _, err := devResolveModelModule("demothing.thing", ""); err == nil {
		t.Fatal("demothing must be unknown before registration")
	}
	RegisterDevModelModule("demothing", "demo_thing")
	t.Cleanup(func() { delete(devExtraModelModules, "demothing") })
	got, err := devResolveModelModule("demothing.thing", "")
	if err != nil {
		t.Fatalf("registered prefix must resolve: %v", err)
	}
	if got != "demo_thing" {
		t.Fatalf("module = %q, want demo_thing", got)
	}
}

// TestDevDependsArgRefusesUnknownModel: the refusal reaches the builders that
// go through devDependsArg, before anything is proposed.
func TestDevDependsArgRefusesUnknownModel(t *testing.T) {
	_, err := devDependsArg(map[string]any{}, "fleet.vehicle")
	if err == nil {
		t.Fatal("devDependsArg must refuse a model with no known owner")
	}
	if !strings.Contains(err.Error(), "model_module") {
		t.Fatalf("the refusal must point at model_module: %s", err)
	}
	depends, err := devDependsArg(map[string]any{"model_module": "fleet"}, "fleet.vehicle")
	if err != nil {
		t.Fatalf("with a declared owner it must build: %v", err)
	}
	if strings.Join(depends, ",") != "base,fleet" {
		t.Fatalf("depends = %s, want base,fleet", strings.Join(depends, ","))
	}
}
