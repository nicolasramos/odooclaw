package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// tokenPrefix pins the token format: every app token starts with "v1.".
const tokenPrefix = "v1"

// maxTokenTTLSeconds is the hard ceiling for a token lifetime. The issuer
// (the Odoo module) must not mint longer-lived tokens; the gateway rejects
// any token claiming more.
const maxTokenTTLSeconds = 900

// iatSkewSeconds tolerates small clock drift between Odoo and the gateway.
const iatSkewSeconds = 60

// tokenClaims is the signed payload. `sub` is the res.users.id of Odoo in
// decimal — the same value the Odoo channel puts in SenderID — because that
// is what the session registry keys the session on.
type tokenClaims struct {
	Version  int    `json:"v"`
	Subject  string `json:"sub"`
	Issued   int64  `json:"iat"`
	Expiry   int64  `json:"exp"`
	ID       string `json:"jti"`
	Audience string `json:"aud,omitempty"`
	DB       string `json:"db,omitempty"`
}

// VerifyError classifies why a token was rejected. The HTTP layer maps
// code token_expired to 401 token_expired (the client may renegotiate) and
// any other code to 401 unauthorized.
type VerifyError struct {
	Code string
	Msg  string
}

func (e *VerifyError) Error() string { return e.Msg }

// Error codes carried by VerifyError.
const (
	ErrCodeInvalid   = "invalid_token"
	ErrCodeExpired   = "token_expired"
	ErrCodeWrongAud  = "wrong_audience"
	ErrCodeBadClaims = "bad_claims"
	// ErrCodeRevoked: the token's jti is on the revocation list (NRA-6107
	// security triage). Emitted by the channel's authentication path, which
	// consults the list right after VerifyToken — VerifyToken itself stays
	// stateless and pure so existing callers and tests keep working.
	ErrCodeRevoked = "token_revoked"
)

// VerifyToken parses and verifies a stateless app token.
//
// Format: "v1." + b64url(payload_json) + "." + b64url(HMAC-SHA256(secret, "v1." + b64url(payload_json)))
// with b64url being RFC 4648 §5 without padding. Signature comparison is
// constant-time (hmac.Equal), never ==. The token is never logged.
func VerifyToken(token, secret, publicURL string, now time.Time) (*tokenClaims, error) {
	if secret == "" {
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "token secret not configured"}
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != tokenPrefix {
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "malformed token"}
	}
	payloadB64, sigB64 := parts[1], parts[2]

	payload, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "invalid token payload encoding"}
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "invalid token signature encoding"}
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tokenPrefix + "." + payloadB64))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "invalid token signature"}
	}

	var claims tokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, &VerifyError{Code: ErrCodeInvalid, Msg: "invalid token claims"}
	}

	if claims.Version != 1 {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "unsupported token version"}
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "token subject is empty"}
	}
	// sub must be a decimal user id: the session registry keys on it.
	if _, err := strconv.ParseInt(claims.Subject, 10, 64); err != nil {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "token subject is not a user id"}
	}
	if strings.TrimSpace(claims.ID) == "" {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "token jti is empty"}
	}
	if claims.Expiry <= 0 {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "token expiry is missing"}
	}
	if claims.Issued > now.Unix()+iatSkewSeconds {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "token issued in the future"}
	}
	if claims.Expiry <= now.Unix() {
		return nil, &VerifyError{Code: ErrCodeExpired, Msg: "token expired"}
	}
	// The ceiling is checked only on a still-valid token: an expired token
	// is `token_expired` (the client may renegotiate), never a claim error.
	if claims.Expiry-claims.Issued > maxTokenTTLSeconds {
		return nil, &VerifyError{Code: ErrCodeBadClaims, Msg: "token lifetime exceeds the ceiling"}
	}
	// aud, when present, must be the configured public URL. A token from
	// another client (different gateway, different public URL) does not
	// verify here: that is the per-client isolation.
	if publicURL != "" && claims.Audience != publicURL {
		return nil, &VerifyError{Code: ErrCodeWrongAud, Msg: "token audience mismatch"}
	}
	return &claims, nil
}

// SignToken mints a stateless app token. Production tokens are minted by
// the Odoo module with the same secret and format (the vector in the spec
// is shared between both implementations); this helper exists so tests can
// build a token without hand-crafting the payload.
func SignToken(secret string, claims tokenClaims, now time.Time) (string, error) {
	if secret == "" {
		return "", fmt.Errorf("app token secret not configured")
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tokenPrefix + "." + payloadB64))
	return tokenPrefix + "." + payloadB64 + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}
