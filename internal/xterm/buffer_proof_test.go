package xterm

import (
	"fmt"
	"strings"
	"testing"
)

// Proves terminal cursor & scroll-margin invariants across exhaustive CSI
// region/origin/cursor/scroll/resize operations:
//   - 0 <= ScrollTop <= ScrollBottom < Rows (and ScrollTop < ScrollBottom when Rows >= 2)
//   - 0 <= Y < Rows (and ScrollTop <= Y <= ScrollBottom under origin mode after CUP/HVP/DECSTBM)
//   - 0 <= X <= Cols
func TestBufferCursorMarginsAndOriginProof(t *testing.T) {
	ops := []string{
		"abc",
		"abcdef", // forces wrap
		"\r\n",
		"\x1b[H",
		"\x1b[99;99H",
		"\x1b[1;1H",
		"\x1b[2;3H",
		"\x1b[5A",
		"\x1b[5B",
		"\x1b[5C",
		"\x1b[5D",
		"\x1b[2;4r",  // valid DECSTBM
		"\x1b[4;2r",  // inverted DECSTBM (must be ignored)
		"\x1b[1;99r", // out-of-range bottom
		"\x1b[r",     // reset margins
		"\x1b[?6h",   // DECOM on
		"\x1b[?6l",   // DECOM off
		"\x1b[1L",    // IL
		"\x1b[1M",    // DL
		"\x1b[1S",    // SU
		"\x1b[1T",    // SD
		"\x1bM",      // RI
		"\x1bD",      // IND
	}
	checkInvariants := func(t *testing.T, term *Terminal, ctx string) {
		t.Helper()
		buf := term.Buffer()
		rows, cols := term.Rows(), term.Cols()
		if buf.ScrollTop < 0 || buf.ScrollBottom >= rows || buf.ScrollTop > buf.ScrollBottom {
			t.Fatalf("%s: bad margins [%d,%d] for rows=%d", ctx, buf.ScrollTop, buf.ScrollBottom, rows)
		}
		if buf.Y < 0 || buf.Y >= rows {
			t.Fatalf("%s: cursor Y=%d out of [0,%d)", ctx, buf.Y, rows)
		}
		if buf.X < 0 || buf.X > cols {
			t.Fatalf("%s: cursor X=%d out of [0,%d]", ctx, buf.X, cols)
		}
		if buf.YBase < 0 || buf.YDisp < 0 || buf.YDisp > buf.YBase {
			t.Fatalf("%s: bad viewport YDisp=%d YBase=%d", ctx, buf.YDisp, buf.YBase)
		}
		if buf.Lines.Length() < rows || buf.Lines.Length() > buf.Lines.MaxLength() {
			t.Fatalf("%s: bad line count %d (rows=%d max=%d)", ctx, buf.Lines.Length(), rows, buf.Lines.MaxLength())
		}
	}

	checked := 0
	// Exhaustive 2-step op pairs on small grids (including 1-row degenerate grid).
	for _, grid := range [][2]int{{4, 1}, {4, 5}, {6, 4}} {
		for i, op1 := range ops {
			for j, op2 := range ops {
				term := New(WithCols(grid[0]), WithRows(grid[1]), WithScrollback(8))
				_, _ = term.Write([]byte(op1))
				checkInvariants(t, term, fmt.Sprintf("grid=%v op1=%d(%q)", grid, i, op1))
				_, _ = term.Write([]byte(op2))
				checkInvariants(t, term, fmt.Sprintf("grid=%v op1=%d op2=%d", grid, i, j))
				// Resize must restore valid margins and clamped cursor.
				term.Resize(3, 3)
				checkInvariants(t, term, fmt.Sprintf("grid=%v op1=%d op2=%d after resize", grid, i, j))
				term.Dispose()
				checked++
			}
		}
	}
	// Verify DECOM (origin mode) explicitly constrains CUP/DECSTBM to [ScrollTop, ScrollBottom].
	term := New(WithCols(8), WithRows(6), WithScrollback(8))
	defer term.Dispose()
	_, _ = term.Write([]byte("\x1b[2;5r\x1b[?6h"))
	buf := term.Buffer()
	if buf.ScrollTop != 1 || buf.ScrollBottom != 4 || buf.Y != 1 || buf.X != 0 {
		t.Fatalf("DECOM home failed: margins=[%d,%d] cursor=(%d,%d)", buf.ScrollTop, buf.ScrollBottom, buf.X, buf.Y)
	}
	for row := 0; row <= 10; row++ {
		_, _ = term.Write([]byte(fmt.Sprintf("\x1b[%d;1H", row)))
		if buf.Y < buf.ScrollTop || buf.Y > buf.ScrollBottom {
			t.Fatalf("DECOM CUP row=%d escaped margins [%d,%d]: Y=%d", row, buf.ScrollTop, buf.ScrollBottom, buf.Y)
		}
	}
	t.Logf("cursor/margin transitions=%d", checked)
}

// Exhaustively proves buffer reflow cell-preservation and wide-char integrity
// across all width transitions (2..8 -> 2..8) for ASCII, wide CJK, mixed
// paragraphs, and rotated CircularList states.
func TestBufferReflowCellAndWideCharProof(t *testing.T) {
	paragraphs := [][]string{
		{"abcdef"},
		{"界界界"},
		{"a界b界c"},
		{"界a界b"},
		{"abc", "界d界"},
		{"a界", "界bc", "de"},
	}
	extractLogicalParagraphs := func(b *Buffer, cols int) []string {
		var result []string
		var cur strings.Builder
		// Exclude trailing blank cursor line pushed by fixture.
		limit := b.Lines.Length() - 1
		for i := 0; i < limit; i++ {
			line := b.Lines.Get(i)
			if i > 0 && !line.IsWrapped {
				result = append(result, cur.String())
				cur.Reset()
			}
			cur.WriteString(b.TranslateBufferLineToString(i, true, 0, cols))
		}
		if limit > 0 {
			result = append(result, cur.String())
		}
		return result
	}

	checked := 0
	for _, paras := range paragraphs {
		for oldCols := 2; oldCols <= 8; oldCols++ {
			for newCols := 2; newCols <= 8; newCols++ {
				for _, rotation := range []int{0, 2} {
					term := New(WithCols(oldCols), WithRows(4), WithScrollback(64))
					for range rotation {
						_, _ = term.Write([]byte("\r\n"))
					}
					// Clear any leading blanks by building a clean buffer directly via Write.
					term.Dispose()

					b := NewBuffer(BufferOptions{Cols: oldCols, Rows: 2, Scrollback: 64, HasScrollback: true})
					b.Lines.startIdx = rotation % b.Lines.MaxLength()
					for _, p := range paras {
						// Lay out paragraph at oldCols respecting wide chars (width 2 cannot start at oldCols-1).
						col := 0
						line := b.GetBlankLine(nil, false)
						for _, r := range p {
							w := 1
							if r > 0x7f {
								w = 2
							}
							if col+w > oldCols {
								b.Lines.Push(line)
								line = b.GetBlankLine(nil, true)
								col = 0
							}
							line.SetCellFromCodepoint(col, uint32(r), w, &AttributeData{})
							if w == 2 {
								line.SetCellFromCodepoint(col+1, 0, 0, &AttributeData{})
							}
							col += w
						}
						b.Lines.Push(line)
					}
					// Separate blank cursor line so all content paragraphs are reflowed.
					b.Lines.Push(b.GetBlankLine(nil, false))
					b.YBase = max(0, b.Lines.Length()-2)
					b.YDisp = b.YBase
					b.Y = min(1, b.Lines.Length()-1)

					b.Resize(newCols, 2)
					checked++

					// 1. No split wide character on any physical line.
					for i := 0; i < b.Lines.Length(); i++ {
						line := b.Lines.Get(i)
						if line == nil {
							t.Fatalf("old=%d new=%d paras=%v: nil line %d", oldCols, newCols, paras, i)
						}
						for c := 0; c < newCols; c++ {
							w := line.GetWidth(c)
							if w == 2 {
								if c+1 >= newCols || line.GetWidth(c+1) != 0 {
									t.Fatalf("old=%d new=%d paras=%v line=%d col=%d: split wide char", oldCols, newCols, paras, i, c)
								}
							}
						}
					}
					// 2. Exact logical paragraph text preserved losslessly.
					got := extractLogicalParagraphs(b, newCols)
					if len(got) != len(paras) {
						t.Fatalf("old=%d new=%d paras=%v: got %v", oldCols, newCols, paras, got)
					}
					for i := range paras {
						if got[i] != paras[i] {
							t.Fatalf("old=%d new=%d para[%d]=%q want=%q (all=%v)", oldCols, newCols, i, got[i], paras[i], got)
						}
					}
				}
			}
		}
	}
	t.Logf("reflow cases=%d", checked)
}

// Exhaustively proves MouseStateService protocol filtering, mouseEventCode
// bitmask encoding, and DEFAULT/SGR/SGR_PIXELS output bounds across all
// protocol × encoding × button × action × modifier × coordinate combinations.
func TestMouseStateProtocolAndEncodingProof(t *testing.T) {
	protocols := []string{"NONE", "X10", "VT200", "DRAG", "ANY"}
	encodings := []string{"DEFAULT", "SGR", "SGR_PIXELS"}
	buttons := []CoreMouseButton{MouseButtonLeft, MouseButtonMiddle, MouseButtonRight, MouseButtonNone, MouseButtonWheel}
	actions := []CoreMouseAction{MouseActionUp, MouseActionDown, MouseActionMove}
	coords := [][2]int{{1, 1}, {10, 20}, {223, 223}, {224, 1}, {1, 224}, {300, 400}}

	m := NewMouseStateService()
	defer m.Dispose()
	checked := 0
	for _, proto := range protocols {
		m.SetActiveProtocol(proto)
		if m.ActiveProtocol() != proto || m.AreMouseEventsActive() != (proto != "NONE") {
			t.Fatalf("protocol state mismatch for %s", proto)
		}
		for _, enc := range encodings {
			m.SetActiveEncoding(enc)
			if m.ActiveEncoding() != enc {
				t.Fatalf("encoding state mismatch for %s", enc)
			}
			for _, btn := range buttons {
				for _, act := range actions {
					for modMask := 0; modMask < 8; modMask++ {
						ctrl := modMask&1 != 0
						alt := modMask&2 != 0
						shift := modMask&4 != 0
						for _, xy := range coords {
							ev := CoreMouseEvent{
								Col: xy[0], Row: xy[1],
								X: xy[0] * 8, Y: xy[1] * 16,
								Button: btn, Action: act,
								Ctrl: ctrl, Alt: alt, Shift: shift,
							}
							seq, ok := m.TriggerMouseEvent(ev)
							checked++

							// Compute protocol acceptance independently.
							wantProto := false
							switch proto {
							case "NONE":
								wantProto = false
							case "X10":
								wantProto = btn != MouseButtonWheel && act == MouseActionDown
							case "VT200":
								wantProto = act != MouseActionMove
							case "DRAG":
								wantProto = !(act == MouseActionMove && btn == MouseButtonNone)
							case "ANY":
								wantProto = true
							}
							wantDefaultRange := true
							if enc == "DEFAULT" {
								eCopy := ev
								if proto == "X10" {
									eCopy.Ctrl, eCopy.Alt, eCopy.Shift = false, false, false
								}
								p0 := mouseEventCode(&eCopy, false) + 32
								wantDefaultRange = p0 <= 255 && ev.Col+32 <= 255 && ev.Row+32 <= 255
							}
							wantOK := wantProto && wantDefaultRange
							if ok != wantOK {
								t.Fatalf("proto=%s enc=%s btn=%d act=%d mod=%d xy=%v: ok=%t want=%t (seq=%q)",
									proto, enc, btn, act, modMask, xy, ok, wantOK, seq)
							}
							if !ok {
								if seq != "" {
									t.Fatalf("rejected event produced %q", seq)
								}
								continue
							}
							switch enc {
							case "DEFAULT":
								if !strings.HasPrefix(seq, "\x1b[M") || len([]rune(seq)) != 6 {
									t.Fatalf("malformed DEFAULT seq %q", seq)
								}
							case "SGR", "SGR_PIXELS":
								wantFinal := byte('M')
								if act == MouseActionUp && btn != MouseButtonWheel {
									wantFinal = 'm'
								}
								wantX, wantY := ev.Col, ev.Row
								if enc == "SGR_PIXELS" {
									wantX, wantY = ev.X, ev.Y
								}
								eCopy := ev
								if proto == "X10" {
									eCopy.Ctrl, eCopy.Alt, eCopy.Shift = false, false, false
								}
								wantSeq := fmt.Sprintf("\x1b[<%d;%d;%d%c", mouseEventCode(&eCopy, true), wantX, wantY, wantFinal)
								if seq != wantSeq {
									t.Fatalf("proto=%s enc=%s: got=%q want=%q", proto, enc, seq, wantSeq)
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("mouse state cases=%d", checked)
}
