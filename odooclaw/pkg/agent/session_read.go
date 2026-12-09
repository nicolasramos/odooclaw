// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package agent

import (
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// SessionReader gives read-only access to the session registry and the
// conversation history of the default agent (NRA-6107). The app channel
// consumes it instead of opening the SQLite registry a second time: the
// agent already owns the only handle, and a second open would risk
// SQLITE_BUSY under load.
type SessionReader interface {
	// Registry returns the inspectable session registry (nil when the
	// feature is not wired).
	Registry() *session.Registry
	// Workspace returns the agent workspace the registry is keyed on.
	Workspace() string
	// DefaultAgentID returns the id of the default agent, so the app channel
	// can derive a per-session key (agent:<agent>:app:<id>) for records that
	// do not have one yet (§4.3). Empty when no agent is wired.
	DefaultAgentID() string
	// History returns the stored conversation for a session key: only the
	// user and assistant messages with non-empty content, in order. Tool
	// messages (role "tool", tool_calls) are never exposed.
	History(sessionKey string, limit int) []HistoryMessage
}

// HistoryMessage is one transcript entry exposed to external readers.
type HistoryMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// DefaultSessionReader adapts an AgentLoop to SessionReader.
type DefaultSessionReader struct {
	loop *AgentLoop
}

// NewSessionReader builds the reader over the default agent of the loop.
// When the loop has no default agent the reader reports an empty registry
// and empty history rather than panicking.
func NewSessionReader(loop *AgentLoop) *DefaultSessionReader {
	return &DefaultSessionReader{loop: loop}
}

func (r *DefaultSessionReader) Registry() *session.Registry {
	agent := r.defaultAgent()
	if agent == nil {
		return nil
	}
	return agent.Registry
}

func (r *DefaultSessionReader) Workspace() string {
	agent := r.defaultAgent()
	if agent == nil {
		return ""
	}
	return agent.Workspace
}

func (r *DefaultSessionReader) DefaultAgentID() string {
	agent := r.defaultAgent()
	if agent == nil {
		return ""
	}
	return agent.ID
}

func (r *DefaultSessionReader) History(sessionKey string, limit int) []HistoryMessage {
	agent := r.defaultAgent()
	if agent == nil || sessionKey == "" {
		return nil
	}
	msgs := agent.Sessions.GetHistory(sessionKey)
	out := make([]HistoryMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if m.Content == "" {
			continue
		}
		out = append(out, HistoryMessage{Role: m.Role, Content: m.Content})
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (r *DefaultSessionReader) defaultAgent() *AgentInstance {
	if r.loop == nil {
		return nil
	}
	return r.loop.registry.GetDefaultAgent()
}
