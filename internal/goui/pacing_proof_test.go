package goui

import (
	"math"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/govt"
)

// Pure-Go bounded exhaustive proofs directly executing all pacing, echo-wait,
// cursor-visibility, reveal-hold, token-bucket, and selection auto-scroll
// functions (complementing the Z3 AST-to-SMT proofs in scripts/formal/gui_test.go).
func TestPacingProof(t *testing.T) {
	t.Run("publicationPeriod", func(t *testing.T) {
		const floor = time.Second / 240
		const ceil = time.Second / 10
		frames := []time.Duration{
			-time.Second, -1, 0, 1,
			floor - 1, floor, floor + 1,
			time.Second / 144, time.Second / 120, time.Second / 60,
			time.Second / 30, time.Second / 20,
			ceil - 1, ceil, ceil + 1, time.Second,
		}
		var prev time.Duration
		for i, f := range frames {
			got := publicationPeriod(f)
			want := min(max(f, floor), ceil)
			if got != want {
				t.Fatalf("frame=%v: got=%v want=%v", f, got, want)
			}
			if got < floor || got > ceil {
				t.Fatalf("frame=%v: out of [%v, %v]: %v", f, floor, ceil, got)
			}
			if i > 0 && got < prev {
				t.Fatalf("non-monotonic: %v < %v", got, prev)
			}
			prev = got
		}
	})

	t.Run("echoWaitAllowed", func(t *testing.T) {
		checked := 0
		for _, focused := range []bool{false, true} {
			for _, visible := range []bool{false, true} {
				for _, catchingUp := range []bool{false, true} {
					for _, closing := range []bool{false, true} {
						got := echoWaitAllowed(focused, visible, catchingUp, closing)
						want := focused && visible && !catchingUp && !closing
						if got != want {
							t.Fatalf("(%t,%t,%t,%t): got=%t want=%t", focused, visible, catchingUp, closing, got, want)
						}
						checked++
					}
				}
			}
		}
		if checked != 16 {
			t.Fatalf("checked=%d want=16", checked)
		}
	})

	t.Run("echoWaitBudget", func(t *testing.T) {
		s := time.Second
		periods := []time.Duration{-s, 0, s / 1000, s / 240, s / 144, s / 120, s / 60, s / 30, s / 10}
		latencies := []time.Duration{
			-time.Millisecond, 0, 1, 100 * time.Microsecond, 500 * time.Microsecond,
			time.Millisecond, 1300 * time.Microsecond, 2 * time.Millisecond,
			2800 * time.Microsecond, 2850 * time.Microsecond, 4 * time.Millisecond, 20 * time.Millisecond,
		}
		for _, p := range periods {
			capBudget := p/6 - echoWaitOverhead
			// Include exact inclusion/cap boundary points for every period.
			testLatencies := append(append([]time.Duration(nil), latencies...),
				capBudget/2, capBudget, capBudget+echoFixedOffsets, capBudget+echoFixedOffsets+1)
			for _, l := range testLatencies {
				got := echoWaitBudget(p, l)
				feasible := l > 0 && capBudget > 0 && l <= capBudget+echoFixedOffsets
				want := time.Duration(0)
				if feasible {
					want = min(capBudget, 2*l)
				}
				if got != want {
					t.Fatalf("period=%v latency=%v: got=%v want=%v", p, l, got, want)
				}
				if got < 0 || (got > 0 && got > capBudget) {
					t.Fatalf("period=%v latency=%v: invalid budget %v (cap=%v)", p, l, got, capBudget)
				}
			}
		}
	})

	t.Run("tokenBucket", func(t *testing.T) {
		const interval = (time.Second + echoBypassRate - 1) / echoBypassRate
		// Zero-value time consumes initial burst once and blocks repeats.
		var zeroBucket tokenBucket
		if !zeroBucket.take(time.Time{}, 0) || zeroBucket.take(time.Time{}, 0) {
			t.Fatal("zero-time initial token failed")
		}
		// Exact interval boundary & backward-clock resilience (denials never move last).
		var b tokenBucket
		start := time.Unix(1, 0)
		if !b.take(start, 0) {
			t.Fatal("initial burst refused")
		}
		for _, dt := range []time.Duration{-time.Second, -1, 0, time.Millisecond, interval - 1} {
			if b.take(start.Add(dt), 0) {
				t.Fatalf("granted early/backward at dt=%v", dt)
			}
		}
		if !b.take(start.Add(interval), 0) {
			t.Fatal("not refilled at exact ceiling interval")
		}
		// Sustained multi-rate traces must never grant more than echoBypassRate times in any <1s span.
		for _, step := range []time.Duration{time.Millisecond, time.Second / 240, time.Second / 120, time.Second / 60, interval - 1, interval} {
			var rateBucket tokenBucket
			var grants []time.Time
			for now := start; now.Sub(start) < 2*time.Second; now = now.Add(step) {
				if rateBucket.take(now, 0) {
					if len(grants) > 0 && now.Sub(grants[len(grants)-1]) < interval {
						t.Fatalf("step=%v: consecutive grants closer than %v", step, interval)
					}
					grants = append(grants, now)
				}
			}
			for i, g := range grants {
				count := 0
				for j := i; j < len(grants) && grants[j].Sub(g) < time.Second; j++ {
					count++
				}
				if count > echoBypassRate {
					t.Fatalf("step=%v: %d grants inside 1s window (max %d)", step, count, echoBypassRate)
				}
			}
		}
		// Period parameter bounds echo bypass to the display refresh cadence.
		var displayBucket tokenBucket
		if !displayBucket.take(start, time.Second/120) {
			t.Fatal("initial 120Hz echo refused")
		}
		if displayBucket.take(start.Add(time.Second/240), time.Second/120) {
			t.Fatal("120Hz echo granted ahead of display period")
		}
		if !displayBucket.take(start.Add(time.Second/120), time.Second/120) {
			t.Fatal("120Hz echo not refilled at display period")
		}
	})

	t.Run("frameScheduleDelay", func(t *testing.T) {
		phases := []time.Duration{
			0, 1, time.Millisecond, 500 * time.Millisecond,
			599 * time.Millisecond, 600*time.Millisecond - 1,
			600 * time.Millisecond, 600*time.Millisecond + 1,
			999 * time.Millisecond, time.Second - 1,
		}
		frames := []time.Duration{0, time.Second / 240, time.Second / 120, time.Second / 60, time.Second / 30, time.Second}
		for _, frame := range frames {
			for _, phase := range phases {
				now := time.Unix(10, int64(phase))
				for _, pending := range []bool{false, true} {
					for _, blinking := range []bool{false, true} {
						got := frameScheduleDelay(now, pending, blinking, frame)
						var want time.Duration
						switch {
						case pending:
							want = publicationPeriod(frame)
						case !blinking:
							want = time.Second
						case phase < 600*time.Millisecond:
							want = 600*time.Millisecond - phase
						default:
							want = time.Second - phase
						}
						if got != want || got <= 0 || got > time.Second {
							t.Fatalf("frame=%v phase=%v pending=%t blinking=%t: got=%v want=%v", frame, phase, pending, blinking, got, want)
						}
					}
				}
			}
		}
	})

	t.Run("nextRevealHold", func(t *testing.T) {
		for hold := 0; hold <= 10; hold++ {
			for _, was := range []bool{false, true} {
				for _, vis := range []bool{false, true} {
					got := nextRevealHold(hold, was, vis)
					want := hold
					if vis {
						if !was {
							want = 8
						} else if hold > 0 {
							want = hold - 1
						} else {
							want = 0
						}
					}
					if got != want || got < 0 {
						t.Fatalf("hold=%d was=%t vis=%t: got=%d want=%d", hold, was, vis, got, want)
					}
				}
			}
		}
	})

	t.Run("outputPublicationDelay", func(t *testing.T) {
		base := time.Unix(10, 0)
		for _, frame := range []time.Duration{0, time.Second / 240, time.Second / 120, time.Second / 60, time.Second / 30, time.Second} {
			period := publicationPeriod(frame)
			idleDelay := min(idleCoalesceIdle, period/3)
			capDelay := min(idleCoalesceMax, period*2/3)
			// Empty burst past window or zero published publishes immediately.
			if got := outputPublicationDelay(time.Time{}, time.Time{}, time.Time{}, base, 0, frame); got != 0 {
				t.Fatalf("frame=%v empty burst delayed by %v", frame, got)
			}
			// Bulk bursts skip idle coalescing once the shared window has elapsed.
			if got := outputPublicationDelay(time.Time{}, base, base, base, idleCoalesceMaxBytes, frame); got != 0 {
				t.Fatalf("frame=%v first bulk burst delayed by %v", frame, got)
			}
			// First small burst after idle waits idleDelay.
			if got := outputPublicationDelay(time.Time{}, base, base, base, 64, frame); got != idleDelay {
				t.Fatalf("frame=%v first small burst: got=%v want=%v", frame, got, idleDelay)
			}
			for _, elapsed := range []time.Duration{-time.Millisecond, 0, time.Millisecond, period - 1, period, period + 1, time.Second} {
				now := base.Add(elapsed)
				for _, burstBytes := range []int64{0, 64, idleCoalesceMaxBytes - 1, idleCoalesceMaxBytes, 128 << 10} {
					if elapsed < period {
						want := period - elapsed
						got := outputPublicationDelay(base, base, now, now, burstBytes, frame)
						if got != want {
							t.Fatalf("within window frame=%v elapsed=%v bytes=%d: got=%v want=%v", frame, elapsed, burstBytes, got, want)
						}
						continue
					}
					if burstBytes >= idleCoalesceMaxBytes {
						if got := outputPublicationDelay(base, base, now, now, burstBytes, frame); got != 0 {
							t.Fatalf("past window bulk frame=%v elapsed=%v bytes=%d: got=%v want=0", frame, elapsed, burstBytes, got)
						}
						continue
					}
					for _, startOff := range []time.Duration{0, idleDelay, capDelay, capDelay + time.Millisecond} {
						burstStart := now.Add(-startOff)
						for _, lastOff := range []time.Duration{0, idleDelay / 2, idleDelay, capDelay} {
							if lastOff > startOff {
								continue
							}
							burstLast := now.Add(-lastOff)
							deadline := burstLast.Add(idleDelay)
							if capDeadline := burstStart.Add(capDelay); capDeadline.Before(deadline) {
								deadline = capDeadline
							}
							want := max(0, deadline.Sub(now))
							got := outputPublicationDelay(base, burstStart, burstLast, now, burstBytes, frame)
							if got != want {
								t.Fatalf("small burst frame=%v elapsed=%v start=-%v last=-%v: got=%v want=%v", frame, elapsed, startOff, lastOff, got, want)
							}
							if got < 0 || got > capDelay || got > period {
								t.Fatalf("small burst delay %v out of bounds [0, %v]", got, min(capDelay, period))
							}
						}
					}
				}
			}
		}
	})

	t.Run("terminalCursorVisible", func(t *testing.T) {
		for _, hide := range []bool{false, true} {
			for cols := 0; cols <= 3; cols++ {
				for rows := 0; rows <= 3; rows++ {
					for cx := -1; cx <= cols; cx++ {
						for cy := -1; cy <= rows; cy++ {
							snap := govt.Snapshot{Cols: cols, Rows: rows, CursorX: cx, CursorY: cy, CursorHide: hide}
							got := terminalCursorVisible(snap)
							want := !hide && cx >= 0 && cx < cols && cy >= 0 && cy < rows
							if got != want {
								t.Fatalf("snap=%+v: got=%t want=%t", snap, got, want)
							}
						}
					}
				}
			}
		}
	})

	t.Run("selectionAutoScrollDirection", func(t *testing.T) {
		ys := []float32{
			float32(math.NaN()), float32(math.Inf(-1)), float32(math.Inf(1)),
			-10, -0.5, 0, 10, 23, 23.99, 24, 25, 100, 175.99, 176, 176.01, 177, 199, 200, 220,
		}
		for _, height := range []int{-10, 0, 1, 20, 48, 49, 200} {
			for _, y := range ys {
				got := selectionAutoScrollDirection(y, height)
				want := 0
				if height > 0 {
					if y < float32(selectionAutoScrollMarginPx) {
						want = -selectionAutoScrollRows
					} else if y > float32(height-selectionAutoScrollMarginPx) {
						want = selectionAutoScrollRows
					}
				}
				if got != want {
					t.Fatalf("y=%v height=%d: got=%d want=%d", y, height, got, want)
				}
			}
		}
	})
}
