package goui

import (
	"sync"
	"time"
)

const (
	echoBypassWindow   = 120 * time.Millisecond
	echoQuietByteLimit = 512
	maxEchoCredits     = 4
)

// The UI and publication pump share one small critical section per
// terminal. No rendering, I/O or waiting for a snapshot holds this lock.
type echoWindow struct {
	mu            sync.Mutex
	inputs        [maxEchoCredits]time.Time
	count         int
	sequence      uint64
	previousBytes int64
	seen          bool
}

type echoCredit struct {
	at       time.Time
	sequence uint64
}

func (e *echoWindow) dropFirst() {
	e.count--
	copy(e.inputs[:e.count], e.inputs[1:e.count+1])
	e.inputs[e.count] = time.Time{}
}

func (e *echoWindow) expire(now time.Time) {
	for e.count > 0 && now.Sub(e.inputs[0]) >= echoBypassWindow {
		e.dropFirst()
	}
}

func (t *terminalClient) noteInputEcho(now time.Time) {
	e := &t.echo
	e.mu.Lock()
	t.inputAt.Store(now.UnixNano())
	total := t.outputBytes.Load()
	streaming := e.seen && total-e.previousBytes > echoQuietByteLimit
	e.previousBytes = total
	e.seen = true
	e.sequence++
	if streaming {
		// Old credits must not become usable again on the next quiet input.
		e.count = 0
		e.mu.Unlock()
		countNativeWork("count.echo_stream_suppressed", 1)
		return
	}
	e.expire(now)
	if e.count == len(e.inputs) {
		e.dropFirst()
	}
	e.inputs[e.count] = now
	e.count++
	e.mu.Unlock()
}

func (t *terminalClient) nextEcho(now time.Time) (echoCredit, bool) {
	e := &t.echo
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expire(now)
	if e.count == 0 || now.Before(e.inputs[0]) {
		return echoCredit{}, false
	}
	return echoCredit{e.inputs[0], e.sequence - uint64(e.count) + 1}, true
}

func (t *terminalClient) echoBypass(now time.Time) bool {
	_, ok := t.nextEcho(now)
	return ok
}

// While the pump built its snapshot the selected credit might have
// expired or been evicted. Never debit a later input in its place.
func (t *terminalClient) consumeEchoCredit(credit echoCredit) {
	e := &t.echo
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.count > 0 && e.sequence-uint64(e.count)+1 == credit.sequence {
		e.dropFirst()
	}
}
