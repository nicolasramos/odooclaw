package agent

import (
	"fmt"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// plainHistory builds n alternating user/assistant messages with distinguishable
// content, so a test can say which ones survived a trim.
func plainHistory(n int) []providers.Message {
	out := make([]providers.Message, 0, n)
	for i := 0; i < n; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		out = append(out, providers.Message{
			Role:    role,
			Content: fmt.Sprintf("message %d", i),
		})
	}
	return out
}

func TestTrimHistoryKeepsTheMostRecentMessages(t *testing.T) {
	history := plainHistory(120)
	got := trimHistory(history, 40)
	if len(got) != 40 {
		t.Fatalf("kept %d messages, want 40", len(got))
	}
	if got[0].Content != "message 80" {
		t.Fatalf("first kept message = %q, want message 80", got[0].Content)
	}
	if got[len(got)-1].Content != "message 119" {
		t.Fatalf("last kept message = %q, want message 119", got[len(got)-1].Content)
	}
}

func TestTrimHistoryUsesTheDefaultWhenUnset(t *testing.T) {
	got := trimHistory(plainHistory(120), 0)
	if len(got) != defaultMaxHistoryMessages {
		t.Fatalf("kept %d messages, want %d", len(got), defaultMaxHistoryMessages)
	}
}

func TestTrimHistoryKeepsTheSystemPrompt(t *testing.T) {
	history := append([]providers.Message{{Role: "system", Content: "sys"}}, plainHistory(120)...)
	got := trimHistory(history, 40)
	if len(got) != 41 {
		t.Fatalf("kept %d messages, want the system prompt plus 40", len(got))
	}
	if got[0].Role != "system" || got[0].Content != "sys" {
		t.Fatalf("the system prompt was dropped: %+v", got[0])
	}
	if got[len(got)-1].Content != "message 119" {
		t.Fatalf("last kept message = %q, want message 119", got[len(got)-1].Content)
	}
}

func TestTrimHistoryDoesNotCutAToolCallPair(t *testing.T) {
	// The cut would land on the tool result at index 80, whose assistant
	// tool_call turn is at 79. Half a pair breaks providers that validate it,
	// so both are dropped and the history keeps one message less.
	history := plainHistory(120)
	history[79] = providers.Message{
		Role:    "assistant",
		Content: "tool call",
		ToolCalls: []providers.ToolCall{
			{ID: "call_1", Type: "function", Function: &providers.FunctionCall{Name: "dev_view", Arguments: "{}"}},
		},
	}
	history[80] = providers.Message{Role: "tool", ToolCallID: "call_1", Content: "tool output"}

	got := trimHistory(history, 40)
	if len(got) != 39 {
		t.Fatalf("kept %d messages, want 39 after dropping the half pair", len(got))
	}
	if got[0].ToolCallID != "" || got[0].Role == "tool" {
		t.Fatalf("the trim left an orphan tool result at the head: %+v", got[0])
	}
	if got[0].Content != "message 81" {
		t.Fatalf("first kept message = %q, want message 81", got[0].Content)
	}
}

func TestTrimHistoryTrimsTheOldToolResults(t *testing.T) {
	history := plainHistory(120)
	// Three tool results inside the kept window: 90, 100 and 110.
	for _, i := range []int{90, 100, 110} {
		history[i] = providers.Message{Role: "tool", ToolCallID: fmt.Sprintf("call_%d", i), Content: fmt.Sprintf("payload %d", i)}
	}
	got := trimHistory(history, 40)
	var contents []string
	for _, msg := range got {
		if msg.Role == "tool" {
			contents = append(contents, msg.Content)
		}
	}
	if len(contents) != 3 {
		t.Fatalf("kept %d tool results, want 3", len(contents))
	}
	if contents[0] != trimmedToolResult {
		t.Fatalf("the oldest tool result kept its payload: %q", contents[0])
	}
	if contents[1] != "payload 100" || contents[2] != "payload 110" {
		t.Fatalf("the recent tool results were lost: %v", contents)
	}
}

func TestTrimHistoryLeavesAShortHistoryAlone(t *testing.T) {
	history := plainHistory(10)
	got := trimHistory(history, 40)
	if len(got) != len(history) {
		t.Fatalf("kept %d messages, want %d", len(got), len(history))
	}
	for i := range history {
		if got[i].Role != history[i].Role || got[i].Content != history[i].Content {
			t.Fatalf("message %d changed in a short history", i)
		}
	}
}

func TestTrimHistoryCanBeDisabled(t *testing.T) {
	history := plainHistory(120)
	got := trimHistory(history, -1)
	if len(got) != len(history) {
		t.Fatalf("a negative cap must keep everything, got %d of %d", len(got), len(history))
	}
}

func TestBuildMessagesCapsTheHistory(t *testing.T) {
	cb := NewContextBuilder(t.TempDir(), 0, 0)
	messages := cb.BuildMessages(plainHistory(120), "", "hola", nil, "test", "chat", "user", nil)
	// One system message, 40 history messages and the current turn.
	if len(messages) != 1+defaultMaxHistoryMessages+1 {
		t.Fatalf("built %d messages, want %d", len(messages), 1+defaultMaxHistoryMessages+1)
	}
	if messages[0].Role != "system" {
		t.Fatalf("first message is %q, want the system prompt", messages[0].Role)
	}
	if messages[len(messages)-2].Content != "message 119" {
		t.Fatalf("the newest history message was dropped: %q", messages[len(messages)-2].Content)
	}
	if messages[len(messages)-1].Content != "hola" {
		t.Fatalf("the current message is missing: %+v", messages[len(messages)-1])
	}
}

func TestBuildMessagesHonoursTheConfiguredCap(t *testing.T) {
	cb := NewContextBuilder(t.TempDir(), 0, 0)
	cb.SetMaxHistoryMessages(6)
	messages := cb.BuildMessages(plainHistory(120), "", "hola", nil, "test", "chat", "user", nil)
	if len(messages) != 1+6+1 {
		t.Fatalf("built %d messages, want %d", len(messages), 1+6+1)
	}
}

func TestBuildMessagesKeepsAShortHistoryWhole(t *testing.T) {
	cb := NewContextBuilder(t.TempDir(), 0, 0)
	messages := cb.BuildMessages(plainHistory(8), "", "hola", nil, "test", "chat", "user", nil)
	if len(messages) != 1+8+1 {
		t.Fatalf("built %d messages, want %d", len(messages), 1+8+1)
	}
}
