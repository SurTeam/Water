//go:build darwin

package textinput

import "testing"

func TestPlatformMarkedTextReadsSynchronousState(t *testing.T) {
	previous := theTextInputImpl.platformMarkedText.Swap(nil)
	t.Cleanup(func() { theTextInputImpl.platformMarkedText.Store(previous) })

	if PlatformMarkedText() {
		t.Fatal("PlatformMarkedText() true before any marked text")
	}
	theTextInputImpl.setPlatformMarkedText("ni")
	if !PlatformMarkedText() {
		t.Fatal("PlatformMarkedText() false after setMarkedText")
	}
	theTextInputImpl.setPlatformMarkedText("")
	if PlatformMarkedText() {
		t.Fatal("PlatformMarkedText() true after marked text cleared")
	}
}

func TestMarkedTextStateTracksUnmark(t *testing.T) {
	var impl textInputImpl
	impl.setPlatformMarkedText("ni")
	if impl.takeUnmarkedText() == nil {
		t.Fatal("takeUnmarkedText() = nil with marked text")
	}
	if impl.platformMarkedText.Load() != nil {
		t.Fatal("marked text still active after unmark")
	}
	if got := impl.unmarkedText.Load(); got == nil || *got != "ni" {
		t.Fatalf("unmarkedText = %v, want ni", got)
	}
	if impl.takeUnmarkedText() != nil {
		t.Fatal("takeUnmarkedText() repeated non-nil")
	}

	impl.setPlatformMarkedText("hao")
	if impl.unmarkedText.Load() != nil {
		t.Fatal("new marked text kept stale unmarked text")
	}
	impl.clearPlatformMarkedText()
	if impl.platformMarkedText.Load() != nil || impl.unmarkedText.Load() != nil {
		t.Fatal("clearPlatformMarkedText() left state behind")
	}
}

func TestApplyMarkedOverlayReplacesSessionComposition(t *testing.T) {
	base := lineView{
		prefix:           "ab",
		marked:           "stale",
		suffix:           "cd",
		prefixLenInUTF16: 2,
		markedLenInUTF16: 5,
		suffixLenInUTF16: 2,
	}
	marked := "a🍣"
	got := applyMarkedOverlay(base, &marked)
	if got.marked != marked || got.markedLenInUTF16 != 3 {
		t.Fatalf("marked overlay = %q (%d UTF-16), want %q (3 UTF-16)", got.marked, got.markedLenInUTF16, marked)
	}
	if got.prefix != "ab" || got.suffix != "cd" || got.prefixLenInUTF16 != 2 || got.suffixLenInUTF16 != 2 {
		t.Fatalf("overlay changed text or lengths: %+v", got)
	}
	cleared := applyMarkedOverlay(base, nil)
	if cleared.marked != "" || cleared.markedLenInUTF16 != 0 {
		t.Fatalf("nil overlay left marked %q (%d UTF-16)", cleared.marked, cleared.markedLenInUTF16)
	}
	empty := ""
	cleared = applyMarkedOverlay(base, &empty)
	if cleared.marked != "" || cleared.markedLenInUTF16 != 0 {
		t.Fatalf("empty overlay left marked %q (%d UTF-16)", cleared.marked, cleared.markedLenInUTF16)
	}
}
