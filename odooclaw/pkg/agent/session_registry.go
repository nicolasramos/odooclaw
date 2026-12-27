// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"path/filepath"
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// OpenSessionRegistry opens (creating if needed) the inspectable session
// registry stored alongside the session JSON files.
func OpenSessionRegistry(workspace string) (*session.Registry, error) {
	return session.OpenRegistry(filepath.Join(workspace, "sessions", "sessions.sqlite"))
}

// touchSessionRegistry records the arrival of a message in the session
// registry (NRA-6014): the session identity is user + workspace + document,
// so the same topic resumed from another channel lands on the same record.
// The channel and the last message always follow the latest message.
//
// It returns the session id and the document it worked on, so the caller can
// carry them into the turn metadata and tools (artifacts, notably) can file
// what they produce under the right session. An empty id means there is no
// session to name — no identity, or a registry that is not wired — and the
// caller must treat that as "unknown", never as a value to invent.
//
// Failures are logged, never propagated: the registry is an index over the
// conversation, and a broken index must not break message processing.
func touchSessionRegistry(agent *AgentInstance, opts processOptions) (sessionID, document string) {
	if agent == nil || agent.Registry == nil {
		return "", ""
	}
	user := strings.TrimSpace(opts.SenderID)
	if user == "" {
		// No identity to own the session (heartbeat, cron): nothing to index.
		return "", ""
	}
	document = session.ExtractDocument(opts.UserMessage)

	// Per-turn overrides (NRA-6794 D5): voice calls file everything under
	// "call:<id>" so one call is one registry record, whatever the user said.
	subject := opts.SessionKey
	if document != "" {
		subject = document
	}
	if opts.Metadata != nil {
		if d := strings.TrimSpace(opts.Metadata["session_document"]); d != "" {
			document = d
		}
		if s := strings.TrimSpace(opts.Metadata["session_subject"]); s != "" {
			subject = s
		}
	}
	rec, err := agent.Registry.ResolveOrCreate(user, agent.Workspace, opts.Channel, document, subject)
	if err != nil {
		logger.WarnCF("agent", "session registry resolve failed", map[string]any{
			"session": opts.SessionKey,
			"error":   err.Error(),
		})
		return "", document
	}
	if err := agent.Registry.Touch(rec.ID, session.TouchUpdate{
		Channel:     opts.Channel,
		LastMessage: firstLine(opts.UserMessage),
		Document:    document,
		Subject:     subject,
		SessionKey:  opts.SessionKey,
	}); err != nil {
		logger.WarnCF("agent", "session registry touch failed", map[string]any{
			"session": opts.SessionKey,
			"error":   err.Error(),
		})
	}
	return rec.ID, document
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}
