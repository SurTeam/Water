//go:build !darwin

package goui

func noteLiveWindow(*EbitengineWindow) {}

func ensureWindowDragHook() {}

func titlebarDragSuppressed() bool { return true }

func isNativeWindowDragging() bool { return false }

func fitWindowHeightToScreen() {}
