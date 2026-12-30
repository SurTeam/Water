package goui

import (
	"maps"
	"slices"
	"time"

	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
)

// A fast byte stream does not require presenting every intermediate screen.
// Keep this clock aligned with the active display refresh rate (up to 240Hz,
// and never slower than 10Hz) so 120Hz ProMotion / 144Hz / 240Hz displays
// present at native smoothness while 30Hz/60Hz panels never queue unseen frames.
func publicationPeriod(frameInterval time.Duration) time.Duration {
	period := time.Second / 240
	if frameInterval > period {
		period = frameInterval
	}
	return min(period, time.Second/10)
}

// echoBypassRate caps how many input echoes may publish ahead of the shared
// window per connection even if the measured frame period is smaller. Within
// that ceiling, tokenBucket.take also respects the display publicationPeriod.
const echoBypassRate = 240

// tokenBucket is a bounded-rate gate with capacity one. It is owned by the
// pump goroutine, so it needs no locking.
type tokenBucket struct {
	last time.Time
	used bool
}

func (b *tokenBucket) take(now time.Time, period time.Duration) bool {
	// Round up to whole nanoseconds. Denials never move the refill time.
	const interval = (time.Second + echoBypassRate - 1) / echoBypassRate
	minInterval := max(interval, period)
	if b.used && now.Sub(b.last) < minInterval {
		return false
	}
	b.last, b.used = now, true
	return true
}

const (
	idleCoalesceIdle     = 4 * time.Millisecond
	idleCoalesceMax      = 8 * time.Millisecond
	idleCoalesceMaxBytes = 4096
)

// outputPublicationDelay returns how long pending output must wait before its
// snapshot is built. Non-echo streams follow the display's refresh cadence
// (clamped to [240Hz, 10Hz]); the input echo has its own bounded bypass.
//
// While output is continuous (within published+period), the shared cadence
// applies. Once that window has elapsed, bulk streams publish immediately so
// they never incur an extra display-period stall; small idle bursts wait
// briefly (scaled to at most period/3 idle and period*2/3 cap, preserving
// 4ms/8ms at 60Hz while staying sub-frame on 120Hz/240Hz displays).
func outputPublicationDelay(published, burstStart, burstLast, now time.Time, burstBytes int64, frameInterval time.Duration) time.Duration {
	period := publicationPeriod(frameInterval)
	if !published.IsZero() {
		if remaining := published.Add(period).Sub(now); remaining > 0 {
			return remaining
		}
	}
	if burstStart.IsZero() || burstBytes >= idleCoalesceMaxBytes {
		return 0
	}
	if burstLast.Before(burstStart) {
		burstLast = burstStart
	}
	idleDelay := min(idleCoalesceIdle, period/3)
	capDelay := min(idleCoalesceMax, period*2/3)
	deadline := burstLast.Add(idleDelay)
	if capDeadline := burstStart.Add(capDelay); capDeadline.Before(deadline) {
		deadline = capDeadline
	}
	return max(0, deadline.Sub(now))
}

// noteVisibleTerminals publishes the terminals this window is actually drawing.
// Output for anything else must not schedule a frame.
func (w *EbitengineWindow) noteVisibleTerminals(c *WorkspaceClient) {
	ids := make(map[uuid.UUID]struct{})
	if v := w.views[c]; v != nil {
		for _, pane := range v.panes {
			if pane.term != nil {
				ids[pane.term.id] = struct{}{}
			}
		}
	}
	w.visibleTerminals.Store(&ids)
}

// Keep idle maintenance independent of display cadence. Pending retries follow
// the active display period (clamped to [240Hz, 10Hz]), and a visible blinking
// cursor adds only its next phase deadline (600ms on, 400ms off).
func frameScheduleDelay(now time.Time, pending, blinking bool, frameInterval time.Duration) time.Duration {
	if pending {
		return publicationPeriod(frameInterval)
	}
	delay := time.Second
	if blinking {
		phase := time.Duration(now.UnixNano() % int64(time.Second))
		next := time.Second
		if phase < 600*time.Millisecond {
			next = 600 * time.Millisecond
		}
		delay = min(delay, next-phase)
	}
	return delay
}

func terminalCursorVisible(snap govt.Snapshot) bool {
	return !snap.CursorHide && snap.CursorX >= 0 && snap.CursorX < snap.Cols && snap.CursorY >= 0 && snap.CursorY < snap.Rows
}

type terminalAppearance struct {
	title            string
	progress         int
	hasProgress      bool
	programState     string
	programName      string
	hasProgramStatus bool
}

// A terminal can rewrite the same cells on every output tick. Compare the
// row hashes already used by the texture cache, even when the cells had to be
// rebuilt. Input modes and other nonvisual state still reach the live snapshot.
func terminalFrameChanged(before, after govt.Snapshot) bool {
	if before.Cols != after.Cols || before.Rows != after.Rows || before.YDisp != after.YDisp ||
		before.AltScreen != after.AltScreen || len(before.Images) != 0 || len(after.Images) != 0 ||
		!maps.Equal(before.ColorOverrides, after.ColorOverrides) {
		return true
	}
	visible := terminalCursorVisible(after)
	if terminalCursorVisible(before) != visible || visible &&
		(before.CursorX != after.CursorX || before.CursorY != after.CursorY ||
			before.CursorStyle != after.CursorStyle || before.CursorBlink != after.CursorBlink) {
		return true
	}
	return !slices.EqualFunc(before.RowsData, after.RowsData, func(a, b govt.Row) bool {
		return a.Hash == b.Hash
	})
}

func (w *EbitengineWindow) focusedCursorBlinks(c *WorkspaceClient) bool {
	if c == nil || !w.isFocused() || !windowChromeVisible(w) {
		return false
	}
	v := w.views[c]
	if v == nil {
		return false
	}
	// Editor fields (rename, settings, remote form) share the terminal
	// cursor's blink preference and phase, so their phase boundary must
	// also wake the frame scheduler while the field is focused.
	if w.fieldCursorBlinks(c) {
		return c.currentConfig().Terminal.CursorBlink
	}
	id, ok := c.activeTerminalID()
	if !ok {
		return false
	}
	for _, pane := range v.panes {
		if pane.term == nil || pane.term.id != id {
			continue
		}
		pane.term.mu.RLock()
		blink := pane.term.snapshot.CursorBlink && terminalCursorVisible(pane.term.snapshot)
		pane.term.mu.RUnlock()
		return blink
	}
	return false
}

// fieldCursorBlinks reports whether the focused input is an editor field
// (rename, settings row, remote form) rather than a terminal.
func (w *EbitengineWindow) fieldCursorBlinks(c *WorkspaceClient) bool {
	if w.isChatVisible() && w.currentRightPanelTab() == "agent" && w.chatFocused {
		return c != nil && c.currentConfig().Terminal.CursorBlink
	}
	v := w.views[c]
	if v == nil {
		return false
	}
	if v.rename != nil {
		return true
	}
	c.layoutMu.Lock()
	focused := c.settings.visible && c.settings.focus >= 0
	c.layoutMu.Unlock()
	if focused {
		return true
	}
	c.connectionMu.RLock()
	remoteVisible := c.remoteFormVisible
	c.connectionMu.RUnlock()
	return remoteVisible && v.remoteFocused
}

func ensureTerminalView(term *terminalClient) bool {
	if term == nil || !term.viewStale.Load() {
		return false
	}
	// A hidden terminal may still be parsing a large output event. Keep the
	// last immutable view and retry next frame instead of blocking the GUI.
	if !term.parseMu.TryLock() {
		return false
	}
	defer term.parseMu.Unlock()
	term.mu.Lock()
	defer term.mu.Unlock()
	if term.emu == nil || !term.viewStale.Swap(false) {
		return false
	}
	term.snapshot = term.emu.FrameSnapshot()
	return true
}

// Active input/output follows display presentation rather than two free-running
// 60Hz clocks. Idle/occluded windows sleep and retain their last rendered frame.
func (w *EbitengineWindow) updateFramePacing() {
	visible := windowChromeVisible(w)
	w.revealHold = nextRevealHold(w.revealHold, w.lastPacingVisible, visible)
	w.lastPacingVisible = visible
	active := w.continuousInput.Load() || len(w.queue) > 0 || time.Since(time.Unix(0, w.frameActivity.Load())) < 120*time.Millisecond
	if w.continuousInput.Load() {
		countNativeWork("count.continuous_input", 1)
	}
	// Enabling vsync in the same frame the window becomes visible makes Metal
	// wait on a display link that cannot produce a drawable until this thread
	// returns to the run loop. Keep event-paced frames until the reveal settles.
	mode := ebiten.FPSModeVsyncOffMinimum
	if visible && w.revealHold == 0 && active && !w.catchingUp {
		mode = ebiten.FPSModeVsyncOn
	}
	if ebiten.FPSMode() != mode {
		ebiten.SetFPSMode(mode)
	}
}

func windowChromeVisible(w *EbitengineWindow) bool {
	visible := !w.isMinimized()
	if platform, ok := w.platform.(interface{ chromeVisible() bool }); ok {
		visible = visible && platform.chromeVisible()
	} else if w.platform != nil {
		state := w.platform.Snapshot()
		visible = visible && state["hidden"] != true && state["occluded"] != true
	}
	return visible
}

// nextRevealHold counts down frames after the window becomes visible again.
// A positive value keeps presentation off the display link.
func nextRevealHold(hold int, wasVisible, visible bool) int {
	if !visible {
		return hold
	}
	if !wasVisible {
		return 8
	}
	if hold > 0 {
		return hold - 1
	}
	return 0
}

type nativeKeyRepeater struct {
	next     map[ebiten.Key]time.Time
	consumed map[ebiten.Key]bool
	initial  time.Duration
	repeat   time.Duration
}

func (r *nativeKeyRepeater) useSystemRepeat(initial, interval time.Duration) {
	if r.initial == 0 && initial > 0 {
		r.initial = initial
	}
	if r.repeat == 0 && interval > 0 {
		r.repeat = interval
	}
}

// Observe releases even on ticks owned by the IME. A consumed press must not
// become a new physical press on the following tick while it is still held.
func (r *nativeKeyRepeater) observeReleases(pressed func(ebiten.Key) bool) {
	for k := range r.next {
		if !pressed(k) {
			delete(r.next, k)
		}
	}
	for k := range r.consumed {
		if !pressed(k) {
			delete(r.consumed, k)
		}
	}
}

// Consume the same pressed-key snapshot that Update already sampled. No key
// from this frame may become a fresh physical press until it is released.
func (r *nativeKeyRepeater) consumePressed(keys []ebiten.Key) {
	clear(r.next)
	clear(r.consumed)
	if len(keys) != 0 && r.consumed == nil {
		r.consumed = make(map[ebiten.Key]bool)
	}
	for _, k := range keys {
		r.consumed[k] = true
	}
}

// Physical navigation/control keys repeat by elapsed time, independent of a
// 60Hz/120Hz display. Never replay missed repeats as a burst after a slow frame.
func (r *nativeKeyRepeater) ready(k ebiten.Key, pressed bool, now time.Time) bool {
	if !pressed {
		delete(r.next, k)
		delete(r.consumed, k)
		return false
	}
	if r.consumed[k] {
		return false
	}
	if r.next == nil {
		r.next = make(map[ebiten.Key]time.Time)
	}
	next, held := r.next[k]
	initial, interval := 350*time.Millisecond, 50*time.Millisecond
	if r.initial > 0 {
		initial = r.initial
	}
	if r.repeat > 0 {
		interval = r.repeat
	}
	if !held {
		r.next[k] = now.Add(initial)
		return true
	}
	if now.Before(next) {
		return false
	}
	// Normal polling jitter must not accumulate one partial frame per repeat.
	// After a stall, discard missed intervals rather than replaying them.
	if now.Sub(next) >= interval {
		next = now
	}
	r.next[k] = next.Add(interval)
	return true
}
