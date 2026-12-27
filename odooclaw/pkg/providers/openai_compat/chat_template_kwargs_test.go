package openai_compat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The voice channel needs chat_template_kwargs {"enable_thinking": false} to
// reach vLLM/llama.cpp so the local model does not burn its budget on
// reasoning. The provider must pass the option through instead of dropping
// unknown keys (spec D4).

func TestProviderChat_PassesChatTemplateKwargs(t *testing.T) {
	var requestBody map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	_, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hola"}},
		nil,
		"qwen-local",
		map[string]any{
			"max_tokens":           256,
			"chat_template_kwargs": map[string]any{"enable_thinking": false},
		},
	)
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	kwargs, ok := requestBody["chat_template_kwargs"].(map[string]any)
	if !ok {
		t.Fatalf("chat_template_kwargs missing from request body: %v", requestBody)
	}
	if thinking, ok := kwargs["enable_thinking"].(bool); !ok || thinking {
		t.Errorf("enable_thinking = %v, want false", kwargs["enable_thinking"])
	}
}

func TestProviderChat_OmitsChatTemplateKwargsWhenAbsent(t *testing.T) {
	var requestBody map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	p := NewProvider("key", server.URL, "")
	if _, err := p.Chat(t.Context(), []Message{{Role: "user", Content: "hola"}}, nil, "gpt-4o", nil); err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if _, ok := requestBody["chat_template_kwargs"]; ok {
		t.Errorf("chat_template_kwargs must not appear when not requested: %v", requestBody)
	}
}
