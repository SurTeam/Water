package gomodel

import (
	"fmt"
	"math"
	"testing"

	"github.com/google/uuid"
)

// Enumerate ordered binary trees by leaf count. At depth <= 4, all
// quarter splits are exact on the 256 x 256 integer reference grid.
type navTree struct {
	vertical bool
	quarter  int
	a, b     *navTree
}

func (s *navTree) String() string {
	if s == nil {
		return "."
	}
	return fmt.Sprintf("%c%d(%s,%s)", map[bool]rune{true: 'V', false: 'H'}[s.vertical], s.quarter, s.a, s.b)
}

type navRect struct{ x, y, r, b int }

func (p navRect) touches(q navRect, d string) bool {
	switch d {
	case "left":
		return q.r == p.x && max(p.y, q.y) < min(p.b, q.b)
	case "right":
		return q.x == p.r && max(p.y, q.y) < min(p.b, q.b)
	case "up":
		return q.b == p.y && max(p.x, q.x) < min(p.r, q.r)
	case "down":
		return q.y == p.b && max(p.x, q.x) < min(p.r, q.r)
	}
	panic(d)
}

func (p navRect) dist2(q navRect) int {
	// Twice the Manhattan center distance, exact on the integer grid.
	dx := (p.x + p.r) - (q.x + q.r)
	if dx < 0 {
		dx = -dx
	}
	dy := (p.y + p.b) - (q.y + q.b)
	if dy < 0 {
		dy = -dy
	}
	return dx + dy
}

func TestNavigationProof(t *testing.T) {
	shapes := make([][]*navTree, 6)
	shapes[1] = []*navTree{nil}
	for n := 2; n < len(shapes); n++ {
		for k := 1; k < n; k++ {
			for _, a := range shapes[k] {
				for _, b := range shapes[n-k] {
					for _, v := range []bool{false, true} {
						for i := 1; i <= 3; i++ {
							shapes[n] = append(shapes[n], &navTree{v, i, a, b})
						}
					}
				}
			}
		}
	}
	layouts, queries, misses := 0, 0, 0
	for _, group := range shapes {
		for _, s := range group {
			layouts++
			m := New()
			tab, root, err := m.CreateTab(m.CreateWorkspace("w"), "t", false)
			if err != nil {
				t.Fatal(err)
			}
			var ids []uuid.UUID
			boxes := map[uuid.UUID]navRect{}
			var build func(*navTree, uuid.UUID, navRect)
			build = func(s *navTree, id uuid.UUID, p navRect) {
				if s == nil {
					ids = append(ids, id)
					boxes[id] = p
					return
				}
				a, b, d := p, p, "right"
				if s.vertical {
					d = "down"
					a.b = p.y + (p.b-p.y)*s.quarter/4
					b.y = a.b
				} else {
					a.r = p.x + (p.r-p.x)*s.quarter/4
					b.x = a.r
				}
				other, err := m.SplitPane(id, d)
				if err != nil {
					t.Fatal(err)
				}
				if err = m.ResizePane(id, float32(s.quarter)/4); err != nil {
					t.Fatal(err)
				}
				build(s.a, id, a)
				build(s.b, other, b)
			}
			build(s, root, navRect{0, 0, 256, 256})
			for _, id := range ids {
				for _, d := range []string{"left", "right", "up", "down"} {
					queries++
					p := boxes[id]
					var want uuid.UUID
					wantDist := math.MaxInt
					for _, cand := range ids {
						if cand == id {
							continue
						}
						q := boxes[cand]
						if !p.touches(q, d) {
							continue
						}
						dist := p.dist2(q)
						// Strict < matches DirectionalPane's pre-order tie-breaking.
						if dist < wantDist {
							want = cand
							wantDist = dist
						}
					}
					got, ok := m.DirectionalPane(tab, id, d)
					if ok != (want != uuid.Nil) || (ok && got != want) {
						if misses == 0 {
							t.Errorf("first counterexample: %s from %v %s got %v (ok=%v) want %v", s, p, d, boxes[got], ok, boxes[want])
						}
						misses++
					}
				}
			}
		}
	}
	// For n leaves there are Catalan(n-1) shapes and six choices per split.
	if layouts != 19303 || queries != 381076 {
		t.Fatalf("incomplete enumeration: layouts=%d queries=%d", layouts, queries)
	}
	if misses != 0 {
		t.Fatalf("navigation violations=%d", misses)
	}
	t.Logf("layouts=%d queries=%d violations=%d", layouts, queries, misses)
}

func TestNavigationExcludesDiagonalCornersAndHandlesNonDyadicRatios(t *testing.T) {
	// Regression for the diagonal corner-jump bug: TL=[0,0.25]x[0,0.5],
	// TR=[0.25,1.0]x[0,0.5], BL=[0,0.25]x[0.5,1.0], and BR split so its
	// top-left corner pane [0.25,0.30]x[0.5,0.55] has a smaller center
	// distance to TL than TR does, yet touches TL only at the single corner
	// (0.25, 0.5). Pressing right from TL must land on TR, never BR's corner.
	m := New()
	tab, top, err := m.CreateTab(m.CreateWorkspace("w"), "t", false)
	if err != nil {
		t.Fatal(err)
	}
	bottom, err := m.SplitPane(top, "down")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := m.SplitPane(top, "right")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ResizePane(top, 0.25); err != nil {
		t.Fatal(err)
	}
	br, err := m.SplitPane(bottom, "right")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ResizePane(bottom, 0.25); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SplitPane(br, "right"); err != nil {
		t.Fatal(err)
	}
	if err := m.ResizePane(br, 0.07); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SplitPane(br, "down"); err != nil {
		t.Fatal(err)
	}
	if err := m.ResizePane(br, 0.10); err != nil {
		t.Fatal(err)
	}
	if got, ok := m.DirectionalPane(tab, top, "right"); !ok || got != tr {
		t.Fatalf("right from top-left jumped to %s (ok=%v), want %s (br corner=%s)", got, ok, tr, br)
	}
	if got, ok := m.DirectionalPane(tab, top, "down"); !ok || got != bottom {
		t.Fatalf("down from top-left = %s (ok=%v), want %s", got, ok, bottom)
	}

	// Non-dyadic float32 ratios across nested splits: every interior edge
	// must still resolve an exact-edge neighbor, and outer edges must fail.
	ratios := []float32{1.0 / 3.0, 2.0 / 7.0, 0.3, 0.7, 0.1, 0.9}
	for _, r1 := range ratios {
		for _, r2 := range ratios {
			m := New()
			tab, a, err := m.CreateTab(m.CreateWorkspace("w"), "t", false)
			if err != nil {
				t.Fatal(err)
			}
			b, err := m.SplitPane(a, "right")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.ResizePane(a, r1); err != nil {
				t.Fatal(err)
			}
			c, err := m.SplitPane(b, "down")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.ResizePane(b, r2); err != nil {
				t.Fatal(err)
			}
			d, err := m.SplitPane(a, "down")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.ResizePane(a, 1-r2); err != nil {
				t.Fatal(err)
			}
			// Check every pane has valid exact-edge directional moves and no outer-edge move.
			var leaves []leafBounds
			collectLeafBounds(m.tabs[tab].Root, paneBounds{right: 1, bottom: 1}, &leaves)
			byID := map[uuid.UUID]paneBounds{}
			for _, lf := range leaves {
				byID[lf.id] = lf.bounds
			}
			for _, id := range []uuid.UUID{a, b, c, d} {
				cur := byID[id]
				for _, dir := range []string{"left", "right", "up", "down"} {
					got, ok := m.DirectionalPane(tab, id, dir)
					atOuter := (dir == "left" && cur.left == 0) ||
						(dir == "right" && cur.right == 1) ||
						(dir == "up" && cur.top == 0) ||
						(dir == "down" && cur.bottom == 1)
					if atOuter && ok {
						t.Fatalf("ratios=(%g,%g) pane=%s dir=%s crossed outer edge to %s", r1, r2, id, dir, got)
					}
					if !atOuter {
						if !ok {
							t.Fatalf("ratios=(%g,%g) pane=%s dir=%s found no neighbor", r1, r2, id, dir)
						}
						if _, adj := directionalScore(byID[got], cur, dir); !adj {
							t.Fatalf("ratios=(%g,%g) pane=%s dir=%s returned non-adjacent %s", r1, r2, id, dir, got)
						}
					}
				}
			}
		}
	}
}
