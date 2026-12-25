package goui

import (
	"image"
	"math"
)

const (
	windowResizeBorderDP = 8
	windowResizeCornerDP = 16
)

// windowResizeEdges returns a bitmask of resize edges (1=left, 2=right, 4=top, 8=bottom)
// for point p inside a window of size s. Corners get a wider grab zone (corner)
// whenever the pointer is already within border of either adjacent edge.
func windowResizeEdges(p, s image.Point, border, corner int) int {
	if s.X <= 0 || s.Y <= 0 || border <= 0 {
		return 0
	}
	edges := 0
	if p.X < border {
		edges |= 1
	} else if p.X >= s.X-border {
		edges |= 2
	}
	if p.Y < border {
		edges |= 4
	} else if p.Y >= s.Y-border {
		edges |= 8
	}
	if edges == 0 || corner <= border {
		return edges
	}
	if edges&(1|2) != 0 {
		if p.Y < corner {
			edges |= 4
		} else if p.Y >= s.Y-corner {
			edges |= 8
		}
	}
	if edges&(4|8) != 0 {
		if p.X < corner {
			edges |= 1
		} else if p.X >= s.X-corner {
			edges |= 2
		}
	}
	return edges
}

// dragTarget is one hit region in window points, origin at the top left.
// Later entries win, matching the framebuffer hit test.
type dragTarget struct {
	kind                   automationHitKind
	minX, minY, maxX, maxY float64
}

type dragTargetList struct {
	targets []dragTarget
}

func (w *EbitengineWindow) publishDragTargets(c *WorkspaceClient) {
	if c == nil {
		return
	}
	scale := w.scale
	if scale <= 0 {
		scale = 1
	}
	targets := make([]dragTarget, len(c.hitRegions))
	for i, hit := range c.hitRegions {
		targets[i] = dragTarget{
			kind: hit.Kind,
			minX: float64(hit.Rect.Min.X) / scale,
			minY: float64(hit.Rect.Min.Y) / scale,
			maxX: float64(hit.Rect.Max.X) / scale,
			maxY: float64(hit.Rect.Max.Y) / scale,
		}
	}
	w.dragTargets.Store(&dragTargetList{targets: targets})
}

func topDragTarget(targets []dragTarget, x, y float64) automationHitKind {
	for i := len(targets) - 1; i >= 0; i-- {
		t := targets[i]
		if x >= t.minX && x < t.maxX && y >= t.minY && y < t.maxY {
			return t.kind
		}
	}
	return 0
}

// Window movement only changes the frame origin. Selection, splits and border
// resizing still need per-tick redraws.
func windowDragNeedsFrames(d *nativeDrag) bool {
	return d != nil && d.kind != hitTitlebar
}

func (w *EbitengineWindow) consumeTitlebarZoom() bool {
	return w != nil && w.titlebarZoom.CompareAndSwap(true, false)
}

// screenFrame is an AppKit-style rectangle: origin at the bottom left, in points.
type screenFrame struct {
	x, y, width, height float64
}

// fitFrameToVisibleHeight shrinks a window that is taller than the screen it
// is on and then shifts it so the reduced height fits that screen. Width and
// horizontal position are left untouched. Windows that already fit in height
// are left alone, so the top or bottom may sit past the visible frame. A
// non-positive visible height means the screen metrics are not usable yet.
func fitFrameToVisibleHeight(frame, visible screenFrame) (screenFrame, bool) {
	if visible.height <= 0 || frame.height <= visible.height {
		return frame, false
	}
	height := visible.height
	y := frame.y
	if y < visible.y {
		y = visible.y
	}
	if y+height > visible.y+visible.height {
		y = visible.y + visible.height - height
	}
	const eps = 0.5
	if math.Abs(y-frame.y) < eps && math.Abs(height-frame.height) < eps {
		return frame, false
	}
	frame.y = y
	frame.height = height
	return frame, true
}
