package goui

import (
	"image"
	"math"
	"testing"

	"github.com/google/uuid"
)

// Exhaustively proves pure geometry invariants for settings scrolling,
// selection normalization/column clamping, glyph fitting, and nearestPaneSplit.
func TestLayoutScrollSelectionGlyphProof(t *testing.T) {
	t.Run("settingsScrollMath", func(t *testing.T) {
		track := image.Rect(300, 40, 310, 240)
		checked := 0
		for _, content := range []int{-10, 0, 50, 200, 201, 400, 1000, 5000} {
			for _, viewport := range []int{1, 50, 200, 400} {
				limit := settingsScrollLimit(content, viewport)
				wantLimit := float64(max(0, content-viewport))
				if limit != wantLimit || limit < 0 {
					t.Fatalf("content=%d viewport=%d: limit=%v want=%v", content, viewport, limit, wantLimit)
				}
				offsets := []float64{-100, -0.5, 0, 0.25, limit / 2, limit, limit + 0.5, limit + 500}
				prevY := track.Min.Y
				for i, off := range offsets {
					clamped := settingsScrollClamp(off, content, viewport)
					if clamped < 0 || clamped > limit {
						t.Fatalf("clamped=%v out of [0,%v]", clamped, limit)
					}
					if settingsScrollClamp(clamped, content, viewport) != clamped {
						t.Fatal("settingsScrollClamp not idempotent")
					}
					thumb := settingsScrollThumb(track, content, viewport, 24, off)
					checked++
					if content <= viewport {
						if !thumb.Empty() {
							t.Fatalf("content=%d <= viewport=%d produced non-empty thumb %v", content, viewport, thumb)
						}
						continue
					}
					if thumb.Empty() || thumb.Min.X != track.Min.X || thumb.Max.X != track.Max.X ||
						thumb.Min.Y < track.Min.Y || thumb.Max.Y > track.Max.Y || thumb.Dy() > track.Dy() {
						t.Fatalf("content=%d viewport=%d off=%v: thumb %v escapes track %v", content, viewport, off, thumb, track)
					}
					if thumb.Dy() < min(track.Dy(), 24) {
						t.Fatalf("thumb height %d below minimum", thumb.Dy())
					}
					if i > 0 && thumb.Min.Y < prevY {
						t.Fatalf("thumb Y not monotonic: %d < %d", thumb.Min.Y, prevY)
					}
					prevY = thumb.Min.Y
					if clamped == 0 && thumb.Min.Y != track.Min.Y {
						t.Fatalf("top offset thumb.Min.Y=%d want=%d", thumb.Min.Y, track.Min.Y)
					}
					if clamped == limit && thumb.Max.Y != track.Max.Y {
						t.Fatalf("bottom offset thumb.Max.Y=%d want=%d", thumb.Max.Y, track.Max.Y)
					}
				}
			}
		}
		if !settingsScrollThumb(image.Rectangle{}, 1000, 200, 24, 0).Empty() {
			t.Fatal("empty track produced non-empty thumb")
		}
		t.Logf("settings scroll cases=%d", checked)
	})

	t.Run("selectionNormalizedAndColumns", func(t *testing.T) {
		checked := 0
		for _, boundaries := range []bool{false, true} {
			for ar := 0; ar <= 2; ar++ {
				for ac := 0; ac <= 4; ac++ {
					for fr := 0; fr <= 2; fr++ {
						for fc := 0; fc <= 4; fc++ {
							fwd := Selection{AnchorCol: ac, AnchorRow: ar, FocusCol: fc, FocusRow: fr, Active: true, Boundaries: boundaries}
							rev := Selection{AnchorCol: fc, AnchorRow: fr, FocusCol: ac, FocusRow: ar, Active: true, Boundaries: boundaries}
							if fwd.empty() != rev.empty() {
								t.Fatalf("asymmetric empty: fwd=%+v rev=%+v", fwd, rev)
							}
							sc1, sr1, ec1, er1 := fwd.normalized()
							sc2, sr2, ec2, er2 := rev.normalized()
							if sc1 != sc2 || sr1 != sr2 || ec1 != ec2 || er1 != er2 {
								t.Fatalf("asymmetric normalized: (%d,%d..%d,%d) != (%d,%d..%d,%d)", sc1, sr1, ec1, er1, sc2, sr2, ec2, er2)
							}
							if sr1 > er1 || (!boundaries && sr1 == er1 && sc1 > ec1) {
								t.Fatalf("normalized order violated: (%d,%d..%d,%d)", sc1, sr1, ec1, er1)
							}
							for cols := 0; cols <= 4; cols++ {
								for row := -1; row <= 3; row++ {
									l1, r1, ok1 := selectionColumns(fwd, row, cols)
									l2, r2, ok2 := selectionColumns(rev, row, cols)
									checked++
									if l1 != l2 || r1 != r2 || ok1 != ok2 {
										t.Fatalf("asymmetric selectionColumns row=%d cols=%d", row, cols)
									}
									if ok1 {
										if fwd.empty() || cols <= 0 || l1 < 0 || r1 >= cols || l1 > r1 || row < sr1 || row > er1 {
											t.Fatalf("invalid selectionColumns (%d,%d) for cols=%d row=%d sel=%+v", l1, r1, cols, row, fwd)
										}
									}
								}
							}
						}
					}
				}
			}
		}
		// Inactive selection is always empty and never yields columns.
		inactive := Selection{AnchorCol: 0, AnchorRow: 0, FocusCol: 3, FocusRow: 1, Active: false}
		if !inactive.empty() {
			t.Fatal("inactive selection reported non-empty")
		}
		if _, _, ok := selectionColumns(inactive, 0, 8); ok {
			t.Fatal("inactive selection returned columns")
		}
		t.Logf("selection cases=%d", checked)
	})

	t.Run("glyphFitBounds", func(t *testing.T) {
		cells := []image.Rectangle{
			image.Rect(0, 0, 0, 0),
			image.Rect(10, 20, 12, 22),
			image.Rect(40, 80, 56, 112),
			image.Rect(40, 80, 72, 124),
		}
		inks := []image.Rectangle{
			image.Rect(0, 0, 0, 0),
			image.Rect(0, 0, 1, 1),
			image.Rect(3, 9, 17, 31),
			image.Rect(-9, -5, 48, 61),
			image.Rect(-4, 2, 36, 18),
			image.Rect(-2, 2, 22, 20),
			image.Rect(0, 0, 100, 10),
			image.Rect(0, 0, 10, 100),
		}
		checked := 0
		for _, cell := range cells {
			for _, ink := range inks {
				for _, maxScale := range []float64{1, 1.5} {
					scale, x, y := fitTerminalGlyph(ink, cell, maxScale)
					checked++
					if ink.Empty() || cell.Empty() {
						if scale != 1 || x != float64(cell.Min.X) || y != float64(cell.Min.Y) {
							t.Fatalf("empty input: scale=%g (%g,%g)", scale, x, y)
						}
						continue
					}
					if scale <= 0 || scale > maxScale+1e-12 || math.IsNaN(scale) {
						t.Fatalf("bad scale=%g (max=%g) ink=%v cell=%v", scale, maxScale, ink, cell)
					}
					left, top := x+float64(ink.Min.X)*scale, y+float64(ink.Min.Y)*scale
					right, bottom := x+float64(ink.Max.X)*scale, y+float64(ink.Max.Y)*scale
					// Centering on both axes.
					if math.Abs((left+right)/2-float64(cell.Min.X+cell.Max.X)/2) > 1e-9 ||
						math.Abs((top+bottom)/2-float64(cell.Min.Y+cell.Max.Y)/2) > 1e-9 {
						t.Fatalf("not centered: ink=%v cell=%v scale=%g", ink, cell, scale)
					}
					// When cell has >=2px margin on each side, scaled ink stays inside 1px padding.
					if cell.Dx() >= 3 && (left < float64(cell.Min.X+1)-1e-9 || right > float64(cell.Max.X-1)+1e-9) {
						t.Fatalf("horizontal overflow: ink=%v cell=%v scale=%g [%g,%g]", ink, cell, scale, left, right)
					}
					if cell.Dy() >= 3 && (top < float64(cell.Min.Y+1)-1e-9 || bottom > float64(cell.Max.Y-1)+1e-9) {
						t.Fatalf("vertical overflow: ink=%v cell=%v scale=%g [%g,%g]", ink, cell, scale, top, bottom)
					}
					// Small ink fitting with maxScale stays at exact maxScale.
					w, h := max(1, cell.Dx()-2), max(1, cell.Dy()-2)
					if float64(ink.Dx())*maxScale <= float64(w) && float64(ink.Dy())*maxScale <= float64(h) {
						if math.Abs(scale-maxScale) > 1e-12 {
							t.Fatalf("small ink did not achieve maxScale=%g: got=%g", maxScale, scale)
						}
					}
				}
			}
		}
		t.Logf("glyph fit cases=%d", checked)
	})

	t.Run("nearestPaneSplit", func(t *testing.T) {
		var buildTrees func(leaves int, nextID *int) []*paneTree
		var cloneUnique func(n *paneTree, nextID *int) *paneTree
		cloneUnique = func(n *paneTree, nextID *int) *paneTree {
			if n.Type == "leaf" {
				*nextID++
				return &paneTree{Type: "leaf", PaneID: uuid.UUID{byte(*nextID), byte(*nextID >> 8)}}
			}
			return &paneTree{Type: "split", Axis: n.Axis, Ratio: 0.5, First: cloneUnique(n.First, nextID), Second: cloneUnique(n.Second, nextID)}
		}
		buildTrees = func(leaves int, nextID *int) []*paneTree {
			if leaves == 1 {
				*nextID++
				return []*paneTree{{Type: "leaf", PaneID: uuid.UUID{byte(*nextID)}}}
			}
			var out []*paneTree
			for l := 1; l < leaves; l++ {
				for _, axis := range []string{"horizontal", "vertical"} {
					for _, lt := range buildTrees(l, nextID) {
						for _, rt := range buildTrees(leaves-l, nextID) {
							out = append(out, &paneTree{
								Type: "split", Axis: axis, Ratio: 0.5,
								First: cloneUnique(lt, nextID), Second: cloneUnique(rt, nextID),
							})
						}
					}
				}
			}
			return out
		}
		var collectLeaves func(n *paneTree, path []bool, out map[uuid.UUID][]bool)
		collectLeaves = func(n *paneTree, path []bool, out map[uuid.UUID][]bool) {
			if n.Type == "leaf" {
				out[n.PaneID] = append([]bool(nil), path...)
				return
			}
			collectLeaves(n.First, append(path, false), out)
			collectLeaves(n.Second, append(path, true), out)
		}
		walkTo := func(root *paneTree, path []bool) *paneTree {
			cur := root
			for _, right := range path {
				if right {
					cur = cur.Second
				} else {
					cur = cur.First
				}
			}
			return cur
		}

		nextID := 0
		checked := 0
		unknown := uuid.New()
		for leaves := 1; leaves <= 4; leaves++ {
			for _, root := range buildTrees(leaves, &nextID) {
				leafPaths := map[uuid.UUID][]bool{}
				collectLeaves(root, nil, leafPaths)
				for _, vertical := range []bool{false, true} {
					if p, s, ok := nearestPaneSplit(root, unknown, vertical, nil); ok || p != nil || s {
						t.Fatalf("unknown pane matched split: %v %t %t", p, s, ok)
					}
					for paneID, fullPath := range leafPaths {
						checked++
						// Reference: deepest ancestor along fullPath matching vertical.
						wantDepth := -1
						cur := root
						for d, step := range fullPath {
							if (cur.Axis == "vertical") == vertical {
								wantDepth = d
							}
							if step {
								cur = cur.Second
							} else {
								cur = cur.First
							}
						}
						gotPath, gotSecond, gotOK := nearestPaneSplit(root, paneID, vertical, nil)
						if wantDepth < 0 {
							if gotOK || gotPath != nil || gotSecond {
								t.Fatalf("expected no match for vertical=%t, got path=%v second=%t", vertical, gotPath, gotSecond)
							}
							continue
						}
						if !gotOK || len(gotPath) != wantDepth || gotSecond != fullPath[wantDepth] {
							t.Fatalf("vertical=%t full=%v: got path=%v second=%t ok=%t want depth=%d second=%t",
								vertical, fullPath, gotPath, gotSecond, gotOK, wantDepth, fullPath[wantDepth])
						}
						for i := range gotPath {
							if gotPath[i] != fullPath[i] {
								t.Fatalf("path prefix mismatch at %d: %v vs %v", i, gotPath, fullPath)
							}
						}
						anc := walkTo(root, gotPath)
						if (anc.Axis == "vertical") != vertical {
							t.Fatalf("ancestor axis %q != vertical=%t", anc.Axis, vertical)
						}
					}
				}
			}
		}
		t.Logf("nearestPaneSplit cases=%d", checked)
	})
}
