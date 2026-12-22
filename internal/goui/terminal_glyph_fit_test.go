package goui

import (
	"image"
	"testing"

	"github.com/SurTeam/Water/internal/govt"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"golang.org/x/image/font/gofont/gomono"
)

func TestTextUnicodePreservesFontOriginAndBaseline(t *testing.T) {
	face := &text.GoTextFace{Source: fontSource(gomono.TTF), Size: 24}
	cell := nativeCellMetrics{width: 16, height: 44, baseline: 32}
	bounds := image.Rect(40, 80, 72, 124)
	for _, value := range []string{"中", "，", "。", "、", "（", "）", "「", "」", "！", "？", "Ａ", "￥", "한", "あ", "e\u0301", "क", "ا", "∫", "→", "🂡", "🀀", "🠖", "🞀", "🄰", "🩀", "♥\ufe0e", "▶\ufe0e", "\U0001f321\ufe0e"} {
		ink := image.Rect(2, 4, 14, 20)
		scale, x, y := terminalGlyphPlacement(value, ink, bounds, cell.baseline-face.Metrics().HAscent)
		if scale != 1 || x != 40 || y != 80+cell.baseline-face.Metrics().HAscent {
			t.Fatalf("text repositioned by its ink: %q => %g %g %g", value, scale, x, y)
		}
	}
	for _, value := range []string{"🔎", "🍺", "👩‍💻", "⌚", "🇨🇳", "♥\ufe0f", ""} {
		if !terminalEmoji(value) && !terminalPrivateIcon(value) {
			t.Fatalf("pictorial glyph lost fitting: %q", value)
		}
	}
}

func TestOverflowingTextGlyphFitsItsSingleColumn(t *testing.T) {
	bounds := image.Rect(40, 80, 56, 112)
	ink := image.Rect(-2, 2, 22, 20)
	scale, x, y := terminalGlyphPlacement("✈", ink, bounds, 4)
	if scale != 14.0/24 || x+float64(ink.Min.X+ink.Max.X)*scale/2 != 48 ||
		y+float64(ink.Min.Y+ink.Max.Y)*scale/2 != 96 {
		t.Fatalf("airplane placement: scale=%g origin=(%g,%g)", scale, x, y)
	}
}

func TestWideUnicodeStaysAtomicBesideLigatures(t *testing.T) {
	e := govt.New(30, 2, 0)
	defer e.Close()
	e.Write([]byte("abcd界ef✈gh"))
	v := &TerminalView{Ligatures: true}
	row := v.prepareRow(e.Snapshot().RowsData[0])
	for _, tc := range []struct {
		text   string
		column int
		width  int
	}{{"", 2, 1}, {"界", 5, 2}, {"✈", 9, 1}} {
		found := false
		for _, run := range row.text {
			if run.text == tc.text {
				found = true
				if run.wide != (tc.width == 2) || run.spanColumns != tc.width || run.drawColumns != tc.width || run.startColumn != tc.column {
					t.Fatalf("wide run: %+v", run)
				}
			}
		}
		if !found {
			t.Fatalf("%s merged into neighboring text: %+v", tc.text, row.text)
		}
	}
}

func TestIconCanUseFollowingBlankWithoutConsumingIt(t *testing.T) {
	for _, text := range []string{" X", "X", ""} {
		e := govt.New(8, 2, 0)
		e.Write([]byte(text))
		v := &TerminalView{Ligatures: true}
		run := v.prepareRow(e.Snapshot().RowsData[0]).text[0]
		want := 2
		if text == "X" {
			want = 1
		}
		if run.spanColumns != 1 || run.drawColumns != want || e.Snapshot().CursorX != len([]rune(text)) {
			t.Fatalf("logical/visual width for %q: %+v", text, run)
		}
		e.Close()
	}
}
