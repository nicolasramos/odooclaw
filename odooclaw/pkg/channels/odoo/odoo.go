package odoo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sync"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/utils"
	"github.com/nicolasramos/odooclaw/pkg/webhookauth"
)

type OdooChannel struct {
	*channels.BaseChannel
	config            config.OdooConfig
	client            *http.Client
	pendingTokens     sync.Map // replyChatID -> replyToken (string), single-use
	workspace         string   // agent workspace for MODULES.md (system webhook)
	allowlistResetter func(ctx context.Context) error
	// sessionSource carries the agent's read-only session handles for the
	// sessions API (NRA-6602). Zero value = not wired: the routes answer
	// 503 registry_unavailable. Injected by the agent loop after startup.
	sessionSource channels.OdooSessionSource
}

// SetAllowlistCacheResetter wires a callback that invalidates the MCP
// odoo-mcp allowlist cache (Go→MCP mechanism). It is injected by the agent
// loop after MCP initialization; when nil, the TTL-60s cache stays as the
// fallback and the system webhook still answers 200.
func (c *OdooChannel) SetAllowlistCacheResetter(fn func(ctx context.Context) error) {
	c.allowlistResetter = fn
}

// systemWebhookPath returns the system-events sub-route served by this
// channel (e.g. /webhook/odoo/system).
func (c *OdooChannel) systemWebhookPath() string {
	return strings.TrimSuffix(c.WebhookPath(), "/") + "/system"
}

// WebhookExtraPaths implements channels.WebhookExtraPaths so the shared HTTP
// server also mounts the system-events endpoint and the read-only sessions
// API (NRA-6602) on the same handler. The detail route rides the subtree
// pattern (trailing slash) so the mux reaches /sessions/<id>; both are
// mounted on every gateway, with or without proactive/pipeline (D8).
func (c *OdooChannel) WebhookExtraPaths() []string {
	return []string{
		c.systemWebhookPath(),
		c.sessionsWebhookPath(),
		c.sessionsWebhookPath() + "/",
	}
}

// ChatterMessage represents a single message from the Odoo record chatter,
// sent in the webhook payload as context for the LLM.
type ChatterMessage struct {
	Date   string `json:"date"`
	Author string `json:"author"`
	Body   string `json:"body"`
}

// FlexInt accepts a number, null or a boolean, because the Odoo module sends
// `author_user_id: ... or False` and a bare false used to fail the whole
// webhook decode ("cannot unmarshal bool into ... of type int") before the
// message was ever processed.
type FlexInt int

func (f *FlexInt) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	switch raw {
	case "", "null", "false", "\"\"":
		*f = 0
		return nil
	case "true":
		*f = 0
		return nil
	}
	// Odoo also ships numeric strings in some fields.
	raw = strings.Trim(raw, `"`)
	var n int
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		return err
	}
	*f = FlexInt(n)
	return nil
}

type OdooWebhookPayload struct {
	MessageID         int              `json:"message_id"`
	Model             string           `json:"model"`
	ResID             int              `json:"res_id"`
	ReplyModel        string           `json:"reply_model"`
	ReplyResID        FlexInt          `json:"reply_res_id"`
	AuthorID          int              `json:"author_id"`
	AuthorUserID      FlexInt          `json:"author_user_id"`
	AuthorName        string           `json:"author_name"`
	Body              string           `json:"body"`
	IsDM              bool             `json:"is_dm"`
	CompanyID         int              `json:"company_id"`
	AllowedCompanyIDs []int            `json:"allowed_company_ids"`
	ReplyToken        string           `json:"reply_token,omitempty"`
	ChatterContext    []ChatterMessage `json:"chatter_context,omitempty"`
	// Structured attachment arrays sent by mail_bot_odooclaw since the
	// document-intake change (NRA-4504). Modules installed before it omit
	// these fields; attachmentRefs then falls back to the id embedded in the
	// body text marker, so both payload shapes keep working.
	InvoiceAttachments []OdooAttachment `json:"invoice_attachments,omitempty"`
	VoiceAttachments   []OdooAttachment `json:"voice_attachments,omitempty"`
	Attachments        []OdooAttachment `json:"attachments,omitempty"`
}

// OdooAttachment is one entry of the structured attachment arrays the Odoo
// addon sends with the webhook: the ir.attachment id plus display metadata.
// The file bytes stay in Odoo — the channel has no authenticated Odoo client —
// so the id is the handle the vision pipeline (ocr-* tools) uses to fetch it.
type OdooAttachment struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Mimetype string `json:"mimetype"`
}

// odooAttachmentRefScheme namespaces Odoo ir.attachment handles inside the
// media list. The ref is a handle for the vision pipeline (the ocr-* tools
// fetch the file from Odoo by id), not a media-store pointer: the agent's
// resolveMediaRefs cannot resolve it and drops it before the provider call,
// so LLM fallback behaviour stays identical to a payload without media.
const odooAttachmentRefScheme = "media://odoo-attachment/"

func odooAttachmentRef(id int) string {
	return odooAttachmentRefScheme + strconv.Itoa(id)
}

// attachmentMarkerRe matches the attachment markers mail_bot_odooclaw
// appends to the body of older-module payloads:
//
//	🧾 [Factura/Documento: factura.pdf (ID: 876)]
//	🎤 [Nota de voz: nota.mp3 (ID: 877)]
//	[Adjunto: ticket.jpg (ID: 878)]
var attachmentMarkerRe = regexp.MustCompile(`(?:🧾 \[Factura/Documento:|🎤 \[Nota de voz:|\[Adjunto:)\s*[^\]]*?\(ID:\s*(\d+)\)`)

// attachmentRefs returns the media references for the attachments carried by
// the payload. New payloads use the structured arrays; payloads from modules
// installed before the change only embed the id in the body text marker, so
// when no array is present the ids are parsed from the markers. Both payload
// shapes yield the same reference for the same attachment id (NRA-5522).
func attachmentRefs(payload OdooWebhookPayload) []string {
	var refs []string
	seen := make(map[int]bool)
	add := func(id int) {
		if id <= 0 || seen[id] {
			return
		}
		seen[id] = true
		refs = append(refs, odooAttachmentRef(id))
	}
	for _, group := range [][]OdooAttachment{payload.InvoiceAttachments, payload.VoiceAttachments, payload.Attachments} {
		for _, att := range group {
			add(att.ID)
		}
	}
	if len(refs) == 0 {
		for _, m := range attachmentMarkerRe.FindAllStringSubmatch(payload.Body, -1) {
			if id, err := strconv.Atoi(m[1]); err == nil {
				add(id)
			}
		}
	}
	return refs
}

type OdooReplyPayload struct {
	Model      string `json:"model"`
	ResID      int    `json:"res_id"`
	Message    string `json:"message"`
	ReplyToken string `json:"reply_token,omitempty"`
}

func NewOdooChannel(cfg config.OdooConfig, messageBus *bus.MessageBus, workspace string) (*OdooChannel, error) {
	base := channels.NewBaseChannel("odoo", cfg, messageBus, cfg.AllowFrom,
		channels.WithReasoningChannelID(cfg.ReasoningChannelID),
	)

	if workspace == "" {
		workspace = defaultWorkspace()
	}

	ch := &OdooChannel{
		BaseChannel: base,
		config:      cfg,
		client:      &http.Client{Timeout: 10 * time.Second},
		workspace:   workspace,
	}

	base.SetOwner(ch)
	return ch, nil
}

// defaultWorkspace returns the agent workspace used by the system webhook
// to write MODULES.md when agents.defaults.workspace is empty.
func defaultWorkspace() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".odooclaw", "workspace")
	}
	return filepath.Join(home, ".odooclaw", "workspace")
}

func (c *OdooChannel) Start(ctx context.Context) error {
	c.SetRunning(true)
	if c.config.WebhookToken == "" {
		if c.config.WebhookAllowNoToken {
			slog.Warn("Odoo webhook running WITHOUT token authentication (webhook_allow_no_token=true); never expose this port to untrusted networks")
		} else {
			slog.Error("Odoo webhook has no webhook_token configured; every webhook request will be rejected. Set channels.odoo.webhook_token (shared with Odoo's odooclaw.webhook_token) or webhook_allow_no_token=true for local development")
		}
	}
	slog.Info("Odoo channel started (Webhook Mode)")
	return nil
}

func (c *OdooChannel) Stop(ctx context.Context) error {
	c.SetRunning(false)
	return nil
}

func (c *OdooChannel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	parts := strings.Split(msg.ChatID, "_")
	if len(parts) != 2 {
		return fmt.Errorf("invalid odoo chatID format: %s", msg.ChatID)
	}

	modelName := parts[0]
	resID, err := strconv.Atoi(parts[1])
	if err != nil {
		return fmt.Errorf("invalid res_id in chatID: %s", parts[1])
	}

	odooURL := os.Getenv("ODOO_URL")
	if odooURL == "" {
		slog.Warn("ODOO_URL env var not set, cannot send message back to Odoo")
		return nil
	}

	reply := OdooReplyPayload{
		Model:   modelName,
		ResID:   resID,
		Message: utils.RemoveReasoning(msg.Content),
	}

	// Include reply token if one was registered for this chatID (single-use).
	// Modules that authenticate the reply endpoint with a token send it; the
	// public /odooclaw/reply endpoint accepts a reply without one.
	// Keep the token: one inbound conversation can produce several replies
	// (a chat answer plus a pipeline note). Deleting it here left the second
	// reply without a token and Odoo rejected it with "Missing reply_token".
	if token, ok := c.pendingTokens.Load(msg.ChatID); ok {
		reply.ReplyToken = token.(string)
	}

	jsonData, err := json.Marshal(reply)
	if err != nil {
		return err
	}

	endpoint := buildReplyEndpoint(odooURL, c.config.TargetDB, os.Getenv("ODOO_DB"))
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewBuffer(jsonData))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	if token := os.Getenv("ODOOCLAW_REPLY_TOKEN"); token != "" {
		req.Header.Set("X-OdooClaw-Token", token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		slog.Error("Failed to send message to Odoo", "error", err)
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// The body carries the reason ("Invalid or expired reply_token",
		// "Unauthorized", ...). Without it a 403 during a live conversation is
		// indistinguishable from a bad IP, a stale token or a missing one.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		slog.Error("Odoo returned non-200 status",
			"status", resp.StatusCode,
			"model", reply.Model,
			"res_id", reply.ResID,
			"token_len", len(reply.ReplyToken),
			"body", strings.TrimSpace(string(body)))
		return fmt.Errorf("odoo api error: %d", resp.StatusCode)
	}

	slog.Info("Message sent to Odoo successfully", "chatID", msg.ChatID)
	return nil
}

func buildReplyEndpoint(odooURL, targetDB, fallbackEnvDB string) string {
	endpoint := fmt.Sprintf("%s/odooclaw/reply", strings.TrimSuffix(odooURL, "/"))

	resolvedDB := strings.TrimSpace(targetDB)
	if resolvedDB == "" {
		resolvedDB = strings.TrimSpace(fallbackEnvDB)
	}

	if resolvedDB != "" {
		endpoint = fmt.Sprintf("%s?db=%s", endpoint, resolvedDB)
	}

	return endpoint
}

func (c *OdooChannel) WebhookPath() string {
	if c.config.WebhookPath != "" {
		return c.config.WebhookPath
	}
	return "/webhook/odoo"
}

func (c *OdooChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == c.systemWebhookPath() {
		c.serveSystemWebhook(w, r)
		return
	}

	// Read-only sessions API (NRA-6602): the list path and the detail
	// subtree, authenticated with the module token (default-deny on empty).
	sessionsBase := c.sessionsWebhookPath()
	if r.URL.Path == sessionsBase || strings.HasPrefix(r.URL.Path, sessionsBase+"/") {
		c.serveSessionsAPI(w, r)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	// Verify the shared-secret token. Fail-closed: an unconfigured token
	// rejects the request unless webhook_allow_no_token was explicitly set.
	token := r.Header.Get("X-OdooClaw-Token")
	if !webhookauth.Authorized(c.config.WebhookToken, token, c.config.WebhookAllowNoToken) {
		if c.config.WebhookToken == "" {
			slog.Error("Rejected Odoo webhook: no webhook_token configured; set channels.odoo.webhook_token (shared with Odoo's odooclaw.webhook_token) or webhook_allow_no_token=true for local development only", "remote", r.RemoteAddr)
		} else {
			slog.Warn("Rejected webhook: invalid token", "remote", r.RemoteAddr)
		}
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var payload OdooWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		slog.Error("Failed to parse Odoo webhook", "error", err)
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if !payload.IsDM && !c.config.AllowGroupMentions {
		slog.Info("Ignoring Odoo group mention because allow_group_mentions is disabled", "model", payload.Model, "res_id", payload.ResID)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ignored","reason":"group_mentions_disabled"}`))
		return
	}

	sourceChatID := fmt.Sprintf("%s_%d", payload.Model, payload.ResID)
	replyModel := strings.TrimSpace(payload.ReplyModel)
	if replyModel == "" {
		replyModel = payload.Model
	}
	replyResID := int(payload.ReplyResID)
	if replyResID <= 0 {
		replyResID = payload.ResID
	}
	replyChatID := fmt.Sprintf("%s_%d", replyModel, replyResID)
	hasPrivateReplyTarget := !payload.IsDM && payload.ReplyModel != "" && payload.ReplyResID > 0 &&
		(payload.ReplyModel != payload.Model || int(payload.ReplyResID) != payload.ResID)

	senderNumericID := int(payload.AuthorUserID)
	if senderNumericID <= 0 {
		senderNumericID = payload.AuthorID
	}
	senderID := fmt.Sprintf("%d", senderNumericID)

	sender := bus.SenderInfo{
		Platform:    "odoo",
		PlatformID:  senderID,
		Username:    payload.AuthorName,
		DisplayName: payload.AuthorName,
	}

	peerKind := "group"
	peerID := sourceChatID
	if payload.IsDM || hasPrivateReplyTarget {
		peerKind = "direct"
		peerID = senderID
	}

	peer := bus.Peer{
		Kind: peerKind,
		ID:   peerID,
	}

	content := strings.TrimSpace(payload.Body)

	// Enrich message with record context when coming from a non-channel model
	if payload.Model != "" && payload.Model != "discuss.channel" && payload.ResID > 0 {
		content = fmt.Sprintf(
			"[Odoo Context: %s ID=%d]\n%s",
			payload.Model,
			payload.ResID,
			content,
		)
	}

	// Prepend chatter context: messages posted since last OdooClaw reply,
	// in chronological order. This gives the LLM visibility into what
	// happened between its last intervention and the current message.
	if len(payload.ChatterContext) > 0 {
		var sb strings.Builder
		sb.WriteString("[Chatter history since last OdooClaw reply]\n")
		for _, msg := range payload.ChatterContext {
			sb.WriteString(fmt.Sprintf("[%s] %s: %s\n", msg.Date, msg.Author, msg.Body))
		}
		sb.WriteString("[End of chatter history]\n\n")
		content = sb.String() + content
	}

	// Odoo filters mentions server-side before sending to the webhook.
	// The attachment refs travel as media so the vision pipeline receives the
	// attachment as a medium, not as a text string (NRA-5522).
	mediaPaths := attachmentRefs(payload)
	metadata := map[string]string{
		"model":        payload.Model,
		"res_id":       strconv.Itoa(payload.ResID),
		"reply_model":  replyModel,
		"reply_res_id": strconv.Itoa(replyResID),
	}
	if payload.CompanyID > 0 {
		metadata["company_id"] = strconv.Itoa(payload.CompanyID)
	}
	if len(payload.AllowedCompanyIDs) > 0 {
		if b, err := json.Marshal(payload.AllowedCompanyIDs); err == nil {
			metadata["allowed_company_ids"] = string(b)
		}
	}

	// Store the single-use reply token when the Odoo module generates one.
	// Older modules expose a public /odooclaw/reply endpoint and send no
	// token; those replies are still delivered.
	if payload.ReplyToken != "" {
		c.pendingTokens.Store(replyChatID, payload.ReplyToken)
		slog.Info("Registered Odoo reply token", "chatID", replyChatID, "message_id", payload.MessageID)
	}

	c.HandleMessage(r.Context(), peer, strconv.Itoa(payload.MessageID), senderID, replyChatID, content, mediaPaths, metadata, sender)

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

// OdooSystemWebhookPayload is the JSON body of the system-events webhook
// (POST /webhook/odoo/system). It carries no reply_token — these events do
// not come from a chat.
type OdooSystemWebhookPayload struct {
	Event   string   `json:"event"`
	Keys    []string `json:"keys"`
	Content string   `json:"content"`
}

// serveSystemWebhook handles Odoo system events: modules_changed and
// config_changed invalidate the MCP allowlist cache; modules_md_rebuild
// writes the provided markdown verbatim to <workspace>/memory/MODULES.md.
func (c *OdooChannel) serveSystemWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	// Verify the shared-secret token — same fail-closed contract as the chat webhook.
	token := r.Header.Get("X-OdooClaw-Token")
	if !webhookauth.Authorized(c.config.WebhookToken, token, c.config.WebhookAllowNoToken) {
		if c.config.WebhookToken == "" {
			slog.Error("Rejected Odoo system webhook: no webhook_token configured; set channels.odoo.webhook_token (shared with Odoo's odooclaw.webhook_token) or webhook_allow_no_token=true for local development only", "remote", r.RemoteAddr)
		} else {
			slog.Warn("Rejected Odoo system webhook: invalid token", "remote", r.RemoteAddr)
		}
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var payload OdooSystemWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		slog.Error("Failed to parse Odoo system webhook", "error", err)
		writeSystemError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	switch payload.Event {
	case "modules_changed", "config_changed":
		// config_changed invalidates regardless of keys (the Odoo module only
		// sends it when odooclaw.denied_models changes).
		c.resetAllowlistCache(r.Context())
	case "modules_md_rebuild":
		if strings.TrimSpace(payload.Content) == "" {
			writeSystemError(w, http.StatusBadRequest, "missing content")
			return
		}
		if err := writeModulesMD(c.workspace, payload.Content); err != nil {
			slog.Error("Failed to write MODULES.md", "error", err)
			writeSystemError(w, http.StatusInternalServerError, "failed to write MODULES.md")
			return
		}
	default:
		writeSystemError(w, http.StatusBadRequest, "unknown event")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

// resetAllowlistCache invalidates the MCP odoo-mcp allowlist cache via the
// injected resetter. When no resetter is wired (MCP unavailable), the
// TTL-60s cache remains as the degradation fallback and the request still
// succeeds — events are fire-and-forget.
func (c *OdooChannel) resetAllowlistCache(ctx context.Context) {
	if c.allowlistResetter == nil {
		slog.Warn("Odoo system webhook: no allowlist cache resetter wired; relying on 60s TTL")
		return
	}
	resetCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.allowlistResetter(resetCtx); err != nil {
		slog.Warn("Odoo system webhook: allowlist cache reset failed; relying on 60s TTL", "error", err)
	}
}

// writeModulesMD writes content verbatim (no merge, no append, no LLM) to
// <workspace>/memory/MODULES.md, creating the directory as needed.
func writeModulesMD(workspace, content string) error {
	dir := filepath.Join(workspace, "memory")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "MODULES.md"), []byte(content), 0o644)
}

// writeSystemError writes a JSON error body.
func writeSystemError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write([]byte(fmt.Sprintf(`{"error":%q}`, message)))
}
