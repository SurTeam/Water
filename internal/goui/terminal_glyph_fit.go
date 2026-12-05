package goui

import (
	"image"
	"image/color"
	"math"
	"sync"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
)

func fitTerminalGlyph(ink, cell image.Rectangle, maxScale float64) (scale, x, y float64) {
	if ink.Empty() || cell.Empty() {
		return 1, float64(cell.Min.X), float64(cell.Min.Y)
	}
	// Preserve an antialiased pixel on each side.
	width, height := max(1, cell.Dx()-2), max(1, cell.Dy()-2)
	scale = math.Min(maxScale, math.Min(float64(width)/float64(ink.Dx()), float64(height)/float64(ink.Dy())))
	x = float64(cell.Min.X) + (float64(cell.Dx())-float64(ink.Dx())*scale)/2 - float64(ink.Min.X)*scale
	y = float64(cell.Min.Y) + (float64(cell.Dy())-float64(ink.Dy())*scale)/2 - float64(ink.Min.Y)*scale
	return
}

func terminalGlyphPlacement(value string, ink, bounds image.Rectangle, baselineOffset float64) (scale, x, y float64) {
	if terminalEmoji(value) {
		return fitTerminalGlyph(ink, bounds, 1.5)
	}
	if terminalPrivateIcon(value) {
		return fitTerminalGlyph(ink, bounds, 1)
	}
	x, y = float64(bounds.Min.X), float64(bounds.Min.Y)+baselineOffset
	if !ink.Empty() && (x+float64(ink.Min.X) < float64(bounds.Min.X) ||
		x+float64(ink.Max.X) > float64(bounds.Max.X) ||
		y+float64(ink.Min.Y) < float64(bounds.Min.Y) ||
		y+float64(ink.Max.Y) > float64(bounds.Max.Y)) {
		return fitTerminalGlyph(ink, bounds, 1)
	}
	return 1, x, y
}

var terminalGlyphPool = sync.Pool{New: func() any { return new([]text.Glyph) }}

var asciiCharStrings = func() [128]string {
	var table [128]string
	for i := 0; i < 128; i++ {
		table[i] = string(byte(i))
	}
	return table
}()

// isPlainASCIINoLigature reports whether s is a multi-character printable ASCII
// run with no adjacent operator/punctuation pairs that could form a coding
// ligature. Drawing such runs per cell reuses Ebitengine's single-rune shape
// and glyph caches instead of running HarfBuzz shaping on every changing line.
func isPlainASCIINoLigature(s string) bool {
	if len(s) == 0 {
		return false
	}
	prevPunct := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b > 0x7e {
			return false
		}
		isPunct := !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == ' ')
		if isPunct && prevPunct {
			return false
		}
		prevPunct = isPunct
	}
	return true
}

type asciiGlyphEntry struct {
	ready   bool
	multi   bool
	image   *ebiten.Image
	gx, gy  float64
	w, h    int
	ink     image.Rectangle
	colored bool
}

type asciiGlyphTable struct {
	hasBaseline    bool
	baselineOffset float64
	entries        [128]asciiGlyphEntry
}

func (t *asciiGlyphTable) lookup(b byte, face text.Face, cell nativeCellMetrics) *asciiGlyphEntry {
	if !t.hasBaseline {
		t.baselineOffset = cell.baseline - face.Metrics().HAscent
		t.hasBaseline = true
	}
	e := &t.entries[b]
	if e.ready {
		return e
	}
	glyphs := terminalGlyphPool.Get().(*[]text.Glyph)
	*glyphs = text.AppendGlyphs((*glyphs)[:0], asciiCharStrings[b], face, nil)
	if len(*glyphs) == 1 {
		g := (*glyphs)[0]
		e.image = g.Image
		e.gx, e.gy = g.X, g.Y
		e.colored = g.Colored
		if g.Image != nil {
			sz := g.Image.Bounds().Size()
			e.w, e.h = sz.X, sz.Y
			origin := image.Pt(int(g.X), int(g.Y))
			e.ink = image.Rectangle{Min: origin, Max: origin.Add(sz)}
		}
	} else if len(*glyphs) > 1 {
		e.multi = true
	}
	e.ready = true
	clear(*glyphs)
	*glyphs = (*glyphs)[:0]
	terminalGlyphPool.Put(glyphs)
	return e
}

func drawTerminalGlyph(dst *ebiten.Image, value string, face text.Face, bounds image.Rectangle, cell nativeCellMetrics, fg color.NRGBA) {
	drawTerminalGlyphCached(dst, value, face, bounds, cell, fg, nil)
}

func drawTerminalGlyphCached(dst *ebiten.Image, value string, face text.Face, bounds image.Rectangle, cell nativeCellMetrics, fg color.NRGBA, ascii *asciiGlyphTable) {
	if ascii != nil && len(value) > 0 && cell.width > 0 && bounds.Dx() == len(value)*cell.width && isPlainASCIINoLigature(value) {
		dstBounds := dst.Bounds()
		var colorScale ebiten.ColorScale
		colorScale.ScaleWithColor(fg)
		for i := 0; i < len(value); i++ {
			b := value[i]
			if b == ' ' {
				continue
			}
			cellBounds := image.Rect(bounds.Min.X+i*cell.width, bounds.Min.Y, bounds.Min.X+(i+1)*cell.width, bounds.Max.Y)
			clipBounds := cellBounds.Intersect(dstBounds)
			if clipBounds.Empty() {
				continue
			}
			e := ascii.lookup(b, face, cell)
			if e.multi {
				drawTerminalGlyphRun(dst, asciiCharStrings[b], face, cellBounds, cell, fg)
				continue
			}
			if e.image == nil {
				continue
			}
			scale := 1.0
			x, y := float64(cellBounds.Min.X), float64(cellBounds.Min.Y)+ascii.baselineOffset
			if !e.ink.Empty() && (x+float64(e.ink.Min.X) < float64(cellBounds.Min.X) ||
				x+float64(e.ink.Max.X) > float64(cellBounds.Max.X) ||
				y+float64(e.ink.Min.Y) < float64(cellBounds.Min.Y) ||
				y+float64(e.ink.Max.Y) > float64(cellBounds.Max.Y)) {
				scale, x, y = fitTerminalGlyph(e.ink, cellBounds, 1)
			}
			left, top := x+e.gx*scale, y+e.gy*scale
			right, bottom := left+float64(e.w)*scale, top+float64(e.h)*scale
			if right <= float64(clipBounds.Min.X) || bottom <= float64(clipBounds.Min.Y) || left >= float64(clipBounds.Max.X) || top >= float64(clipBounds.Max.Y) {
				continue
			}
			target := dst
			if left < float64(clipBounds.Min.X) || top < float64(clipBounds.Min.Y) || right > float64(clipBounds.Max.X) || bottom > float64(clipBounds.Max.Y) {
				target = dst.SubImage(clipBounds).(*ebiten.Image)
			}
			var op ebiten.DrawImageOptions
			if scale != 1 {
				op.Filter = ebiten.FilterLinear
				op.GeoM.Scale(scale, scale)
			}
			op.GeoM.Translate(left, top)
			if e.colored {
				op.ColorScale.ScaleAlpha(float32(fg.A) / 255)
			} else {
				op.ColorScale = colorScale
			}
			target.DrawImage(e.image, &op)
		}
		return
	}
	drawTerminalGlyphRun(dst, value, face, bounds, cell, fg)
}

func drawTerminalGlyphRun(dst *ebiten.Image, value string, face text.Face, bounds image.Rectangle, cell nativeCellMetrics, fg color.NRGBA) {
	clipBounds := bounds.Intersect(dst.Bounds())
	if clipBounds.Empty() {
		return
	}
	glyphs := terminalGlyphPool.Get().(*[]text.Glyph)
	*glyphs = text.AppendGlyphs((*glyphs)[:0], value, face, nil)
	defer func() {
		clear(*glyphs) // Do not keep glyph textures alive through the pool.
		*glyphs = (*glyphs)[:0]
		terminalGlyphPool.Put(glyphs)
	}()
	var ink image.Rectangle
	for _, glyph := range *glyphs {
		if glyph.Image != nil {
			size := glyph.Image.Bounds().Size()
			origin := image.Pt(int(glyph.X), int(glyph.Y))
			ink = ink.Union(image.Rectangle{Min: origin, Max: origin.Add(size)})
		}
	}
	scale, x, y := terminalGlyphPlacement(value, ink, bounds, cell.baseline-face.Metrics().HAscent)
	bounds = clipBounds
	var clipped *ebiten.Image
	for _, glyph := range *glyphs {
		if glyph.Image == nil {
			continue
		}
		left, top := x+glyph.X*scale, y+glyph.Y*scale
		right := left + float64(glyph.Image.Bounds().Dx())*scale
		bottom := top + float64(glyph.Image.Bounds().Dy())*scale
		if right <= float64(bounds.Min.X) || bottom <= float64(bounds.Min.Y) || left >= float64(bounds.Max.X) || top >= float64(bounds.Max.Y) {
			continue
		}
		target := dst
		// Most glyphs fit their cells. Giving every cell its own scissor
		// rectangle breaks GPU batching and creates thousands of native calls.
		// Keep exact clipping only for ink that actually crosses a cell edge.
		if left < float64(bounds.Min.X) || top < float64(bounds.Min.Y) || right > float64(bounds.Max.X) || bottom > float64(bounds.Max.Y) {
			if clipped == nil {
				clipped = dst.SubImage(bounds).(*ebiten.Image)
			}
			target = clipped
		}
		var op ebiten.DrawImageOptions
		if scale != 1 {
			op.Filter = ebiten.FilterLinear
		}
		op.GeoM.Scale(scale, scale)
		op.GeoM.Translate(left, top)
		if glyph.Colored {
			op.ColorScale.ScaleAlpha(float32(fg.A) / 255)
		} else {
			op.ColorScale.ScaleWithColor(fg)
		}
		target.DrawImage(glyph.Image, &op)
	}
}
