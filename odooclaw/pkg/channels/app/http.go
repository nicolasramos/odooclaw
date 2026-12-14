package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/logger"
)

// maxBodyBytes is the per-request body limit (§5.1).
const maxBodyBytes = 64 * 1024

// errBody is the uniform error envelope.
type errBody struct {
	Error errDetail `json:"error"`
}

type errDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Stable error codes (§5.1). The set is part of the public API contract:
// clients match on these strings, so a code is never removed just because no
// current path emits it.
const (
	codeUnauthorized    = "unauthorized"
	codeTokenExpired    = "token_expired"
	// codeTokenRevoked: the token's jti is on the revocation list
	// (NRA-6107 security triage). The client must renegotiate a token.
	codeTokenRevoked = "token_revoked"
	// codeRateLimited: the token subject exhausted its per-minute budget
	// (NRA-6107 security triage). The client backs off and retries.
	codeRateLimited    = "rate_limited"
	codeInvalidRequest = "invalid_request"
	codeSessionNotFound = "session_not_found"
	// codeNotResumable is reserved. §4.3 once implied a session could be
	// non-resumable; that contradiction is resolved by the channel always
	// deriving a per-session key (Channel.sessionKeyFor), so every session is
	// resumable from its first turn. The code stays in the contract for a
	// future non-resumable state and is deliberately not emitted today.
	codeNotResumable     = "session_not_resumable"
	codeTurnInProgress   = "turn_in_progress"
	codeDuplicateMessage = "duplicate_message"
	codeTurnTimeout      = "turn_timeout"
	codeTurnFailed       = "turn_failed"
	codeJobLimit         = "job_limit"
	codeArtifactsNotSupp = "artifacts_not_supported"
	codeArtSourceUnavail = "artifact_source_unavailable"
	codeArtSourceUnconf  = "artifact_source_unconfigured"
	codeInternal         = "internal"
)

// writeError sends the uniform error envelope with no-store.
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errBody{Error: errDetail{Code: code, Message: message}})
}

// writeJSON sends a JSON body with no-store.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// route dispatches the /app/ subtree after the body limit is applied.
func (c *Channel) route(w http.ResponseWriter, r *http.Request) {
	// Strip the mount prefix so routes are relative to /app/.
	path := strings.TrimPrefix(r.URL.Path, "/app")
	if path == "" {
		path = "/"
	}

	// Authenticate every route (§5.1): Bearer token, default-deny.
	// authenticate also enforces the revocation list (NRA-6107 security
	// triage): a revoked jti is rejected with 401 token_revoked here.
	claims, err := c.authenticate(w, r)
	if err != nil {
		return
	}

	// Per-token rate limit (NRA-6107 security triage): keyed by subject so
	// re-minting a token never resets the budget. Exceeding it answers
	// 429 rate_limited before any work is done.
	if !c.limiter.allow(claims.Subject, time.Now()) {
		logger.WarnCF("channels.app", "app rate limit exceeded", map[string]any{
			"sub":   claims.Subject,
			"jti":   jtiPrefix(claims.ID),
			"path":  r.URL.Path,
			"limit": c.limiter.limit,
		})
		writeError(w, http.StatusTooManyRequests, codeRateLimited, "rate_limited")
		return
	}

	// Log the request (never the token): method, path, sub, jti prefix.
	logger.InfoCF("channels.app", "app request", map[string]any{
		"method": r.Method,
		"path":   r.URL.Path,
		"sub":    claims.Subject,
		"jti":    jtiPrefix(claims.ID),
	})

	switch {
	case path == "/sessions" && r.Method == http.MethodGet:
		c.handleListSessions(w, r, claims)
	case path == "/sessions" && r.Method == http.MethodPost:
		c.handleCreateSession(w, r, claims)
	case path == "/sessions":
		// The route exists, the method does not (§5.1: 405 with Allow).
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
	case strings.HasPrefix(path, "/sessions/"):
		c.handleSessionSubroutes(w, r, claims, strings.TrimPrefix(path, "/sessions/"))
	default:
		writeError(w, http.StatusNotFound, codeInvalidRequest, "not found")
	}
}

// bodyTooLarge reports whether a decode failed because the 64 KiB body limit
// was hit (§5.1: 413 invalid_request). errors.As, not a direct assertion:
// json.Decoder wraps the MaxBytesError, so a bare type assertion misses it.
func bodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// authenticate extracts and verifies the Bearer token. On failure it
// writes the 401 (or 401 token_expired) and returns the error.
func (c *Channel) authenticate(w http.ResponseWriter, r *http.Request) (*tokenClaims, error) {
	header := r.Header.Get("Authorization")
	if header == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "unauthorized")
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "missing Authorization header"}
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "unauthorized")
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "malformed Authorization header"}
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, prefix))

	claims, err := VerifyToken(token, c.cfg.TokenSecret, c.cfg.PublicURL, time.Now())
	if err != nil {
		verr, ok := err.(*VerifyError)
		if ok && verr.Code == ErrCodeExpired {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, codeTokenExpired, "token_expired")
		} else {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, codeUnauthorized, "unauthorized")
		}
		return nil, err
	}

	// Revocation list (NRA-6107 security triage): tokens are stateless, so
	// without this a leaked token stays valid until it expires. The list
	// lives in the session registry's SQLite (same file, same handle — the
	// channel never opens a second one). Checked AFTER signature verification:
	// probing which jtis are revoked must not be possible with a forged token.
	if reg := c.reader.Registry(); reg != nil {
		revoked, rerr := reg.IsTokenRevoked(claims.ID, time.Now())
		if rerr != nil {
			// Best-effort: a registry failure degrades to the pre-revocation
			// behaviour (the token TTL is <= 900 s, so the exposure window is
			// bounded) instead of bricking the channel.
			logger.WarnCF("channels.app", "token revocation check failed", map[string]any{
				"sub":   claims.Subject,
				"jti":   jtiPrefix(claims.ID),
				"error": rerr.Error(),
			})
		} else if revoked {
			logger.WarnCF("channels.app", "revoked token rejected", map[string]any{
				"sub": claims.Subject,
				"jti": jtiPrefix(claims.ID),
			})
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, codeTokenRevoked, "token_revoked")
			return nil, &VerifyError{Code: ErrCodeRevoked, Msg: "token revoked"}
		}
	} else if c.reader != nil {
		// No registry wired: revocation cannot be enforced. Warn once (not
		// per request) and serve: the channel degrades to its documented
		// nil-registry behaviour instead of rejecting every token.
		c.warnNoRevocation()
	}

	return claims, nil
}

// jtiPrefix returns the first 8 chars of the jti for log correlation.
func jtiPrefix(jti string) string {
	if len(jti) > 8 {
		return jti[:8]
	}
	return jti
}
