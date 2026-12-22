package goclient

import (
	"context"
	"net"
	"testing"

	"github.com/google/uuid"
)

// Exhaustively verify TerminalSubscription ownership over parent.terminalSubscriptions
// and parent.terminalInputs[id]: closing a stale or replaced subscription must
// never remove a newer subscription's input session, double-Close is idempotent,
// and parent.Close() cleans every active subscription.
func TestSubscriptionOwnershipProof(t *testing.T) {
	newStubSession := func() (*Session, net.Conn) {
		a, b := net.Pipe()
		return &Session{
			conn:                  a,
			done:                  make(chan struct{}),
			terminalSubscriptions: make(map[*TerminalSubscription]struct{}),
			terminalInputs:        make(map[uuid.UUID]*Session),
		}, b
	}

	makeSub := func(parent *Session, id uuid.UUID, registerInput bool) (*TerminalSubscription, net.Conn) {
		stream, peer := newStubSession()
		_, cancel := context.WithCancel(context.Background())
		ev := make(chan TerminalPush, 2)
		close(ev)
		sub := &TerminalSubscription{
			Events:  ev,
			id:      id,
			parent:  parent,
			session: stream,
			done:    make(chan struct{}),
			cancel:  cancel,
		}
		parent.terminalMu.Lock()
		parent.terminalSubscriptions[sub] = struct{}{}
		if registerInput {
			parent.terminalInputs[id] = stream
		}
		parent.terminalMu.Unlock()
		return sub, peer
	}

	// Exhaustive 3-subscription permutations of close order (3! = 6) x
	// target-ID assignment ({A,B}^3 = 8) x registration mode = 96 schedules.
	idA, idB := uuid.New(), uuid.New()
	perms := [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	schedules := 0
	for idMask := 0; idMask < 8; idMask++ {
		for _, staleFailed := range []bool{false, true} {
			for _, order := range perms {
				schedules++
				parent, pPeer := newStubSession()
				subs := make([]*TerminalSubscription, 3)
				peers := make([]net.Conn, 3)
				subIDs := make([]uuid.UUID, 3)
				// Track ground-truth owner of terminalInputs[id]: last registered subscription
				// for that id (registration happens in creation order 0 -> 1 -> 2).
				owner := map[uuid.UUID]*TerminalSubscription{}
				alive := [3]bool{true, true, true}
				for i := 0; i < 3; i++ {
					if (idMask>>i)&1 == 0 {
						subIDs[i] = idA
					} else {
						subIDs[i] = idB
					}
					// If staleFailed is true, sub 0 simulates a failed attach that
					// registered in terminalSubscriptions but never claimed terminalInputs.
					regInput := !(staleFailed && i == 0)
					subs[i], peers[i] = makeSub(parent, subIDs[i], regInput)
					if regInput {
						owner[subIDs[i]] = subs[i]
					}
				}

				for _, idx := range order {
					_ = subs[idx].Close()
					// Idempotent second close must never disturb a replacement.
					_ = subs[idx].Close()
					alive[idx] = false
					if owner[subIDs[idx]] == subs[idx] {
						delete(owner, subIDs[idx])
					}
					parent.terminalMu.Lock()
					wantCount := 0
					for i, ok := range alive {
						_, present := parent.terminalSubscriptions[subs[i]]
						if present != ok {
							parent.terminalMu.Unlock()
							t.Fatalf("sub %d present=%v want %v", i, present, ok)
						}
						if ok {
							wantCount++
						}
					}
					if len(parent.terminalSubscriptions) != wantCount {
						parent.terminalMu.Unlock()
						t.Fatalf("subscription count=%d want %d", len(parent.terminalSubscriptions), wantCount)
					}
					for _, id := range []uuid.UUID{idA, idB} {
						got := parent.terminalInputs[id]
						var want *Session
						if o := owner[id]; o != nil {
							want = o.session
						}
						if got != want {
							parent.terminalMu.Unlock()
							t.Fatalf("idMask=%03b staleFailed=%v order=%v after close %d: terminalInputs[%s]=%p want %p",
								idMask, staleFailed, order, idx, id, got, want)
						}
					}
					parent.terminalMu.Unlock()
				}
				_ = parent.Close()
				_ = pPeer.Close()
				for _, p := range peers {
					_ = p.Close()
				}
			}
		}
	}

	// Verify parent.Close() sweeps every remaining subscription and input handle.
	parent, pPeer := newStubSession()
	s1, peer1 := makeSub(parent, idA, true)
	s2, peer2 := makeSub(parent, idA, true)
	s3, peer3 := makeSub(parent, idB, true)
	_ = parent.Close()
	parent.terminalMu.Lock()
	remSubs, remInputs := len(parent.terminalSubscriptions), len(parent.terminalInputs)
	parent.terminalMu.Unlock()
	if remSubs != 0 || remInputs != 0 {
		t.Fatalf("parent.Close left subs=%d inputs=%d", remSubs, remInputs)
	}
	for i, s := range []*TerminalSubscription{s1, s2, s3} {
		select {
		case <-s.done:
		default:
			t.Fatalf("sub %d not closed by parent.Close", i)
		}
	}
	_ = pPeer.Close()
	_ = peer1.Close()
	_ = peer2.Close()
	_ = peer3.Close()
	t.Logf("subscription ownership schedules=%d", schedules)
}
