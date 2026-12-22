package gosupervisor

import (
	"net"
	"testing"

	"github.com/google/uuid"
)

// Exhaustively verify Client's FIFO pending-reply queue, cancelled-request
// tombstone alignment, terminal-ID mismatch fail-closed behavior, cross-slot
// isolation, and retired-generation event filtering.
func TestClientFIFOAndGenerationProof(t *testing.T) {
	newBareClient := func() (*Client, net.Conn) {
		a, b := net.Pipe()
		return &Client{
			conn:        a,
			events:      make(map[string]chan Event),
			generations: make(map[string]uint64),
			closed:      make(chan struct{}),
		}, b
	}

	// 1. Exhaustive 3-request schedules on a single slot: every combination of
	// cancelled/active mask (2^3 = 8) x terminal-ID assignment ({A,B}^3 = 8)
	// x reply slots ({spawned, attached, foreground}) = 192 schedules.
	schedules := 0
	ids := []string{uuid.NewString(), uuid.NewString()}
	for _, slot := range []int{spawnedSlot, attachedSlot, foregroundSlot} {
		for cancelMask := 0; cancelMask < 8; cancelMask++ {
			for idMask := 0; idMask < 8; idMask++ {
				schedules++
				c, peer := newBareClient()
				chs := make([]chan any, 3)
				wantIDs := make([]string, 3)
				for i := 0; i < 3; i++ {
					wantIDs[i] = ids[(idMask>>i)&1]
					chs[i] = make(chan any, 1)
					c.pending[slot] = append(c.pending[slot], &pendingReply{id: wantIDs[i], ch: chs[i]})
					if slot == attachedSlot {
						c.events[wantIDs[i]] = make(chan Event, 4)
					}
				}
				// Interleave a request on an unrelated slot to verify slot isolation.
				listedCh := make(chan any, 1)
				c.pending[listedSlot] = append(c.pending[listedSlot], &pendingReply{id: "", ch: listedCh})

				// Deliver replies in exact wire FIFO order. Cancelled waiters keep
				// their buffered tombstone channel and are simply never read.
				for i := 0; i < 3; i++ {
					var reply any
					switch slot {
					case spawnedSlot:
						reply = spawnedResponse{ID: wantIDs[i], PID: 100 + i}
					case attachedSlot:
						reply = attachedResponse{ID: wantIDs[i], PID: 100 + i, Generation: uint64(i + 1)}
					case foregroundSlot:
						reply = foregroundResponse{ID: wantIDs[i], Group: 200 + i}
					}
					c.deliver(slot, reply)
				}
				c.deliver(listedSlot, listedResponse{Terminals: []listedTerminal{{ID: ids[0], PID: 1}}})

				// Every non-cancelled waiter must receive its exact own reply.
				for i := 0; i < 3; i++ {
					if cancelMask&(1<<i) != 0 {
						continue
					}
					select {
					case got := <-chs[i]:
						switch v := got.(type) {
						case spawnedResponse:
							if v.ID != wantIDs[i] || v.PID != 100+i {
								t.Fatalf("spawned mismatch at %d: %+v", i, v)
							}
						case attachedResponse:
							if v.ID != wantIDs[i] || v.PID != 100+i || v.Generation != uint64(i+1) {
								t.Fatalf("attached mismatch at %d: %+v", i, v)
							}
						case foregroundResponse:
							if v.ID != wantIDs[i] || v.Group != 200+i {
								t.Fatalf("foreground mismatch at %d: %+v", i, v)
							}
						}
					default:
						t.Fatalf("slot=%d cancel=%03b id=%03b: waiter %d starved", slot, cancelMask, idMask, i)
					}
				}
				select {
				case <-listedCh:
				default:
					t.Fatal("listedSlot reply lost")
				}
				select {
				case <-c.closed:
					t.Fatalf("slot=%d cancel=%03b id=%03b: valid FIFO closed client", slot, cancelMask, idMask)
				default:
				}
				if len(c.pending[slot]) != 0 || len(c.pending[listedSlot]) != 0 {
					t.Fatal("pending queue not drained")
				}
				_ = c.Close()
				_ = peer.Close()
			}
		}
	}

	// 2. Terminal-ID mismatch MUST fail-closed on every ID-bearing slot and
	// never deliver the wrong terminal's reply to the waiter.
	for _, slot := range []int{spawnedSlot, attachedSlot, foregroundSlot} {
		c, peer := newBareClient()
		ch := make(chan any, 1)
		c.pending[slot] = append(c.pending[slot], &pendingReply{id: ids[0], ch: ch})
		var wrong any
		switch slot {
		case spawnedSlot:
			wrong = spawnedResponse{ID: ids[1], PID: 9}
		case attachedSlot:
			wrong = attachedResponse{ID: ids[1], PID: 9, Generation: 1}
		case foregroundSlot:
			wrong = foregroundResponse{ID: ids[1], Group: 9}
		}
		c.deliver(slot, wrong)
		select {
		case v := <-ch:
			t.Fatalf("slot=%d delivered mismatched reply %+v", slot, v)
		default:
		}
		select {
		case <-c.closed:
		default:
			t.Fatalf("slot=%d mismatch did not fail-close client", slot)
		}
		_ = peer.Close()
	}

	// 3. Generation isolation: publish & publishEvent must drop all events from
	// retired or future generations and only accept exact current generation.
	c, peer := newBareClient()
	termID := uuid.New()
	key := termID.String()
	ch := make(chan Event, 8)
	c.events[key] = ch
	c.generations[key] = 5
	for gen := uint64(0); gen <= 8; gen++ {
		c.publish(outputHeader{id: termID, generation: gen, offset: gen}, []byte("x"))
		c.publishEvent(key, gen, Event{Kind: EventResize, Lines: uint16(gen), Columns: 80})
		c.publishEvent(key, gen, Event{Kind: EventExit, ExitCode: int32(gen)})
	}
	if len(ch) != 3 {
		t.Fatalf("generation filter delivered %d events, want exactly 3", len(ch))
	}
	for _, wantKind := range []EventKind{EventOutput, EventResize, EventExit} {
		ev := <-ch
		if ev.Kind != wantKind {
			t.Fatalf("got kind=%v want %v", ev.Kind, wantKind)
		}
	}
	_ = c.Close()
	_ = peer.Close()
	t.Logf("fifo schedules=%d", schedules)
}
