package goui

import (
	"testing"
	"time"
)

// Finite quotient of the queue transitions under monotonic input times.
// For ordered timestamps any expired set is a prefix. A publish can
// return before or after any subsequent input, expiration or eviction.
func TestEchoProof(t *testing.T) {
	now := time.Unix(1, 0)
	transitions := 0
	for count := 0; count <= 4; count++ {
		for expired := 0; expired <= count; expired++ {
			for _, age := range []time.Duration{120 * time.Millisecond, 121 * time.Millisecond} {
				for _, bytes := range []int64{0, 3, 512, 513, 65536} {
					for _, seq := range []uint64{10, ^uint64(0)} {
						checkEchoTransition(t, now, count, expired, age, bytes, seq)
						transitions++
					}
				}
			}
		}
	}
	if transitions != 300 {
		t.Fatal(transitions)
	}
	// The initial replay is exempt. Even a burst of equal timestamps has
	// distinct credits, all expiring at the exact boundary.
	term := &terminalClient{}
	term.outputBytes.Store(65536)
	for i := 1; i <= 10; i++ {
		term.noteInputEcho(now)
		if term.echo.count != min(i, 4) {
			t.Fatal("wrong burst capacity")
		}
	}
	// A publish sampled before the earliest queued input must not grant a
	// negative-latency bypass or drop the future-timestamped credit.
	if credit, ok := term.nextEcho(now.Add(-time.Nanosecond)); ok || credit != (echoCredit{}) || term.echo.count != 4 {
		t.Fatalf("backward clock granted bypass or mutated queue: credit=%v ok=%v count=%d", credit, ok, term.echo.count)
	}
	if !term.echoBypass(now) || term.echoBypass(now.Add(120*time.Millisecond)) || term.echo.count != 0 || !term.echo.inputs[0].IsZero() {
		t.Fatal("wrong expiry boundary")
	}
	t.Logf("queue transitions=%d", transitions)
}

func checkEchoTransition(t *testing.T, now time.Time, count, expired int, age time.Duration, bytes int64, seq uint64) {
	term := &terminalClient{}
	e := &term.echo
	e.count, e.sequence, e.seen = count, seq, true
	var want []echoCredit
	for i := 0; i < count; i++ {
		at := now.Add(-age)
		if i >= expired {
			at = now.Add(-120*time.Millisecond + time.Duration(i+1)*time.Nanosecond)
			want = append(want, echoCredit{at, seq - uint64(count-i-1)})
		}
		e.inputs[i] = at
	}
	old := echoCredit{e.inputs[0], seq - uint64(count) + 1}
	term.outputBytes.Store(bytes)
	term.noteInputEcho(now)
	if bytes > 512 {
		want = nil
	} else {
		want = append(want, echoCredit{now, seq + 1})
		if len(want) > 4 {
			want = want[1:]
		}
	}
	first, eligible := term.nextEcho(now)
	if eligible != (len(want) > 0) || eligible && first != want[0] || e.count != len(want) {
		t.Fatalf("wrong candidate n=%d expired=%d bytes=%d seq=%d", count, expired, bytes, seq)
	}
	if count > 0 {
		term.consumeEchoCredit(old)
		if len(want) > 0 && want[0] == old {
			want = want[1:]
		}
	}
	for len(want) > 0 {
		got, ok := term.nextEcho(now)
		if !ok || got != want[0] || e.count != len(want) {
			t.Fatalf("n=%d expired=%d bytes=%d seq=%d got=%v want=%v", count, expired, bytes, seq, got, want)
		}
		term.consumeEchoCredit(got)
		term.consumeEchoCredit(got)
		want = want[1:]
	}
	if term.echoBypass(now) || e.count != 0 {
		t.Fatal("surplus bypass")
	}
}
