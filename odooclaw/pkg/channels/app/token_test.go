package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// The shared vector from the spec (§6.2): the Go implementation must
// reproduce the exact mac_hex the Python side computes, or the two sides
// diverge and no token ever verifies.
const (
	sharedSecret = "test-secret-please-change-0123456789"
	sharedMACHex = "29bfad626e75f38110b30f86ebbfbae849aad06254b9e525dc0f6c8572af4879"
)

func TestVerifyToken_SharedVector(t *testing.T) {
	// The §6.2 payload, compact JSON with the exact key order.
	payload := `{"v":1,"sub":"7","iat":1765200000,"exp":1765200900,"jti":"a1b2c3d4","aud":"https://gw.example.test","db":"demo"}`
	payloadB64 := base64.RawURLEncoding.EncodeToString([]byte(payload))

	// Recompute the MAC over "v1." + payload and compare with the vector.
	mac := hmac.New(sha256.New, []byte(sharedSecret))
	mac.Write([]byte("v1." + payloadB64))
	got := hex.EncodeToString(mac.Sum(nil))
	if got != sharedMACHex {
		t.Fatalf("shared vector mismatch:\n got %s\nwant %s", got, sharedMACHex)
	}

	// The token built from the vector must verify.
	token := "v1." + payloadB64 + "." + base64.RawURLEncoding.EncodeToString(mustDecodeHex(t, sharedMACHex))
	claims, err := VerifyToken(token, sharedSecret, "https://gw.example.test", time.Unix(1765200000, 0))
	if err != nil {
		t.Fatalf("valid shared token rejected: %v", err)
	}
	if claims.Subject != "7" {
		t.Fatalf("sub = %q, want 7", claims.Subject)
	}
	if claims.DB != "demo" {
		t.Fatalf("db = %q, want demo", claims.DB)
	}
}

// The Python side of the vector uses json.dumps(separators=(',',':'));
// verify our own marshalling of the same claims produces identical bytes.
func TestSignToken_BytesMatchVector(t *testing.T) {
	claims := tokenClaims{
		Version: 1, Subject: "7",
		Issued: 1765200000, Expiry: 1765200900, ID: "a1b2c3d4",
		Audience: "https://gw.example.test", DB: "demo",
	}
	token, err := SignToken(sharedSecret, claims, time.Unix(claims.Issued, 0))
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token must have 3 parts, got %d", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	want := `{"v":1,"sub":"7","iat":1765200000,"exp":1765200900,"jti":"a1b2c3d4","aud":"https://gw.example.test","db":"demo"}`
	if string(payload) != want {
		t.Fatalf("payload bytes differ:\n got %s\nwant %s", payload, want)
	}
	// And the signature must equal the vector.
	mac := hmac.New(sha256.New, []byte(sharedSecret))
	mac.Write([]byte("v1." + parts[1]))
	if hex.EncodeToString(mac.Sum(nil)) != sharedMACHex {
		t.Fatal("SignToken signature does not match the shared vector")
	}
}

func TestVerifyToken_Expired(t *testing.T) {
	token := signFor(t, tokenClaims{
		Version: 1, Subject: "7",
		Issued: 1765200000, Expiry: 1765200900, ID: "jti-1",
	}, "https://gw.example.test")

	_, err := VerifyToken(token, sharedSecret, "https://gw.example.test", time.Unix(1765200901, 0))
	if err == nil {
		t.Fatal("expired token accepted")
	}
	verr, ok := err.(*VerifyError)
	if !ok || verr.Code != ErrCodeExpired {
		t.Fatalf("want token_expired, got %v", err)
	}
}

func TestVerifyToken_BadSignature(t *testing.T) {
	token := signFor(t, tokenClaims{
		Version: 1, Subject: "7",
		Issued: 1765200000, Expiry: 1765200900, ID: "jti-1",
	}, "https://gw.example.test")

	// Payload altered: the signature no longer covers it.
	parts := strings.Split(token, ".")
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"sub":"999"}`)) + "." + parts[2]
	if _, err := VerifyToken(tampered, sharedSecret, "https://gw.example.test", time.Unix(1765200000, 0)); err == nil {
		t.Fatal("tampered payload accepted")
	}

	// Same token, another client's secret: must not verify.
	wrongSecret := strings.Replace(sharedSecret, "test", "xtst", 1)
	if _, err := VerifyToken(token, wrongSecret, "https://gw.example.test", time.Unix(1765200000, 0)); err == nil {
		t.Fatal("token from another secret accepted")
	}
}

func TestVerifyToken_WrongAudience(t *testing.T) {
	// Token minted with an audience belonging to ANOTHER client.
	token := signFor(t, tokenClaims{
		Version: 1, Subject: "7",
		Issued: 1765200000, Expiry: 1765200900, ID: "jti-1",
		Audience: "https://other-client.example.test",
	}, "")

	_, err := VerifyToken(token, sharedSecret, "https://gw.example.test", time.Unix(1765200000, 0))
	if err == nil {
		t.Fatal("token from another audience accepted")
	}
	verr, ok := err.(*VerifyError)
	if !ok || verr.Code != ErrCodeWrongAud {
		t.Fatalf("want wrong_audience, got %v", err)
	}
}

func TestVerifyToken_Malformed(t *testing.T) {
	now := time.Unix(1765200000, 0)
	cases := []struct {
		name  string
		token string
	}{
		{"wrong prefix", "v2.abc.def"},
		{"too few parts", "v1.abc"},
		{"too many parts", "v1.abc.def.ghi"},
		{"invalid base64 payload", "v1.!!!.AAA"},
		{"invalid base64 signature", "v1.AAAA.!!!"},
		{"invalid json", "v1." + base64.RawURLEncoding.EncodeToString([]byte("{not json")) + ".AAA"},
		{"empty sub", signFor(t, tokenClaims{Version: 1, Subject: "", Issued: 1765200000, Expiry: 1765200900, ID: "j"}, "")},
		{"non-numeric sub", signFor(t, tokenClaims{Version: 1, Subject: "abc", Issued: 1765200000, Expiry: 1765200900, ID: "j"}, "")},
		{"empty jti", signFor(t, tokenClaims{Version: 1, Subject: "7", Issued: 1765200000, Expiry: 1765200900, ID: ""}, "")},
		{"missing exp", signFor(t, tokenClaims{Version: 1, Subject: "7", Issued: 1765200000, Expiry: 0, ID: "j"}, "")},
		{"iat in the future", signFor(t, tokenClaims{Version: 1, Subject: "7", Issued: now.Unix() + 120, Expiry: now.Unix() + 900, ID: "j"}, "")},
		{"ttl over ceiling", signFor(t, tokenClaims{Version: 1, Subject: "7", Issued: now.Unix(), Expiry: now.Unix() + 901, ID: "j"}, "")},
		{"wrong version", signFor(t, tokenClaims{Version: 2, Subject: "7", Issued: 1765200000, Expiry: 1765200900, ID: "j"}, "")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := VerifyToken(tc.token, sharedSecret, "", now); err == nil {
				t.Fatalf("malformed token accepted: %q", tc.token)
			}
		})
	}
}

// The signature comparison must be constant-time: hmac.Equal, never ==.
// A one-bit-flipped signature must be rejected; the use of hmac.Equal is
// pinned by inspection in review.
func TestVerifyToken_ConstantTimeCompare(t *testing.T) {
	token := signFor(t, tokenClaims{
		Version: 1, Subject: "7",
		Issued: 1765200000, Expiry: 1765200900, ID: "jti-1",
	}, "https://gw.example.test")

	parts := strings.Split(token, ".")
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	sig[0] ^= 0x01
	flipped := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	if _, err := VerifyToken(flipped, sharedSecret, "https://gw.example.test", time.Unix(1765200000, 0)); err == nil {
		t.Fatal("one-bit-flipped signature accepted")
	}
}

// signFor builds a token for the given claims with the shared secret.
func signFor(t *testing.T, claims tokenClaims, aud string) string {
	t.Helper()
	if aud != "" {
		claims.Audience = aud
	}
	token, err := SignToken(sharedSecret, claims, time.Unix(claims.Issued, 0))
	if err != nil {
		t.Fatalf("SignToken: %v", err)
	}
	return token
}

func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("decode mac hex: %v", err)
	}
	return b
}
