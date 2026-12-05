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

// capturingProvider replays scripted responses and records the system prompt
// of every call, so a test can assert what the model was told per turn.
type capturingProvider struct {
	responses []*providers.LLMResponse
	calls     int
	systems   []string
}

func (p *capturingProvider) Chat(
	ctx context.Context,
	messages []providers.Message,
	tools []providers.ToolDefinition,
	model string,
	opts map[string]any,
) (*providers.LLMResponse, error) {
	for _, m := range messages {
		if m.Role == "system" {
			p.systems = append(p.systems, m.Content)
			break
		}
	}
	if p.calls >= len(p.responses) {
		return &providers.LLMResponse{Content: "sin respuesta"}, nil
	}
	resp := p.responses[p.calls]
	p.calls++
	return resp, nil
}

func (p *capturingProvider) GetDefaultModel() string { return "capturing-model" }

// AC1 evidence: two turns over the same change. Turn one applies the change
// through the ledger; turn two must be steered to cite the state instead of
// repeating the plan, and its system prompt carries the narrative block.
func TestTwoTurnsSameChangeSecondCitesState(t *testing.T) {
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
	provider := &capturingProvider{
		responses: []*providers.LLMResponse{
			devCallResponse("dev_apply_change"),
			textResponse("Se ha aplicado el cambio de la vista sale.order_pending."),
			textResponse("Estado: el cambio de la vista ya esta aplicado; no hay nada pendiente."),
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	agent := al.registry.GetDefaultAgent()
	agent.Tools.Register(&fakeDevTool{
		name:    "dev_apply_change",
		payload: tools.NewToolResult(`{"change_id": 7, "status": "applied", "detail": {"id": 7}}`),
	})
	sessionKey := "two-turn-session"
	agent.Sessions.GetOrCreate(sessionKey)

	turn1, err := al.runAgentLoop(context.Background(), agent, processOptions{
		SessionKey:      sessionKey,
		Channel:         "test",
		ChatID:          "test-chat",
		UserMessage:     "Anade una vista para los pedidos pendientes",
		DefaultResponse: defaultResponse,
	})
	if err != nil {
		t.Fatalf("turno 1: %v", err)
	}
	turn2, err := al.runAgentLoop(context.Background(), agent, processOptions{
		SessionKey:      sessionKey,
		Channel:         "test",
		ChatID:          "test-chat",
		UserMessage:     "y ahora que pasa",
		DefaultResponse: defaultResponse,
	})
	if err != nil {
		t.Fatalf("turno 2: %v", err)
	}

	// Turn one applied for real, so its claim stands untouched.
	if !strings.Contains(turn1, "Se ha aplicado el cambio") {
		t.Fatalf("turno 1 perdio su afirmacion confirmada por el ledger: %q", turn1)
	}
	// Turn one makes two model calls (tool call + final text), turn two one.
	if len(provider.systems) != 3 {
		t.Fatalf("esperaba 3 llamadas al modelo, got %d", len(provider.systems))
	}
	for i := 0; i < 2; i++ {
		if strings.Contains(provider.systems[i], "Relato por sesion") {
			t.Fatalf("el primer turno no debe llevar el bloque de relato:\n%s", provider.systems[i])
		}
	}
	for _, want := range []string{"Relato por sesion", "no repitas el plan", "cita el estado"} {
		if !strings.Contains(provider.systems[2], want) {
			t.Fatalf("el segundo turno no cita el estado (%q):\n%s", want, provider.systems[2])
		}
	}
	if !strings.Contains(turn2, "Estado:") {
		t.Fatalf("el segundo turno debe citar el estado, got: %q", turn2)
	}
	// The truthful state citation must not be rewritten into a contradiction:
	// the ledger really did apply the change in turn one.
	if strings.Contains(turn2, "no se ha aplicado") {
		t.Fatalf("la guarda contradice un estado confirmado por el ledger: %q", turn2)
	}
}
