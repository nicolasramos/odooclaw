package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ArtifactCreateTool stores something the assistant built as a named Odoo
// artifact, so the conversation is not the only place it exists.
//
// The tool is deliberately dumb: it validates presence, posts, and reports the
// id. The record, its ownership and its privacy rule live in Odoo.
type ArtifactCreateTool struct {
	baseURL string
	token   string
	client  *http.Client

	// Turn context, injected by the registry before Execute. The session
	// identity is read from here and never from the model's arguments: a model
	// that invents a session id would file the artifact under a session that
	// does not exist.
	turnSessionID string
	turnDocument  string
}

func NewArtifactCreateTool(baseURL, token string) *ArtifactCreateTool {
	return &ArtifactCreateTool{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		client:  &http.Client{Timeout: 15 * time.Second},
	}
}

// SetMessageContext implements MessageContextualTool. The metadata carries the
// session id and the document of the turn being processed (NRA-6014 wiring in
// the agent loop); both may be empty, and an artifact without a session is
// still worth saving.
func (t *ArtifactCreateTool) SetMessageContext(channel, chatID, senderID string, metadata map[string]string) {
	if metadata == nil {
		return
	}
	t.turnSessionID = strings.TrimSpace(metadata["session_id"])
	t.turnDocument = strings.TrimSpace(metadata["document"])
}

func (t *ArtifactCreateTool) Name() string { return "artifact_create" }

func (t *ArtifactCreateTool) Description() string {
	return "Save something you produced in the conversation (a summary, a table, a code " +
		"snippet, a small chart) as a named artifact in Odoo, so the user can find it " +
		"later. Call it when the user asks to keep it or clearly wants it stored. Pass " +
		"the content as HTML."
}

func (t *ArtifactCreateTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Short, human title",
			},
			"artifact_type": map[string]any{
				"type":        "string",
				"enum":        []string{"document", "table", "code", "chart", "other"},
				"description": "Kind of artifact; document if unsure",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "The artifact itself, as HTML",
			},
			"tags": map[string]any{
				"type":        "string",
				"description": "Optional comma-separated tags",
			},
			"user_id": map[string]any{
				"type":        "integer",
				"description": "Odoo user id who asked for it, when known",
			},
			"artifact_role": map[string]any{
				"type":        "string",
				"enum":        []string{"document", "change", "check", "proof"},
				"description": "What it means in the flow: a document, a change " +
					"still to be approved, a check that ran, or the proof of what " +
					"was applied. Independent of artifact_type. Default document.",
			},
			"change_reference": map[string]any{
				"type":        "string",
				"description": "Ledger change reference when this artifact came " +
					"from a change. Required for role=proof.",
			},
			"proof": map[string]any{
				"type":        "string",
				"description": "JSON evidence of what was applied, when role=proof",
			},
		},
		"required": []string{"name", "content"},
	}
}

func (t *ArtifactCreateTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	name, _ := args["name"].(string)
	content, _ := args["content"].(string)
	name = strings.TrimSpace(name)
	content = strings.TrimSpace(content)
	if name == "" || content == "" {
		return ErrorResult("name and content are required")
	}
	payload := map[string]any{
		"name":          name,
		"artifact_type": args["artifact_type"],
		"content":       content,
	}
	if tags, _ := args["tags"].(string); strings.TrimSpace(tags) != "" {
		payload["tags"] = tags
	}
	switch v := args["user_id"].(type) {
	case int:
		payload["user_id"] = v
	case float64:
		payload["user_id"] = int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			payload["user_id"] = n
		}
	}
	for _, key := range []string{"artifact_role", "change_reference", "proof"} {
		if value, _ := args[key].(string); strings.TrimSpace(value) != "" {
			payload[key] = strings.TrimSpace(value)
		}
	}
	// The turn's identity wins over anything the model passes: these come from
	// the session registry, and a session the model invented is a session that
	// does not exist.
	if t.turnSessionID != "" {
		payload["session_id"] = t.turnSessionID
	}
	if t.turnDocument != "" {
		payload["document"] = t.turnDocument
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ErrorResult(err.Error())
	}
	return postArtifact(ctx, t.baseURL, t.token, t.client, body)
}

// postArtifact sends the payload to the Odoo artifact endpoint. Shared with
// the apply path, which records the proof of what it applied as an artifact.
func postArtifact(
	ctx context.Context,
	baseURL, token string,
	client *http.Client,
	body []byte,
) *ToolResult {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/odooclaw/artifact",
		bytes.NewReader(body),
	)
	if err != nil {
		return ErrorResult(err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-OdooClaw-Token", token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return ErrorResult(fmt.Sprintf("could not reach Odoo to save the artifact: %v", err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return ErrorResult(fmt.Sprintf("Odoo refused the artifact (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw))))
	}
	var out struct {
		ID int `json:"id"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.ID == 0 {
		return NewToolResult("Artifact saved.")
	}
	return NewToolResult(fmt.Sprintf("Artifact saved with id %d.", out.ID))
}
