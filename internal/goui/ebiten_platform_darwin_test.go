package goui

import "testing"

func TestNativeMenuUsesConfiguredWindowShortcuts(t *testing.T) {
	for _, tc := range []struct {
		binding, name string
		mask          uintptr
	}{
		{"cmd-w", "w", 1 << 20}, {"cmd-alt-w", "w", 1<<20 | 1<<19}, {"ctrl-shift-m", "m", 1<<18 | 1<<17},
		{"", "", 0}, {"cmd-left", "", 0},
	} {
		name, mask := macMenuEquivalent(tc.binding)
		if name != tc.name || mask != tc.mask {
			t.Fatalf("%s: got %q/%d", tc.binding, name, mask)
		}
	}
}

func TestShouldPromoteMainWindowOnActivation(t *testing.T) {
	base := macActivationState{
		appActive:     true,
		hasMainWindow: true,
	}
	for _, tc := range []struct {
		name  string
		state macActivationState
		want  bool
	}{
		{"active without key window promotes", base, true},
		{"inactive app never steals focus", macActivationState{appActive: false, hasMainWindow: true}, false},
		{"existing key window left alone", macActivationState{appActive: true, hasMainWindow: true, hasKeyWindow: true}, false},
		{"modal window keeps focus", macActivationState{appActive: true, hasMainWindow: true, hasModalWindow: true}, false},
		{"file picker keeps focus", macActivationState{appActive: true, hasMainWindow: true, filePickerOpen: true}, false},
		{"missing main window skips", macActivationState{appActive: true, hasMainWindow: false}, false},
		{"miniaturized skipped on passive activation", macActivationState{appActive: true, hasMainWindow: true, miniaturized: true, deminiaturize: false}, false},
		{"miniaturized promoted on reopen", macActivationState{appActive: true, hasMainWindow: true, miniaturized: true, deminiaturize: true}, true},
	} {
		if got := shouldPromoteMainWindow(tc.state); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
