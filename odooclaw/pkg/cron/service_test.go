package cron

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveStore_FilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file permission bits are not enforced on Windows")
	}

	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "cron", "jobs.json")

	cs := NewCronService(storePath, nil)

	_, err := cs.AddJob("test", CronSchedule{Kind: "every", EveryMS: int64Ptr(60000)}, "hello", false, "cli", "direct")
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}

	info, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}

	perm := info.Mode().Perm()
	if perm != 0o600 {
		t.Errorf("cron store has permission %04o, want 0600", perm)
	}
}

func int64Ptr(v int64) *int64 {
	return &v
}

// An old jobs.json without the session fields (NRA-6107) must load without
// error: the fields are omitempty, so a store written before this change
// still parses.
func TestCronStore_LoadWithoutSessionFields(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "jobs.json")

	legacy := `{
	  "version": 1,
	  "jobs": [
	    {
	      "id": "legacy-1",
	      "name": "Old job",
	      "enabled": true,
	      "schedule": {"kind": "every", "everyMs": 60000},
	      "payload": {"kind": "agent_turn", "message": "hi", "deliver": false, "channel": "cli", "to": "direct"},
	      "state": {"nextRunAtMs": 1765200000000},
	      "createdAtMs": 1765100000000,
	      "updatedAtMs": 1765100000000,
	      "deleteAfterRun": false
	    }
	  ]
	}`
	if err := os.WriteFile(storePath, []byte(legacy), 0o600); err != nil {
		t.Fatalf("write store: %v", err)
	}

	cs := NewCronService(storePath, nil)
	jobs := cs.ListJobs(true)
	if len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(jobs))
	}
	if jobs[0].Payload.SessionID != "" || jobs[0].Payload.SessionUser != "" {
		t.Fatalf("session fields must default to empty: %+v", jobs[0].Payload)
	}
}
