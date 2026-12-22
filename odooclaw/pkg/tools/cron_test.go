package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/cron"
)

// NRA-6603 §3.5/§3.6: the cron tool stamps the Odoo owner of jobs born in a
// conversation, and owned delivered jobs go to the bot's private chat through
// /odooclaw/notify instead of the (broken) reply-token path.

func newBareCronTool(t *testing.T) (*CronTool, *cron.CronService) {
	t.Helper()
	cs := cron.NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
	return &CronTool{cronService: cs}, cs
}

func addArgs(message string) map[string]any {
	// The tool reads numbers as float64 (the shape JSON decoding produces).
	return map[string]any{
		"action":        "add",
		"message":       message,
		"every_seconds": float64(3600),
	}
}

func onlyJob(t *testing.T, cs *cron.CronService) *cron.CronJob {
	t.Helper()
	jobs := cs.ListJobs(true)
	if len(jobs) != 1 {
		t.Fatalf("expected exactly 1 job, got %d", len(jobs))
	}
	return &jobs[0]
}

// C8: a job created from an odoo (or app) conversation carries the sender as
// SessionUser; any other channel leaves it empty.
func TestCronTool_StampsSessionUserByChannel(t *testing.T) {
	cases := []struct {
		channel string
		sender  string
		want    string
	}{
		{"odoo", "7", "7"},
		{"app", "42", "42"},
		{"cli", "7", ""},
		{"telegram", "7", ""},
		{"odoo", "", ""}, // no sender known: never stamp a guess
	}
	for _, tc := range cases {
		ct, cs := newBareCronTool(t)
		ct.SetMessageContext(tc.channel, "chat-1", tc.sender, nil)
		res := ct.Execute(context.Background(), addArgs("recordar esto"))
		if res.IsError {
			t.Fatalf("channel %s sender %q: add failed: %s", tc.channel, tc.sender, res.ForLLM)
		}
		job := onlyJob(t, cs)
		if job.Payload.SessionUser != tc.want {
			t.Errorf("channel %s sender %q: SessionUser = %q, want %q",
				tc.channel, tc.sender, job.Payload.SessionUser, tc.want)
		}
	}
}

// The legacy SetContext (channel/chatID only) keeps working and stamps nobody.
func TestCronTool_SetContextLegacyNoStamp(t *testing.T) {
	ct, cs := newBareCronTool(t)
	ct.SetContext("odoo", "chat-1")
	res := ct.Execute(context.Background(), addArgs("m"))
	if res.IsError {
		t.Fatalf("add failed: %s", res.ForLLM)
	}
	if got := onlyJob(t, cs).Payload.SessionUser; got != "" {
		t.Errorf("SessionUser = %q, want empty", got)
	}
}

type capturedRequest struct {
	method string
	path   string
	body   map[string]any
	token  string
}

func newNotifyCapture(t *testing.T, status int) (*httptest.Server, *[]capturedRequest) {
	t.Helper()
	var captured []capturedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		captured = append(captured, capturedRequest{
			method: r.Method,
			path:   r.URL.Path,
			body:   parsed,
			token:  r.Header.Get("X-OdooClaw-Token"),
		})
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &captured
}

// C9: a delivered job with an owner is posted to /odooclaw/notify with the
// user id and the message; the gateway never falls back to /odooclaw/reply.
func TestExecuteJob_OwnedDeliverPostsNotify(t *testing.T) {
	srv, captured := newNotifyCapture(t, http.StatusOK)
	ct, _ := newBareCronTool(t)
	ct.SetOdooNotifier(srv.URL, "gw-token")

	job := &cron.CronJob{
		ID: "job-1",
		Payload: cron.CronPayload{
			Kind:        "agent_turn",
			Message:     "Revisa el presupuesto S00042",
			Deliver:     true,
			Channel:     "odoo",
			To:          "user:7",
			SessionUser: "7",
		},
	}
	result, err := ct.ExecuteJob(context.Background(), job)
	if err != nil {
		t.Fatalf("ExecuteJob returned error: %v (result %q)", err, result)
	}
	if len(*captured) != 1 {
		t.Fatalf("expected 1 call to Odoo, got %d", len(*captured))
	}
	got := (*captured)[0]
	if got.method != http.MethodPost || got.path != "/odooclaw/notify" {
		t.Errorf("call = %s %s, want POST /odooclaw/notify", got.method, got.path)
	}
	if got.token != "gw-token" {
		t.Errorf("X-OdooClaw-Token = %q, want gw-token", got.token)
	}
	if uid, ok := got.body["user_id"].(float64); !ok || int(uid) != 7 {
		t.Errorf("user_id = %v, want 7", got.body["user_id"])
	}
	if msg, _ := got.body["message"].(string); msg != "Revisa el presupuesto S00042" {
		t.Errorf("message = %v, want the job message", got.body["message"])
	}
}

// A failing notify leaves an error behind (last_status=error), never a silent ok.
func TestExecuteJob_NotifyFailureReturnsError(t *testing.T) {
	srv, _ := newNotifyCapture(t, http.StatusInternalServerError)
	ct, _ := newBareCronTool(t)
	ct.SetOdooNotifier(srv.URL, "gw-token")

	job := &cron.CronJob{
		ID: "job-2",
		Payload: cron.CronPayload{
			Message: "m", Deliver: true, Channel: "odoo", To: "user:7", SessionUser: "7",
		},
	}
	if _, err := ct.ExecuteJob(context.Background(), job); err == nil {
		t.Fatalf("ExecuteJob must return an error when Odoo rejects the notify")
	}
}

// Without a configured endpoint the job fails loudly instead of pretending.
func TestExecuteJob_OwnedDeliverWithoutEndpoint(t *testing.T) {
	ct, _ := newBareCronTool(t)
	job := &cron.CronJob{
		ID: "job-3",
		Payload: cron.CronPayload{
			Message: "m", Deliver: true, Channel: "odoo", To: "user:7", SessionUser: "7",
		},
	}
	if _, err := ct.ExecuteJob(context.Background(), job); err == nil {
		t.Fatalf("ExecuteJob must fail when no Odoo endpoint is configured")
	}
}

// Jobs without an owner keep the old bus delivery: no notify call happens.
func TestExecuteJob_UnownedDeliverDoesNotNotify(t *testing.T) {
	srv, captured := newNotifyCapture(t, http.StatusOK)
	cs := cron.NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
	msgBus := bus.NewMessageBus()
	ct := &CronTool{cronService: cs, msgBus: msgBus}
	ct.SetOdooNotifier(srv.URL, "gw-token")

	job := &cron.CronJob{
		ID: "job-4",
		Payload: cron.CronPayload{
			Message: "m", Deliver: true, Channel: "cli", To: "direct",
		},
	}
	if _, err := ct.ExecuteJob(context.Background(), job); err != nil {
		t.Fatalf("unowned delivered job must keep the legacy path: %v", err)
	}
	if len(*captured) != 0 {
		t.Errorf("unowned job must not call /odooclaw/notify, got %v", *captured)
	}
}