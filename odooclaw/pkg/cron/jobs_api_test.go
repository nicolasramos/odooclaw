package cron

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// NRA-6603 §3: the /odooclaw/cron/jobs API tests. Test data follows the
// spec's test plan (T1..T7): user 7 owns job-7f3a-like jobs, user 8 owns one.

const testAPIToken = "test-token-6603"

func newTestJobsAPI(t *testing.T, maxJobsPerUser int) (*CronService, *JobsAPI, string) {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "jobs.json")
	cs := NewCronService(storePath, nil)
	api := NewJobsAPI(cs, testAPIToken, maxJobsPerUser)
	return cs, api, storePath
}

// seedJob adds a job owned by user `owner` ("" = unowned), mimicking jobs
// created through conversations or the app channel.
func seedJob(t *testing.T, cs *CronService, name, owner string, schedule CronSchedule) *CronJob {
	t.Helper()
	job, err := cs.AddJob(name, schedule, "msg of "+name, true, "odoo", "user:"+owner)
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}
	if owner != "" {
		job.Payload.SessionUser = owner
		if err := cs.UpdateJob(job); err != nil {
			t.Fatalf("UpdateJob failed: %v", err)
		}
	}
	return job
}

func apiRequest(method, target string, body []byte, token string) (*httptest.ResponseRecorder, *http.Request) {
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, target, bytes.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if token != "" {
		r.Header.Set("X-OdooClaw-Token", token)
	}
	w := httptest.NewRecorder()
	return w, r
}

func decodeJob(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, string(body))
	}
	return out
}

// jobField walks a dotted path into the decoded JSON body, e.g.
// jobField(body, "job", "next_run_at").
func jobField(t *testing.T, body []byte, path ...string) any {
	t.Helper()
	var cur any = decodeJob(t, body)
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("field %q not an object in response: %s", p, string(body))
		}
		next, ok := m[p]
		if !ok {
			t.Fatalf("field %q missing in response: %s", p, string(body))
		}
		cur = next
	}
	return cur
}

func timeNowMS() int64 { return time.Now().UnixMilli() }

// C1: GET returns only the jobs whose SessionUser matches user_id.
func TestJobsAPI_ListFiltersByUser(t *testing.T) {
	cs, api, _ := newTestJobsAPI(t, 50)
	jobA := seedJob(t, cs, "seven-a", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})
	jobA.Payload.SessionID = "sess-1" // owned jobs may carry a session too
	_ = cs.UpdateJob(jobA)
	seedJob(t, cs, "seven-b", "7", CronSchedule{Kind: "cron", Expr: "0 9 * * *"})
	seedJob(t, cs, "eight-c", "8", CronSchedule{Kind: "every", EveryMS: int64Ptr(3600000)})
	seedJob(t, cs, "unowned-d", "", CronSchedule{Kind: "every", EveryMS: int64Ptr(3600000)})

	w, r := apiRequest(http.MethodGet, "/odooclaw/cron/jobs?user_id=7", nil, testAPIToken)
	api.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var out struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Jobs) != 2 {
		t.Fatalf("got %d jobs, want exactly 2: %s", len(out.Jobs), w.Body.String())
	}
	ids := map[string]bool{}
	for _, j := range out.Jobs {
		ids[j["id"].(string)] = true
		if name := j["name"]; name != "seven-a" && name != "seven-b" {
			t.Errorf("unexpected job in user 7 list: %v", j)
		}
	}
	if !ids[jobA.ID] {
		t.Errorf("job %s (user 7) missing from list", jobA.ID)
	}
}

// C2: missing or wrong token -> 401 with an error body and zero jobs.
func TestJobsAPI_ListRequiresToken(t *testing.T) {
	cs, api, _ := newTestJobsAPI(t, 50)
	seedJob(t, cs, "seven-a", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})

	for _, token := range []string{"", "wrong-token"} {
		w, r := apiRequest(http.MethodGet, "/odooclaw/cron/jobs?user_id=7", nil, token)
		api.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: status = %d, want 401", token, w.Code)
		}
		out := decodeJob(t, w.Body.Bytes())
		errObj, ok := out["error"].(map[string]any)
		if !ok {
			t.Fatalf("token %q: body must be an error object: %s", token, w.Body.String())
		}
		if errObj["code"] != "unauthorized" {
			t.Errorf("token %q: error code = %v, want unauthorized", token, errObj["code"])
		}
		if _, hasJobs := out["jobs"]; hasJobs {
			t.Errorf("token %q: 401 body must not carry jobs", token)
		}
	}
}

// C3: missing or non-integer user_id -> 400.
func TestJobsAPI_ListRequiresUserID(t *testing.T) {
	_, api, _ := newTestJobsAPI(t, 50)
	for _, target := range []string{"/odooclaw/cron/jobs", "/odooclaw/cron/jobs?user_id=abc"} {
		w, r := apiRequest(http.MethodGet, target, nil, testAPIToken)
		api.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", target, w.Code)
		}
	}
}

// C4: POST creates a delivered job owned by the user, persisted with the
// ownership fields in jobs.json.
func TestJobsAPI_Create(t *testing.T) {
	cs, api, storePath := newTestJobsAPI(t, 50)
	body := []byte(`{"user_id":7,"name":"Recordatorio presupuesto",` +
		`"message":"Revisa el presupuesto S00042",` +
		`"schedule":{"kind":"every","every_ms":86400000,"tz":"Europe/Madrid"}}`)
	w, r := apiRequest(http.MethodPost, "/odooclaw/cron/jobs", body, testAPIToken)
	api.ServeHTTP(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", w.Code, w.Body.String())
	}
	jobOut, ok := jobField(t, w.Body.Bytes(), "job").(map[string]any)
	if !ok {
		t.Fatalf("job object missing in response: %s", w.Body.String())
	}
	if enabled, _ := jobOut["enabled"].(bool); !enabled {
		t.Errorf("created job enabled = %v, want true", jobOut["enabled"])
	}
	if next, ok := jobOut["next_run_at"].(string); !ok || next == "" {
		t.Errorf("created job next_run_at = %v, want non-null", jobOut["next_run_at"])
	}

	// The persisted job carries the ownership fields (spec §3.2).
	data, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	var store CronStore
	if err := json.Unmarshal(data, &store); err != nil {
		t.Fatalf("decode store: %v", err)
	}
	var found *CronJob
	for i := range store.Jobs {
		if store.Jobs[i].Name == "Recordatorio presupuesto" {
			found = &store.Jobs[i]
		}
	}
	if found == nil {
		t.Fatalf("created job not persisted in jobs.json")
	}
	if found.Payload.SessionUser != "7" {
		t.Errorf("sessionUser = %q, want 7", found.Payload.SessionUser)
	}
	if found.Payload.Channel != "odoo" {
		t.Errorf("channel = %q, want odoo", found.Payload.Channel)
	}
	if found.Payload.To != "user:7" {
		t.Errorf("to = %q, want user:7", found.Payload.To)
	}
	if !found.Payload.Deliver {
		t.Errorf("deliver = false, want true")
	}
	if found.Payload.SessionID != "" || found.Payload.SessionKey != "" || found.Payload.Document != "" {
		t.Errorf("session binding must be empty: %+v", found.Payload)
	}
	_ = cs
}

// C5: invalid schedules are rejected with 400 and create nothing.
func TestJobsAPI_CreateInvalid(t *testing.T) {
	cs, api, storePath := newTestJobsAPI(t, 50)
	cases := []string{
		`{"user_id":7,"name":"x","message":"m","schedule":{"kind":"every","every_ms":59999}}`,
		`{"user_id":7,"name":"x","message":"m","schedule":{"kind":"expr","expr":"no es un cron"}}`,
		`{"user_id":7,"name":"","message":"m","schedule":{"kind":"every","every_ms":60000}}`,
		`{"user_id":7,"name":"x","message":"","schedule":{"kind":"every","every_ms":60000}}`,
		`{"user_id":7,"name":"x","message":"m","schedule":{"kind":"at","at_ms":1}}`,
		`{"user_id":7,"name":"x","message":"m","schedule":{"kind":"every","every_ms":60000,"tz":"Mars/Olympus_Mons"}}`,
		`{"user_id":7,"name":"x","message":"m"}`,
	}
	before := len(cs.ListJobs(true))
	for _, body := range cases {
		w, r := apiRequest(http.MethodPost, "/odooclaw/cron/jobs", []byte(body), testAPIToken)
		api.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400", body, w.Code)
		}
		errObj, ok := decodeJob(t, w.Body.Bytes())["error"].(map[string]any)
		if !ok || errObj["code"] != "invalid_request" {
			t.Errorf("body %s: error code = %v, want invalid_request", body, w.Body.String())
		}
	}
	if after := len(cs.ListJobs(true)); after != before {
		t.Fatalf("rejected creates added jobs: %d -> %d", before, after)
	}
	data, _ := os.ReadFile(storePath)
	if bytes.Contains(data, []byte(`"name": "x"`)) {
		t.Errorf("rejected jobs leaked into jobs.json")
	}
}

// C6: PATCH enables/disables only for the owner; a consumed "at" is not
// resumed.
func TestJobsAPI_PatchEnableDisable(t *testing.T) {
	cs, api, _ := newTestJobsAPI(t, 50)
	job := seedJob(t, cs, "seven-a", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})

	// Owner disables.
	w, r := apiRequest(http.MethodPatch, "/odooclaw/cron/jobs/"+job.ID,
		[]byte(`{"user_id":7,"enabled":false}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("disable: status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	if enabled, _ := jobField(t, w.Body.Bytes(), "job", "enabled").(bool); enabled {
		t.Errorf("disabled job still reports enabled=true")
	}
	if next := jobField(t, w.Body.Bytes(), "job", "next_run_at"); next != nil {
		t.Errorf("disabled job next_run_at = %v, want null", next)
	}

	// Another user gets 404 and changes nothing.
	w, r = apiRequest(http.MethodPatch, "/odooclaw/cron/jobs/"+job.ID,
		[]byte(`{"user_id":8,"enabled":true}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign patch: status = %d, want 404", w.Code)
	}
	got := cs.GetJob(job.ID)
	if got == nil || got.Enabled {
		t.Errorf("foreign patch changed the job: %+v", got)
	}

	// Owner re-enables: next run recomputed.
	w, r = apiRequest(http.MethodPatch, "/odooclaw/cron/jobs/"+job.ID,
		[]byte(`{"user_id":7,"enabled":true}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("enable: status = %d, want 200", w.Code)
	}
	if next, ok := jobField(t, w.Body.Bytes(), "job", "next_run_at").(string); !ok || next == "" {
		t.Errorf("re-enabled job next_run_at = %v, want non-null",
			jobField(t, w.Body.Bytes(), "job", "next_run_at"))
	}

	// A consumed one-shot is not resumed: 409.
	past := timeNowMS() - 3600_000
	consumed, err := cs.AddJob("past-at", CronSchedule{Kind: "at", AtMS: &past}, "m", true, "odoo", "user:7")
	if err != nil {
		t.Fatalf("AddJob: %v", err)
	}
	consumed.Payload.SessionUser = "7"
	_ = cs.UpdateJob(consumed)
	w, r = apiRequest(http.MethodPatch, "/odooclaw/cron/jobs/"+consumed.ID,
		[]byte(`{"user_id":7,"enabled":true}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("consumed at: status = %d, want 409", w.Code)
	}
}

// C7: DELETE works for the owner (204) and answers 404 for anyone else.
func TestJobsAPI_Delete(t *testing.T) {
	cs, api, _ := newTestJobsAPI(t, 50)
	job7 := seedJob(t, cs, "seven-a", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})
	job8 := seedJob(t, cs, "eight-c", "8", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})

	// Foreign user: 404, job stays.
	w, r := apiRequest(http.MethodDelete, "/odooclaw/cron/jobs/"+job7.ID+"?user_id=8", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign delete: status = %d, want 404", w.Code)
	}
	if cs.GetJob(job7.ID) == nil {
		t.Fatalf("foreign delete removed the job")
	}

	// Owner: 204, job gone.
	w, r = apiRequest(http.MethodDelete, "/odooclaw/cron/jobs/"+job7.ID+"?user_id=7", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("owner delete: status = %d, want 204 (body %q)", w.Code, w.Body.String())
	}
	if w.Body.Len() != 0 {
		t.Errorf("204 must not carry a body, got %q", w.Body.String())
	}
	if cs.GetJob(job7.ID) != nil {
		t.Errorf("job still present after delete")
	}
	if cs.GetJob(job8.ID) == nil {
		t.Errorf("delete of job7 removed job8")
	}

	// Missing user_id on delete: 400.
	w, r = apiRequest(http.MethodDelete, "/odooclaw/cron/jobs/"+job8.ID, nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("delete without user_id: status = %d, want 400", w.Code)
	}
}

// The per-user cap answers 409 job_limit.
func TestJobsAPI_JobLimit(t *testing.T) {
	cs, api, _ := newTestJobsAPI(t, 2)
	seedJob(t, cs, "one", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})
	seedJob(t, cs, "two", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})

	body := []byte(`{"user_id":7,"name":"three","message":"m","schedule":{"kind":"every","every_ms":86400000}}`)
	w, r := apiRequest(http.MethodPost, "/odooclaw/cron/jobs", body, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
	errObj := decodeJob(t, w.Body.Bytes())["error"].(map[string]any)
	if errObj["code"] != "job_limit" {
		t.Errorf("error code = %v, want job_limit", errObj["code"])
	}
	// Other users are not affected by the cap.
	body = []byte(`{"user_id":9,"name":"nine","message":"m","schedule":{"kind":"every","every_ms":86400000}}`)
	w, r = apiRequest(http.MethodPost, "/odooclaw/cron/jobs", body, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("other user status = %d, want 201", w.Code)
	}
	_ = cs
}

// Bodies above the 64 KiB cap are refused, and unknown paths 404.
func TestJobsAPI_BodyLimitAndUnknownPath(t *testing.T) {
	_, api, _ := newTestJobsAPI(t, 50)
	big := bytes.Repeat([]byte("a"), 1<<16+1024)
	body := append([]byte(`{"user_id":7,"name":"`), big...)
	body = append(body, []byte(`","message":"m","schedule":{"kind":"every","every_ms":60000}}`)...)
	w, r := apiRequest(http.MethodPost, "/odooclaw/cron/jobs", body, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("oversized body: status = %d, want 400", w.Code)
	}

	w, r = apiRequest(http.MethodGet, "/odooclaw/cron/nope", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown path: status = %d, want 404", w.Code)
	}
}

// Method discipline: PATCH on the collection and GET on an item are 405/404
// shaped errors, never data.
func TestJobsAPI_Methods(t *testing.T) {
	_, api, _ := newTestJobsAPI(t, 50)
	w, r := apiRequest(http.MethodPatch, "/odooclaw/cron/jobs", []byte(`{}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusBadRequest {
		t.Fatalf("PATCH on collection: status = %d, want 405/400", w.Code)
	}
	w, r = apiRequest(http.MethodGet, "/odooclaw/cron/jobs/abc", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET on item: status = %d, want 404/405", w.Code)
	}
}

// Ownership migration: scope=all lists every job with its owner, channel and
// destination, so Odoo can find the jobs that were born without an owner.
func TestJobsAPI_ListScopeAll(t *testing.T) {
	cs, api, _ := newTestJobsAPI(t, 50)
	seedJob(t, cs, "seven-a", "7", CronSchedule{Kind: "every", EveryMS: int64Ptr(86400000)})
	seedJob(t, cs, "unowned-d", "", CronSchedule{Kind: "every", EveryMS: int64Ptr(3600000)})
	jobs := cs.ListAllJobs()
	for i := range jobs {
		if jobs[i].Name == "unowned-d" {
			j := jobs[i]
			j.Payload.To = "discuss.channel_656"
			if err := cs.UpdateJob(&j); err != nil {
				t.Fatalf("UpdateJob: %v", err)
			}
		}
	}

	w, r := apiRequest(http.MethodGet, "/odooclaw/cron/jobs?scope=all", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var out struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Jobs) != 2 {
		t.Fatalf("got %d jobs, want 2: %s", len(out.Jobs), w.Body.String())
	}
	for _, j := range out.Jobs {
		switch j["name"] {
		case "seven-a":
			if j["owner"] != "7" {
				t.Errorf("seven-a owner = %v, want 7", j["owner"])
			}
		case "unowned-d":
			if j["owner"] != "" {
				t.Errorf("unowned-d owner = %v, want empty", j["owner"])
			}
			if j["to"] != "discuss.channel_656" {
				t.Errorf("unowned-d to = %v, want discuss.channel_656", j["to"])
			}
			if j["channel"] != "odoo" {
				t.Errorf("unowned-d channel = %v, want odoo", j["channel"])
			}
		default:
			t.Errorf("unexpected job: %v", j)
		}
	}
}

// Adoption: POST /{id}/adopt stamps the owner of an orphan job, is idempotent
// for the same owner, never steals a job from another owner and never
// touches an unknown id silently.
func TestJobsAPI_Adopt(t *testing.T) {
	cs, api, storePath := newTestJobsAPI(t, 50)
	orphan := seedJob(t, cs, "orphan", "", CronSchedule{Kind: "every", EveryMS: int64Ptr(3600000)})
	owned := seedJob(t, cs, "owned", "8", CronSchedule{Kind: "every", EveryMS: int64Ptr(3600000)})

	w, r := apiRequest(http.MethodPost, "/odooclaw/cron/jobs/no-such-job/adopt", []byte(`{"user_id":7}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown job: status = %d, want 404", w.Code)
	}

	w, r = apiRequest(http.MethodPost, "/odooclaw/cron/jobs/"+orphan.ID+"/adopt", []byte(`{}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing user_id: status = %d, want 400", w.Code)
	}

	w, r = apiRequest(http.MethodPost, "/odooclaw/cron/jobs/"+orphan.ID+"/adopt", []byte(`{"user_id":7}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("adopt orphan: status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	job, _ := decodeJob(t, w.Body.Bytes())["job"].(map[string]any)
	if job["owner"] != "7" {
		t.Errorf("adopted owner = %v, want 7", job["owner"])
	}

	// Persisted to disk: a fresh service reads the owner back.
	reloaded := NewCronService(storePath, nil)
	got := reloaded.GetJob(orphan.ID)
	if got == nil || got.Payload.SessionUser != "7" {
		t.Fatalf("owner not persisted: %+v", got)
	}

	// It now answers the owner's list.
	w, r = apiRequest(http.MethodGet, "/odooclaw/cron/jobs?user_id=7", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("list after adopt: status = %d", w.Code)
	}
	var list struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Jobs) != 1 || list.Jobs[0]["id"] != orphan.ID {
		t.Fatalf("user 7 list after adopt = %s", w.Body.String())
	}

	// Same owner again: idempotent 200.
	w, r = apiRequest(http.MethodPost, "/odooclaw/cron/jobs/"+orphan.ID+"/adopt", []byte(`{"user_id":7}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("idempotent adopt: status = %d, want 200", w.Code)
	}

	// Somebody else's job: 409, never stolen.
	w, r = apiRequest(http.MethodPost, "/odooclaw/cron/jobs/"+owned.ID+"/adopt", []byte(`{"user_id":7}`), testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("adopt owned job: status = %d, want 409", w.Code)
	}
	if cur := cs.GetJob(owned.ID); cur.Payload.SessionUser != "8" {
		t.Fatalf("owned job changed owner to %q", cur.Payload.SessionUser)
	}

	// Wrong method and missing token keep the usual shapes.
	w, r = apiRequest(http.MethodGet, "/odooclaw/cron/jobs/"+orphan.ID+"/adopt", nil, testAPIToken)
	api.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET adopt: status = %d, want 405", w.Code)
	}
	w, r = apiRequest(http.MethodPost, "/odooclaw/cron/jobs/"+orphan.ID+"/adopt", []byte(`{"user_id":7}`), "")
	api.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("adopt without token: status = %d, want 401", w.Code)
	}
}
