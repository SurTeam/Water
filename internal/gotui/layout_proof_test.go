package gotui

import (
	"math"
	"testing"

	"github.com/google/uuid"
)

func layoutTreesUpTo(leaves int, nextID *int) []*tree {
	if leaves == 1 {
		*nextID++
		id := uuid.UUID{byte(*nextID)}
		return []*tree{{Type: "leaf", Pane: id}}
	}
	var out []*tree
	for left := 1; left < leaves; left++ {
		right := leaves - left
		for _, axis := range []string{"horizontal", "vertical"} {
			for _, l := range layoutTreesUpTo(left, nextID) {
				for _, r := range layoutTreesUpTo(right, nextID) {
					out = append(out, &tree{
						Type:   "split",
						Axis:   axis,
						Ratio:  0.5,
						First:  cloneTreeWithUniqueIDs(l, nextID),
						Second: cloneTreeWithUniqueIDs(r, nextID),
					})
				}
			}
		}
	}
	return out
}

func cloneTreeWithUniqueIDs(n *tree, nextID *int) *tree {
	if n == nil {
		return nil
	}
	if n.Type == "leaf" {
		*nextID++
		return &tree{Type: "leaf", Pane: uuid.UUID{byte(*nextID), byte(*nextID >> 8)}}
	}
	return &tree{
		Type:   n.Type,
		Axis:   n.Axis,
		Ratio:  n.Ratio,
		First:  cloneTreeWithUniqueIDs(n.First, nextID),
		Second: cloneTreeWithUniqueIDs(n.Second, nextID),
	}
}

func setAllRatios(n *tree, ratio float64) {
	if n == nil || n.Type == "leaf" {
		return
	}
	n.Ratio = ratio
	setAllRatios(n.First, ratio)
	setAllRatios(n.Second, ratio)
}

func collectLeafSet(n *tree, out map[uuid.UUID]bool) {
	if n == nil {
		return
	}
	if n.Type == "leaf" {
		out[n.Pane] = true
		return
	}
	collectLeafSet(n.First, out)
	collectLeafSet(n.Second, out)
}

func rectContains(outer, inner rect) bool {
	return inner.w >= 0 && inner.h >= 0 &&
		inner.x >= outer.x && inner.y >= outer.y &&
		inner.x+inner.w <= outer.x+outer.w &&
		inner.y+inner.h <= outer.y+outer.h
}

func rectsOverlap(a, b rect) bool {
	return a.x < b.x+b.w && b.x < a.x+a.w && a.y < b.y+b.h && b.y < a.y+a.h
}

// Exhaustively proves split-layout geometry invariants over all binary split
// topologies up to 4 leaves, edge/invalid/NaN ratios, and small bounding rects:
// containment, valid minimum sizes, pairwise disjointness, and exact tiling.
func TestLayoutGeometryProof(t *testing.T) {
	var trees []*tree
	nextID := 0
	for leaves := 1; leaves <= 4; leaves++ {
		trees = append(trees, layoutTreesUpTo(leaves, &nextID)...)
	}
	ratios := []float64{math.NaN(), -1, 0, 0.01, 0.25, 0.5, 0.75, 0.99, 1, 2}
	sizes := [][2]int{
		{0, 0}, {1, 1}, {1, 10}, {10, 1},
		{2, 2}, {2, 3}, {2, 4}, {2, 5}, {2, 12},
		{3, 2}, {3, 3}, {3, 4}, {3, 5},
		{4, 2}, {4, 4}, {4, 5}, {4, 12},
		{5, 2}, {5, 4}, {5, 5}, {5, 11},
		{6, 6}, {8, 8}, {11, 5}, {12, 12}, {17, 13},
	}

	checked := 0
	for ti, root := range trees {
		leafSet := map[uuid.UUID]bool{}
		collectLeafSet(root, leafSet)
		var anyLeaf uuid.UUID
		for id := range leafSet {
			anyLeaf = id
			break
		}
		for _, ratio := range ratios {
			setAllRatios(root, ratio)
			for _, sz := range sizes {
				bounds := rect{x: 3, y: 2, w: sz[0], h: sz[1]}
				a := &app{focus: anyLeaf}
				a.layout(root, bounds, nil)
				checked++

				if bounds.w < 2 || bounds.h < 2 {
					if len(a.panes) != 0 || len(a.dividers) != 0 {
						t.Fatalf("tree=%d ratio=%v bounds=%+v: emitted panes=%d dividers=%d on undersized rect",
							ti, ratio, bounds, len(a.panes), len(a.dividers))
					}
					continue
				}

				if len(a.panes) == 0 {
					t.Fatalf("tree=%d ratio=%v bounds=%+v: emitted no panes", ti, ratio, bounds)
				}
				seenPanes := make(map[uuid.UUID]bool, len(a.panes))
				occupied := make([]rect, 0, len(a.panes)+len(a.dividers))
				area := 0
				for _, p := range a.panes {
					if !leafSet[p.id] {
						t.Fatalf("tree=%d bounds=%+v: unknown pane id %s", ti, bounds, p.id)
					}
					if seenPanes[p.id] {
						t.Fatalf("tree=%d bounds=%+v: duplicate pane id %s", ti, bounds, p.id)
					}
					seenPanes[p.id] = true
					if p.box.w < 2 || p.box.h < 2 {
						t.Fatalf("tree=%d ratio=%v bounds=%+v: degenerate pane %+v", ti, ratio, bounds, p.box)
					}
					if !rectContains(bounds, p.box) {
						t.Fatalf("tree=%d ratio=%v bounds=%+v: pane %+v escapes bounds", ti, ratio, bounds, p.box)
					}
					occupied = append(occupied, p.box)
					area += p.box.w * p.box.h
				}
				for _, d := range a.dividers {
					if !rectContains(bounds, d.parent) || !rectContains(d.parent, d.box) {
						t.Fatalf("tree=%d ratio=%v bounds=%+v: divider %+v escapes parent %+v or bounds", ti, ratio, bounds, d.box, d.parent)
					}
					if d.axis == "horizontal" {
						if d.box.w != 1 || d.box.h < 2 {
							t.Fatalf("tree=%d bounds=%+v: invalid horizontal divider %+v", ti, bounds, d.box)
						}
					} else {
						if d.box.h != 1 || d.box.w < 2 {
							t.Fatalf("tree=%d bounds=%+v: invalid vertical divider %+v", ti, bounds, d.box)
						}
					}
					occupied = append(occupied, d.box)
					area += d.box.w * d.box.h
				}
				for i := 0; i < len(occupied); i++ {
					for j := i + 1; j < len(occupied); j++ {
						if rectsOverlap(occupied[i], occupied[j]) {
							t.Fatalf("tree=%d ratio=%v bounds=%+v: overlapping rects %+v and %+v", ti, ratio, bounds, occupied[i], occupied[j])
						}
					}
				}
				if area != bounds.w*bounds.h {
					t.Fatalf("tree=%d ratio=%v bounds=%+v: area=%d want=%d (panes=%d dividers=%d)",
						ti, ratio, bounds, area, bounds.w*bounds.h, len(a.panes), len(a.dividers))
				}
			}
		}
	}
	t.Logf("layout cases=%d trees=%d", checked, len(trees))
}
