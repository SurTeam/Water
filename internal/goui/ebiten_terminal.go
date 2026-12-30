package goui

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"sort"
	"time"

	"github.com/SurTeam/Water/internal/govt"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

// newUnmanagedImageFromImage creates an Unmanaged ebiten.Image from src so
// transient or large bitmaps (file/PDF previews, QR codes) never expand the
// shared glyph atlas and release GPU memory immediately on Deallocate.
func newUnmanagedImageFromImage(src image.Image) *ebiten.Image {
	if src == nil {
		return nil
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	var pix []byte
	if rgba, ok := src.(*image.RGBA); ok && rgba.Stride == w*4 && rgba.Rect.Min == bounds.Min && len(rgba.Pix) >= w*h*4 {
		pix = rgba.Pix[:w*h*4]
	} else {
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(rgba, rgba.Bounds(), src, bounds.Min, draw.Src)
		pix = rgba.Pix
	}
	img := ebiten.NewImageWithOptions(image.Rect(0, 0, w, h), &ebiten.NewImageOptions{Unmanaged: true})
	img.WritePixels(pix)
	return img
}

type nativeCellMetrics struct {
	width, height int
	baseline      float64
}

func measureNativeCell(faces []text.Face, requestedHeight int) nativeCellMetrics {
	var ascent, descent float64
	for _, face := range faces {
		metrics := face.Metrics()
		ascent, descent = max(ascent, metrics.HAscent), max(descent, metrics.HDescent)
	}
	width, _ := text.Measure("M", faces[0], 0)
	// One physical pixel of clearance also preserves antialiased glyph edges.
	height := max(requestedHeight, int(math.Ceil(ascent+descent))+2)
	return nativeCellMetrics{max(1, int(width+.5)), height, math.Floor((float64(height)-ascent-descent)/2) + ascent}
}

func (w *EbitengineWindow) terminalFaces(c *WorkspaceClient) []text.Face {
	cfg := c.currentConfig()
	size := float64(w.dp(float64(cfg.Terminal.FontSize)))
	return []text.Face{
		w.fonts.face(cfg.Terminal.FontFamily, size, true, false, false, cfg.Terminal.Ligatures),
		w.fonts.cachedFace(cfg.Terminal.FontFamily, size, true, true, false, cfg.Terminal.Ligatures),
		w.fonts.cachedFace(cfg.Terminal.FontFamily, size, true, false, true, cfg.Terminal.Ligatures),
		w.fonts.cachedFace(cfg.Terminal.FontFamily, size, true, true, true, cfg.Terminal.Ligatures),
	}
}

type nativeRowTexture struct {
	hash    uint64
	image   *ebiten.Image
	dirty   bool
	painted bool
}
type nativeTerminalStyle struct {
	fontFamily     string
	fontSize       float32
	cellWidth      int
	lineHeight     int
	theme          TerminalTheme
	hyperlinks     bool
	ligatures      bool
	fontGeneration uint64
}

// Per the Kitty graphics protocol spec, z-indices below INT32_MIN/2 (-1<<30)
// draw beneath cell background colors, [-1<<30, 0) draw above cell backgrounds
// and beneath text, and z >= 0 draw above text.
const kittyBackgroundZIndexLimit int32 = -1 << 30

type nativeRowBgMode uint8

const (
	nativeRowBgOpaque nativeRowBgMode = iota
	nativeRowBgTransparentDefault
	nativeRowBgTextOnly
)

func classifyTerminalImageLayers(images []govt.TerminalImage) (hasDeepUnderlay, hasMidUnderlay bool, mode nativeRowBgMode) {
	for _, graphic := range images {
		if graphic.ZIndex < kittyBackgroundZIndexLimit {
			hasDeepUnderlay = true
		} else if graphic.ZIndex < 0 {
			hasMidUnderlay = true
		}
	}
	switch {
	case hasMidUnderlay:
		return hasDeepUnderlay, hasMidUnderlay, nativeRowBgTextOnly
	case hasDeepUnderlay:
		return hasDeepUnderlay, hasMidUnderlay, nativeRowBgTransparentDefault
	default:
		return false, false, nativeRowBgOpaque
	}
}

type nativeTerminalTexture struct {
	rows          map[int]nativeRowTexture
	images        map[uint64]*ebiten.Image
	style         nativeTerminalStyle
	surface       *ebiten.Image
	nextRow       int
	asciiGlyphs   [4]asciiGlyphTable
	rowBgMode     nativeRowBgMode
	// Scratch buffers reused across recycleNativeRows calls to avoid per-frame map/slice churn.
	matchBuf      []int
	unusedBuf     []int
	usedBuf       []bool
	unusedSlotBuf []bool
	byHashBuf     map[uint64][]int
	nextRowsBuf   map[int]nativeRowTexture
	preparedBuf   map[int]preparedRow
}

// Match content before recycling any texture: scrolling moves unchanged rows
// to different screen indices. Each old texture is consumed at most once.
func matchNativeRows(rows []govt.Row, old map[int]nativeRowTexture) ([]int, []int) {
	byHash := make(map[uint64][]int, len(old))
	used := make(map[int]bool, len(old))
	matches := make([]int, len(rows))
	for y := range matches {
		matches[y] = -1
	}
	for y, row := range old {
		if row.dirty {
			continue
		}
		// Reserve unchanged slots before matching scrolls. With duplicate
		// hashes a greedy match can steal the only painted fallback of a
		// changed row, leaving it blank if this frame runs out of time.
		if y >= 0 && y < len(rows) && rows[y].Hash == row.hash {
			matches[y] = y
			used[y] = true
			continue
		}
		byHash[row.hash] = append(byHash[row.hash], y)
	}
	for y, row := range rows {
		if matches[y] >= 0 {
			continue
		}
		if indices := byHash[row.Hash]; len(indices) > 0 {
			index := indices[len(indices)-1]
			matches[y], used[index] = index, true
			byHash[row.Hash] = indices[:len(indices)-1]
		}
	}
	var unused []int
	for y := range old {
		if !used[y] {
			unused = append(unused, y)
		}
	}
	sort.Ints(unused)
	return matches, unused
}

func recycleNativeRows(cache *nativeTerminalTexture, v *TerminalView, rows []govt.Row) {
	// Cursor-only draws and unchanged panes retain their existing row slots.
	// Check membership explicitly: a missing slot must not match a zero hash.
	if len(cache.rows) == len(rows) {
		unchanged := true
		for y, row := range rows {
			if cached, ok := cache.rows[y]; !ok || cached.dirty || cached.hash != row.Hash {
				unchanged = false
				break
			}
		}
		if unchanged {
			return
		}
	}
	n := len(rows)
	maxIdx := n
	for y := range cache.rows {
		if y+1 > maxIdx {
			maxIdx = y + 1
		}
	}
	if cap(cache.matchBuf) < n {
		cache.matchBuf = make([]int, n)
	} else {
		cache.matchBuf = cache.matchBuf[:n]
	}
	matches := cache.matchBuf
	for y := range matches {
		matches[y] = -1
	}
	if cap(cache.usedBuf) < maxIdx {
		cache.usedBuf = make([]bool, maxIdx)
	} else {
		cache.usedBuf = cache.usedBuf[:maxIdx]
		clear(cache.usedBuf)
	}
	used := cache.usedBuf
	if cache.byHashBuf == nil {
		cache.byHashBuf = make(map[uint64][]int, len(cache.rows))
	} else {
		for h, s := range cache.byHashBuf {
			cache.byHashBuf[h] = s[:0]
		}
	}
	byHash := cache.byHashBuf
	for y, row := range cache.rows {
		if row.dirty {
			continue
		}
		if y >= 0 && y < n && rows[y].Hash == row.hash {
			matches[y] = y
			used[y] = true
			continue
		}
		byHash[row.hash] = append(byHash[row.hash], y)
	}
	for y, row := range rows {
		if matches[y] >= 0 {
			continue
		}
		if indices := byHash[row.Hash]; len(indices) > 0 {
			index := indices[len(indices)-1]
			matches[y] = index
			if index >= 0 && index < len(used) {
				used[index] = true
			}
			byHash[row.Hash] = indices[:len(indices)-1]
		}
	}
	if cap(cache.unusedSlotBuf) < maxIdx {
		cache.unusedSlotBuf = make([]bool, maxIdx)
	} else {
		cache.unusedSlotBuf = cache.unusedSlotBuf[:maxIdx]
		clear(cache.unusedSlotBuf)
	}
	unusedSlot := cache.unusedSlotBuf
	unused := cache.unusedBuf[:0]
	for y := range cache.rows {
		if y < 0 || y >= len(used) || !used[y] {
			unused = append(unused, y)
			if y >= 0 && y < len(unusedSlot) {
				unusedSlot[y] = true
			}
		}
	}
	sort.Ints(unused)
	cache.unusedBuf = unused

	next := cache.nextRowsBuf
	if next == nil {
		next = make(map[int]nativeRowTexture, n)
	} else {
		clear(next)
	}
	prepared := cache.preparedBuf
	if prepared == nil {
		prepared = make(map[int]preparedRow, n)
	} else {
		clear(prepared)
	}
	for y, index := range matches {
		if index >= 0 {
			next[y] = cache.rows[index]
			if row, ok := v.cache[index]; ok {
				prepared[y] = row
			}
		} else if y < len(unusedSlot) && unusedSlot[y] {
			// Keep row y's own previous texture slot when updating in place so
			// a rasterDeadline break displays the previous frame instead of
			// flashing blank background rows.
			unusedSlot[y] = false
			texture := cache.rows[y]
			texture.dirty = true
			next[y] = texture
			if row, ok := v.cache[y]; ok {
				row.hash = ^rows[y].Hash
				prepared[y] = row
			}
		}
	}
	remaining := unused[:0]
	for _, index := range unused {
		if index >= 0 && index < len(unusedSlot) && unusedSlot[index] {
			remaining = append(remaining, index)
		}
	}
	for y, index := range matches {
		if index >= 0 {
			continue
		}
		if _, ok := next[y]; ok {
			continue
		}
		if len(remaining) > 0 {
			slot := remaining[len(remaining)-1]
			remaining = remaining[:len(remaining)-1]
			// Reassigned from another row: its old content must not be drawn.
			texture := cache.rows[slot]
			texture.dirty = true
			texture.painted = false
			next[y] = texture
			if row, ok := v.cache[slot]; ok {
				row.hash = ^rows[y].Hash
				prepared[y] = row
			}
		}
	}
	cache.nextRowsBuf = cache.rows
	cache.preparedBuf = v.cache
	cache.rows, v.cache = next, prepared
}

func (w *EbitengineWindow) resizeTerminal(c *WorkspaceClient, term *terminalClient, r image.Rectangle, cw, lh int) bool {
	cols, rows := min(512, max(2, r.Dx()/cw)), min(256, max(1, r.Dy()/lh))
	// Parsing and terminal lifetime changes must not stall the frame loop.
	// Leave geometry uncommitted when busy so the next layout retries it.
	if !term.parseMu.TryLock() {
		return false
	}
	defer term.parseMu.Unlock()
	term.mu.Lock()
	if term.emu == nil {
		term.mu.Unlock()
		return false
	}
	cellChanged := cw != term.cellWidth || lh != term.cellHeight
	// Pixel metrics belong to this client's renderer, including before native
	// focus arrives. Only changing the shared PTY's grid requires focus.
	if cellChanged {
		term.emu.SetCellSize(cw, lh)
		term.cellWidth, term.cellHeight = cw, lh
	}
	if !c.nativeFocused {
		if cellChanged {
			term.snapshot = term.emu.FrameSnapshot()
		}
		// Keep the shared PTY's row/column grid owned by the focused window,
		// but publish this window's measured cell pixels when the grid already
		// matches. kitty icat reads those pixels from TIOCGWINSZ and rejects a
		// zero-size terminal even though CSI 14 t/16 t can already reply.
		sameGrid := cols == term.cols && rows == term.rows
		id := term.id
		term.mu.Unlock()
		if cellChanged && sameGrid && c.session != nil {
			_ = c.session.DispatchAsync(map[string]any{"type": "terminal.resize", "terminal_id": id, "columns": cols, "lines": rows, "cell_width": cw, "cell_height": lh})
		}
		return cellChanged
	}
	if cols == term.cols && rows == term.rows && !cellChanged && term.resizeGeneration == c.focusGeneration {
		term.mu.Unlock()
		return false
	}
	if cols != term.cols || rows != term.rows {
		term.emu.Resize(cols, rows)
	}
	term.cols, term.rows = cols, rows
	term.resizeGeneration = c.focusGeneration
	term.snapshot = term.emu.FrameSnapshot()
	term.mu.Unlock()
	_ = c.session.DispatchAsync(map[string]any{"type": "terminal.resize", "terminal_id": term.id, "columns": cols, "lines": rows, "cell_width": cw, "cell_height": lh})
	return true
}

func (c *WorkspaceClient) updateWindowFocus(focused bool) {
	if c.focusKnown && c.nativeFocused == focused {
		return
	}
	if err := c.session.Notify("session.focus", map[string]any{"focused": focused}); err != nil {
		return
	}
	c.focusKnown, c.nativeFocused = true, focused
	if focused {
		c.focusGeneration++
	}
}

func (w *EbitengineWindow) drawTerminal(c *WorkspaceClient, dst *ebiten.Image, term *terminalClient, r image.Rectangle, cw, lh int, focused bool) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	dst = dst.SubImage(r).(*ebiten.Image)
	term.mu.RLock()
	snap, selection := term.snapshot, term.selection
	term.mu.RUnlock()
	if at := term.publishedAt.Swap(0); at != 0 {
		sampleNativeLatency("publish.present", time.Since(time.Unix(0, at)))
		// A fresh snapshot is about to be drawn; if it follows a keystroke,
		// this is the frame in which that keystroke's echo becomes visible.
		if input := term.inputAt.Swap(0); input != 0 {
			sampleNativeLatency("input.present", time.Since(time.Unix(0, input)))
		}
	}
	v := term.view
	cfg := c.currentConfig()
	faces := w.terminalFaces(c)
	requested := [4]bool{true}
	faceForStyle := func(index int) text.Face {
		if !requested[index] {
			faces[index] = w.fonts.face(cfg.Terminal.FontFamily, float64(w.dp(float64(cfg.Terminal.FontSize))), true, index&1 != 0, index&2 != 0, cfg.Terminal.Ligatures)
			requested[index] = true
		}
		return faces[index]
	}
	if !cfg.Features.Selection {
		selection = Selection{}
	}
	cell := measureNativeCell(faces, lh)
	v.mu.Lock()
	defer v.mu.Unlock()
	applyTerminalColors(v, snap)
	cache := w.textures[term.id]
	if cache == nil {
		cache = &nativeTerminalTexture{rows: map[int]nativeRowTexture{}, images: map[uint64]*ebiten.Image{}}
		w.textures[term.id] = cache
	}
	style := nativeTerminalStyle{
		fontFamily: cfg.Terminal.FontFamily, fontSize: cfg.Terminal.FontSize,
		cellWidth: cw, lineHeight: lh, theme: v.Theme,
		hyperlinks: cfg.Terminal.Hyperlinks, ligatures: cfg.Terminal.Ligatures,
		fontGeneration: w.fonts.generation.Load(),
	}
	rowCount := min(snap.Rows, len(snap.RowsData), (r.Dy()+lh-1)/lh)
	width, height := max(1, snap.Cols*cw), max(1, rowCount*lh)
	hasDeepUnderlay, hasMidUnderlay, desiredRowBgMode := classifyTerminalImageLayers(snap.Images)
	if style != cache.style || cache.surface == nil || cache.surface.Bounds().Size() != image.Pt(width, height) {
		if cache.surface != nil {
			cache.surface.Deallocate()
		}
		// A large, repeatedly updated render target must not expand the shared
		// glyph atlas to the next power-of-two size when its rows are sampled.
		cache.surface = ebiten.NewImageWithOptions(image.Rect(0, 0, width, height), &ebiten.NewImageOptions{Unmanaged: true})
		cache.rows = map[int]nativeRowTexture{}
		for y := 0; y < rowCount; y++ {
			cache.rows[y] = nativeRowTexture{
				image: cache.surface.SubImage(image.Rect(0, y*lh, width, (y+1)*lh)).(*ebiten.Image),
				dirty: true,
			}
		}
		cache.nextRow = max(0, min(snap.CursorY, rowCount-1))
		cache.asciiGlyphs = [4]asciiGlyphTable{}
		v.cache = map[int]preparedRow{}
		cache.style = style
		cache.rowBgMode = desiredRowBgMode
	}
	endMatch := traceNativeWork("terminal.row_match")
	recycleNativeRows(cache, v, snap.RowsData[:rowCount])
	if cache.rowBgMode != desiredRowBgMode {
		cache.rowBgMode = desiredRowBgMode
		for y, row := range cache.rows {
			row.dirty = true
			cache.rows[y] = row
		}
	}
	if endMatch != nil {
		endMatch()
	}
	endRaster := traceNativeWork("terminal.raster")
	preparedRows, rasterRows, textRuns := 0, 0, 0
	// All row slots share a render target. Finish its updates before reading
	// any slot into the window, avoiding one Metal pass switch per row.
	startRow := cache.nextRow
	for offset := 0; offset < rowCount; offset++ {
		y := (startRow + offset) % rowCount
		row := snap.RowsData[y]
		rendered := cache.rows[y]
		if !rendered.dirty {
			continue
		}
		if !w.rasterDeadline.IsZero() && rasterRows > 0 && time.Now().After(w.rasterDeadline) {
			cache.nextRow = y
			w.rasterPending = true
			break
		}
		prepared, ok := v.cache[y]
		if !ok || prepared.hash != row.Hash {
			preparedRows++
			prepared = v.prepareRowInto(row, prepared)
			v.cache[y] = prepared
		}
		{
			rasterRows++
			target := rendered.image
			top := target.Bounds().Min.Y
			if desiredRowBgMode == nativeRowBgOpaque {
				target.Fill(v.Theme.Background)
			} else {
				target.Fill(color.RGBA{})
			}
			if desiredRowBgMode != nativeRowBgTextOnly {
				for _, bg := range prepared.backgrounds {
					nativeRect(target, image.Rect(bg.startColumn*cw, top, (bg.startColumn+bg.spanColumns)*cw, top+lh), bg.color)
				}
			}
			for _, run := range prepared.text {
				textRuns++
				bounds := image.Rect(run.startColumn*cw, top, (run.startColumn+run.spanColumns)*cw, top+lh).Intersect(target.Bounds())
				if bounds.Empty() || run.text == "" {
					continue
				}
				fg := run.style.fg
				if run.style.dim {
					fg.A = uint8(uint16(fg.A) * 2 / 3)
				}
				styleIndex := 0
				if run.style.bold {
					styleIndex++
				}
				if run.style.italic {
					styleIndex += 2
				}
				face := faceForStyle(styleIndex)
				glyphBounds := bounds
				if run.drawColumns > run.spanColumns {
					glyphBounds.Max.X = min(target.Bounds().Max.X, bounds.Min.X+run.drawColumns*cw)
				}
				if rects, block := terminalDrawingRects(run.text, bounds.Dx(), lh); block {
					for _, rect := range rects {
						nativeRect(target, rect.Add(bounds.Min), fg)
					}
				} else {
					if terminalEmoji(run.text) {
						w.fonts.requestEmoji(float64(w.dp(float64(cfg.Terminal.FontSize))))
					}
					drawTerminalGlyphCached(target, run.text, face, glyphBounds, cell, fg, &cache.asciiGlyphs[styleIndex])
				}
				if run.style.underline {
					underline := bounds
					if run.style.linkURI != "" {
						underline = glyphBounds
					}
					nativeRect(target, image.Rect(underline.Min.X, top+lh-2, underline.Max.X, top+lh-1), fg)
				}
				if run.style.strikethrough {
					nativeRect(target, image.Rect(bounds.Min.X, top+lh/2, bounds.Max.X, top+lh/2+1), fg)
				}
			}
			cache.rows[y] = nativeRowTexture{hash: row.Hash, image: target, painted: true}
		}
	}
	if endRaster != nil {
		endRaster()
	}
	countNativeWork("count.visible_rows", rowCount)
	countNativeWork("count.prepared_rows", preparedRows)
	countNativeWork("count.raster_rows", rasterRows)
	countNativeWork("count.text_runs", textRuns)
	endComposite := traceNativeWork("terminal.composite")
	if endComposite != nil {
		defer endComposite()
	}
	nativeRect(dst, r, v.Theme.Background)
	var visibleImages map[uint64]bool
	if len(snap.Images) > 0 || len(cache.images) > 0 {
		visibleImages = make(map[uint64]bool, len(snap.Images))
	}
	drawGraphic := func(graphic govt.TerminalImage) {
		visibleImages[graphic.ID] = true
		tex := cache.images[graphic.ID]
		if tex == nil && graphic.PixelWidth > 0 && graphic.PixelHeight > 0 && len(graphic.RGBA) == graphic.PixelWidth*graphic.PixelHeight*4 {
			tex = ebiten.NewImageWithOptions(image.Rect(0, 0, graphic.PixelWidth, graphic.PixelHeight), &ebiten.NewImageOptions{Unmanaged: true})
			tex.WritePixels(graphic.RGBA)
			cache.images[graphic.ID] = tex
		}
		if tex == nil {
			return
		}
		source := image.Rect(graphic.SourceX, graphic.SourceY, graphic.SourceX+graphic.SourceWidth, graphic.SourceY+graphic.SourceHeight).Intersect(tex.Bounds())
		if source.Empty() {
			source = tex.Bounds()
		}
		var op ebiten.DrawImageOptions
		destW, destH := graphic.Width*cw, graphic.Height*lh
		if source.Dx() != destW || source.Dy() != destH {
			op.Filter = ebiten.FilterLinear
		}
		op.GeoM.Translate(float64(-source.Min.X), float64(-source.Min.Y))
		op.GeoM.Scale(float64(destW)/float64(source.Dx()), float64(destH)/float64(source.Dy()))
		op.GeoM.Translate(float64(r.Min.X+graphic.Column*cw), float64(r.Min.Y+graphic.Row*lh))
		imageDst := dst
		if graphic.ClipWidth > 0 && graphic.ClipHeight > 0 {
			clip := image.Rect(r.Min.X+graphic.ClipColumn*cw, r.Min.Y+graphic.ClipRow*lh, r.Min.X+(graphic.ClipColumn+graphic.ClipWidth)*cw, r.Min.Y+(graphic.ClipRow+graphic.ClipHeight)*lh).Intersect(dst.Bounds())
			if clip.Empty() {
				return
			}
			imageDst = dst.SubImage(clip).(*ebiten.Image)
		}
		imageDst.DrawImage(tex.SubImage(source).(*ebiten.Image), &op)
	}
	if hasDeepUnderlay {
		for _, graphic := range snap.Images {
			if graphic.ZIndex < kittyBackgroundZIndexLimit {
				drawGraphic(graphic)
			}
		}
	}
	if hasMidUnderlay {
		for y := 0; y < rowCount; y++ {
			row := snap.RowsData[y]
			prepared, ok := v.cache[y]
			if !ok || prepared.hash != row.Hash {
				prepared = v.prepareRowInto(row, prepared)
				v.cache[y] = prepared
			}
			for _, bg := range prepared.backgrounds {
				nativeRect(dst, image.Rect(r.Min.X+bg.startColumn*cw, r.Min.Y+y*lh, r.Min.X+(bg.startColumn+bg.spanColumns)*cw, r.Min.Y+(y+1)*lh), bg.color)
			}
		}
		for _, graphic := range snap.Images {
			if graphic.ZIndex >= kittyBackgroundZIndexLimit && graphic.ZIndex < 0 {
				drawGraphic(graphic)
			}
		}
	}
	var rowOp ebiten.DrawImageOptions
	for y := 0; y < rowCount; y++ {
		rendered := cache.rows[y]
		if rendered.image == nil || (rendered.dirty && !rendered.painted) {
			continue
		}
		rowOp.GeoM.Reset()
		rowOp.GeoM.Translate(float64(r.Min.X), float64(r.Min.Y+y*lh))
		dst.DrawImage(rendered.image, &rowOp)
		if left, right, ok := selectionColumnsForSnapshot(snap, selection, y); ok {
			clr := v.Theme.Selection
			clr.A = 100
			nativeRect(dst, image.Rect(r.Min.X+left*cw, r.Min.Y+y*lh, r.Min.X+(right+1)*cw, r.Min.Y+(y+1)*lh), clr)
		}
	}
	for _, graphic := range snap.Images {
		if graphic.ZIndex >= 0 {
			drawGraphic(graphic)
		}
	}
	if len(cache.images) > 0 {
		for id, tex := range cache.images {
			if !visibleImages[id] {
				tex.Deallocate()
				delete(cache.images, id)
			}
		}
	}
	if terminalCursorVisible(snap) {
		x, y := r.Min.X+snap.CursorX*cw, r.Min.Y+snap.CursorY*lh
		glyph, columns, face := "", 1, faces[0]
		if snap.CursorY < len(snap.RowsData) && snap.CursorX < len(snap.RowsData[snap.CursorY].Cells) {
			cells, column := snap.RowsData[snap.CursorY].Cells, snap.CursorX
			if cells[column].Width == 0 && column > 0 && cells[column-1].Width == 2 {
				column--
				x -= cw
			}
			cursorCell := cells[column]
			glyph, columns = cursorCell.Text, v.glyphDrawColumns(cells, column)
			styleIndex := 0
			if cursorCell.Bold {
				styleIndex++
			}
			if cursorCell.Italic {
				styleIndex += 2
			}
			face = faceForStyle(styleIndex)
		}
		clr := v.Theme.InactiveCursor
		if focused {
			clr = v.Theme.Cursor
		}
		if !focused || !snap.CursorBlink || time.Now().UnixMilli()%1000 < 600 {
			cursorRect := image.Rect(x, y, x+columns*cw, y+lh)
			if !focused {
				vector.StrokeRect(dst, float32(x)+.5, float32(y)+.5, float32(columns*cw-1), float32(lh-1), 1, clr, false)
			} else if snap.CursorStyle == "underline" {
				nativeRect(dst, image.Rect(x, y+lh-w.dp(2), x+columns*cw, y+lh), clr)
			} else if snap.CursorStyle == "bar" {
				nativeRect(dst, image.Rect(x, y, x+w.dp(2), y+lh), clr)
			} else {
				nativeRect(dst, cursorRect, clr)
				if glyph != "" {
					if rects, drawing := terminalDrawingRects(glyph, columns*cw, lh); drawing {
						for _, rect := range rects {
							nativeRect(dst, rect.Add(image.Pt(x, y)).Intersect(cursorRect).Intersect(dst.Bounds()), v.Theme.CursorForeground)
						}
					} else {
						drawTerminalGlyph(dst, glyph, face, cursorRect, cell, v.Theme.CursorForeground)
					}
				}
			}
		}
		if focused && w.composition != "" && w.terminalAcceptsIME(c) {
			face := faces[0]
			width, _ := text.Measure(w.composition, face, 0)
			bounds := image.Rect(x, y, min(r.Max.X, x+int(width)+w.dp(4)), y+lh)
			nativeRect(dst, bounds, v.Theme.Background)
			op := &text.DrawOptions{}
			op.GeoM.Translate(float64(x), float64(y)+cell.baseline-face.Metrics().HAscent)
			op.ColorScale.ScaleWithColor(v.Theme.Foreground)
			text.Draw(dst, w.composition, face, op)
			nativeRect(dst, image.Rect(x, y+lh-1, bounds.Max.X, y+lh), v.Theme.Foreground)
		}
	}
}
