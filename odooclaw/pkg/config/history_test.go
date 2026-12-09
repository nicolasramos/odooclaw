package config

import (
	"encoding/json"
	"testing"
)

func TestToolsHistoryConfigDefault(t *testing.T) {
	var cfg ToolsHistoryConfig
	if got := cfg.GetMaxMessages(); got != DefaultMaxHistoryMessages {
		t.Fatalf("GetMaxMessages() = %d, want %d", got, DefaultMaxHistoryMessages)
	}
	if DefaultMaxHistoryMessages != 40 {
		t.Fatalf("the default history cap moved to %d; update the docs too", DefaultMaxHistoryMessages)
	}
}

func TestToolsHistoryConfigFromJSON(t *testing.T) {
	var cfg struct {
		Tools ToolsConfig `json:"tools"`
	}
	if err := json.Unmarshal([]byte(`{"tools":{"history":{"max_messages":12}}}`), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := cfg.Tools.History.GetMaxMessages(); got != 12 {
		t.Fatalf("GetMaxMessages() = %d, want 12", got)
	}
}

func TestToolsHistoryConfigDisablesWithANegativeValue(t *testing.T) {
	cfg := ToolsHistoryConfig{MaxMessages: -1}
	if got := cfg.GetMaxMessages(); got != -1 {
		t.Fatalf("GetMaxMessages() = %d, want the disabled marker -1", got)
	}
}
