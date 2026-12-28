//go:build darwin

package goui

import "testing"

func TestEditingSpecLeavesMarkedTextKeysToIME(t *testing.T) {
	const (
		keyReturn      = 0x24
		keyKeypadEnter = 0x4c
		keyBackspace   = 0x33
	)
	for _, tc := range []struct {
		name   string
		code   uint16
		flags  uint64
		marked bool
		want   string
		ok     bool
	}{
		{"return", keyReturn, 0, false, "Return", true},
		{"keypad enter", keyKeypadEnter, 0, false, "Return", true},
		{"return commits marked text", keyReturn, 0, true, "", false},
		{"backspace edits marked text", keyBackspace, 0, true, "", false},
		{"shift return", keyReturn, nsEventModifierShift, false, "shift-Return", true},
		{"command return", keyReturn, nsEventModifierCommand, false, "", false},
		{"backspace", keyBackspace, 0, false, "Backspace", true},
		{"letter stays on text path", 0x00, 0, false, "", false},
	} {
		got, ok := editingSpecFor(tc.code, tc.flags, tc.marked)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: editingSpecFor() = (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
