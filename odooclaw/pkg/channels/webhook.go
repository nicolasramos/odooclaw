package channels

import (
	"context"
	"net/http"

	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// WebhookHandler is an optional interface for channels that receive messages
// via HTTP webhooks. Manager discovers channels implementing this interface
// and registers them on the shared HTTP server.
type WebhookHandler interface {
	// WebhookPath returns the path to mount this handler on the shared server.
	// Examples: "/webhook/line", "/webhook/wecom"
	WebhookPath() string
	http.Handler // ServeHTTP(w http.ResponseWriter, r *http.Request)
}

// WebhookExtraPaths is an optional interface for channels that serve
// additional webhook paths alongside WebhookPath(). Manager registers each
// returned path with the same handler.
type WebhookExtraPaths interface {
	WebhookExtraPaths() []string
}

// AllowlistCacheResetter is an optional interface for channels that can
// invalidate an external allowlist cache (e.g. the MCP odoo-mcp server's
// in-process policy cache) on system events. The agent loop wires the
// callback after MCP initialization.
type AllowlistCacheResetter interface {
	SetAllowlistCacheResetter(fn func(ctx context.Context) error)
}

// HealthChecker is an optional interface for channels that expose
// a health check endpoint on the shared HTTP server.
type HealthChecker interface {
	HealthPath() string
	HealthHandler(w http.ResponseWriter, r *http.Request)
}

// SessionHistoryReader returns the stored conversation for a session key.
// *session.SessionManager satisfies it; the agent loop injects its own handle
// so a channel never re-reads the session JSON files from disk (NRA-6602).
type SessionHistoryReader interface {
	GetHistory(sessionKey string) []providers.Message
}

// OdooSessionSource carries the read-only session state a channel serves in
// its sessions API (NRA-6602). Every handle is the agent's own: the channel
// must never open the SQLite registry a second time (SQLITE_BUSY, D7 of the
// spec). A zero value means "not wired" and the routes answer 503.
type OdooSessionSource struct {
	// Registry is the inspectable session registry (nil when not wired).
	Registry *session.Registry
	// History reads the conversation transcript of a session key (nil when
	// not wired; the detail route then returns an empty transcript).
	History SessionHistoryReader
	// Workspace is the agent workspace the registry records are keyed on.
	Workspace string
}

// SessionSourceSetter is an optional interface for channels that serve
// read-only session routes. The agent loop wires the source after startup;
// channels that never receive it keep answering 503 registry_unavailable.
type SessionSourceSetter interface {
	SetSessionSource(src OdooSessionSource)
}
