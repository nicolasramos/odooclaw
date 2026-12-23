package cron

import (
	"path/filepath"
	"testing"
	"time"
)

// A cron expression has to be read in the job's own timezone when it names one:
// "0 9 * * *" with tz Europe/Madrid fires at 09:00 Madrid (08:00 UTC in winter),
// not at 09:00 UTC. UX-6 of the NRA-6603 review.
func TestComputeNextRun_CronHonoursTimezone(t *testing.T) {
	cs := NewCronService(filepath.Join(t.TempDir(), "cron", "jobs.json"), nil)

	// 2026-01-01 07:30 UTC = 08:30 in Europe/Madrid (CET, UTC+1).
	now := time.Date(2026, 1, 1, 7, 30, 0, 0, time.UTC).UnixMilli()

	utc := CronSchedule{Kind: "cron", Expr: "0 9 * * *"}
	gotUTC := cs.ComputeNextRun(&utc, now)
	if gotUTC == nil {
		t.Fatalf("utc schedule: no next run")
	}
	wantUTC := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC).UnixMilli()
	if *gotUTC != wantUTC {
		t.Errorf("utc: got %v, want %v", time.UnixMilli(*gotUTC).UTC(), time.UnixMilli(wantUTC).UTC())
	}

	madrid := CronSchedule{Kind: "cron", Expr: "0 9 * * *", TZ: "Europe/Madrid"}
	gotMadrid := cs.ComputeNextRun(&madrid, now)
	if gotMadrid == nil {
		t.Fatalf("madrid schedule: no next run")
	}
	wantMadrid := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC).UnixMilli()
	if *gotMadrid != wantMadrid {
		t.Errorf("madrid: got %v, want %v", time.UnixMilli(*gotMadrid).UTC(), time.UnixMilli(wantMadrid).UTC())
	}
}

// An unknown zone must not kill the schedule: it falls back to UTC.
func TestComputeNextRun_UnknownTimezoneFallsBackToUTC(t *testing.T) {
	cs := NewCronService(filepath.Join(t.TempDir(), "cron", "jobs.json"), nil)
	now := time.Date(2026, 1, 1, 7, 30, 0, 0, time.UTC).UnixMilli()

	sched := CronSchedule{Kind: "cron", Expr: "0 9 * * *", TZ: "Mars/Olympus_Mons"}
	got := cs.ComputeNextRun(&sched, now)
	if got == nil {
		t.Fatalf("no next run for an unknown zone")
	}
	want := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC).UnixMilli()
	if *got != want {
		t.Errorf("unknown tz: got %v, want %v", time.UnixMilli(*got).UTC(), time.UnixMilli(want).UTC())
	}
}
