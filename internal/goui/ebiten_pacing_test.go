package goui

import (
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/hajimehoshi/ebiten/v2"
)

func TestPhysicalKeyRepeatUsesTimeWithoutCatchUpBursts(t *testing.T) {
	for _, cadence := range []time.Duration{time.Second / 60, time.Second / 120} {
		var r nativeKeyRepeater
		start := time.Unix(1, 0)
		if !r.ready(ebiten.KeyBackspace, true, start) {
			t.Fatal("first press missing")
		}
		for elapsed := cadence; elapsed < 350*time.Millisecond; elapsed += cadence {
			if r.ready(ebiten.KeyBackspace, true, start.Add(elapsed)) {
				t.Fatal("repeat delay depends on refresh rate")
			}
		}
		now := start.Add(time.Second)
		if !r.ready(ebiten.KeyBackspace, true, now) || r.ready(ebiten.KeyBackspace, true, now) {
			t.Fatal("missed repeats replayed in a burst")
		}
		if r.ready(ebiten.KeyBackspace, true, now.Add(49*time.Millisecond)) || !r.ready(ebiten.KeyBackspace, true, now.Add(50*time.Millisecond)) {
			t.Fatal("repeat interval differs")
		}
		r.ready(ebiten.KeyBackspace, false, now)
		if !r.ready(ebiten.KeyBackspace, true, now) {
			t.Fatal("new press did not reset repeat state")
		}
	}
}

func TestPhysicalKeyRepeatPreservesCadenceBetweenPolls(t *testing.T) {
	const initial, interval = 100 * time.Millisecond, 35 * time.Millisecond
	for _, poll := range []time.Duration{time.Second / 60, time.Second / 120} {
		r := nativeKeyRepeater{initial: initial, repeat: interval}
		start := time.Unix(1, 0)
		r.ready(ebiten.KeyBackspace, true, start)
		repeats := 0
		for elapsed := poll; elapsed < time.Second; elapsed += poll {
			if r.ready(ebiten.KeyBackspace, true, start.Add(elapsed)) {
				repeats++
			}
			want := 0
			if elapsed >= initial {
				want = 1 + int((elapsed-initial)/interval)
			}
			if repeats != want {
				t.Fatalf("poll %v at %v: got %d repeats, want %d", poll, elapsed, repeats, want)
			}
		}
	}
}

func TestIMEConsumedKeysStaySuppressedUntilRelease(t *testing.T) {
	for _, k := range []ebiten.Key{ebiten.KeyEnter, ebiten.KeyBackspace, ebiten.KeyArrowDown} {
		var r nativeKeyRepeater
		now := time.Unix(1, 0)
		pressed := func(key ebiten.Key) bool { return key == k }
		r.consumePressed([]ebiten.Key{k})
		for _, elapsed := range []time.Duration{time.Second / 60, time.Second} {
			r.observeReleases(pressed)
			if r.ready(k, true, now.Add(elapsed)) {
				t.Fatalf("IME consumed key %v was sent again", k)
			}
		}
		// A release can occur while composition still owns the frame.
		r.consumePressed(nil)
		if !r.ready(k, true, now.Add(2*time.Second)) {
			t.Fatalf("fresh press %v was suppressed", k)
		}
	}
}

func TestIMEConsumedChordTracksOnlyCurrentSnapshot(t *testing.T) {
	var r nativeKeyRepeater
	now := time.Unix(1, 0)
	r.ready(ebiten.KeyBackspace, true, now)
	r.consumePressed([]ebiten.Key{ebiten.KeyBackspace, ebiten.KeyEnter})
	if r.ready(ebiten.KeyBackspace, true, now.Add(time.Second)) || r.ready(ebiten.KeyEnter, true, now.Add(time.Second)) {
		t.Fatal("IME-owned chord leaked to physical input")
	}
	r.consumePressed([]ebiten.Key{ebiten.KeyEnter})
	if !r.ready(ebiten.KeyBackspace, true, now.Add(2*time.Second)) || r.ready(ebiten.KeyEnter, true, now.Add(2*time.Second)) {
		t.Fatal("only the released key should be available for a fresh press")
	}
}

func TestFieldCursorBlinksCoversEditorFields(t *testing.T) {
	c := NewWorkspaceClientWithConnection(nil, nil, goconfig.Default(), "")
	w := &EbitengineWindow{views: map[*WorkspaceClient]*nativeView{}}
	v := w.view(c)
	if w.fieldCursorBlinks(c) {
		t.Fatal("no focused field would blink")
	}
	v.remoteFocused = true
	if w.fieldCursorBlinks(c) {
		t.Fatal("remote field without an open form would blink")
	}
	c.connectionMu.Lock()
	c.remoteFormVisible = true
	c.connectionMu.Unlock()
	if !w.fieldCursorBlinks(c) {
		t.Fatal("focused remote field would not blink")
	}
	v.remoteFocused = false
	c.layoutMu.Lock()
	c.settings.visible = true
	c.settings.focus = 1
	c.layoutMu.Unlock()
	if !w.fieldCursorBlinks(c) {
		t.Fatal("focused settings field would not blink")
	}
	v.rename = &nativeRename{}
	if !w.fieldCursorBlinks(c) {
		t.Fatal("rename field would not blink")
	}
}

func TestKeyRepeaterObserveOnlyScansTrackedKeysWhenNotConsuming(t *testing.T) {
	var r nativeKeyRepeater
	now := time.Unix(1, 0)
	if !r.ready(ebiten.KeyBackspace, true, now) {
		t.Fatal("initial press not ready")
	}
	r.consumed = map[ebiten.Key]bool{ebiten.KeyEnter: true}
	calls := 0
	r.observeReleases(func(k ebiten.Key) bool {
		calls++
		return k == ebiten.KeyBackspace
	})
	if calls != 2 {
		t.Fatalf("expected only tracked keys to be queried, got %d calls", calls)
	}
	if _, ok := r.next[ebiten.KeyBackspace]; !ok {
		t.Fatal("held key was cleared")
	}
	if r.consumed[ebiten.KeyEnter] {
		t.Fatal("released consumed key was not cleared")
	}
}

func TestDisplayRefreshRateAdaptsFrameIntervalAndCadence(t *testing.T) {
	w := &EbitengineWindow{}
	// Default before any monitor or presentation measurement is 60Hz.
	if got, want := w.frameInterval(), time.Second/60; got != want {
		t.Fatalf("default frameInterval=%v want=%v", got, want)
	}
	// ProMotion 120Hz monitor seeds frameInterval, publicationPeriod, and pending schedule delay.
	w.displayRefreshHz.Store(120)
	if got, want := w.frameInterval(), time.Second/120; got != want {
		t.Fatalf("120Hz frameInterval=%v want=%v", got, want)
	}
	if got, want := publicationPeriod(w.frameInterval()), time.Second/120; got != want {
		t.Fatalf("120Hz publicationPeriod=%v want=%v", got, want)
	}
	if got, want := frameScheduleDelay(time.Unix(10, 0), true, false, w.frameInterval()), time.Second/120; got != want {
		t.Fatalf("120Hz pending schedule delay=%v want=%v", got, want)
	}
	// 240Hz monitor adapts up to 240Hz.
	w.displayRefreshHz.Store(240)
	if got, want := w.frameInterval(), time.Second/240; got != want {
		t.Fatalf("240Hz frameInterval=%v want=%v", got, want)
	}
	// Out-of-range refresh rates clamp to [30Hz, 240Hz].
	w.displayRefreshHz.Store(480)
	if got, want := w.frameInterval(), time.Second/240; got != want {
		t.Fatalf("480Hz clamped frameInterval=%v want=%v", got, want)
	}
	w.displayRefreshHz.Store(15)
	if got, want := w.frameInterval(), time.Second/30; got != want {
		t.Fatalf("15Hz clamped frameInterval=%v want=%v", got, want)
	}
}
