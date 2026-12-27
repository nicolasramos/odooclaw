package voice

import (
	"sync"
	"testing"
	"time"
)

// TestWebCallCloseCallTranscriptRace reproduces NRA-6813 B2: closeCall reads
// c.transcript AFTER releasing muMu, while a processTurn goroutine appends to
// it under that same lock. Run with -race: before the fix the detector flags
// the unsynchronized read; after the fix closeCall only uses the snapshot it
// copied under the lock, so the test is clean.
func TestWebCallCloseCallTranscriptRace(t *testing.T) {
	env := newTestEnv(t, nil)
	conn := env.dial(t)
	env.auth(t, conn, "42")
	readEvent(t, conn, 5*time.Second) // "ready"

	env.ch.callsMu.Lock()
	var call *Call
	for _, c := range env.ch.calls {
		call = c
		break
	}
	env.ch.callsMu.Unlock()
	if call == nil {
		t.Fatal("no active call registered after auth")
	}

	// Stand-in for the processTurn transcript append (call.go appends under
	// muMu): spin writes while closeCall runs.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			call.muMu.Lock()
			call.transcript = append(call.transcript, "user: hola")
			call.muMu.Unlock()
		}
	}()

	call.closeCall(OutcomeSilenceTimeout)
	close(stop)
	wg.Wait()

	if call.outcome != OutcomeSilenceTimeout {
		t.Fatalf("outcome = %q, want %q", call.outcome, OutcomeSilenceTimeout)
	}
}
