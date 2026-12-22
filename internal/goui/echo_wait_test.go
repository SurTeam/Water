package goui

import (
	"testing"
	"time"
)

func TestPresentMissDisablesEchoWait(t *testing.T) {
	w := &EbitengineWindow{}
	start := time.Unix(1, 0)
	w.notePresentedFrame(start)
	w.notePresentedFrame(start.Add(time.Second / 60))
	if w.presentMisses.Load() != 0 {
		t.Fatal("healthy frame counted as a miss")
	}
	w.notePresentedFrame(start.Add(time.Second / 60).Add(time.Second / 30))
	if w.presentMisses.Load() != 1 {
		t.Fatalf("dropped frame not counted: %d", w.presentMisses.Load())
	}
	// An idle gap is not a dropped frame.
	w.notePresentedFrame(start.Add(time.Second))
	if w.presentMisses.Load() != 1 {
		t.Fatal("idle gap counted as a miss")
	}
	if interval := w.frameInterval(); interval < time.Second/240 || interval > time.Second/30 {
		t.Fatalf("frame interval out of range: %v", interval)
	}
	// A frame that waited for its echo and still missed the presentation counts
	// against the wait; enough of them disable it. Each round pins the measured
	// period to 60Hz so a dropped frame stays detectable.
	now := start.Add(2 * time.Second)
	for i := 0; i < echoWaitMissLimit; i++ {
		w.frameIntervalNanos.Store(int64(time.Second / 60))
		w.lastDrawAt = now
		now = now.Add(time.Second / 30)
		w.echoWaitArmed = true
		w.notePresentedFrame(now)
	}
	if w.echoWaitDisabledUntil.IsZero() {
		t.Fatal("repeated present misses did not disable the echo wait")
	}
}

func TestEchoInputPathDoesNotAllocate(t *testing.T) {
	term := &terminalClient{echoSignal: make(chan struct{}, 1)}
	c := &WorkspaceClient{}
	now := time.Now()
	allocs := testing.AllocsPerRun(200, func() {
		term.noteInputEcho(now)
		credit, _ := term.nextEcho(now)
		term.consumeEchoCredit(credit)
		c.echoWaitTerm.Store(term)
		c.echoWaitTerm.Swap(nil)
	})
	if allocs != 0 {
		t.Fatalf("input echo path allocated %.2f objects per key", allocs)
	}
}
