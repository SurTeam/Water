package goserver

import (
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/google/uuid"
)

// The session writer is the observable commit point. Reject a write
// outside the lifecycle lock, or before supervisor preservation is set.
type recoveryWriter struct {
	net.Conn
	s                     *Server
	failed, wrote, unsafe bool
}

func (w *recoveryWriter) Write(b []byte) (int, error) {
	w.wrote = true
	if w.s.lifecycleMu.TryLock() {
		w.s.lifecycleMu.Unlock()
		w.unsafe = true
	}
	if !w.s.preserveSupervisor.Load() {
		w.unsafe = true
	}
	if w.failed {
		return 0, io.ErrClosedPipe
	}
	return len(b), nil
}

// commandMu serializes requests. At the lifecycle lock, ordinary Close
// either already won or can run only after acknowledgement/rollback.
// Partition each guard by its truth value, including a duplicate request
// before the asynchronous Close starts. Check closure of the committed
// state under every possible next request outcome.
func TestRecoveryDecisionProof(t *testing.T) {
	const (
		committed = 1 << iota
		writeFails
		closing
		expired
		staleLayout
		wrongOwner
		wrongToken
		extraWindows
		noLease
		limit
	)
	token := uuid.New()
	raw, err := json.Marshal(map[string]uuid.UUID{"token": token})
	if err != nil {
		t.Fatal(err)
	}
	msg := goprotocol.WireMessage{Method: "recovery.shutdown", Params: raw}
	for mask := 0; mask < limit; mask++ {
		s := New("")
		a, b := net.Pipe()
		writer := &recoveryWriter{Conn: a, s: s, failed: mask&writeFails != 0}
		ss := &session{conn: writer, id: uuid.New()}
		lease := &recoveryLease{token: token, owner: ss.id, revision: s.model.Revision(), expires: time.Now().Add(time.Hour)}
		if mask&expired != 0 {
			lease.expires = time.Now().Add(-time.Hour)
		}
		if mask&staleLayout != 0 {
			lease.revision++
		}
		if mask&wrongOwner != 0 {
			lease.owner = uuid.New()
		}
		if mask&wrongToken != 0 {
			lease.token = uuid.New()
		}
		if mask&noLease == 0 {
			s.recovery.Store(lease)
		}
		if mask&extraWindows != 0 {
			s.sessions[ss] = struct{}{}
			s.sessions[&session{conn: b}] = struct{}{}
		}
		s.preserveSupervisor.Store(mask&committed != 0)
		if mask&closing != 0 {
			_ = s.Close()
		}
		wantActive := mask&committed != 0 || mask&(noLease|expired) == 0
		if s.recoveryActiveLocked() != wantActive || s.recoveryActive() != wantActive {
			t.Fatalf("mask=%09b incorrect admission decision", mask)
		}
		// WT5 binary input must honor the same lock-free recovery freeze.
		ss.opened = true
		binErr := s.handleBinaryInput(ss, &goprotocol.TerminalInputFrame{TerminalID: uuid.New(), Data: []byte("a")})
		if wantActive {
			if binErr == nil || binErr.Error() != "server recovery is in progress" {
				t.Fatalf("mask=%09b binary input bypassed recovery freeze: %v", mask, binErr)
			}
		} else if binErr != nil && binErr.Error() == "server recovery is in progress" {
			t.Fatalf("mask=%09b binary input wrongly rejected as recovery: %v", mask, binErr)
		}
		// Once recovery shutdown is committed, neither recovery.prepare nor
		// recovery.cancel may succeed or clear preserveSupervisor.
		if mask&committed != 0 {
			for _, method := range []string{"recovery.prepare", "recovery.cancel"} {
				m := goprotocol.WireMessage{Method: method, Params: raw}
				if err := s.recoveryRequest(ss, m); err == nil {
					t.Fatalf("mask=%09b %s succeeded after commit", mask, method)
				}
				if !s.preserveSupervisor.Load() {
					t.Fatalf("mask=%09b %s cleared preserveSupervisor", mask, method)
				}
			}
		}
		err := s.recoveryRequest(ss, msg)
		kept := s.preserveSupervisor.Load()
		_ = s.Close()
		_ = a.Close()
		_ = b.Close()
		if writer.unsafe || writer.wrote != (mask&^writeFails == 0) || (err == nil) != (mask == 0) || kept != (mask == 0 || mask&committed != 0) {
			t.Errorf("mask=%09b wrote=%t unsafe=%t kept=%t err=%v", mask, writer.wrote, writer.unsafe, kept, err)
		}
	}
	t.Logf("recovery decisions=%d", limit)
}
