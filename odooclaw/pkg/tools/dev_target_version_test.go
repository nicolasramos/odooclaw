package tools

import (
	"context"
	"strings"
	"testing"
)

// TestDevTargetVersionIsSessionData: the client carries the declared target
// version (the session data) and the generated manifest follows it instead of
// the hardcoded 18.
func TestDevTargetVersionIsSessionData(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	client.TargetVersion = "17.0"
	res := NewDevComposeTool(client).Execute(context.Background(), devComposeArgs())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest version", "'version': '17.0.1.0.0'")
}

// TestDevTargetVersionPerCallOverride: a single request can declare a
// different target than the session default.
func TestDevTargetVersionPerCallOverride(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	client.TargetVersion = "18.0"
	args := devComposeArgs()
	args["target_version"] = "16.0"
	res := NewDevComposeTool(client).Execute(context.Background(), args)
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest version", "'version': '16.0.1.0.0'")
}

// TestDevTargetVersionDefaultIs18: with nothing declared the engine keeps the
// behaviour it had before this feature.
func TestDevTargetVersionDefaultIs18(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	res := NewDevComposeTool(client).Execute(context.Background(), devComposeArgs())
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.ForLLM)
	}
	files := devSingleModuleProposal(t, recorder, "sale.order")
	devAssertContains(t, files["__manifest__.py"], "manifest version", "'version': '18.0.1.0.0'")
}

// TestDevTargetVersionRejectsGarbage: a declared version that is not a version
// is refused before anything is proposed.
func TestDevTargetVersionRejectsGarbage(t *testing.T) {
	client, recorder := newDevModuleServer(t)
	args := devComposeArgs()
	args["target_version"] = "eighteen"
	res := NewDevComposeTool(client).Execute(context.Background(), args)
	if !res.IsError {
		t.Fatalf("a bogus target_version must be refused: %s", res.ForLLM)
	}
	if !strings.Contains(res.ForLLM, "target_version") {
		t.Fatalf("the refusal must name target_version: %s", res.ForLLM)
	}
	devAssertNoProposal(t, recorder)
}
