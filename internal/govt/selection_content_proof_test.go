package govt

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Enumerates all valid width-1/width-2 cell layouts for a row of width cols
// (where every width-2 cell occupies [c, c+1] and has width 2 at c, 0 at c+1).
func rowWidthLayouts(cols int) [][]int {
	if cols == 0 {
		return [][]int{{}}
	}
	var out [][]int
	var build func(pos int, cur []int)
	build = func(pos int, cur []int) {
		if pos == cols {
			out = append(out, append([]int(nil), cur...))
			return
		}
		build(pos+1, append(cur, 1))
		if pos+1 < cols {
			build(pos+2, append(cur, 2, 0))
		}
	}
	build(0, make([]int, 0, cols))
	return out
}

// Exhaustively proves ExpandSelectionColumns invariants over all valid cell
// width layouts up to 6 columns and all endpoint pairs (including out-of-range
// and inverted endpoints): clamping, wide-glyph completeness, idempotence, and
// monotonicity.
func TestExpandSelectionColumnsProof(t *testing.T) {
	checked := 0
	for cols := 0; cols <= 6; cols++ {
		for _, widths := range rowWidthLayouts(cols) {
			widthAt := func(c int) int { return widths[c] }
			for left := -1; left <= cols; left++ {
				for right := -1; right <= cols; right++ {
					outL, outR, ok := ExpandSelectionColumns(left, right, cols, widthAt)
					checked++

					clampedL, clampedR := max(0, left), min(cols-1, right)
					wantOK := cols > 0 && clampedL <= clampedR
					if ok != wantOK {
						t.Fatalf("cols=%d widths=%v [%d,%d]: ok=%t want=%t", cols, widths, left, right, ok, wantOK)
					}
					if !ok {
						if outL != 0 || outR != 0 {
							t.Fatalf("cols=%d widths=%v [%d,%d]: invalid false return (%d,%d)", cols, widths, left, right, outL, outR)
						}
						continue
					}
					// Bounds and containment of clamped range.
					if outL < 0 || outR >= cols || outL > outR || outL > clampedL || outR < clampedR {
						t.Fatalf("cols=%d widths=%v [%d,%d]: bad bounds (%d,%d)", cols, widths, left, right, outL, outR)
					}
					// Wide-glyph completeness: never start on a continuation cell
					// (width 0 after width 2) and never end on the lead cell of a
					// width-2 glyph.
					if widths[outL] == 0 {
						t.Fatalf("cols=%d widths=%v [%d,%d]: left=%d split wide glyph", cols, widths, left, right, outL)
					}
					if widths[outR] == 2 {
						t.Fatalf("cols=%d widths=%v [%d,%d]: right=%d split wide glyph", cols, widths, left, right, outR)
					}
					// Idempotence.
					idL, idR, idOK := ExpandSelectionColumns(outL, outR, cols, widthAt)
					if !idOK || idL != outL || idR != outR {
						t.Fatalf("cols=%d widths=%v [%d,%d]: not idempotent (%d,%d) -> (%d,%d,%t)",
							cols, widths, left, right, outL, outR, idL, idR, idOK)
					}
					// Monotonicity: shrinking left never moves outL right; growing
					// right never moves outR left.
					if left > 0 {
						prevL, _, prevOK := ExpandSelectionColumns(left-1, right, cols, widthAt)
						if !prevOK || prevL > outL {
							t.Fatalf("cols=%d widths=%v [%d,%d]: left non-monotonic %d > %d", cols, widths, left, right, prevL, outL)
						}
					}
					if right+1 < cols {
						_, nextR, nextOK := ExpandSelectionColumns(left, right+1, cols, widthAt)
						if !nextOK || nextR < outR {
							t.Fatalf("cols=%d widths=%v [%d,%d]: right non-monotonic %d < %d", cols, widths, left, right, nextR, outR)
						}
					}
				}
			}
		}
	}
	t.Logf("selection column cases=%d", checked)
}

// Exhaustively verifies CellDrawingColumns private-use icon borrowing rules
// across all combinations of trailing text, width, BG/FG/Inverse, and URLID.
func TestCellDrawingColumnsProof(t *testing.T) {
	pua := "\ue0b0"
	bgA := Color{Mode: ColorPalette, Value: 1}
	bgB := Color{Mode: ColorPalette, Value: 2}
	fgA := Color{Mode: ColorPalette, Value: 3}
	fgB := Color{Mode: ColorPalette, Value: 4}

	checked := 0
	for _, nextText := range []string{"", " ", "x"} {
		for _, nextWidth := range []uint8{0, 1, 2} {
			for _, sameBG := range []bool{false, true} {
				for _, inv := range []bool{false, true} {
					for _, sameFG := range []bool{false, true} {
						for _, curURL := range []int{0, 7} {
							for _, nextURL := range []int{0, 7, 8} {
								cur := Cell{Text: pua, Width: 1, FG: fgA, BG: bgA, Inverse: inv, URLID: curURL}
								next := Cell{Text: nextText, Width: nextWidth, FG: fgB, BG: bgB, Inverse: inv, URLID: nextURL}
								if sameBG {
									next.BG = bgA
								}
								if sameFG {
									next.FG = fgA
								}
								got := CellDrawingColumns([]Cell{cur, next}, 0)
								checked++
								wantBorrow := (nextURL == 0 || nextURL == curURL) &&
									sameBG && (!inv || sameFG) &&
									nextWidth == 1 && (nextText == "" || nextText == " ")
								want := 1
								if wantBorrow {
									want = 2
								}
								if got != want {
									t.Fatalf("nextText=%q nextW=%d sameBG=%t inv=%t sameFG=%t url=%d/%d: got=%d want=%d",
										nextText, nextWidth, sameBG, inv, sameFG, curURL, nextURL, got, want)
								}
							}
						}
					}
				}
			}
		}
	}
	// End-of-row PUA cell can never borrow past len(cells).
	if got := CellDrawingColumns([]Cell{{Text: pua, Width: 1}}, 0); got != 1 {
		t.Fatalf("end-of-row PUA got=%d want=1", got)
	}
	t.Logf("cell drawing cases=%d", checked)
}

// Exhaustively verifies ReadContent pagination bounds, read-only isolation,
// lossless multi-page reconstruction, and the 1 MiB byte ceiling.
func TestReadContentPaginationBoundsProof(t *testing.T) {
	states := []struct {
		name       string
		cols, rows int
		scrollback int
		lines      int
		scroll     int
		alt        bool
	}{
		{"fresh", 16, 4, 10, 0, 0, false},
		{"partial", 16, 4, 10, 6, -2, false},
		{"trimmed", 16, 4, 5, 25, -3, false},
		{"alt", 16, 4, 10, 12, 0, true},
	}
	checked := 0
	for _, st := range states {
		e := New(st.cols, st.rows, st.scrollback)
		for i := 0; i < st.lines; i++ {
			e.Write([]byte(fmt.Sprintf("L%02d\r\n", i)))
		}
		if st.alt {
			e.Write([]byte("\x1b[?1049hALT-ROW"))
		} else if st.scroll != 0 {
			e.Scroll(st.scroll)
		}
		beforeSnap := e.Snapshot()
		full, err := e.ReadContent(nil, nil)
		if err != nil {
			t.Fatalf("%s default ReadContent failed: %v", st.name, err)
		}
		total := full.TotalRows

		for start := -1; start <= total+1; start++ {
			for _, req := range []int{-1, 0, 1, 2, 3, total, MaxContentRows, MaxContentRows + 1} {
				s, r := start, req
				out, err := e.ReadContent(&s, &r)
				checked++
				validStart := start >= 0 && start <= total
				validCount := req >= 1 && req <= MaxContentRows
				if validStart && validCount {
					if err != nil {
						t.Fatalf("%s start=%d req=%d: unexpected error %v", st.name, start, req, err)
					}
					wantRows := min(req, total-start)
					if out.StartRow != start || out.Rows != wantRows || len(out.Lines) != wantRows || out.TotalRows != total {
						t.Fatalf("%s start=%d req=%d: got start=%d rows=%d lines=%d total=%d, want rows=%d total=%d",
							st.name, start, req, out.StartRow, out.Rows, len(out.Lines), out.TotalRows, wantRows, total)
					}
				} else if err == nil {
					t.Fatalf("%s start=%d req=%d: expected error for out-of-bounds request, got %+v", st.name, start, req, out)
				}
			}
		}

		// Verify exact page stitching across page sizes 1..5.
		allStart, allReq := 0, MaxContentRows
		allPage, err := e.ReadContent(&allStart, &allReq)
		if err != nil || allPage.Rows != total {
			t.Fatalf("%s full read failed: %+v %v", st.name, allPage, err)
		}
		for pageSize := 1; pageSize <= 5; pageSize++ {
			var stitched []string
			for pos := 0; pos < total; {
				s, r := pos, pageSize
				page, err := e.ReadContent(&s, &r)
				if err != nil || page.Rows == 0 {
					t.Fatalf("%s pageSize=%d pos=%d: err=%v rows=%d", st.name, pageSize, pos, err, page.Rows)
				}
				stitched = append(stitched, page.Lines...)
				pos += page.Rows
			}
			if !reflect.DeepEqual(stitched, allPage.Lines) {
				t.Fatalf("%s pageSize=%d stitched=%v != full=%v", st.name, pageSize, stitched, allPage.Lines)
			}
		}

		// ReadContent must never alter emulator state or emit responses.
		if !reflect.DeepEqual(beforeSnap, e.Snapshot()) || len(e.TakeResponses()) != 0 {
			t.Fatalf("%s ReadContent mutated emulator state", st.name)
		}
		e.Close()
	}

	// Verify MaxContentBytes (1 MiB) rejection boundary using wide UTF-8 cells.
	e := New(256, 4, 256)
	defer e.Close()
	// 256 cols * 4-byte emoji = 1024 bytes/row? Actually emoji is width 2 -> 128 emojis = 512 bytes + 128 continuations (max(1,0)=1 -> 128 bytes) = 640 bytes/row;
	// use combining marks so a single cell holds many bytes to exceed 1 MiB cleanly within <= 256 rows.
	heavyCell := "a" + strings.Repeat("\u0301", 32) // 65 bytes per cell -> 256*65 = 16,640 bytes/row -> 64 rows > 1 MiB
	heavyLine := strings.Repeat(heavyCell, 256)
	for i := 0; i < 80; i++ {
		e.Write([]byte(heavyLine + "\r\n"))
	}
	start, count := 0, 80
	if _, err := e.ReadContent(&start, &count); err == nil {
		t.Fatal("ReadContent accepted payload exceeding MaxContentBytes")
	}
	t.Logf("content bound cases=%d", checked)
}
