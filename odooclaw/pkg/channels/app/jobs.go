package app

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// jobJSON is the serialised job (§5.7). The payload is never dumped.
type jobJSON struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	Enabled    bool         `json:"enabled"`
	Schedule   scheduleJSON `json:"schedule"`
	NextRunAt  *string      `json:"next_run_at"`
	LastRunAt  *string      `json:"last_run_at"`
	LastStatus string       `json:"last_status"`
}

type scheduleJSON struct {
	Kind    string `json:"kind"`
	AtMS    *int64 `json:"at_ms,omitempty"`
	EveryMS *int64 `json:"every_ms,omitempty"`
	Expr    string `json:"expr,omitempty"`
	TZ      string `json:"tz,omitempty"`
}

func toJobJSON(job *cron.CronJob) jobJSON {
	// The engine's canonical kind for a cron expression is "cron" (see
	// pkg/cron/service.go); the API surface is "expr" (§5.8). Map it back on
	// the way out so a client that posted kind=expr reads back kind=expr
	// instead of the internal "cron" (round-trip symmetry, NIT).
	kind := job.Schedule.Kind
	if kind == "cron" {
		kind = "expr"
	}
	j := jobJSON{
		ID:         job.ID,
		Name:       job.Name,
		Enabled:    job.Enabled,
		Schedule:   scheduleJSON{Kind: kind, AtMS: job.Schedule.AtMS, EveryMS: job.Schedule.EveryMS, Expr: job.Schedule.Expr, TZ: job.Schedule.TZ},
		LastStatus: job.State.LastStatus,
	}
	if job.State.NextRunAtMS != nil {
		t := time.UnixMilli(*job.State.NextRunAtMS).UTC()
		s := t.Format(time.RFC3339)
		j.NextRunAt = &s
	}
	if job.State.LastRunAtMS != nil {
		t := time.UnixMilli(*job.State.LastRunAtMS).UTC()
		s := t.Format(time.RFC3339)
		j.LastRunAt = &s
	}
	return j
}

// handleListJobs serves GET /app/sessions/{id}/jobs (§5.7).
func (c *Channel) handleListJobs(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rec *session.Record) {
	if c.crons == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []jobJSON{}})
		return
	}
	jobs := c.crons.ListJobs(true)
	out := make([]jobJSON, 0, len(jobs))
	for i := range jobs {
		if jobs[i].Payload.SessionID != rec.ID {
			continue
		}
		out = append(out, toJobJSON(&jobs[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
}

// handleCreateJob serves POST /app/sessions/{id}/jobs (§5.8).
func (c *Channel) handleCreateJob(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rec *session.Record) {
	if c.crons == nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "cron service unavailable")
		return
	}

	var body struct {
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
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if bodyTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalidRequest, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid JSON body")
		return
	}

	name := body.Name
	message := body.Message
	if runeLen(name) < 1 || runeLen(name) > 80 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "name must be 1..80 characters")
		return
	}
	if runeLen(message) < 1 || runeLen(message) > 4000 {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "message must be 1..4000 characters")
		return
	}

	schedule, err := parseSchedule(body.Schedule)
	if err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	// Tope max_jobs_per_session (§5.8). Unset (<= 0) falls back to the
	// shared safe default (NRA-6107 security triage: 5, was 50 — a cost
	// abuse vector for a mobile client).
	maxJobs := c.cfg.MaxJobsPerSession
	if maxJobs <= 0 {
		maxJobs = config.DefaultMaxJobsPerSession
	}
	existing := 0
	for _, j := range c.crons.ListJobs(true) {
		if j.Payload.SessionID == rec.ID {
			existing++
		}
	}
	if existing >= maxJobs {
		writeError(w, http.StatusConflict, codeJobLimit, "job_limit")
		return
	}

	job, err := c.crons.AddJob(name, schedule, message, false, "app", rec.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return
	}

	// Bind the job to the session (same pattern as pkg/tools/cron.go).
	job.Payload.SessionID = rec.ID
	job.Payload.SessionUser = rec.UserID
	job.Payload.SessionKey = rec.SessionKey
	job.Payload.Document = rec.Document
	if err := c.crons.UpdateJob(job); err != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{"job": toJobJSON(job)})
}

// parseSchedule validates and converts the request schedule (§5.8).
func parseSchedule(in struct {
	Kind    string `json:"kind"`
	AtMS    *int64 `json:"at_ms"`
	EveryMS *int64 `json:"every_ms"`
	Expr    string `json:"expr"`
	TZ      string `json:"tz"`
}) (cron.CronSchedule, error) {
	s := cron.CronSchedule{Kind: in.Kind, TZ: in.TZ}
	if in.TZ != "" {
		if _, err := time.LoadLocation(in.TZ); err != nil {
			return s, errInvalid("tz must be a valid IANA timezone")
		}
	}
	switch in.Kind {
	case "at":
		if in.AtMS == nil {
			return s, errInvalid("at_ms is required for kind=at")
		}
		if *in.AtMS <= time.Now().UnixMilli() {
			return s, errInvalid("at_ms must be in the future")
		}
		if *in.AtMS > time.Now().AddDate(1, 0, 0).UnixMilli() {
			return s, errInvalid("at_ms must be at most one year ahead")
		}
		s.AtMS = in.AtMS
	case "every":
		if in.EveryMS == nil {
			return s, errInvalid("every_ms is required for kind=every")
		}
		if *in.EveryMS < 60000 {
			return s, errInvalid("every_ms must be at least 60000")
		}
		s.EveryMS = in.EveryMS
	case "expr":
		if in.Expr == "" {
			return s, errInvalid("expr is required for kind=expr")
		}
		// The engine's kind for a cron expression is "cron" (see
		// pkg/tools/cron.go and computeNextRun); the API surface is "expr".
		schedule := cron.CronSchedule{Kind: "cron", Expr: in.Expr}
		if cronServiceNextRun(&schedule) == nil {
			return s, errInvalid("expr must produce a next run")
		}
		s.Kind = "cron"
		s.Expr = in.Expr
	default:
		return s, errInvalid("schedule.kind must be at, every or expr")
	}
	return s, nil
}

// cronServiceNextRun asks the engine for the next run of an expr schedule:
// nil means the expression is invalid (§5.8). It uses a throwaway service so
// no job is persisted.
func cronServiceNextRun(schedule *cron.CronSchedule) *int64 {
	cs := cron.NewCronService("", nil)
	return cs.ComputeNextRun(schedule, time.Now().UnixMilli())
}

type invalidErr struct{ msg string }

func (e invalidErr) Error() string { return e.msg }

func errInvalid(msg string) error { return invalidErr{msg: msg} }

// handlePatchJob serves PATCH /app/sessions/{id}/jobs/{jobID} (§5.9).
func (c *Channel) handlePatchJob(w http.ResponseWriter, r *http.Request, claims *tokenClaims, rec *session.Record, jobID string) {
	if c.crons == nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "cron service unavailable")
		return
	}

	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if bodyTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, codeInvalidRequest, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "invalid JSON body")
		return
	}
	if body.Enabled == nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "enabled is required")
		return
	}

	// The job must belong to this session and user; otherwise 404.
	var target *cron.CronJob
	for _, j := range c.crons.ListJobs(true) {
		if j.ID == jobID {
			jc := j
			target = &jc
			break
		}
	}
	if target == nil || target.Payload.SessionID != rec.ID || target.Payload.SessionUser != rec.UserID {
		writeError(w, http.StatusNotFound, codeSessionNotFound, "session not found")
		return
	}

	// A one-shot `at` job already consumed cannot be resumed.
	if target.Schedule.Kind == "at" && !target.Enabled && target.State.LastRunAtMS != nil {
		writeError(w, http.StatusConflict, codeInvalidRequest, "one-time job already consumed")
		return
	}

	updated := c.crons.EnableJob(jobID, *body.Enabled)
	if updated == nil {
		writeError(w, http.StatusNotFound, codeSessionNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": toJobJSON(updated)})
}
