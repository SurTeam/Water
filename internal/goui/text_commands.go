package goui

import (
	"image"
	"sync"
	"sync/atomic"
)

// imeCaretFrame converts a framebuffer caret into AppKit points, top-left
// origin. macOS text views are in points; the framebuffer is already
// points times the display scale, so the scale must be divided out once.
func imeCaretFrame(bounds image.Rectangle, scale float64) (x, bottom, width, height float64, ok bool) {
	if bounds.Empty() {
		return 0, 0, 0, 0, false
	}
	if scale < 1 {
		scale = 1
	}
	return float64(bounds.Min.X)/scale + 6, float64(bounds.Max.Y) / scale, float64(max(bounds.Dx(), 1)) / scale, float64(max(bounds.Dy(), 1)) / scale, true
}

// textCommandWindow wakes the frame loop when a text command arrives. Commands
// originate on the platform thread while the game loop may be parked waiting
// for events; the key that produced them was swallowed before GLFW sampled it.
var textCommandWindow atomic.Pointer[EbitengineWindow]

type textCommandEntry struct {
	spec        string
	imeFallback bool
}

// Text commands are delivered by the platform input method, one OS event at a
// time. They are not sampled from a key-repeat timer. App-directed commands
// apply once a frame runs; commands the input method only declined while it
// owned marked text are dropped if that frame is still composing.
var textCommandQueue struct {
	mu      sync.Mutex
	entries []textCommandEntry
}

// macVirtualKeySpec distinguishes Backspace (left) from Forward Delete (right).
// macOS otherwise delivers both as the DEL character, which the tty erases backward.
func macVirtualKeySpec(code uint16) (string, bool) {
	switch code {
	case 0x33:
		return "Backspace", true
	case 0x75:
		return "Delete", true
	case 0x7B:
		return "Left", true
	case 0x7C:
		return "Right", true
	case 0x7E:
		return "Up", true
	case 0x7D:
		return "Down", true
	case 0x24, 0x4C:
		return "Return", true
	case 0x30:
		return "Tab", true
	case 0x73:
		return "Home", true
	case 0x77:
		return "End", true
	case 0x74:
		return "PageUp", true
	case 0x79:
		return "PageDown", true
	case 0x35:
		return "Escape", true
	default:
		return "", false
	}
}

func textCommandSpec(selector string) (string, bool) {
	switch selector {
	case "deleteBackward:":
		return "Backspace", true
	case "deleteForward:":
		return "Delete", true
	case "deleteWordBackward:":
		return "alt-Backspace", true
	case "deleteWordForward:":
		return "alt-Delete", true
	case "insertNewline:", "insertLineBreak:":
		return "Return", true
	case "insertTab:":
		return "Tab", true
	case "moveLeft:":
		return "Left", true
	case "moveRight:":
		return "Right", true
	case "moveUp:":
		return "Up", true
	case "moveDown:":
		return "Down", true
	case "moveToBeginningOfLine:", "moveToLeftEndOfLine:":
		return "Home", true
	case "moveToEndOfLine:", "moveToRightEndOfLine:":
		return "End", true
	case "scrollPageUp:", "pageUp:":
		return "PageUp", true
	case "scrollPageDown:", "pageDown:":
		return "PageDown", true
	case "cancelOperation:":
		return "Escape", true
	default:
		return "", false
	}
}

func noteTextCommand(selector string) {
	spec, ok := textCommandSpec(selector)
	if !ok {
		return
	}
	noteTextCommandSpec(spec)
}

func noteTextCommandSpec(spec string) {
	noteTextCommandEntry(textCommandEntry{spec: spec})
}

// noteIMEFallbackSpec queues a command the input method declined while it still
// owned marked text. A frame applies it only once composition has ended.
func noteIMEFallbackSpec(spec string) {
	noteTextCommandEntry(textCommandEntry{spec: spec, imeFallback: true})
}

func noteTextCommandEntry(entry textCommandEntry) {
	if entry.spec == "" {
		return
	}
	textCommandQueue.mu.Lock()
	textCommandQueue.entries = append(textCommandQueue.entries, entry)
	textCommandQueue.mu.Unlock()
	if w := textCommandWindow.Load(); w != nil {
		w.invalidateOutput()
	}
}

func takeTextCommands(composing bool) []string {
	textCommandQueue.mu.Lock()
	defer textCommandQueue.mu.Unlock()
	if len(textCommandQueue.entries) == 0 {
		return nil
	}
	entries := textCommandQueue.entries
	textCommandQueue.entries = nil
	var specs []string
	for _, entry := range entries {
		if composing && entry.imeFallback {
			continue
		}
		specs = append(specs, entry.spec)
	}
	return specs
}
