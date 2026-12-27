package voice

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Call tokens follow the format of the /app/ channel (NRA-6107, PR #159):
//
//	v1.<b64url(payload JSON)>.<b64url(HMAC-SHA256(secret, "v1."+b64url(payload))>>
//
// Odoo (mail_bot_odooclaw) issues the token for the logged-in user; the
// gateway verifies it as the first WebSocket control message. The format is
// re-implemented here rather than imported because the /app/ channel lives
// on an unmerged branch; the two must stay byte-compatible.
const (
	tokenVersion   = "v1"
	MaxTokenTTL    = 15 * time.Minute // hard cap on any issued token
	minSecretBytes = 32               // HMAC-SHA256 shared secret length floor
	iatSkewSeconds = 60               // tolerate small clock skew on iat
)

// TokenClaims is the payload of a v1 call token.
type TokenClaims struct {
	V   int    `json:"v"`
	Sub string `json:"sub"` // Odoo res.users.id
	Iat int64  `json:"iat"`
	Exp int64  `json:"exp"`
	Jti string `json:"jti"`
	Aud string `json:"aud,omitempty"` // gateway public URL
	Db  int    `json:"db,omitempty"`  // Odoo database id (informational)
}

// Verification error codes (mirrors the /app/ channel semantics).
const (
	ErrCodeInvalidToken  = "invalid_token"
	ErrCodeTokenExpired  = "token_expired"
	ErrCodeWrongAudience = "wrong_audience"
	ErrCodeBadClaims     = "bad_claims"
)

// VerifyError carries a machine-readable code so the client event can name
// the failure without leaking token material.
type VerifyError struct {
	Code    string
	Message string
}

func (e *VerifyError) Error() string { return e.Code + ": " + e.Message }

func verifyErr(code, format string, args ...any) *VerifyError {
	return &VerifyError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func b64url(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func unb64url(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(s)
}

func mac(secret []byte, payloadB64 string) []byte {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(tokenVersion + "." + payloadB64))
	return h.Sum(nil)
}

// IssueToken mints a v1 call token. ttl is clamped to MaxTokenTTL. It is used
// by tests and by operational tooling; production tokens are issued by Odoo.
func IssueToken(secret, sub, aud string, ttl time.Duration, now time.Time) (string, *TokenClaims, error) {
	if len(secret) < minSecretBytes {
		return "", nil, fmt.Errorf("token secret must be at least %d bytes", minSecretBytes)
	}
	if strings.TrimSpace(sub) == "" {
		return "", nil, errors.New("token sub (user id) is required")
	}
	if ttl <= 0 || ttl > MaxTokenTTL {
		ttl = MaxTokenTTL
	}
	jti := make([]byte, 8)
	if _, err := rand.Read(jti); err != nil {
		return "", nil, fmt.Errorf("token jti: %w", err)
	}
	claims := &TokenClaims{
		V:   1,
		Sub: sub,
		Iat: now.Unix(),
		Exp: now.Add(ttl).Unix(),
		Jti: b64url(jti),
		Aud: aud,
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", nil, fmt.Errorf("token payload: %w", err)
	}
	payloadB64 := b64url(payload)
	sig := b64url(mac([]byte(secret), payloadB64))
	return tokenVersion + "." + payloadB64 + "." + sig, claims, nil
}

// VerifyToken checks a v1 token against the shared secret and the gateway
// public URL (the expected audience). It is fail-closed: anything malformed,
// expired, mis-audience'd or tampered with returns a *VerifyError.
func VerifyToken(token, secret, publicURL string, now time.Time) (*TokenClaims, *VerifyError) {
	if len(secret) < minSecretBytes {
		return nil, verifyErr(ErrCodeBadClaims, "gateway token secret too short")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != tokenVersion {
		return nil, verifyErr(ErrCodeInvalidToken, "malformed token")
	}
	payloadB64, sigB64 := parts[1], parts[2]
	wantSig, err := unb64url(sigB64)
	if err != nil {
		return nil, verifyErr(ErrCodeInvalidToken, "malformed signature")
	}
	gotSig := mac([]byte(secret), payloadB64)
	if subtle.ConstantTimeCompare(gotSig, wantSig) != 1 {
		return nil, verifyErr(ErrCodeInvalidToken, "signature mismatch")
	}
	payload, err := unb64url(payloadB64)
	if err != nil {
		return nil, verifyErr(ErrCodeInvalidToken, "malformed payload")
	}
	var claims TokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, verifyErr(ErrCodeBadClaims, "payload not valid JSON")
	}
	if claims.V != 1 {
		return nil, verifyErr(ErrCodeBadClaims, "unsupported token version")
	}
	if strings.TrimSpace(claims.Sub) == "" {
		return nil, verifyErr(ErrCodeBadClaims, "missing sub")
	}
	if claims.Jti == "" {
		return nil, verifyErr(ErrCodeBadClaims, "missing jti")
	}
	if claims.Exp <= claims.Iat {
		return nil, verifyErr(ErrCodeBadClaims, "exp must be after iat")
	}
	if now.Unix() > claims.Exp {
		return nil, verifyErr(ErrCodeTokenExpired, "token expired")
	}
	if claims.Iat > now.Unix()+iatSkewSeconds {
		return nil, verifyErr(ErrCodeBadClaims, "iat too far in the future")
	}
	if claims.Exp-claims.Iat > int64(MaxTokenTTL.Seconds()) {
		return nil, verifyErr(ErrCodeBadClaims, "ttl exceeds maximum")
	}
	if claims.Aud != "" {
		if publicURL == "" {
			return nil, verifyErr(ErrCodeBadClaims, "gateway public URL not configured")
		}
		if !strings.EqualFold(strings.TrimRight(claims.Aud, "/"), strings.TrimRight(publicURL, "/")) {
			return nil, verifyErr(ErrCodeWrongAudience, "token audience does not match this gateway")
		}
	}
	// Sanity: db, when present, must be a positive integer.
	if claims.Db < 0 {
		return nil, verifyErr(ErrCodeBadClaims, "invalid db")
	}
	return &claims, nil
}

// SubInt parses the token sub (an Odoo res.users.id) as an integer.
func SubInt(sub string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(sub))
}
