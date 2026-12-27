package cron

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// NRA-6603 §3: the /odooclaw/cron/jobs management API. Odoo is the interface,
// the gateway stays the source of truth: every answer (next run, last run,
// enabled) is computed here and presented as-is by the Odoo mirror.
//
// Jobs are owned by a user, not by a session (spec decision D1): the owner is
// Payload.SessionUser, the res.users.id stamped when the job is created from
// an Odoo conversation or through this API.

const (
	// JobsAPIPathPrefix is the mount point of the API on the shared HTTP
	// server. It deliberately does not collide with /odooclaw/job (pipeline).
	JobsAPIPathPrefix = "/odooclaw/cron/jobs"

	// jobsAPIBodyLimit caps request bodies at 64 KiB (§3).
	jobsAPIBodyLimit = 1 << 16

	// DefaultMaxJobsPerUser is the per-user creation cap when the config does
	// not name one (§3.2).
	DefaultMaxJobsPerUser = 50

	headerToken = "X-OdooClaw-Token"
)

// Error codes of the API surface (§3).
const (
	CodeInvalidRequest = "invalid_request"
	CodeUnauthorized   = "unauthorized"
	CodeNotFound       = "not_found"
	CodeJobLimit       = "job_limit"
	CodeInternal       = "internal"
	CodeConflict       = "conflict"
)

// JobsAPI serves GET/POST /odooclaw/cron/jobs and PATCH/DELETE
// /odooclaw/cron/jobs/{jobID}. Authentication is the X-OdooClaw-Token secret
// the gateway already uses toward Odoo, compared in constant time; anything
// else answers 401 with an error body and zero data.
type JobsAPI struct {
	crons          *CronService
	token          string
	maxJobsPerUser int
}

func NewJobsAPI(crons *CronService, token string, maxJobsPerUser int) *JobsAPI {
	if maxJobsPerUser <= 0 {
		maxJobsPerUser = DefaultMaxJobsPerUser
	}
	return &JobsAPI{crons: crons, token: token, maxJobsPerUser: maxJobsPerUser}
}

func (a *JobsAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.authorize(w, r) {
		return
	}

	rest := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, JobsAPIPathPrefix), "/")
	if rest == "" {
		switch r.Method {
		case http.MethodGet:
			a.handleList(w, r)
		case http.MethodPost:
			a.handleCreate(w, r)
		default:
			writeJobsError(w, http.StatusMethodNotAllowed, CodeInvalidRequest, "method not allowed")
		}
		return
	}

	parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	jobID := parts[0]
	if jobID == "" || len(parts) > 2 || (len(parts) == 2 && parts[1] != "adopt") {
		writeJobsError(w, http.StatusNotFound, CodeNotFound, "job not found")
		return
	}
	if len(parts) == 2 {
		// POST /odooclaw/cron/jobs/{jobID}/adopt: stamp the owner of a job
		// created before ownership was recorded.
		if r.Method != http.MethodPost {
			writeJobsError(w, http.StatusMethodNotAllowed, CodeInvalidRequest, "method not allowed")
			return
		}
		a.handleAdopt(w, r, jobID)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		a.handlePatch(w, r, jobID)
	case http.MethodDelete:
		a.handleDelete(w, r, jobID)
	default:
		writeJobsError(w, http.StatusMethodNotAllowed, CodeInvalidRequest, "method not allowed")
	}
}

// authorize enforces the shared-secret header. A missing configuration is a
// missing credential: default-deny, never "allow everyone".
func (a *JobsAPI) authorize(w http.ResponseWriter, r *http.Request) bool {
	presented := r.Header.Get(headerToken)
	if a.token == "" || presented == "" ||
		subtle.ConstantTimeCompare([]byte(presented), []byte(a.token)) != 1 {
		writeJobsError(w, http.StatusUnauthorized, CodeUnauthorized, "unauthorized")
		return false
	}
	return true
}

// handleList serves GET /odooclaw/cron/jobs?user_id=<int> (§3.1). With
// scope=all it answers every job, owned or not, so Odoo can adopt the ones
// born before ownership was stamped.
func (a *JobsAPI) handleList(w http.ResponseWriter, r *http.Request) {
	var jobs []CronJob
	if r.URL.Query().Get("scope") == "all" {
		jobs = a.crons.ListAllJobs()
	} else {
		userID, ok := userIDFromQuery(r)
		if !ok {
			writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "user_id is required and must be an integer")
			return
		}
		jobs = a.crons.ListJobsByUser(strconv.Itoa(userID))
	}
	out := make([]jobJSON, 0, len(jobs))
	for i := range jobs {
		out = append(out, toJobJSON(&jobs[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
}

// createBody is the POST /odooclaw/cron/jobs payload (§3.2).
type createBody struct {
	UserID   *int   `json:"user_id"`
	Name     string `json:"name"`
	Message  string `json:"message"`
	Schedule struct {
		Kind    string `json:"kind"`
		AtMS    *int64 `json:"at_ms"`
		EveryMS *int64 `json:"every_ms"`
		Expr    string `json:"expr"`
		TZ      string `json:"tz"`
	} `json:"schedule"`
}

// handleCreate serves POST /odooclaw/cron/jobs (§3.2). The job is born as a
// delivered reminder owned by the user: it lands in the bot's private chat
// with that person when it fires (spec decision D4).
func (a *JobsAPI) handleCreate(w http.ResponseWriter, r *http.Request) {
	var body createBody
	if err := decodeJobsBody(w, r, &body); err != nil {
		return
	}
	if body.UserID == nil {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "user_id is required")
		return
	}
	userID := *body.UserID
	owner := strconv.Itoa(userID)

	if n := utf8.RuneCountInString(body.Name); n < 1 || n > 80 {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "name must be 1..80 characters")
		return
	}
	if n := utf8.RuneCountInString(body.Message); n < 1 || n > 4000 {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "message must be 1..4000 characters")
		return
	}

	schedule, err := parseJobsSchedule(body.Schedule.Kind, body.Schedule.AtMS,
		body.Schedule.EveryMS, body.Schedule.Expr, body.Schedule.TZ)
	if err != nil {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}

	if a.crons.CountJobsByUser(owner) >= a.maxJobsPerUser {
		writeJobsError(w, http.StatusConflict, CodeJobLimit, "job_limit")
		return
	}

	job, err := a.crons.AddJob(body.Name, schedule, body.Message, true, "odoo", "user:"+owner)
	if err != nil {
		writeJobsError(w, http.StatusInternalServerError, CodeInternal, "internal error")
		return
	}
	job.Payload.SessionUser = owner
	if err := a.crons.UpdateJob(job); err != nil {
		writeJobsError(w, http.StatusInternalServerError, CodeInternal, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"job": toJobJSON(job)})
}

// handlePatch serves PATCH /odooclaw/cron/jobs/{jobID} (§3.3). Only the
// enabled flag changes; a consumed one-shot is not resumed.
func (a *JobsAPI) handlePatch(w http.ResponseWriter, r *http.Request, jobID string) {
	var body struct {
		UserID  *int  `json:"user_id"`
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJobsBody(w, r, &body); err != nil {
		return
	}
	if body.UserID == nil || body.Enabled == nil {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "user_id and enabled are required")
		return
	}
	owner := strconv.Itoa(*body.UserID)

	target := a.crons.GetJob(jobID)
	// The job must exist AND belong to this user; both answer 404 identically
	// so the API does not leak which ids exist (§3.3).
	if target == nil || target.Payload.SessionUser != owner {
		writeJobsError(w, http.StatusNotFound, CodeNotFound, "job not found")
		return
	}

	if *body.Enabled && target.Schedule.Kind == "at" &&
		target.Schedule.AtMS != nil && *target.Schedule.AtMS <= time.Now().UnixMilli() {
		writeJobsError(w, http.StatusConflict, CodeInvalidRequest, "one-time job already consumed")
		return
	}

	job := a.crons.EnableJob(jobID, *body.Enabled)
	if job == nil {
		writeJobsError(w, http.StatusNotFound, CodeNotFound, "job not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": toJobJSON(job)})
}

// handleAdopt serves POST /odooclaw/cron/jobs/{jobID}/adopt. It stamps the
// owner of a job that has none (jobs created before ownership existed). A job
// already owned by the same user answers 200 with the job; owned by somebody
// else it answers 409: a task is never taken away from its owner.
func (a *JobsAPI) handleAdopt(w http.ResponseWriter, r *http.Request, jobID string) {
	var body struct {
		UserID *int `json:"user_id"`
	}
	if err := decodeJobsBody(w, r, &body); err != nil {
		return
	}
	if body.UserID == nil {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "user_id is required")
		return
	}
	job, conflict := a.crons.AdoptJob(jobID, strconv.Itoa(*body.UserID))
	if conflict {
		writeJobsError(w, http.StatusConflict, CodeConflict, "job already has an owner")
		return
	}
	if job == nil {
		writeJobsError(w, http.StatusNotFound, CodeNotFound, "job not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": toJobJSON(job)})
}

// handleDelete serves DELETE /odooclaw/cron/jobs/{jobID}?user_id=<int> (§3.4).
func (a *JobsAPI) handleDelete(w http.ResponseWriter, r *http.Request, jobID string) {
	userID, ok := userIDFromQuery(r)
	if !ok {
		writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "user_id is required and must be an integer")
		return
	}
	target := a.crons.GetJob(jobID)
	if target == nil || target.Payload.SessionUser != strconv.Itoa(userID) {
		writeJobsError(w, http.StatusNotFound, CodeNotFound, "job not found")
		return
	}
	if !a.crons.RemoveJob(jobID) {
		writeJobsError(w, http.StatusNotFound, CodeNotFound, "job not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func userIDFromQuery(r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("user_id")
	if raw == "" {
		return 0, false
	}
	userID, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return userID, true
}

func decodeJobsBody(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, jobsAPIBodyLimit))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "invalid JSON body")
		} else if isBodyTooLarge(err) {
			writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "request body too large")
		} else {
			writeJobsError(w, http.StatusBadRequest, CodeInvalidRequest, "invalid JSON body")
		}
		return err
	}
	return nil
}

func isBodyTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

// parseJobsSchedule validates a request schedule (§3.2, same rules as
// NRA-6107 §5.8) and converts it to the engine's internal kind ("expr" on
// the surface is "cron" inside).
func parseJobsSchedule(kind string, atMS, everyMS *int64, expr, tz string) (CronSchedule, error) {
	s := CronSchedule{Kind: kind, TZ: tz}
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return s, fmt.Errorf("tz must be a valid IANA timezone")
		}
	}
	nowMS := time.Now().UnixMilli()
	switch kind {
	case "at":
		if atMS == nil {
			return s, fmt.Errorf("at_ms is required for kind=at")
		}
		if *atMS <= nowMS {
			return s, fmt.Errorf("at_ms must be in the future")
		}
		if *atMS > time.Now().AddDate(1, 0, 0).UnixMilli() {
			return s, fmt.Errorf("at_ms must be at most one year ahead")
		}
		s.AtMS = atMS
	case "every":
		if everyMS == nil {
			return s, fmt.Errorf("every_ms is required for kind=every")
		}
		if *everyMS < 60000 {
			return s, fmt.Errorf("every_ms must be at least 60000")
		}
		s.EveryMS = everyMS
	case "expr":
		if expr == "" {
			return s, fmt.Errorf("expr is required for kind=expr")
		}
		probe := CronSchedule{Kind: "cron", Expr: expr}
		if NewCronService("", nil).ComputeNextRun(&probe, nowMS) == nil {
			return s, fmt.Errorf("expr must produce a next run")
		}
		s.Kind = "cron"
		s.Expr = expr
	default:
		return s, fmt.Errorf("schedule.kind must be at, every or expr")
	}
	return s, nil
}

// jobJSON is the API surface of a job. Times are RFC3339 UTC or null; the
// engine's "cron" kind is exposed as "expr" (same convention as NRA-6107).
type jobJSON struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	Message    string       `json:"message"`
	Enabled    bool         `json:"enabled"`
	Schedule   scheduleJSON `json:"schedule"`
	NextRunAt  *string      `json:"next_run_at"`
	LastRunAt  *string      `json:"last_run_at"`
	LastStatus string       `json:"last_status"`
	SessionID  string       `json:"session_id"`
	Owner      string       `json:"owner"`
	Channel    string       `json:"channel,omitempty"`
	To         string       `json:"to,omitempty"`
}

type scheduleJSON struct {
	Kind    string `json:"kind"`
	AtMS    *int64 `json:"at_ms,omitempty"`
	EveryMS *int64 `json:"every_ms,omitempty"`
	Expr    string `json:"expr,omitempty"`
	TZ      string `json:"tz,omitempty"`
}

func toJobJSON(job *CronJob) jobJSON {
	kind := job.Schedule.Kind
	if kind == "cron" {
		kind = "expr"
	}
	return jobJSON{
		ID:      job.ID,
		Name:    job.Name,
		Message: job.Payload.Message,
		Enabled: job.Enabled,
		Schedule: scheduleJSON{
			Kind:    kind,
			AtMS:    job.Schedule.AtMS,
			EveryMS: job.Schedule.EveryMS,
			Expr:    job.Schedule.Expr,
			TZ:      job.Schedule.TZ,
		},
		NextRunAt:  msToRFC3339(job.State.NextRunAtMS),
		LastRunAt:  msToRFC3339(job.State.LastRunAtMS),
		LastStatus: job.State.LastStatus,
		SessionID:  job.Payload.SessionID,
		Owner:      job.Payload.SessionUser,
		Channel:    job.Payload.Channel,
		To:         job.Payload.To,
	}
}

func msToRFC3339(ms *int64) *string {
	if ms == nil {
		return nil
	}
	s := time.UnixMilli(*ms).UTC().Format(time.RFC3339)
	return &s
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJobsError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}

// GetJob returns a copy of the job with this id, or nil. Read-side helper for
// the management API (§3.3/§3.4).
func (cs *CronService) GetJob(jobID string) *CronJob {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	for i := range cs.store.Jobs {
		if cs.store.Jobs[i].ID == jobID {
			jobCopy := cs.store.Jobs[i]
			return &jobCopy
		}
	}
	return nil
}

// ListJobsByUser returns the jobs owned by the given SessionUser, enabled or
// not (§3.1).
func (cs *CronService) ListJobsByUser(user string) []CronJob {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	var out []CronJob
	for _, job := range cs.store.Jobs {
		if user != "" && job.Payload.SessionUser == user {
			out = append(out, job)
		}
	}
	return out
}

// ListAllJobs returns every job in the store, owned or not. Read-side helper
// for GET ?scope=all (ownership migration of legacy jobs).
func (cs *CronService) ListAllJobs() []CronJob {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]CronJob, len(cs.store.Jobs))
	copy(out, cs.store.Jobs)
	return out
}

// AdoptJob stamps owner as the SessionUser of a job that has none. It never
// takes a job away from another owner: conflict is true when the job already
// belongs to somebody else. job is nil when the id is unknown.
func (cs *CronService) AdoptJob(jobID, owner string) (job *CronJob, conflict bool) {
	if owner == "" {
		return nil, false
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for i := range cs.store.Jobs {
		j := &cs.store.Jobs[i]
		if j.ID != jobID {
			continue
		}
		if j.Payload.SessionUser == owner {
			cp := *j
			return &cp, false
		}
		if j.Payload.SessionUser != "" {
			return nil, true
		}
		j.Payload.SessionUser = owner
		j.UpdatedAtMS = time.Now().UnixMilli()
		if err := cs.saveStoreUnsafe(); err != nil {
			log.Printf("[cron] failed to save store after adopt: %v", err)
		}
		cp := *j
		return &cp, false
	}
	return nil, false
}

// CountJobsByUser counts the jobs owned by the given SessionUser (§3.2 cap).
func (cs *CronService) CountJobsByUser(user string) int {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	n := 0
	for _, job := range cs.store.Jobs {
		if user != "" && job.Payload.SessionUser == user {
			n++
		}
	}
	return n
}
