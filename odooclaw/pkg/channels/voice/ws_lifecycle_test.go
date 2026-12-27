package voice

import (
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// stallConn simulates a stalled WebSocket peer (frozen tab, buggy or
// malicious client): every write blocks forever UNLESS the call armed a
// write deadline first, in which case the write fails with a timeout error
// like gorilla does when the deadline expires. It exists so the B1 slot
// leak (NRA-6813) can be tested deterministically, without filling real
// TCP buffers.
type stallConn struct {
	deadlineArmed atomic.Bool
	closed        atomic.Int32
	controlWrites atomic.Int32
}

func (s *stallConn) ReadMessage() (int, []byte, error) {
	return websocket.TextMessage, nil, io.EOF
}

func (s *stallConn) WriteJSON(v any) error { return s.write() }

func (s *stallConn) WriteMessage(int, []byte) error { return s.write() }

func (s *stallConn) write() error {
	if !s.deadlineArmed.Load() {
		// Unbounded write: this is what blocks closeCall forever today.
		time.Sleep(30 * time.Second)
		return errors.New("unbounded write finished late")
	}
	return errors.New("write deadline exceeded")
}

func (s *stallConn) WriteControl(int, []byte, time.Time) error {
	s.controlWrites.Add(1)
	return nil
}

func (s *stallConn) SetWriteDeadline(time.Time) error {
	s.deadlineArmed.Store(true)
	return nil
}

func (s *stallConn) Close() error {
	s.closed.Store(1)
	return nil
}

// newStalledCall registers a real call in the channel and swaps its conn
// for the stalled-peer fake. The caller must closeCall to release the slot.
func newStalledCall(t *testing.T, env *testEnv) (*Call, *stallConn) {
	t.Helper()
	call, denial := env.ch.acquire("42")
	if denial != "" {
		t.Fatalf("acquire: %s", denial)
	}
	sc := &stallConn{}
	call.conn = sc
	return call, sc
}

// TestWebCallSendEventArmsWriteDeadline is the B1 contract: every server
// write must carry a bounded deadline, so a peer that stopped reading
// surfaces as a write error instead of blocking the call goroutines.
func TestWebCallSendEventArmsWriteDeadline(t *testing.T) {
	env := newTestEnv(t, nil)
	call, sc := newStalledCall(t, env)
	defer call.closeCall(OutcomeCompleted)

	done := make(chan struct{})
	go func() {
		call.sendEvent(wsEvent{Type: "state", State: StateListening})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("sendEvent blocked on a stalled peer: no write deadline armed (B1)")
	}
	if !sc.deadlineArmed.Load() {
		t.Fatal("sendEvent wrote without arming SetWriteDeadline first")
	}
}

// TestWebCallCloseCallCompletesWithStalledWriter is the slot-leak regression
// (B1): with MaxConcurrentCalls=2, two stalled clients used to freeze
// closeCall before conn.Close()/release(), disabling the voice channel
// until the gateway restarted. closeCall must always finish, close the conn
// and give the slot back.
func TestWebCallCloseCallCompletesWithStalledWriter(t *testing.T) {
	env := newTestEnv(t, nil)
	call, sc := newStalledCall(t, env)

	done := make(chan struct{})
	go func() {
		call.closeCall(OutcomeSilenceTimeout)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("closeCall blocked on a stalled writer before Close/release: slot leaked (B1)")
	}
	if sc.closed.Load() == 0 {
		t.Fatal("closeCall never closed the stalled connection")
	}
	if sc.controlWrites.Load() == 0 {
		t.Fatal("closeCall never sent the WebSocket close frame")
	}
	env.ch.callsMu.Lock()
	live := len(env.ch.calls)
	env.ch.callsMu.Unlock()
	if live != 0 {
		t.Fatalf("call slot not released: %d live calls remain", live)
	}
}
