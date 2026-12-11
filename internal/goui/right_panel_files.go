package goui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
)

type paneContextMenu struct {
	pos         image.Point
	rect        image.Rectangle
	workspaceID uuid.UUID
	paneID      uuid.UUID
	hasDefault  bool
}

const (
	maxFileBrowserEntries = 400
	maxPreviewBytes       = 128 * 1024
)

type rightFileEntry struct {
	name  string
	path  string
	isDir bool
	size  int64
}

type rightFilesState struct {
	rootDir              string
	currentDir           string
	entries              []rightFileEntry
	scroll               int
	contentHeight        int
	listRect             image.Rectangle
	previewPath          string
	previewName          string
	previewContent       string
	previewBinary        bool
	previewMarkdown      bool
	previewScroll        int
	previewContentHeight int
	previewRect          image.Rectangle
}

func (w *EbitengineWindow) ensureRightFiles(cwd string) *rightFilesState {
	if w.rightFiles == nil {
		w.rightFiles = &rightFilesState{}
	}
	st := w.rightFiles
	if cwd != "" && st.rootDir != cwd {
		st.rootDir = cwd
		st.currentDir = cwd
		st.scroll = 0
		st.reloadEntries()
	} else if st.currentDir == "" && cwd != "" {
		st.currentDir = cwd
		st.reloadEntries()
	}
	return st
}

func (st *rightFilesState) reloadEntries() {
	if st.currentDir == "" {
		st.entries = nil
		return
	}
	dirEntries, err := os.ReadDir(st.currentDir)
	if err != nil {
		st.entries = nil
		return
	}
	var dirs, files []rightFileEntry
	for _, e := range dirEntries {
		name := e.Name()
		if name == ".git" || name == ".DS_Store" {
			continue
		}
		var sz int64
		if info, err := e.Info(); err == nil {
			sz = info.Size()
		}
		entry := rightFileEntry{
			name:  name,
			path:  filepath.Join(st.currentDir, name),
			isDir: e.IsDir(),
			size:  sz,
		}
		if entry.isDir {
			dirs = append(dirs, entry)
		} else {
			files = append(files, entry)
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].name) < strings.ToLower(dirs[j].name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].name) < strings.ToLower(files[j].name) })
	all := append(dirs, files...)
	if len(all) > maxFileBrowserEntries {
		all = all[:maxFileBrowserEntries]
	}
	st.entries = all
}

func (st *rightFilesState) openPreview(path string) {
	st.previewPath = path
	st.previewName = filepath.Base(path)
	st.previewScroll = 0
	st.previewBinary = false
	ext := strings.ToLower(filepath.Ext(path))
	st.previewMarkdown = ext == ".md" || ext == ".markdown"

	f, err := os.Open(path)
	if err != nil {
		st.previewContent = err.Error()
		return
	}
	defer f.Close()
	buf := make([]byte, maxPreviewBytes+1)
	n, _ := f.Read(buf)
	data := buf[:n]
	truncated := len(data) > maxPreviewBytes
	if truncated {
		data = data[:maxPreviewBytes]
	}
	if bytes.IndexByte(data, 0) >= 0 {
		st.previewBinary = true
		st.previewContent = ""
		return
	}
	text := string(data)
	if truncated {
		text += "\n\n… (truncated)"
	}
	st.previewContent = text
}

func formatCompactSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1fM", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1fK", float64(n)/1024)
	default:
		return fmt.Sprintf("%dB", n)
	}
}

func (w *EbitengineWindow) handleFileEntryClick(c *WorkspaceClient, target string) {
	if target == "__set_default_pane__" {
		c.mu.RLock()
		var wsID, paneID uuid.UUID
		if c.state.ActiveWorkspace != nil {
			wsID = *c.state.ActiveWorkspace
		}
		if c.state.FocusedPane != nil {
			paneID = *c.state.FocusedPane
		}
		c.mu.RUnlock()
		if wsID != uuid.Nil && paneID != uuid.Nil {
			w.applyWorkspaceDefaultFromPane(c, wsID, paneID)
		}
		return
	}
	ctx := w.chatContextFor(c)
	st := w.ensureRightFiles(ctx.cwd)
	if target == "__refresh__" {
		st.reloadEntries()
		return
	}
	info, err := os.Stat(target)
	if err != nil {
		return
	}
	if info.IsDir() {
		st.currentDir = target
		st.scroll = 0
		st.reloadEntries()
		return
	}
	st.openPreview(target)
	w.rightPanelTab = "preview"
}

func (w *EbitengineWindow) handleFileUpClick(c *WorkspaceClient) {
	ctx := w.chatContextFor(c)
	st := w.ensureRightFiles(ctx.cwd)
	if st.currentDir == "" || st.rootDir == "" {
		return
	}
	// Never allow navigating above the fixed workspace root directory.
	if filepath.Clean(st.currentDir) == filepath.Clean(st.rootDir) {
		return
	}
	parent := filepath.Dir(st.currentDir)
	if parent != "" && parent != st.currentDir {
		rel, err := filepath.Rel(st.rootDir, parent)
		if err != nil || strings.HasPrefix(rel, "..") {
			parent = st.rootDir
		}
		st.currentDir = parent
		st.scroll = 0
		st.reloadEntries()
	}
}

func (w *EbitengineWindow) resolvePaneCWD(c *WorkspaceClient, paneID uuid.UUID) string {
	if c == nil {
		return ""
	}
	// Prefer live OSC 7 WorkingDirectoryURI from the pane's terminal emulator.
	if pane, ok := w.view(c).panes[paneID]; ok && pane.term != nil {
		pane.term.mu.RLock()
		uri := pane.term.snapshot.WorkingDirectoryURI
		pane.term.mu.RUnlock()
		if u, err := url.Parse(uri); err == nil && u.Scheme == "file" && filepath.IsAbs(u.Path) {
			return filepath.Clean(u.Path)
		}
	}
	c.mu.RLock()
	state := c.state
	c.mu.RUnlock()
	if ws := activeWorkspace(state); ws != nil {
		if tab := activeTab(*ws); tab != nil {
			if cwd := findPaneCWDInPaneTree(c.cachedTabTree(state, *tab), paneID); cwd != "" {
				return filepath.Clean(cwd)
			}
		}
	}
	return ""
}

func (w *EbitengineWindow) tryOpenContextMenu(c *WorkspaceClient, p image.Point) bool {
	if c == nil || c.settings.visible || w.updateVisible {
		return false
	}
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	for i := len(c.hitRegions) - 1; i >= 0; i-- {
		h := c.hitRegions[i]
		if !p.In(h.Rect) {
			continue
		}
		if h.Kind == hitPane {
			pane, ok := w.view(c).panes[h.ID]
			if ok && pane.term != nil {
				pane.term.mu.RLock()
				mt := pane.term.snapshot.MouseTracking
				pane.term.mu.RUnlock()
				if mt != "" && mt != "none" && c.currentConfig().Features.MouseReporting && !ebiten.IsKeyPressed(ebiten.KeyShift) {
					return false
				}
			}
			c.mu.RLock()
			var wsID uuid.UUID
			if c.state.ActiveWorkspace != nil {
				wsID = *c.state.ActiveWorkspace
			}
			c.mu.RUnlock()
			if wsID == uuid.Nil {
				return false
			}
			w.chatMenu = nil
			w.contextMenu = &paneContextMenu{
				pos:         p,
				workspaceID: wsID,
				paneID:      h.ID,
				hasDefault:  c.WorkspaceDefaultCWD(wsID) != "",
			}
			w.invalidateOutput()
			return true
		}
		break
	}
	return false
}

func (w *EbitengineWindow) applyWorkspaceDefaultFromPane(c *WorkspaceClient, wsID, paneID uuid.UUID) {
	if c == nil || wsID == uuid.Nil || paneID == uuid.Nil {
		return
	}
	reported := w.resolvePaneCWD(c, paneID)
	applyDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		c.SetWorkspaceDefaultCWD(wsID, dir)
		if base := filepath.Base(dir); base != "" && base != "." && base != string(filepath.Separator) && c.session != nil {
			_ = c.session.DispatchAsync(map[string]any{
				"type":         "workspace.rename",
				"workspace_id": wsID,
				"title":        base,
			})
		}
		w.chatMu.Lock()
		if w.rightFiles != nil {
			w.rightFiles.rootDir = ""
			w.rightFiles.currentDir = ""
		}
		w.chatMu.Unlock()
		w.invalidateOutput()
	}
	if c.session == nil {
		applyDir(reported)
		return
	}
	go func() {
		cmd := map[string]any{"type": "pane.cwd", "pane_id": paneID}
		if reported != "" {
			cmd["cwd"] = reported
		}
		var resp struct {
			CWD string `json:"cwd"`
		}
		if err := c.session.Dispatch(cmd, &resp); err == nil && resp.CWD != "" {
			applyDir(resp.CWD)
			return
		}
		applyDir(reported)
	}()
}

func (w *EbitengineWindow) handleContextMenuAction(c *WorkspaceClient, action string) {
	menu := w.contextMenu
	w.contextMenu = nil
	if menu == nil || c == nil {
		return
	}
	switch action {
	case "set-default-cwd":
		w.applyWorkspaceDefaultFromPane(c, menu.workspaceID, menu.paneID)
	case "clear-default-cwd":
		c.SetWorkspaceDefaultCWD(menu.workspaceID, "")
		if w.rightFiles != nil {
			w.rightFiles.rootDir = ""
			w.rightFiles.currentDir = ""
		}
		w.invalidateOutput()
	}
}

func (w *EbitengineWindow) drawContextMenu(c *WorkspaceClient, dst *ebiten.Image) {
	menu := w.contextMenu
	if menu == nil {
		return
	}
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xececef)
	chrome := configColor(cfg.Theme.ChromeBackground, 0x141416)
	muted := mixColor(chrome, fg, .48)
	menuBg := mixColor(chrome, fg, .07)
	menuBorder := mixColor(chrome, fg, .18)

	type ctxItem struct {
		action string
		label  string
	}
	items := []ctxItem{
		{action: "set-default-cwd", label: c.tr("Set as workspace folder")},
	}
	if menu.hasDefault {
		items = append(items, ctxItem{
			action: "clear-default-cwd",
			label:  c.tr("Clear workspace folder"),
		})
	}

	rowH := w.dp(26)
	padY := w.dp(4)
	menuW := w.dp(176)
	menuH := len(items)*rowH + 2*padY
	x0 := menu.pos.X
	if x0+menuW > w.size.X-w.dp(8) {
		x0 = max(w.dp(8), w.size.X-w.dp(8)-menuW)
	}
	y0 := menu.pos.Y
	if y0+menuH > w.size.Y-w.dp(8) {
		y0 = max(w.dp(8), w.size.Y-w.dp(8)-menuH)
	}
	box := image.Rect(x0, y0, x0+menuW, y0+menuH)
	menu.rect = box
	w.round(dst, box, w.dp(7), menuBorder)
	w.round(dst, box.Inset(1), w.dp(6), menuBg)

	for i, it := range items {
		ry := box.Min.Y + padY + i*rowH
		row := image.Rect(box.Min.X+w.dp(4), ry, box.Max.X-w.dp(4), ry+rowH)
		if w.mouse.In(row) {
			w.round(dst, row, w.dp(5), mixColor(menuBg, fg, .10))
		}
		clr := fg
		if it.action == "clear-default-cwd" {
			clr = muted
		}
		w.sidebarLabel(dst, c, image.Rect(row.Min.X+w.dp(8), row.Min.Y, row.Max.X-w.dp(8), row.Max.Y), it.label, 10.5, clr, false, "left")
		w.hit(c, row, hitContextMenuAction, uuid.Nil, it.action)
	}
}

func (w *EbitengineWindow) drawRightFilesTab(c *WorkspaceClient, dst *ebiten.Image, body image.Rectangle, panelBg, fg, muted, subtle, borderClr, accent color.NRGBA) {
	c.mu.RLock()
	var wsID, focusedPane uuid.UUID
	if c.state.ActiveWorkspace != nil {
		wsID = *c.state.ActiveWorkspace
	}
	if c.state.FocusedPane != nil {
		focusedPane = *c.state.FocusedPane
	}
	c.mu.RUnlock()

	wsDefaultDir := c.WorkspaceDefaultCWD(wsID)
	if wsDefaultDir == "" {
		w.chatListRect = body
		pad := w.dp(14)
		midY := body.Min.Y + body.Dy()/2
		w.centeredLabel(dst, c, image.Rect(body.Min.X+pad, midY-w.dp(46), body.Max.X-pad, midY-w.dp(24)), c.tr("No workspace folder set"), 12.5, fg, true)
		w.centeredLabel(dst, c, image.Rect(body.Min.X+pad, midY-w.dp(20), body.Max.X-pad, midY), c.tr("Right-click a terminal pane to set its folder as default."), 10, subtle, false)
		if focusedPane != uuid.Nil {
			btnLabel := c.tr("Set as workspace folder")
			btnW := min(body.Dx()-2*pad, max(w.dp(140), w.measureUIText(c.currentConfig().UI.UIFontFamily, 10.5, true, btnLabel)+w.dp(24)))
			btnH := w.dp(28)
			bx0 := body.Min.X + (body.Dx()-btnW)/2
			by0 := midY + w.dp(12)
			btnRect := image.Rect(bx0, by0, bx0+btnW, by0+btnH)
			w.round(dst, btnRect, w.dp(6), accent)
			w.centeredLabel(dst, c, btnRect, btnLabel, 10.5, panelBg, true)
			w.hit(c, btnRect, hitFileEntry, uuid.Nil, "__set_default_pane__")
		}
		return
	}

	st := w.ensureRightFiles(wsDefaultDir)

	// Sub-header: [..] [dir path] [Refresh]
	subH := w.dp(30)
	subBar := image.Rect(body.Min.X, body.Min.Y, body.Max.X, body.Min.Y+subH)
	nativeRect(dst, image.Rect(subBar.Min.X, subBar.Max.Y-1, subBar.Max.X, subBar.Max.Y), borderClr)
	pad := w.dp(10)
	btnH := w.dp(20)
	btnY := subBar.Min.Y + (subH-btnH)/2

	atRoot := st.rootDir != "" && filepath.Clean(st.currentDir) == filepath.Clean(st.rootDir)
	upBtn := image.Rect(subBar.Min.X+pad, btnY, subBar.Min.X+pad+w.dp(26), btnY+btnH)
	if !atRoot && w.mouse.In(upBtn) {
		w.round(dst, upBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	upClr := muted
	if atRoot {
		upClr = mixColor(panelBg, fg, .20)
	}
	w.centeredLabel(dst, c, upBtn, "..", 10.5, upClr, !atRoot)
	if !atRoot {
		w.hit(c, upBtn, hitFileUp, uuid.Nil, "up")
	}

	refBtn := image.Rect(subBar.Max.X-pad-w.dp(46), btnY, subBar.Max.X-pad, btnY+btnH)
	if w.mouse.In(refBtn) {
		w.round(dst, refBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	w.centeredLabel(dst, c, refBtn, c.tr("Refresh"), 10, muted, false)
	w.hit(c, refBtn, hitFileEntry, uuid.Nil, "__refresh__")

	dirDisplay := filepath.Base(st.currentDir)
	if rel, err := filepath.Rel(st.rootDir, st.currentDir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		dirDisplay = filepath.Base(st.rootDir) + "/" + rel
	}
	w.sidebarLabel(dst, c, image.Rect(upBtn.Max.X+w.dp(6), subBar.Min.Y, max(upBtn.Max.X+w.dp(6), refBtn.Min.X-w.dp(6)), subBar.Max.Y), dirDisplay, 10.5, fg, false, "left")

	listRect := image.Rect(body.Min.X, subBar.Max.Y, body.Max.X, body.Max.Y)
	st.listRect = listRect
	w.chatListRect = listRect
	if listRect.Empty() {
		return
	}
	var listImg *ebiten.Image
	if dst != nil {
		listImg = dst.SubImage(listRect.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	if len(st.entries) == 0 {
		w.centeredLabel(listImg, c, listRect, c.tr("Empty directory"), 11, subtle, false)
		return
	}
	rowH := w.dp(26)
	totalH := len(st.entries)*rowH + w.dp(12)
	st.contentHeight = totalH
	maxScroll := max(0, totalH-listRect.Dy())
	st.scroll = min(max(0, st.scroll), maxScroll)

	y := listRect.Min.Y + w.dp(6) - st.scroll
	hitStart := len(c.hitRegions)
	for _, ent := range st.entries {
		row := image.Rect(listRect.Min.X+w.dp(6), y, listRect.Max.X-w.dp(6), y+rowH)
		if row.Max.Y >= listRect.Min.Y && row.Min.Y <= listRect.Max.Y {
			if st.previewPath == ent.path {
				w.round(listImg, row, w.dp(6), mixColor(panelBg, fg, .10))
			} else if w.mouse.In(row) && row.Overlaps(listRect) {
				w.round(listImg, row, w.dp(6), mixColor(panelBg, fg, .05))
			}
			icon, iconClr := "·", subtle
			label := ent.name
			if ent.isDir {
				icon, iconClr = "▸", accent
				label += "/"
			}
			w.centeredLabel(listImg, c, image.Rect(row.Min.X+w.dp(4), row.Min.Y, row.Min.X+w.dp(18), row.Max.Y), icon, 10, iconClr, false)
			nameMaxX := row.Max.X - w.dp(8)
			if !ent.isDir {
				szW := w.dp(42)
				w.sidebarLabel(listImg, c, image.Rect(row.Max.X-w.dp(6)-szW, row.Min.Y, row.Max.X-w.dp(6), row.Max.Y), formatCompactSize(ent.size), 9.5, subtle, false, "right")
				nameMaxX = row.Max.X - w.dp(10) - szW
			}
			w.sidebarLabel(listImg, c, image.Rect(row.Min.X+w.dp(20), row.Min.Y, max(row.Min.X+w.dp(20), nameMaxX), row.Max.Y), label, 11, fg, ent.isDir, "left")
			w.hit(c, row, hitFileEntry, uuid.Nil, ent.path)
		}
		y += rowH
	}
	for i := hitStart; i < len(c.hitRegions); i++ {
		c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(listRect)
	}
}

func (w *EbitengineWindow) drawRightPreviewTab(c *WorkspaceClient, dst *ebiten.Image, body image.Rectangle, panelBg, fg, muted, subtle, borderClr, accent color.NRGBA) {
	ctx := w.chatContextFor(c)
	st := w.ensureRightFiles(ctx.cwd)

	// Sub-header: [← Files] [filename]
	subH := w.dp(30)
	subBar := image.Rect(body.Min.X, body.Min.Y, body.Max.X, body.Min.Y+subH)
	nativeRect(dst, image.Rect(subBar.Min.X, subBar.Max.Y-1, subBar.Max.X, subBar.Max.Y), borderClr)
	pad := w.dp(10)
	btnH := w.dp(20)
	btnY := subBar.Min.Y + (subH-btnH)/2

	backBtn := image.Rect(subBar.Min.X+pad, btnY, subBar.Min.X+pad+w.dp(54), btnY+btnH)
	if w.mouse.In(backBtn) {
		w.round(dst, backBtn, w.dp(5), mixColor(panelBg, fg, .08))
	}
	w.centeredLabel(dst, c, backBtn, "← "+c.tr("Files"), 10, muted, false)
	w.hit(c, backBtn, hitPreviewBack, uuid.Nil, "back")

	title := st.previewName
	if title == "" {
		title = c.tr("Preview")
	}
	w.sidebarLabel(dst, c, image.Rect(backBtn.Max.X+w.dp(8), subBar.Min.Y, subBar.Max.X-pad, subBar.Max.Y), title, 10.5, fg, true, "left")

	viewRect := image.Rect(body.Min.X, subBar.Max.Y, body.Max.X, body.Max.Y)
	st.previewRect = viewRect
	w.chatListRect = viewRect
	if viewRect.Empty() {
		return
	}
	var viewImg *ebiten.Image
	if dst != nil {
		viewImg = dst.SubImage(viewRect.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	if st.previewPath == "" {
		w.centeredLabel(viewImg, c, viewRect.Inset(pad), c.tr("Select a file in Files to preview it here."), 11, subtle, false)
		return
	}
	if st.previewBinary {
		w.centeredLabel(viewImg, c, viewRect.Inset(pad), c.tr("Binary file cannot be previewed"), 11, subtle, false)
		return
	}

	cfg := c.currentConfig()
	if st.previewMarkdown {
		mdStyle := mdRenderStyle{
			uiFamily:   cfg.UI.UIFontFamily,
			monoFamily: cfg.Terminal.FontFamily,
			baseSize:   11.5,
			bodyClr:    mixColor(fg, panelBg, .06),
			boldClr:    fg,
			mutedClr:   muted,
			codeFg:     mixColor(fg, accent, .28),
			codeBg:     mixColor(panelBg, fg, .08),
			codeBorder: mixColor(panelBg, fg, .15),
			accentClr:  accent,
		}
		blocks, mdH := w.layoutMarkdown(st.previewContent, mdStyle, max(w.dp(60), viewRect.Dx()-2*pad))
		st.previewContentHeight = mdH + 2*pad
		maxScroll := max(0, st.previewContentHeight-viewRect.Dy())
		st.previewScroll = min(max(0, st.previewScroll), maxScroll)
		w.drawMarkdownBlocks(viewImg, c, blocks, mdStyle, viewRect.Min.X+pad, viewRect.Max.X-pad, viewRect.Min.Y+pad-st.previewScroll)
		return
	}

	// Plain text / source code preview with monospace font & line numbers.
	var monoFace text.Face
	lineH := w.dp(16)
	if w.fonts != nil {
		fam := cfg.Terminal.FontFamily
		if fam == "" {
			fam = cfg.UI.UIFontFamily
		}
		monoFace = w.fonts.face(fam, float64(w.dp(10.5)), true, false, false)
		lineH = max(w.dp(15), int(monoFace.Metrics().HAscent+monoFace.Metrics().HDescent)+w.dp(3))
	}
	rawLines := strings.Split(strings.ReplaceAll(st.previewContent, "\r\n", "\n"), "\n")
	st.previewContentHeight = len(rawLines)*lineH + 2*pad
	maxScroll := max(0, st.previewContentHeight-viewRect.Dy())
	st.previewScroll = min(max(0, st.previewScroll), maxScroll)

	gutterW := w.dp(34)
	y := viewRect.Min.Y + pad - st.previewScroll
	codeClr := mixColor(fg, panelBg, .08)
	for i, ln := range rawLines {
		if y+lineH >= viewRect.Min.Y && y <= viewRect.Max.Y {
			w.sidebarLabel(viewImg, c, image.Rect(viewRect.Min.X+w.dp(4), y, viewRect.Min.X+gutterW, y+lineH), fmt.Sprint(i+1), 9.5, subtle, false, "right")
			if monoFace != nil && viewImg != nil && ln != "" {
				op := &text.DrawOptions{}
				op.GeoM.Translate(float64(viewRect.Min.X+gutterW+w.dp(8)), float64(y))
				op.ColorScale.ScaleWithColor(codeClr)
				text.Draw(viewImg, ln, monoFace, op)
			}
		}
		y += lineH
	}
}
