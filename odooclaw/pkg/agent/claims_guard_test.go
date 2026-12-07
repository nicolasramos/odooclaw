// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/tools"
)

// fakeDevTool stands in for a dev tool that returns one fixed payload.
type fakeDevTool struct {
	name    string
	payload *tools.ToolResult
}

func (f *fakeDevTool) Name() string        { return f.name }
func (f *fakeDevTool) Description() string { return "test tool" }
func (f *fakeDevTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (f *fakeDevTool) Execute(ctx context.Context, args map[string]any) *tools.ToolResult {
	return f.payload
}

// scriptedProvider replays one response per LLM call.
type scriptedProvider struct {
	responses []*providers.LLMResponse
	calls     int
}

func (p *scriptedProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	if p.calls >= len(p.responses) {
		return &providers.LLMResponse{Content: "sin respuesta"}, nil
	}
	resp := p.responses[p.calls]
	p.calls++
	return resp, nil
}

func (p *scriptedProvider) GetDefaultModel() string { return "scripted-model" }

func devCallResponse(name string) *providers.LLMResponse {
	return &providers.LLMResponse{
		ToolCalls: []providers.ToolCall{
			{ID: "call_1", Name: name, Arguments: map[string]any{"model": "sale.order"}},
		},
	}
}

func textResponse(content string) *providers.LLMResponse {
	return &providers.LLMResponse{Content: content, ToolCalls: []providers.ToolCall{}}
}

// runGuardTurn runs one full agent turn against a scripted provider with one
// fake dev tool registered, and returns the answer the user would receive.
func runGuardTurn(t *testing.T, guarded *bool, toolName string, toolResult *tools.ToolResult, final string) string {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         tmpDir,
				Model:             "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 5,
			},
		},
	}
	cfg.Tools.Claims.Guard = guarded

	provider := &scriptedProvider{
		responses: []*providers.LLMResponse{
			devCallResponse(toolName),
			textResponse(final),
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	agent.Tools.Register(&fakeDevTool{name: toolName, payload: toolResult})
	sessionKey := "claims-guard-session"
	agent.Sessions.GetOrCreate(sessionKey)

	response, err := al.runAgentLoop(context.Background(), agent, processOptions{
		SessionKey:      sessionKey,
		Channel:         "test",
		ChatID:          "test-chat",
		UserMessage:     "Anade una vista para los pedidos pendientes",
		DefaultResponse: defaultResponse,
	})
	if err != nil {
		t.Fatalf("runAgentLoop: %v", err)
	}
	return response
}

// A claim with no application in the run is replaced by a truthful message that
// carries the last tool error as the reason.
func TestClaimsGuardCorrectsClaimWithoutApply(t *testing.T) {
	response := runGuardTurn(t, nil, "dev_view",
		tools.ErrorResult("dev_view refused the request and proposed nothing:\n- the column x_pending does not exist"),
		"I've created a new view sale.order_pending.")

	if strings.Contains(response, "I've created") {
		t.Fatalf("el mensaje falso llego al usuario: %q", response)
	}
	if !strings.Contains(response, "No se ha aplicado ningun cambio") {
		t.Fatalf("falta la correccion, got: %q", response)
	}
	if !strings.Contains(response, "x_pending does not exist") {
		t.Fatalf("el motivo no viene del ultimo error: %q", response)
	}
}

// A claim backed by a real application is left untouched.
func TestClaimsGuardKeepsClaimWithApply(t *testing.T) {
	final := "He creado la vista sale.order_pending y ya esta aplicada."
	response := runGuardTurn(t, nil, "dev_view",
		tools.NewToolResult(`{"applied": true, "change_id": 7, "view_change": {"applied": true, "status": "applied"}}`),
		final)

	if response != final {
		t.Fatalf("respuesta modificada sin motivo: %q", response)
	}
}

// A batch apply reports the application inside changes[] and at top level;
// the guard must see it (NRA-6016: the batch payload is the real shape).
func TestClaimsGuardKeepsClaimWithBatchApply(t *testing.T) {
	final := "Batch EVB-0007 applied: field, view and automation are in place."
	response := runGuardTurn(t, nil, "dev_batch_apply",
		tools.NewToolResult(`{"id":7,"reference":"EVB-0007","status":"applied","proof":[{"kind":"field"}],"changes":[{"id":147,"status":"applied","proof":{"field_id":1}}]}`),
		final)

	if response != final {
		t.Fatalf("answer modified without reason: %q", response)
	}
}

// dev_apply_change reports the application as a top level status.
func TestClaimsGuardKeepsClaimWithApplyStatus(t *testing.T) {
	final := "Aplicado: la vista sale.order_pending ya existe."
	response := runGuardTurn(t, nil, "dev_apply_change",
		tools.NewToolResult(`{"change_id": 7, "status": "applied", "detail": {"id": 7}}`),
		final)

	if response != final {
		t.Fatalf("respuesta modificada sin motivo: %q", response)
	}
}

// An answer that claims nothing passes through.
func TestClaimsGuardKeepsAnswerWithoutClaim(t *testing.T) {
	final := "El modelo sale.order tiene 42 campos; dime cual quieres cambiar."
	response := runGuardTurn(t, nil, "dev_get_fields",
		tools.ErrorResult("model not found"), final)

	if response != final {
		t.Fatalf("respuesta modificada sin afirmacion: %q", response)
	}
}

// With the guard disabled the answer reaches the user unchanged.
func TestClaimsGuardDisabled(t *testing.T) {
	disabled := false
	final := "He creado la vista sale.order_pending."
	response := runGuardTurn(t, &disabled, "dev_view",
		tools.ErrorResult("dev_view refused the request and proposed nothing"), final)

	if response != final {
		t.Fatalf("la guarda desactivada modifico la respuesta: %q", response)
	}
}

// The reason comes from the last error of the run, not the first one.
func TestClaimsGuardUsesLastErrorAsReason(t *testing.T) {
	outcomes := []toolOutcome{
		{Name: "dev_view", Content: "dev_view refused: first failure", IsError: true},
		{Name: "dev_apply_change", Content: "the ledger rejected the payload: second failure", IsError: true},
	}
	guarded, fix := applyClaimsGuard("He aplicado la vista sale.order_pending.", outcomes)

	if fix == nil {
		t.Fatal("esperaba una correccion")
	}
	if !strings.Contains(guarded, "second failure") {
		t.Fatalf("esperaba el ultimo error como motivo, got: %q", guarded)
	}
	if strings.Contains(guarded, "first failure") {
		t.Fatalf("uso el primer error como motivo, got: %q", guarded)
	}
}

// A claim with no dev activity at all is ambiguous: the answer is kept and the
// closing note is appended.
func TestClaimsGuardAnnotatesAmbiguousClaim(t *testing.T) {
	guarded, fix := applyClaimsGuard("I have installed the module sale_pending.", nil)

	if fix == nil || !fix.Annotated {
		t.Fatalf("esperaba una nota anotada, got: %+v", fix)
	}
	if !strings.HasSuffix(guarded, claimsGuardNote) {
		t.Fatalf("falta la nota final, got: %q", guarded)
	}
	if !strings.HasPrefix(guarded, "I have installed the module sale_pending.") {
		t.Fatalf("se perdio el texto original, got: %q", guarded)
	}
}

// An answer that already states nothing was applied is never corrected.
func TestClaimsGuardKeepsTruthfulDenial(t *testing.T) {
	final := "No se ha aplicado ningun cambio: la validacion rechazo la columna."
	response := runGuardTurn(t, nil, "dev_view",
		tools.ErrorResult("dev_view refused the request and proposed nothing"), final)

	if response != final {
		t.Fatalf("se corrigio una respuesta ya veraz: %q", response)
	}
}

// Spanish and English claim phrasings are detected.
func TestClaimsApplicationPatterns(t *testing.T) {
	claims := []string{
		"He creado la vista sale.order_pending.",
		"La vista sale.order_pending quedo creada.",
		"El campo se ha aplicado correctamente.",
		"Ya esta instalada la accion.",
		"I've created a new view sale.order_pending.",
		"I installed the module and applied the change.",
		"The view sale.order_pending has been created.",
	}
	for _, content := range claims {
		if !claimsApplication(content) {
			t.Errorf("no detecto la afirmacion: %q", content)
		}
	}

	plain := []string{
		"Puedo crear la vista cuando confirmes el modelo.",
		"El cambio esta en borrador y no se ha aplicado.",
		"I can create the view once you confirm the model.",
		"",
	}
	for _, content := range plain {
		if claimsApplication(content) {
			t.Errorf("falso positivo en: %q", content)
		}
	}
}
