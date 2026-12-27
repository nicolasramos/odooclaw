package voice

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// VerifyTwilioSignature validates the X-Twilio-Signature header of an inbound
// webhook (spec D6: a webhook without a valid signature is rejected — the call
// is not answered and no record is created).
//
// Algorithm (Twilio public docs): base64(HMAC-SHA1(authToken, url + concat of
// sorted key+value pairs)). An empty configured token never verifies: the
// endpoint is fail-closed, mirroring pkg/webhookauth.
func VerifyTwilioSignature(authToken, signature, requestURL string, params url.Values) bool {
	if authToken == "" || signature == "" {
		return false
	}
	expected := computeTwilioSignature(authToken, requestURL, params)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(signature)) == 1
}

func computeTwilioSignature(authToken, requestURL string, params url.Values) string {
	var b strings.Builder
	b.WriteString(requestURL)
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range params[k] {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	m := hmac.New(sha1.New, []byte(authToken))
	m.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// IssueStreamToken mints the ephemeral token carried in the WSS URL (spec D6:
// the WebSocket rejects connections without the token). Format:
// base64url(callSID).expiryUnix.hexHMAC — the HMAC-SHA256 binds the call SID
// and the expiry to the channel secret, so neither can be tampered with.
func IssueStreamToken(secret, callSID string, ttl time.Duration, now time.Time) string {
	if secret == "" || callSID == "" || strings.ContainsAny(callSID, ".") {
		return ""
	}
	expiry := now.Add(ttl).Unix()
	payload := callSID + "." + strconv.FormatInt(expiry, 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(callSID)) +
		"." + strconv.FormatInt(expiry, 10) +
		"." + fmt.Sprintf("%x", m.Sum(nil))
}

// VerifyStreamToken validates an ephemeral stream token and returns the bound
// call SID. Expired tokens, wrong secrets and tampered payloads are rejected.
func VerifyStreamToken(secret, token string, now time.Time) (string, bool) {
	if secret == "" || token == "" {
		return "", false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false
	}
	callSIDBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	callSID := string(callSIDBytes)
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", false
	}
	if now.Unix() > expiry {
		return "", false
	}
	payload := callSID + "." + parts[1]
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(payload))
	expected := fmt.Sprintf("%x", m.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(expected), []byte(parts[2])) != 1 {
		return "", false
	}
	return callSID, true
}

// NormalizeNumber canonicalises a phone number for allowlist comparison:
// keeps digits only, maps a "00" international prefix to "+", and always
// prefixes "+". It is a comparison key, not a full E.164 validator.
func NormalizeNumber(raw string) string {
	s := strings.TrimSpace(raw)
	plus := strings.HasPrefix(s, "+")
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if digits == "" {
		return ""
	}
	if !plus && strings.HasPrefix(digits, "00") {
		digits = digits[2:]
	}
	return "+" + digits
}

// NumberAllowed reports whether a caller number is in the allowlist.
//
// Fail-closed by design (spec D6 / acceptance criterion 28): an EMPTY allowlist
// denies every number. This is the opposite of chat channels (where empty
// means "everyone") because a voice endpoint is public ingress.
func NumberAllowed(allowList []string, number string) bool {
	if len(allowList) == 0 {
		return false
	}
	n := NormalizeNumber(number)
	if n == "" {
		return false
	}
	for _, allowed := range allowList {
		if NormalizeNumber(allowed) == n {
			return true
		}
	}
	return false
}
