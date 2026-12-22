package goui

import (
	"testing"

	"github.com/SurTeam/Water/internal/govt"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/gomonoitalic"
)

func TestNativeCellPreservesDescendersAtTightLineHeights(t *testing.T) {
	for _, size := range []float64{12, 16, 18, 32} {
		var faces []text.Face
		for _, data := range [][]byte{gomono.TTF, gomonobold.TTF, gomonoitalic.TTF} {
			faces = append(faces, &text.GoTextFace{Source: fontSource(data), Size: size})
		}
		cell := measureNativeCell(faces, int(size))
		for _, face := range faces {
			m := face.Metrics()
			if cell.baseline-m.HAscent < 0 || cell.baseline+m.HDescent > float64(cell.height) {
				t.Fatalf("clipped font metrics: %+v, %+v", cell, m)
			}
			for _, glyph := range text.AppendLazyGlyphs(nil, "gypqj", face, nil) {
				bounds := glyph.ImageBounds
				y := cell.baseline - m.HAscent
				if float64(bounds.Min.Y)+y < 0 || float64(bounds.Max.Y)+y > float64(cell.height) {
					t.Fatalf("size %g: descender glyph clipped: bounds=%v offset=%g height=%d", size, bounds, y, cell.height)
				}
			}
		}
	}
}

func TestClassifyTerminalImageLayers(t *testing.T) {
	cases := []struct {
		name     string
		images   []govt.TerminalImage
		wantDeep bool
		wantMid  bool
		wantMode nativeRowBgMode
	}{
		{
			name:     "empty",
			wantMode: nativeRowBgOpaque,
		},
		{
			name:     "foreground_only",
			images:   []govt.TerminalImage{{ZIndex: 0}, {ZIndex: 5}},
			wantMode: nativeRowBgOpaque,
		},
		{
			name:     "mid_underlay_minus_one",
			images:   []govt.TerminalImage{{ZIndex: -1}},
			wantMid:  true,
			wantMode: nativeRowBgTextOnly,
		},
		{
			name:     "mid_underlay_boundary",
			images:   []govt.TerminalImage{{ZIndex: kittyBackgroundZIndexLimit}},
			wantMid:  true,
			wantMode: nativeRowBgTextOnly,
		},
		{
			name:     "deep_underlay_boundary",
			images:   []govt.TerminalImage{{ZIndex: kittyBackgroundZIndexLimit - 1}},
			wantDeep: true,
			wantMode: nativeRowBgTransparentDefault,
		},
		{
			name:     "deep_and_foreground",
			images:   []govt.TerminalImage{{ZIndex: kittyBackgroundZIndexLimit - 1}, {ZIndex: 1}},
			wantDeep: true,
			wantMode: nativeRowBgTransparentDefault,
		},
		{
			name:     "deep_and_mid",
			images:   []govt.TerminalImage{{ZIndex: kittyBackgroundZIndexLimit - 1}, {ZIndex: -1}},
			wantDeep: true,
			wantMid:  true,
			wantMode: nativeRowBgTextOnly,
		},
		{
			name:     "deep_mid_and_foreground",
			images:   []govt.TerminalImage{{ZIndex: -1 << 31}, {ZIndex: -1}, {ZIndex: 0}},
			wantDeep: true,
			wantMid:  true,
			wantMode: nativeRowBgTextOnly,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotDeep, gotMid, gotMode := classifyTerminalImageLayers(tc.images)
			if gotDeep != tc.wantDeep || gotMid != tc.wantMid || gotMode != tc.wantMode {
				t.Fatalf("classifyTerminalImageLayers(%+v) = (%v, %v, %v), want (%v, %v, %v)",
					tc.images, gotDeep, gotMid, gotMode, tc.wantDeep, tc.wantMid, tc.wantMode)
			}
		})
	}
}
