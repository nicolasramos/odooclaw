package agent

import (
	"strings"
	"testing"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
	"github.com/nicolasramos/odooclaw/pkg/providers"
)

func TestDetectSkillLearningIntent(t *testing.T) {
	cases := []struct {
		message string
		want    bool
	}{
		{"Aprende este procedimiento y guárdalo para el informe de ITV", true},
		{"Guarda cómo se hace el cierre de caja mensual", true},
		{"Crea una skill con los pasos de conciliación bancaria", true},
		{"Crea una habilidad para revisar albaranes", true},
		{"Recuerda cómo se corrige el redondeo de la factura", true},
		{"El procedimiento para dar de alta un proveedor es el siguiente", true},
		{"Learn this: how to reconcile the bank statement", true},
		{"Save this procedure for later", true},
		{"¿Qué skills tienes guardadas?", true},
		{"crea una factura para el cliente Acme", false},
		{"muéstrame las facturas pendientes de este mes", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := DetectSkillLearningIntent(tc.message); got != tc.want {
			t.Errorf("DetectSkillLearningIntent(%q) = %v, want %v", tc.message, got, tc.want)
		}
	}
}

func TestBuildMessagesInjectsLearningInstruction(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)
	builder := newPromptTestBuilder(t, workspace, store)

	messages := builder.BuildMessages(nil, "", "Aprende este procedimiento y guárdalo", nil, "", "", "", nil)
	system := messages[0].Content

	if !strings.Contains(system, "Learning intent") {
		t.Fatalf("learning instruction missing from the system prompt:\n%s", system)
	}
	if !strings.Contains(system, "skill_write") {
		t.Fatalf("instruction does not name skill_write:\n%s", system)
	}
	if !strings.Contains(system, "do not invent tool names") {
		t.Fatalf("instruction does not forbid invented tools:\n%s", system)
	}
	if !strings.Contains(system, "slug (lowercase letters, digits and dashes") {
		t.Fatalf("instruction does not pin the slug format:\n%s", system)
	}
}

func TestBuildMessagesSkipsLearningInstructionWithoutIntent(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)
	builder := newPromptTestBuilder(t, workspace, store)

	messages := builder.BuildMessages(nil, "", "muéstrame las facturas pendientes", nil, "", "", "", nil)
	if strings.Contains(messages[0].Content, "Learning intent") {
		t.Fatalf("learning instruction leaked into an unrelated turn:\n%s", messages[0].Content)
	}
}

func TestBuildMessagesSkipsLearningInstructionWhenSteeringIsOff(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)
	builder := newPromptTestBuilder(t, workspace, store)
	builder.SetSkillSteering(false)

	messages := builder.BuildMessages(nil, "", "Aprende este procedimiento y guárdalo", nil, "", "", "", nil)
	if strings.Contains(messages[0].Content, "Learning intent") {
		t.Fatalf("steering=false must not inject the instruction:\n%s", messages[0].Content)
	}
}

func TestBuildMessagesSkipsLearningInstructionWithoutStore(t *testing.T) {
	workspace := t.TempDir()
	builder := newPromptTestBuilder(t, workspace, nil)

	messages := builder.BuildMessages(nil, "", "Aprende este procedimiento y guárdalo", nil, "", "", "", nil)
	if strings.Contains(messages[0].Content, "Learning intent") {
		t.Fatalf("no store must mean no learning instruction:\n%s", messages[0].Content)
	}
}

func TestLearningInstructionListsExistingSlugs(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)
	if _, err := store.Create("informe-itv", "Informe ITV", "ITV expiry report", "body", corememory.SkillStatusActive); err != nil {
		t.Fatalf("create skill: %v", err)
	}

	instruction := skillSteeringInstruction([]string{"informe-itv"})
	if !strings.Contains(instruction, "informe-itv") {
		t.Fatalf("existing slug missing from the instruction: %s", instruction)
	}
	if !strings.Contains(instruction, "skill_patch") {
		t.Fatalf("instruction does not point at skill_patch for updates: %s", instruction)
	}
}

func TestLearnedSkillsSectionForbidsInventedSlugs(t *testing.T) {
	workspace := t.TempDir()
	store := corememory.NewSkillStore(workspace)
	if _, err := store.Create("informe-itv", "Informe ITV", "ITV expiry report", "body", corememory.SkillStatusActive); err != nil {
		t.Fatalf("create skill: %v", err)
	}

	prompt := newPromptTestBuilder(t, workspace, store).BuildSystemPrompt()
	if !strings.Contains(prompt, "Use exactly these slugs: informe-itv") {
		t.Fatalf("index does not list the exact slugs:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Do not invent slugs") {
		t.Fatalf("index does not forbid invented slugs:\n%s", prompt)
	}
	if !strings.Contains(prompt, "create it with skill_write") {
		t.Fatalf("index does not point at skill_write:\n%s", prompt)
	}
}

// skillToolNames is the test-side view of the offered definitions.
func skillToolNames(defs []providers.ToolDefinition) map[string]bool {
	names := make(map[string]bool, len(defs))
	for _, def := range defs {
		names[def.Function.Name] = true
	}
	return names
}
