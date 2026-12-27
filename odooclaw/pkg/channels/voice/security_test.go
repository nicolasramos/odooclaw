package voice

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"
)

// twilioSign mirrors the documented Twilio webhook signature algorithm:
// base64(HMAC-SHA1(authToken, url + concat(sorted key+value))).
func twilioSign(token, requestURL string, params url.Values) string {
	var b strings.Builder
	b.WriteString(requestURL)
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	// simple insertion sort keeps the test independent of sort.Slice stability
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	for _, k := range keys {
		for _, v := range params[k] {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	m := hmac.New(sha1.New, []byte(token))
	m.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func TestVerifyTwilioSignatureValid(t *testing.T) {
	token := "authTokenSecret123"
	requestURL := "https://bot.example.com/voice/incoming"
	params := url.Values{}
	params.Set("CallSid", "CS1234567890")
	params.Set("From", "+34600111222")
	params.Set("To", "+34900111111")
	params.Set("Direction", "inbound")

	sig := twilioSign(token, requestURL, params)
	if !VerifyTwilioSignature(token, sig, requestURL, params) {
		t.Fatal("valid signature rejected")
	}
}

func TestVerifyTwilioSignatureRejectsWrongToken(t *testing.T) {
	requestURL := "https://bot.example.com/voice/incoming"
	params := url.Values{}
	params.Set("CallSid", "CS1")
	sig := twilioSign("rightToken", requestURL, params)
	if VerifyTwilioSignature("wrongToken", sig, requestURL, params) {
		t.Fatal("signature accepted with the wrong auth token")
	}
}

func TestVerifyTwilioSignatureRejectsTamperedParams(t *testing.T) {
	token := "tok"
	requestURL := "https://bot.example.com/voice/incoming"
	params := url.Values{}
	params.Set("From", "+34600111222")
	sig := twilioSign(token, requestURL, params)

	tampered := url.Values{}
	tampered.Set("From", "+346999999999") // swapped caller
	if VerifyTwilioSignature(token, sig, requestURL, tampered) {
		t.Fatal("signature accepted after param tampering")
	}
}

func TestVerifyTwilioSignatureRejectsEmpty(t *testing.T) {
	params := url.Values{"From": []string{"+34600111222"}}
	if VerifyTwilioSignature("tok", "", "https://x/voice/incoming", params) {
		t.Fatal("empty signature accepted")
	}
	if VerifyTwilioSignature("", "anything", "https://x/voice/incoming", params) {
		t.Fatal("signature accepted with no configured auth token")
	}
}

func TestStreamTokenIssueAndVerify(t *testing.T) {
	secret := "wssSecret"
	now := time.Now()
	token := IssueStreamToken(secret, "CS999", 5*time.Minute, now)

	callSID, ok := VerifyStreamToken(secret, token, now.Add(10*time.Second))
	if !ok || callSID != "CS999" {
		t.Fatalf("VerifyStreamToken = (%q, %v), want (CS999, true)", callSID, ok)
	}
}

func TestStreamTokenRejectsExpiry(t *testing.T) {
	secret := "wssSecret"
	now := time.Now()
	token := IssueStreamToken(secret, "CS999", time.Minute, now)

	if _, ok := VerifyStreamToken(secret, token, now.Add(2*time.Minute)); ok {
		t.Fatal("expired stream token accepted")
	}
}

func TestStreamTokenRejectsWrongSecret(t *testing.T) {
	now := time.Now()
	token := IssueStreamToken("secretA", "CS999", time.Minute, now)
	if _, ok := VerifyStreamToken("secretB", token, now); ok {
		t.Fatal("stream token accepted with the wrong secret")
	}
}

func TestStreamTokenRejectsTamperedCallSID(t *testing.T) {
	secret := "wssSecret"
	now := time.Now()
	token := IssueStreamToken(secret, "CS999", time.Minute, now)

	// Flip a character of the signature part; verification must fail.
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		t.Fatalf("token format unexpected: %q", token)
	}
	bad := parts[0] + "." + strings.Repeat("0", len(parts[1]))
	if _, ok := VerifyStreamToken(secret, bad, now); ok {
		t.Fatal("tampered stream token accepted")
	}
}

func TestNormalizeNumber(t *testing.T) {
	cases := []struct{ in, want string }{
		{"+34 600 111 222", "+34600111222"},
		{"+34-600-111-222", "+34600111222"},
		{"(0034) 600 111 222", "+34600111222"},
		{"34600111222", "+34600111222"},
		{"+34600111222", "+34600111222"},
		{"  +34600111222 ", "+34600111222"},
	}
	for _, tc := range cases {
		if got := NormalizeNumber(tc.in); got != tc.want {
			t.Errorf("NormalizeNumber(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestNumberAllowedFailClosed is acceptance criterion 28: an empty allowlist
// denies every number (voice is public ingress — the opposite of chat channels).
func TestNumberAllowedFailClosed(t *testing.T) {
	if NumberAllowed(nil, "+34600111222") {
		t.Fatal("empty allowlist allowed a number")
	}
	if NumberAllowed([]string{}, "+34600111222") {
		t.Fatal("empty allowlist allowed a number")
	}
}

func TestNumberAllowedMatches(t *testing.T) {
	allow := []string{"+34600111222", "+34900222333"}
	if !NumberAllowed(allow, "+34 600 111 222") {
		t.Fatal("listed number (with formatting) not allowed")
	}
	if !NumberAllowed(allow, "34600111222") {
		t.Fatal("listed number without + not allowed")
	}
	if NumberAllowed(allow, "+34699888777") {
		t.Fatal("unlisted number allowed")
	}
}
