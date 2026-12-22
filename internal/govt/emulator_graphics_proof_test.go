package govt

import (
	"fmt"
	"testing"

	"github.com/SurTeam/Water/internal/xterm"
)

// Exhaustively proves the CSI 3 J -> CSI 2 J clear-screen & alternate-screen
// state machine over all short action sequences (depth <= 4).
func TestClearScreenStateMachineProof(t *testing.T) {
	type action int
	const (
		actWritePrimary action = iota
		actCSI2J
		actCSI3J
		actAltEnter
		actAltLeave
		actReset
	)
	actions := []action{actWritePrimary, actCSI2J, actCSI3J, actAltEnter, actAltLeave, actReset}

	// Exhaustive 4-step sequences (6^4 = 1296 sequences) checking exact clear-screen
	// history invariants after every step.
	checked := 0
	var trace [4]action
	var dfs func(depth int)
	dfs = func(depth int) {
		if depth == len(trace) {
			const rows, scrollback = 3, 5
			e := New(16, rows, scrollback)
			defer e.Close()
			// Reference shadow tracking whether primary scrollback was cleared
			// by CSI 3 J without subsequent primary printable text.
			clearedNoNewPrimary := false
			inAlt := false
			hasVisiblePrimary := false
			for step, a := range trace {
				prevYBase := e.Snapshot().YBase
				switch a {
				case actWritePrimary:
					e.Write([]byte("x\r\n"))
					if !inAlt {
						clearedNoNewPrimary = false
						hasVisiblePrimary = true
					}
				case actCSI2J:
					e.Write([]byte("\x1b[H\x1b[2J"))
					if !inAlt {
						hasVisiblePrimary = false
					}
				case actCSI3J:
					e.Write([]byte("\x1b[3J"))
					if !inAlt {
						clearedNoNewPrimary = true
					}
				case actAltEnter:
					e.Write([]byte("\x1b[?1049h"))
					inAlt = true
				case actAltLeave:
					e.Write([]byte("\x1b[?1049l"))
					inAlt = false
				case actReset:
					e.Write([]byte("\x1bc"))
					inAlt = false
					clearedNoNewPrimary = false
					hasVisiblePrimary = false
				}
				s := e.Snapshot()
				if s.AltScreen != inAlt {
					t.Fatalf("trace=%v step=%d: AltScreen=%t want=%t", trace, step, s.AltScreen, inAlt)
				}
				if s.YBase < 0 || s.YBase > scrollback {
					t.Fatalf("trace=%v step=%d: YBase=%d out of [0,%d]", trace, step, s.YBase, scrollback)
				}
				if inAlt {
					if s.YBase != 0 {
						t.Fatalf("trace=%v step=%d: alt screen has non-zero YBase=%d", trace, step, s.YBase)
					}
				} else {
					if clearedNoNewPrimary && s.YBase != 0 {
						t.Fatalf("trace=%v step=%d: cleared history revived (YBase=%d)", trace, step, s.YBase)
					}
					if a == actCSI2J && clearedNoNewPrimary && s.YBase > prevYBase {
						t.Fatalf("trace=%v step=%d: CSI 2 J after CSI 3 J grew YBase %d -> %d", trace, step, prevYBase, s.YBase)
					}
					_ = hasVisiblePrimary
				}
				checked++
			}
			return
		}
		for _, a := range actions {
			trace[depth] = a
			dfs(depth + 1)
		}
	}
	dfs(0)
	t.Logf("clear-screen state transitions=%d", checked)
}

// Exhaustively proves graphicsState placement occlusion eviction, storedBytes
// accounting, and deterministic (ZIndex, ID) snapshot ordering across
// placement rectangle lattices, buffers, z-indices, and placeholder modes.
func TestGraphicsOcclusionAndOrderProof(t *testing.T) {
	type box struct{ row, col, w, h int }
	oldBox := box{row: 2, col: 2, w: 3, h: 3} // covers [2,5) x [2,5)
	incomingBoxes := []box{
		{2, 2, 3, 3}, // exact match -> occluded
		{1, 1, 5, 5}, // strictly larger -> occluded
		{0, 2, 3, 6}, // exact col, larger row -> occluded
		{2, 0, 6, 3}, // exact row, larger col -> occluded
		{2, 2, 2, 3}, // smaller width -> NOT occluded
		{2, 2, 3, 2}, // smaller height -> NOT occluded
		{3, 2, 3, 3}, // shifted down -> NOT occluded
		{2, 3, 3, 3}, // shifted right -> NOT occluded
		{6, 6, 2, 2}, // disjoint -> NOT occluded
	}
	mkPlacement := func(buf *xterm.Buffer, b box, z int32) *imagePlacement {
		return &imagePlacement{
			buffer: buf,
			marker: buf.AddMarker(b.row + b.h - 1),
			column: b.col,
			width:  b.w,
			height: b.h,
			zIndex: z,
		}
	}

	evictChecked := 0
	for _, inBox := range incomingBoxes {
		for _, sameBuf := range []bool{false, true} {
			for _, sameZ := range []bool{false, true} {
				for _, inPlaceholder := range []bool{false, true} {
					term := xterm.New(xterm.WithCols(12), xterm.WithRows(10), xterm.WithScrollback(10))
					normalBuf := term.Buffer()
					_, _ = term.Write([]byte("\x1b[?1049h"))
					altBuf := term.Buffer()
					_, _ = term.Write([]byte("\x1b[?1049l"))

					g := newGraphicsState()
					img1 := &decodedImage{width: 2, height: 2, rgba: make([]byte, 16)}
					img2 := &decodedImage{width: 2, height: 2, rgba: make([]byte, 24)}
					g.store(1, img1, mkPlacement(normalBuf, oldBox, 0), false, [2]int{})

					targetBuf := altBuf
					if sameBuf {
						targetBuf = normalBuf
					}
					targetZ := int32(1)
					if sameZ {
						targetZ = 0
					}
					g.store(2, img2, mkPlacement(targetBuf, inBox, targetZ), inPlaceholder, [2]int{})
					evictChecked++

					covers := inBox.row <= oldBox.row && inBox.col <= oldBox.col &&
						inBox.row+inBox.h >= oldBox.row+oldBox.h && inBox.col+inBox.w >= oldBox.col+oldBox.w
					wantEvicted := !inPlaceholder && sameBuf && sameZ && covers
					_, stillPresent := g.images[1]
					if stillPresent == wantEvicted {
						t.Fatalf("in=%+v sameBuf=%t sameZ=%t ph=%t: present=%t wantEvicted=%t",
							inBox, sameBuf, sameZ, inPlaceholder, stillPresent, wantEvicted)
					}
					wantBytes := len(img2.rgba)
					if !wantEvicted {
						wantBytes += len(img1.rgba)
					}
					if g.storedBytes != wantBytes {
						t.Fatalf("storedBytes=%d want=%d (evicted=%t)", g.storedBytes, wantBytes, wantEvicted)
					}
					g.close()
					term.Dispose()
				}
			}
		}
	}

	// Prove deterministic (ZIndex, ID) total order in snapshot() across
	// negative, zero, and positive z-indices and multiple store orders.
	zSets := [][]int32{
		{-2, -1, 0, 1, 2},
		{2, 0, -2, 0, -1},
		{0, 0, 0, 0, 0},
		{5, -5, 5, -5, 0},
	}
	orderChecked := 0
	for _, zs := range zSets {
		term := xterm.New(xterm.WithCols(20), xterm.WithRows(10), xterm.WithScrollback(10))
		buf := term.Buffer()
		g := newGraphicsState()
		for i, z := range zs {
			// Disjoint columns so none occlude each other.
			p := mkPlacement(buf, box{row: 0, col: i * 2, w: 1, h: 1}, z)
			g.store(uint32(i+1), &decodedImage{width: 1, height: 1, rgba: make([]byte, 4)}, p, false, [2]int{})
		}
		// Run snapshot multiple times to rule out Go map iteration nondeterminism.
		var firstOrder []string
		for run := 0; run < 20; run++ {
			snap := g.snapshot(term, nil)
			if len(snap) != len(zs) {
				t.Fatalf("zs=%v: got %d images want %d", zs, len(snap), len(zs))
			}
			var curOrder []string
			for i, img := range snap {
				curOrder = append(curOrder, fmt.Sprintf("%d:%d", img.ZIndex, img.ID))
				if i > 0 {
					prev := snap[i-1]
					if prev.ZIndex > img.ZIndex || (prev.ZIndex == img.ZIndex && prev.ID >= img.ID) {
						t.Fatalf("zs=%v: out of (ZIndex,ID) order: %+v before %+v", zs, prev, img)
					}
				}
			}
			if run == 0 {
				firstOrder = curOrder
			} else {
				for i := range curOrder {
					if curOrder[i] != firstOrder[i] {
						t.Fatalf("nondeterministic snapshot order: %v vs %v", curOrder, firstOrder)
					}
				}
			}
			orderChecked++
		}
		g.close()
		term.Dispose()
	}
	t.Logf("graphics eviction=%d order=%d", evictChecked, orderChecked)
}
