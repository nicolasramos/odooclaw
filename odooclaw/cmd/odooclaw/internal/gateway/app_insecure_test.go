package gateway

import (
	"strings"
	"testing"
)

// NRA-6107 security triage: when the app channel runs with
// allow_insecure_http=true on a NON-localhost public URL, the gateway must
// log a loud INSECURE warning at startup (console + structured log). It must
// not block the mount: .21 verification keeps working.

func TestAppInsecureHTTPWarningNonLocalhost(t *testing.T) {
	msg := appInsecureHTTPWarning("http://192.168.1.21:18069", true)
	if msg == "" {
		t.Fatal("plain http on a non-localhost URL with allow_insecure_http: want a warning")
	}
	if !strings.HasPrefix(msg, "INSECURE:") {
		t.Errorf("warning must start with INSECURE:, got %q", msg)
	}
	if !strings.Contains(msg, "192.168.1.21") {
		t.Errorf("warning must name the host, got %q", msg)
	}
}

func TestAppInsecureHTTPWarningLocalhost(t *testing.T) {
	for _, url := range []string{"http://localhost:18069", "http://127.0.0.1:18069"} {
		if msg := appInsecureHTTPWarning(url, true); msg != "" {
			t.Errorf("%s: localhost http is the documented dev case, want no loud warning, got %q", url, msg)
		}
	}
}

func TestAppInsecureHTTPWarningHTTPS(t *testing.T) {
	if msg := appInsecureHTTPWarning("https://gw.example.test", true); msg != "" {
		t.Errorf("https URL: want no warning, got %q", msg)
	}
}

// Without the flag the mount rejects a non-localhost http URL before any
// warning matters; the helper stays silent so the error path owns the case.
func TestAppInsecureHTTPWarningFlagOff(t *testing.T) {
	if msg := appInsecureHTTPWarning("http://192.168.1.21:18069", false); msg != "" {
		t.Errorf("allow_insecure_http=false: want no warning (mount rejects), got %q", msg)
	}
}