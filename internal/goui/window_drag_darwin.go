//go:build darwin

package goui

import (
	"image"
	"math"
	"sync/atomic"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/hajimehoshi/ebiten/v2"
)

var (
	liveWindow         atomic.Pointer[EbitengineWindow]
	windowDragHooked   atomic.Bool
	nativeDragActive   atomic.Bool
	originalMouseDown  uintptr
	windowDragCallback uintptr
	originalMagnify    uintptr
	magnifyCallback    uintptr
)

func noteLiveWindow(w *EbitengineWindow) { liveWindow.Store(w) }

func ensureWindowDragHook() {
	if windowDragHooked.Load() {
		return
	}
	class := objc.GetClass("GLFWContentView")
	if class == 0 {
		return
	}
	lib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return
	}
	var (
		getMethod func(uintptr, uintptr) uintptr
		setImpl   func(uintptr, uintptr) uintptr
		addMethod func(uintptr, uintptr, uintptr, string) bool
	)
	purego.RegisterLibFunc(&getMethod, lib, "class_getInstanceMethod")
	purego.RegisterLibFunc(&setImpl, lib, "method_setImplementation")
	purego.RegisterLibFunc(&addMethod, lib, "class_addMethod")
	method := getMethod(uintptr(class), uintptr(objc.RegisterName("mouseDown:")))
	if method == 0 {
		return
	}
	windowDragCallback = purego.NewCallback(func(self, cmd, event uintptr) {
		if startNativeTitlebarDrag(objc.ID(self), objc.ID(event)) {
			return
		}
		if imp := originalMouseDown; imp != 0 {
			purego.SyscallN(imp, self, cmd, event)
		}
	})
	originalMouseDown = setImpl(method, windowDragCallback)

	// Hook macOS trackpad pinch-to-zoom (NSEventTypeMagnify -> magnifyWithEvent:).
	magnifySel := uintptr(objc.RegisterName("magnifyWithEvent:"))
	magnifyCallback = purego.NewCallback(func(self, cmd, event uintptr) {
		if handleNativeMagnify(objc.ID(self), objc.ID(event)) {
			return
		}
		if imp := originalMagnify; imp != 0 {
			purego.SyscallN(imp, self, cmd, event)
		}
	})
	if !addMethod(uintptr(class), magnifySel, magnifyCallback, "v@:@") {
		if magMethod := getMethod(uintptr(class), magnifySel); magMethod != 0 {
			originalMagnify = setImpl(magMethod, magnifyCallback)
		}
	}

	windowDragHooked.Store(true)
}

func handleNativeMagnify(view, event objc.ID) bool {
	w := liveWindow.Load()
	if w == nil || view == 0 || event == 0 {
		return false
	}
	delta := objc.Send[float64](event, objc.RegisterName("magnification"))
	if delta == 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return false
	}
	frame := objc.Send[macRect](view, objc.RegisterName("frame"))
	loc := objc.Send[macPoint](event, objc.RegisterName("locationInWindow"))
	scale := w.scale
	if scale <= 0 {
		scale = 1
	}
	pt := image.Pt(
		int(math.Round(loc.x*scale)),
		int(math.Round((frame.size.height-loc.y)*scale)),
	)
	w.enqueuePinch(delta, pt)
	return true
}

// startNativeTitlebarDrag moves the window inside AppKit's mouse-down tracking
// loop. Doing it from the frame loop waits for vsync and a full redraw, so the
// window trails the cursor.
func startNativeTitlebarDrag(view, event objc.ID) bool {
	w := liveWindow.Load()
	if w == nil || view == 0 || event == 0 {
		return false
	}
	if !nativeDragActive.CompareAndSwap(false, true) {
		return true
	}
	defer nativeDragActive.Store(false)
	snapshot := w.dragTargets.Load()
	if snapshot == nil {
		return false
	}
	frame := objc.Send[macRect](view, objc.RegisterName("frame"))
	loc := objc.Send[macPoint](event, objc.RegisterName("locationInWindow"))
	topY := frame.size.height - loc.y
	window := macSend(view, "window")
	if window != 0 && macSend(window, "isZoomed") == 0 {
		pt := image.Pt(int(math.Round(loc.x)), int(math.Round(topY)))
		sz := image.Pt(int(math.Round(frame.size.width)), int(math.Round(frame.size.height)))
		if windowResizeEdges(pt, sz, windowResizeBorderDP, windowResizeCornerDP) != 0 {
			return false
		}
	}
	kind := topDragTarget(snapshot.targets, loc.x, topY)
	if kind != hitTitlebar {
		return false
	}
	if objc.Send[int64](event, objc.RegisterName("clickCount")) >= 2 {
		w.titlebarZoom.Store(true)
		return true
	}
	// isZoomed only means the frame matches the screen's zoomed frame.
	// Refusing the drag left a filled window stuck in place.
	if window == 0 {
		return false
	}
	sel := objc.RegisterName("performWindowDragWithEvent:")
	if macSend(window, "respondsToSelector:", sel) == 0 {
		return false
	}
	macSend(window, "setMovable:", true)
	macSend(window, "performWindowDragWithEvent:", event)
	w.Invalidate()
	return true
}

func isNativeWindowDragging() bool { return nativeDragActive.Load() }

func titlebarDragSuppressed() bool { return false }

// fitWindowHeightToScreen runs on the main thread. Update is not that thread,
// and AppKit geometry calls from it deadlock while the window is activating.
func fitWindowHeightToScreen() {
	if ebiten.IsFullscreen() || ebiten.IsWindowMinimized() {
		return
	}
	ebiten.RunOnMainThread(func() {
		window := macSend(macApplication(), "mainWindow")
		if window == 0 {
			window = macSend(macApplication(), "keyWindow")
		}
		if window == 0 || macSend(window, "isMiniaturized") != 0 {
			return
		}
		screen := macSend(window, "screen")
		if screen == 0 {
			return
		}
		visible := objc.Send[macRect](screen, objc.RegisterName("visibleFrame"))
		current := objc.Send[macRect](window, objc.RegisterName("frame"))
		next, ok := fitFrameToVisibleHeight(
			screenFrame{x: current.origin.x, y: current.origin.y, width: current.size.width, height: current.size.height},
			screenFrame{x: visible.origin.x, y: visible.origin.y, width: visible.size.width, height: visible.size.height},
		)
		if !ok {
			return
		}
		window.Send(objc.RegisterName("setFrame:display:"), macRect{
			origin: macPoint{x: current.origin.x, y: next.y},
			size:   macSize{width: current.size.width, height: next.height},
		}, true)
	})
}
