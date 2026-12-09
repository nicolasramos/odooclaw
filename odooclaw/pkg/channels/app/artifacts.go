package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// artifactJSON is one artifact as exposed by the API (§5.6). The gateway
// validates the shape and re-emits only these fields; unknown fields from
// Odoo are dropped.
type artifactJSON struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	ArtifactType string `json:"artifact_type"`
	Content      string `json:"content"`
	Tags         string `json:"tags"`
	Created      string `json:"created"`
}

// handleArtifacts serves GET /app/sessions/{id}/artifacts (§5.6). It is a
// pass-through read against the Odoo module route; a failure is never a 200
// with an empty list.
func (c *Channel) handleArtifacts(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rec *session.Record) {
	odooURL := strings.TrimSpace(c.odooURL)
	if odooURL == "" || strings.TrimSpace(c.odooToken) == "" {
		// Either the Odoo URL or its webhook token is missing: the source is
		// not configured. Which one is missing is logged, not answered (§5.6).
		logger.WarnCF("channels.app", "artifacts source unconfigured", map[string]any{
			"odoo_url_set":      odooURL != "",
			"webhook_token_set": c.odooToken != "",
		})
		writeError(w, http.StatusServiceUnavailable, codeArtSourceUnconf, "artifact_source_unconfigured")
		return
	}

	endpoint := fmt.Sprintf("%s/odooclaw/session/%s/artifacts", strings.TrimSuffix(odooURL, "/"), rec.ID)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}
	// §5.6: the gateway authenticates to Odoo with channels.odoo.webhook_token,
	// never with the app token secret.
	req.Header.Set("X-OdooClaw-Token", c.odooToken)

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		// The module does not expose the route yet (NRA-5685 not landed).
		writeError(w, http.StatusNotImplemented, codeArtifactsNotSupp, "artifacts_not_supported")
		return
	case resp.StatusCode != http.StatusOK:
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}

	// The `artifacts` key must be present and an array. `{}` or
	// `{"artifacts":null}` is a malformed source response, not "no artifacts"
	// (WARNING 6, §5.6/CA12): answering 200 with an empty list would hide a
	// broken Odoo module behind a healthy-looking response.
	var raw struct {
		Artifacts json.RawMessage `json:"artifacts"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}
	if len(raw.Artifacts) == 0 || string(raw.Artifacts) == "null" {
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}
	var payload struct {
		Artifacts []map[string]any `json:"artifacts"`
	}
	if err := json.Unmarshal(raw.Artifacts, &payload.Artifacts); err != nil {
		writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
		return
	}

	out := make([]artifactJSON, 0, len(payload.Artifacts))
	for _, item := range payload.Artifacts {
		id, okID := item["id"].(float64)
		name, okName := item["name"].(string)
		if !okID || !okName {
			// Invalid shape: never pretend an empty list.
			writeError(w, http.StatusBadGateway, codeArtSourceUnavail, "artifact_source_unavailable")
			return
		}
		aj := artifactJSON{
			ID:           int(id),
			Name:         name,
			ArtifactType: stringOf(item["artifact_type"]),
			Content:      stringOf(item["content"]),
			Tags:         stringOf(item["tags"]),
			Created:      stringOf(item["created"]),
		}
		out = append(out, aj)
	}

	writeJSON(w, http.StatusOK, map[string]any{"artifacts": out})
}

func stringOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
