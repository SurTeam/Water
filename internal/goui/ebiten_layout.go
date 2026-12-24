package goui

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"reflect"
	"strings"
	"time"

	"gioui.org/unit"
	"gioui.org/widget"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

func nativeRect(dst *ebiten.Image, r image.Rectangle, c color.NRGBA) {
	if dst != nil && !r.Empty() {
		vector.FillRect(dst, float32(r.Min.X), float32(r.Min.Y), float32(r.Dx()), float32(r.Dy()), c, false)
	}
}

func (w *EbitengineWindow) round(dst *ebiten.Image, r image.Rectangle, radius int, c color.NRGBA) {
	if dst == nil || r.Empty() {
		return
	}
	radius = min(radius, min(r.Dx(), r.Dy())/2)
	if radius <= 0 {
		nativeRect(dst, r, c)
		return
	}
	// Rounded panes used a large rasterized vector-path atlas. Compute edge
	// alpha in the shader instead, so pane/window size cannot grow that atlas.
	op := &ebiten.DrawRectShaderOptions{Uniforms: map[string]any{
		"Origin": []float32{float32(r.Min.X), float32(r.Min.Y)},
		"Size":   []float32{float32(r.Dx()), float32(r.Dy())}, "Radius": float32(radius)}}
	op.GeoM.Translate(float64(r.Min.X), float64(r.Min.Y))
	op.ColorScale.ScaleWithColor(c)
	dst.DrawRectShader(r.Dx(), r.Dy(), w.roundedShader(), op)
}

// roundBordered draws a rounded border and concentric inner fill so Retina/HiDPI
// corners never pinch or clip the highlight stroke.
func (w *EbitengineWindow) roundBordered(dst *ebiten.Image, r image.Rectangle, radius, borderW int, borderClr, fillClr color.NRGBA) {
	if borderW <= 0 {
		w.round(dst, r, radius, fillClr)
		return
	}
	w.round(dst, r, radius, borderClr)
	w.round(dst, r.Inset(borderW), max(0, radius-borderW), fillClr)
}

var sharedWhitePixel *ebiten.Image

func nativeWhitePixel() *ebiten.Image {
	if sharedWhitePixel == nil {
		sharedWhitePixel = ebiten.NewImage(3, 3)
		sharedWhitePixel.Fill(color.White)
	}
	return sharedWhitePixel
}

func drawScrollTriangle(dst *ebiten.Image, center image.Point, size int, dir string, clr color.NRGBA) {
	if dst == nil || size <= 0 || clr.A == 0 {
		return
	}
	cx, cy := float32(center.X), float32(center.Y)
	half := float32(size) / 2
	var path vector.Path
	switch dir {
	case "up":
		path.MoveTo(cx, cy-half*0.7)
		path.LineTo(cx+half, cy+half*0.7)
		path.LineTo(cx-half, cy+half*0.7)
	case "down":
		path.MoveTo(cx-half, cy-half*0.7)
		path.LineTo(cx+half, cy-half*0.7)
		path.LineTo(cx, cy+half*0.7)
	case "left":
		path.MoveTo(cx-half*0.7, cy)
		path.LineTo(cx+half*0.7, cy-half)
		path.LineTo(cx+half*0.7, cy+half)
	case "right":
		path.MoveTo(cx+half*0.7, cy)
		path.LineTo(cx-half*0.7, cy-half)
		path.LineTo(cx-half*0.7, cy+half)
	default:
		return
	}
	path.Close()
	vs, is := path.AppendVerticesAndIndicesForFilling(nil, nil)
	r := float32(clr.R) / 255
	g := float32(clr.G) / 255
	b := float32(clr.B) / 255
	a := float32(clr.A) / 255
	for i := range vs {
		vs[i].SrcX = 1
		vs[i].SrcY = 1
		vs[i].ColorR = r * a
		vs[i].ColorG = g * a
		vs[i].ColorB = b * a
		vs[i].ColorA = a
	}
	op := &ebiten.DrawTrianglesOptions{AntiAlias: true}
	dst.DrawTriangles(vs, is, nativeWhitePixel(), op)
}

func (w *EbitengineWindow) label(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, value string, size float64, clr color.NRGBA, bold bool) {
	w.alignedLabel(dst, c, r, value, size, clr, bold, false)
}

func (w *EbitengineWindow) centeredLabel(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, value string, size float64, clr color.NRGBA, bold bool) {
	w.alignedLabel(dst, c, r, value, size, clr, bold, true)
}

func (w *EbitengineWindow) alignedLabel(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, value string, size float64, clr color.NRGBA, bold, centered bool) {
	if dst == nil || r.Empty() || value == "" {
		return
	}
	face := w.fonts.face(c.currentConfig().UI.UIFontFamily, float64(w.dp(size)), false, bold, false)
	if tw, _ := text.Measure(value, face, 0); tw > float64(r.Dx()) {
		runes := []rune(value)
		for len(runes) > 0 {
			runes = runes[:len(runes)-1]
			if tw, _ := text.Measure(string(runes)+"…", face, 0); tw <= float64(r.Dx()) {
				value = string(runes) + "…"
				break
			}
		}
	}
	op := &text.DrawOptions{}
	x, y := float64(r.Min.X), float64(r.Min.Y)
	if centered {
		width, _ := text.Measure(value, face, 0)
		metrics := face.Metrics()
		x += (float64(r.Dx()) - width) / 2
		y += (float64(r.Dy()) - metrics.HAscent - metrics.HDescent) / 2
	}
	op.GeoM.Translate(x, y)
	op.ColorScale.ScaleWithColor(clr)
	text.Draw(dst.SubImage(r.Intersect(dst.Bounds())).(*ebiten.Image), value, face, op)
}
func (w *EbitengineWindow) hit(c *WorkspaceClient, r image.Rectangle, kind automationHitKind, id uuid.UUID, label string) {
	if !r.Empty() {
		c.hitRegions = append(c.hitRegions, automationHit{Rect: r, Kind: kind, ID: id, Label: label})
	}
}
func (w *EbitengineWindow) button(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, title string, kind automationHitKind, id uuid.UUID, selected bool) {
	w.buttonWithFontSize(dst, c, r, title, kind, id, selected, c.currentConfig().UI.UIFontSize)
}

func (w *EbitengineWindow) buttonWithFontSize(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, title string, kind automationHitKind, id uuid.UUID, selected bool, fontSize float32) {
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	if selected {
		w.round(dst, r, w.dp(7), configColor(cfg.Theme.SidebarWorkspaceActiveBackground, 0x353539))
	} else if kind == hitSettingsControl {
		border := mixColor(configColor(cfg.Theme.ChromeBackground, 0x171b20), fg, .28)
		w.round(dst, r, w.dp(5), border)
		fill := configColor(cfg.Theme.ChromeBackground, 0x171b20)
		if w.mouse.In(r) {
			fill = mixColor(fill, fg, .08)
		}
		w.round(dst, r.Inset(max(1, w.dp(1))), w.dp(4), fill)
	} else if w.mouse.In(r) && !c.settings.visible {
		w.round(dst, r, w.dp(6), mixColor(configColor(cfg.Theme.ChromeBackground, 0x171b20), fg, .06))
	}
	textRect := image.Rect(r.Min.X+w.dp(4), r.Min.Y, r.Max.X-w.dp(4), r.Max.Y)
	w.centeredLabel(dst, c, textRect, c.tr(title), float64(fontSize), fg, selected)
	w.hit(c, r, kind, id, "")
}

func (w *EbitengineWindow) settingsPrimaryButton(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, title string) {
	cfg := c.currentConfig()
	w.round(dst, r, w.dp(5), configColor(cfg.Theme.Accent, 0x72d6ab))
	w.centeredLabel(dst, c, r.Inset(w.dp(4)), c.tr(title), 11, configColor(cfg.Theme.AccentForeground, 0x111714), true)
	w.hit(c, r, hitSettingsControl, uuid.Nil, "")
}

func (w *EbitengineWindow) layout(c *WorkspaceClient, dst *ebiten.Image) {
	c.layoutMu.Lock()
	defer c.layoutMu.Unlock()
	defer w.publishDragTargets(c)
	defer w.noteVisibleTerminals(c)
	w.overlayBounds = image.Rectangle{}
	c.pollSettingsSave()
	c.pollAgentSettings()
	c.mu.RLock()
	state, connectionError := c.state, c.connectionError
	c.mu.RUnlock()
	cfg := c.currentConfig()
	v := w.view(c)
	c.frameSize = w.size
	c.frameMetric = unit.Metric{PxPerDp: float32(w.scale), PxPerSp: float32(w.scale)}
	c.frameStateRevision = state.StateRevision
	c.frameActiveWorkspace = uuid.Nil
	c.frameFocusedPane = uuid.Nil
	c.frameActiveTerminal = uuid.Nil
	if state.ActiveWorkspace != nil {
		c.frameActiveWorkspace = *state.ActiveWorkspace
	}
	if state.FocusedPane != nil {
		c.frameFocusedPane = *state.FocusedPane
	}
	if id, ok := activeTerminalIDFromState(state); ok {
		c.frameActiveTerminal = id
	}
	c.hitRegions = c.hitRegions[:0]
	v.panes = map[uuid.UUID]nativePane{}
	v.splits = map[string]nativeSplit{}
	chrome, sidebar, fg := configColor(cfg.Theme.ChromeBackground, 0x141416), configColor(cfg.Theme.SidebarBackground, 0x19191b), configColor(cfg.Theme.UIForeground, 0xececef)
	muted := mixColor(chrome, fg, .48)
	line := mixColor(chrome, fg, .09)
	if dst != nil {
		dst.Fill(chrome)
	}
	titleHeight := w.titleHeight(c)
	baseHeight := w.dp(float64(titlebarBaseHeight(cfg.UI)))
	if v.lastUI != cfg.UI {
		if v.lastUI.SidebarVisible != cfg.UI.SidebarVisible {
			c.sidebarHidden = !cfg.UI.SidebarVisible
		}
		if v.lastUI.SidebarWidth != cfg.UI.SidebarWidth {
			v.sidebarWidth = cfg.UI.SidebarWidth
			w.sidebarWidthOverride = 0
		}
		v.lastUI = cfg.UI
	}
	if w.sidebarWidthOverride > 0 {
		v.sidebarWidth = w.sidebarWidthOverride
	}
	sideWidth := w.dp(float64(v.sidebarWidth))
	if c.sidebarHidden {
		sideWidth = 0
	}
	// Reserve two actual cells rather than a fixed pixel width. A fixed 300-dp
	// minimum silently enlarged small configured startup grids by shrinking the sidebar.
	cell := measureNativeCell(w.terminalFaces(c), w.dp(float64(cfg.Terminal.LineHeight)))
	minimumContent := 2*cell.width + 2*w.dp(float64(cfg.UI.PanePadding)) + w.dp(float64(cfg.UI.SidebarResizeHandleWidth))
	sideWidth = min(sideWidth, max(0, w.size.X-minimumContent))

	// Right-side Chat Panel width (clamped so terminal always keeps minimumContent).
	chatWidth := 0
	if w.isChatVisible() {
		desired := w.dp(float64(w.currentChatWidth()))
		maxAvail := w.size.X - sideWidth - minimumContent - w.dp(float64(cfg.UI.WindowPadding))
		if maxAvail >= w.dp(float64(minChatPanelWidth)) {
			chatWidth = min(desired, maxAvail)
		}
	} else {
		w.chatFocused = false
		w.chatMenu = nil
	}
	mainRight := w.size.X - chatWidth

	// The undecorated window's titlebar is entirely ours, including controls.
	titlebar := image.Rect(0, 0, mainRight, titleHeight)
	nativeRect(dst, titlebar, chrome)
	if sideWidth > 0 {
		// Seamlessly extend the sidebar surface into the top-left behind the traffic lights.
		nativeRect(dst, image.Rect(0, 0, sideWidth, titleHeight), sidebar)
		nativeRect(dst, image.Rect(sideWidth-1, 0, sideWidth, titleHeight), mixColor(sidebar, fg, .10))
	}
	controlsEnd := w.dp(float64(cfg.UI.TitlebarPadding)*2 + 33 + float64(cfg.UI.TitlebarGap)*2)
	w.hit(c, image.Rect(controlsEnd, 0, mainRight, titleHeight), hitTitlebar, uuid.Nil, "")
	for i, item := range []struct {
		kind  automationHitKind
		clr   color.NRGBA
		glyph string
	}{{hitWindowClose, configColor("#ef766f", 0), "×"}, {hitWindowMinimize, configColor("#e3bb63", 0), "−"}, {hitWindowMaximize, configColor("#79bf93", 0), "+"}} {
		cx := w.dp(float64(cfg.UI.TitlebarPadding) + 5.5 + float64(i)*(11+float64(cfg.UI.TitlebarGap)))
		cy := baseHeight / 2
		r := image.Rect(cx-w.dp(10), 0, cx+w.dp(10), baseHeight)
		if !w.isFocused() {
			item.clr = mixColor(chrome, fg, .25)
		}
		if dst != nil {
			vector.FillCircle(dst, float32(cx), float32(cy), float32(min(w.dp(5.5), max(1, cy-1))), item.clr, true)
		}
		if w.isFocused() && w.mouse.In(r) {
			w.centeredLabel(dst, c, r, item.glyph, 11, configColor("#272b2d", 0), false)
		}
		w.hit(c, r, item.kind, uuid.Nil, "")
	}
	// Sidebar collapse/expand toggle icon button in the top bar.
	btnS := w.dp(22)
	btnTop := (baseHeight - btnS) / 2
	sideToggleRect := image.Rect(controlsEnd+w.dp(4), btnTop, controlsEnd+w.dp(4)+btnS, btnTop+btnS)
	if sideWidth > 0 {
		sideToggleRect = image.Rect(max(controlsEnd+w.dp(2), sideWidth-w.dp(30)), btnTop, sideWidth-w.dp(8), btnTop+btnS)
	}
	if w.mouse.In(sideToggleRect) {
		w.round(dst, sideToggleRect, w.dp(5), mixColor(sidebar, fg, .08))
	}
	w.drawSidebarToggleGlyph(dst, sideToggleRect, muted, sideWidth > 0)
	w.hit(c, sideToggleRect, hitSidebarToggle, uuid.Nil, "sidebar-toggle")

	workspace := activeWorkspace(state)
	if sideWidth > 0 {
		titleLabelMaxX := sideToggleRect.Min.X - w.dp(4)
		if titleLabelMaxX > controlsEnd+w.dp(24) {
			w.centeredLabel(dst, c, image.Rect(controlsEnd, 0, titleLabelMaxX, baseHeight), w.windowTitle(), float64(min(11, cfg.UI.TitlebarHeight-2)), muted, true)
		}
		w.drawSidebar(c, dst, image.Rect(0, titleHeight, sideWidth, w.size.Y), sidebar)
		handle := w.dp(float64(cfg.UI.SidebarResizeHandleWidth))
		edge := sideWidth - handle/2
		w.hit(c, image.Rect(edge, titleHeight, edge+handle, w.size.Y), hitSidebarResize, uuid.Nil, "sidebar-resize")
	} else {
		v.sidebarRect = image.Rectangle{}
	}

	// Chat panel toggle button on the far right of the main titlebar.
	chatToggleBtn := image.Rect(mainRight-w.dp(32), btnTop, mainRight-w.dp(8), btnTop+btnS)
	if chatWidth > 0 {
		w.round(dst, chatToggleBtn, w.dp(5), mixColor(chrome, fg, .10))
	} else if w.mouse.In(chatToggleBtn) {
		w.round(dst, chatToggleBtn, w.dp(5), mixColor(chrome, fg, .07))
	}
	chatGlyphClr := muted
	if chatWidth > 0 {
		chatGlyphClr = fg
	}
	w.drawChatToggleGlyph(dst, chatToggleBtn, chatGlyphClr, chatWidth > 0)
	w.hit(c, chatToggleBtn, hitChatToggle, uuid.Nil, "chat-toggle")

	if workspace != nil {
		activeAgentSess := w.activeAgentTabSession(c)
		pad := w.dp(float64(cfg.UI.WindowPadding))
		left := pad
		if sideWidth > 0 {
			left = sideWidth - pad + w.dp(float64(cfg.UI.SidebarResizeHandleWidth))
		}
		rightPad := pad
		if chatWidth > 0 {
			rightPad = max(w.dp(4), pad/2)
		}
		contentRect := image.Rect(left, titleHeight+pad, max(left+1, mainRight-rightPad), w.size.Y-pad)
		if activeAgentSess != nil {
			w.layoutAgentTerminalPane(c, dst, activeAgentSess, contentRect)
		} else if tab := activeTab(*workspace); tab != nil {
			if root := c.cachedTabTree(state, *tab); root != nil {
				w.layoutNativePane(c, dst, root, *tab, contentRect, nil)
			}
		}
		x := w.dp(float64(cfg.UI.WindowPadding))
		if sideWidth > 0 {
			x = sideWidth - w.dp(float64(cfg.UI.WindowPadding)) + w.dp(float64(cfg.UI.SidebarResizeHandleWidth))
		} else {
			x = max(x, sideToggleRect.Max.X+w.dp(8))
		}
		x = max(x, controlsEnd)
		available := max(0, chatToggleBtn.Min.X-x-w.dp(float64(26+cfg.UI.TabGap+6)))
		if v.tabTitleRevision != state.StateRevision || v.tabTitles == nil {
			v.tabTitles = map[uuid.UUID]string{}
			for _, ws := range state.Workspaces {
				for _, item := range ws.Tabs {
					v.tabTitles[item.ID] = tabCommandTitle(item)
				}
			}
			v.tabTitleRevision = state.StateRevision
		}
		measureKey := tabMeasureKey{
			fontFamily:     cfg.UI.UIFontFamily,
			fontSize:       cfg.UI.TabFontSize,
			scale:          w.scale,
			fontGeneration: w.fonts.generation.Load(),
		}
		if v.tabMeasureKey != measureKey || v.tabTextWidths == nil || len(v.tabTextWidths) > 256 {
			v.tabMeasureKey = measureKey
			v.tabTextWidths = map[string]int{}
		}
		agentTabs := w.visibleAgentTabs(workspace.ID)
		totalTabs := len(workspace.Tabs) + len(agentTabs)
		tabWidths := make([]int, totalTabs)
		tabOffsets := make([]int, totalTabs+1)
		measureTabText := func(title string) int {
			textWidth, ok := v.tabTextWidths[title]
			if !ok {
				// Measure both weights so selecting a tab cannot move its neighbors.
				width := 0.0
				space := 0.0
				for _, bold := range []bool{false, true} {
					face := w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(float64(cfg.UI.TabFontSize))), false, bold, false)
					tw, _ := text.Measure(title, face, 0)
					sw, _ := text.Measure(" ", face, 0)
					width, space = max(width, tw), max(space, sw)
				}
				textWidth = int(math.Ceil(width + 2*space))
				v.tabTextWidths[title] = textWidth
			}
			return textWidth
		}
		for i, tab := range workspace.Tabs {
			title := boundedTabTitle(v.tabTitles[tab.ID], cfg.UI.TabMaxTitleLength)
			textWidth := measureTabText(title)
			tabWidths[i] = min(max(1, available), textWidth+2*w.dp(float64(cfg.UI.TabPadding)))
			tabOffsets[i+1] = tabOffsets[i] + tabWidths[i] + w.dp(float64(cfg.UI.TabGap))
		}
		closeBtnW := w.dp(16)
		for j, sess := range agentTabs {
			idx := len(workspace.Tabs) + j
			title := ">_ " + boundedTabTitle(sess.tabTitle(), cfg.UI.TabMaxTitleLength)
			textWidth := measureTabText(title)
			tabWidths[idx] = min(max(1, available), textWidth+2*w.dp(float64(cfg.UI.TabPadding))+closeBtnW)
			tabOffsets[idx+1] = tabOffsets[idx] + tabWidths[idx] + w.dp(float64(cfg.UI.TabGap))
		}
		tabHeight := min(baseHeight, w.dp(float64(cfg.UI.TabHeight)))
		tabTop := (baseHeight - tabHeight) / 2
		v.tabRect = image.Rect(x, 0, x+available, titleHeight)
		maxScroll := max(0, tabOffsets[totalTabs]-available)
		v.tabMaxScroll = maxScroll
		if activeAgentSess != nil {
			for j, sess := range agentTabs {
				if sess.id == activeAgentSess.id {
					idx := len(workspace.Tabs) + j
					v.tabScroll = max(tabOffsets[idx]+tabWidths[idx]-available, min(v.tabScroll, tabOffsets[idx]))
					break
				}
			}
		} else if workspace.ActiveTab != nil && v.lastActiveTab != *workspace.ActiveTab {
			for i, tab := range workspace.Tabs {
				if tab.ID == *workspace.ActiveTab {
					v.tabScroll = max(tabOffsets[i]+tabWidths[i]-available, min(v.tabScroll, tabOffsets[i]))
					break
				}
			}
			v.lastActiveTab = *workspace.ActiveTab
		}
		v.tabScroll = min(max(0, v.tabScroll), maxScroll)
		hasLeftOverflow := v.tabScroll > 0
		hasRightOverflow := v.tabScroll < maxScroll
		v.tabOverflowLeft = hasLeftOverflow
		v.tabOverflowRight = hasRightOverflow
		arrowW := w.dp(18)
		tabMinX := x
		tabMaxX := x + available
		if hasLeftOverflow && available > 2*arrowW {
			tabMinX += arrowW + w.dp(2)
		}
		if hasRightOverflow && available > 2*arrowW {
			tabMaxX -= arrowW + w.dp(2)
		}
		tabViewport := image.Rect(tabMinX, 0, max(tabMinX, tabMaxX), titleHeight)
		var tabImg *ebiten.Image
		if dst != nil && !tabViewport.Empty() {
			tabImg = dst.SubImage(tabViewport.Intersect(dst.Bounds())).(*ebiten.Image)
		}
		for i, tab := range workspace.Tabs {
			r := image.Rect(x+tabOffsets[i]-v.tabScroll, tabTop, x+tabOffsets[i]+tabWidths[i]-v.tabScroll, tabTop+tabHeight)
			if r.Max.X <= tabMinX || r.Min.X >= tabMaxX {
				continue
			}
			selected := activeAgentSess == nil && workspace.ActiveTab != nil && tab.ID == *workspace.ActiveTab
			if selected {
				w.round(tabImg, r.Add(image.Pt(0, w.dp(1))), w.dp(5), color.NRGBA{A: 40})
				w.round(tabImg, r, w.dp(5), configColor(cfg.Theme.TabActiveBackground, 0x414145))
			} else {
				w.round(tabImg, r, w.dp(5), configColor(cfg.Theme.TabInactiveBackground, 0x28282b))
				if w.mouse.In(r.Intersect(tabViewport)) {
					w.round(tabImg, r, w.dp(5), mixColor(chrome, fg, .05))
				}
			}
			labelColor := muted
			if selected {
				labelColor = fg
			}
			if v.tabTitleRevision != state.StateRevision || v.tabTitles == nil {
				v.tabTitles = map[uuid.UUID]string{}
				for _, ws := range state.Workspaces {
					for _, item := range ws.Tabs {
						v.tabTitles[item.ID] = tabCommandTitle(item)
					}
				}
				v.tabTitleRevision = state.StateRevision
			}
			title := boundedTabTitle(v.tabTitles[tab.ID], cfg.UI.TabMaxTitleLength)
			w.centeredLabel(tabImg, c, image.Rect(r.Min.X+w.dp(float64(cfg.UI.TabPadding)), r.Min.Y, r.Max.X-w.dp(float64(cfg.UI.TabPadding)), r.Max.Y), title, float64(cfg.UI.TabFontSize), labelColor, selected)
			if w.longRunTabs[longRunLocation{w.multi.ActiveConnectionID(), workspace.ID, tab.ID}] > 0 {
				w.drawLongRunDot(tabImg, r)
			}
			if hitR := r.Intersect(tabViewport); !hitR.Empty() {
				w.hit(c, hitR, hitTab, tab.ID, title)
			}
		}
		accentClr := configColor(cfg.Theme.Accent, 0x5c9cf5)
		for j, sess := range agentTabs {
			idx := len(workspace.Tabs) + j
			r := image.Rect(x+tabOffsets[idx]-v.tabScroll, tabTop, x+tabOffsets[idx]+tabWidths[idx]-v.tabScroll, tabTop+tabHeight)
			if r.Max.X <= tabMinX || r.Min.X >= tabMaxX {
				continue
			}
			selected := activeAgentSess != nil && activeAgentSess.id == sess.id
			if selected {
				w.round(tabImg, r, w.dp(5), mixColor(chrome, accentClr, .35))
				w.round(tabImg, r.Inset(1), w.dp(4), mixColor(configColor(cfg.Theme.TabActiveBackground, 0x414145), accentClr, .14))
			} else {
				w.round(tabImg, r, w.dp(5), mixColor(chrome, accentClr, .20))
				w.round(tabImg, r.Inset(1), w.dp(4), configColor(cfg.Theme.TabInactiveBackground, 0x28282b))
				if w.mouse.In(r.Intersect(tabViewport)) {
					w.round(tabImg, r.Inset(1), w.dp(4), mixColor(chrome, accentClr, .12))
				}
			}
			labelColor := mixColor(muted, accentClr, .45)
			if selected {
				labelColor = fg
			}
			title := ">_ " + boundedTabTitle(sess.tabTitle(), cfg.UI.TabMaxTitleLength)
			closeR := image.Rect(r.Max.X-closeBtnW-w.dp(2), r.Min.Y, r.Max.X-w.dp(2), r.Max.Y)
			titleR := image.Rect(r.Min.X+w.dp(float64(cfg.UI.TabPadding)), r.Min.Y, max(r.Min.X+w.dp(float64(cfg.UI.TabPadding)), closeR.Min.X), r.Max.Y)
			w.centeredLabel(tabImg, c, titleR, title, float64(cfg.UI.TabFontSize), labelColor, selected)
			closeClr := muted
			if w.mouse.In(closeR.Intersect(tabViewport)) {
				closeClr = fg
			}
			w.centeredLabel(tabImg, c, closeR, "×", 10.5, closeClr, false)
			if hitR := r.Intersect(tabViewport); !hitR.Empty() {
				w.hit(c, hitR, hitAgentTab, sess.id, workspace.ID.String())
			}
			if closeHitR := closeR.Intersect(tabViewport); !closeHitR.Empty() {
				w.hit(c, closeHitR, hitAgentTabClose, sess.id, workspace.ID.String())
			}
		}
		if hasLeftOverflow && available > 2*arrowW {
			lr := image.Rect(x, tabTop, x+arrowW, tabTop+tabHeight)
			bgClr := mixColor(chrome, fg, .06)
			triClr := mixColor(chrome, fg, .72)
			if w.mouse.In(lr) {
				bgClr = mixColor(chrome, fg, .14)
				triClr = fg
			}
			w.round(dst, lr, w.dp(4), bgClr)
			drawScrollTriangle(dst, image.Pt((lr.Min.X+lr.Max.X)/2, (lr.Min.Y+lr.Max.Y)/2), max(6, w.dp(7)), "left", triClr)
			w.hit(c, lr, hitTabScrollLeft, uuid.Nil, "tab-scroll-left")
		}
		if hasRightOverflow && available > 2*arrowW {
			rr := image.Rect(x+available-arrowW, tabTop, x+available, tabTop+tabHeight)
			bgClr := mixColor(chrome, fg, .06)
			triClr := mixColor(chrome, fg, .72)
			if w.mouse.In(rr) {
				bgClr = mixColor(chrome, fg, .14)
				triClr = fg
			}
			w.round(dst, rr, w.dp(4), bgClr)
			drawScrollTriangle(dst, image.Pt((rr.Min.X+rr.Max.X)/2, (rr.Min.Y+rr.Max.Y)/2), max(6, w.dp(7)), "right", triClr)
			w.hit(c, rr, hitTabScrollRight, uuid.Nil, "tab-scroll-right")
		}
		addX := min(x+tabOffsets[totalTabs]-v.tabScroll, x+available)
		add := image.Rect(addX, tabTop, addX+w.dp(26), tabTop+tabHeight)
		w.round(dst, add, w.dp(5), configColor(cfg.Theme.TabAddBackground, 0x28282b))
		if w.mouse.In(add) {
			w.round(dst, add, w.dp(5), mixColor(chrome, fg, .06))
		}
		w.centeredLabel(dst, c, add, "+", 12, muted, false)
		w.hit(c, add, hitNewTab, uuid.Nil, "")
	} else {
		w.label(dst, c, image.Rect(sideWidth+w.dp(30), titleHeight+w.dp(30), mainRight, w.size.Y), c.tr("Creating workspace…"), 13, muted, false)
	}
	nativeRect(dst, image.Rect(sideWidth, titleHeight-1, mainRight, titleHeight), line)

	// Right-side Chat Panel and its left-edge resize handle.
	if chatWidth > 0 {
		chatRect := image.Rect(mainRight, 0, w.size.X, w.size.Y)
		w.drawChatPanel(c, dst, chatRect, titleHeight)
		handle := w.dp(6)
		w.hit(c, image.Rect(mainRight-handle/2, titleHeight, mainRight+handle/2, w.size.Y), hitChatResize, uuid.Nil, "chat-resize")
	} else {
		w.chatRect = image.Rectangle{}
		w.chatListRect = image.Rectangle{}
		w.chatInputRect = image.Rectangle{}
	}

	if w.contextMenu != nil {
		w.drawContextMenu(c, dst)
	}
	notice := w.quitError
	if notice == "" && connectionError != "" {
		notice = c.trf("Connection closed: %s", connectionError)
	}
	if notice != "" {
		r := image.Rect(sideWidth+w.dp(12), titleHeight+w.dp(10), mainRight-w.dp(12), titleHeight+w.dp(42))
		w.round(dst, r, w.dp(7), chrome)
		w.label(dst, c, r.Inset(w.dp(8)), notice, 11, configColor("#ef766f", 0), false)
	}
	c.connectionMu.RLock()
	remoteVisible := c.remoteFormVisible
	clearRemote := c.remoteClearEditor
	c.connectionMu.RUnlock()
	if clearRemote {
		c.remoteEditor.SetText("")
		c.connectionMu.Lock()
		c.remoteClearEditor = false
		c.connectionMu.Unlock()
	}
	if remoteVisible {
		w.drawRemote(c, dst)
	}
	if c.settings.visible {
		if c.ServerPanelState().WebVisible {
			w.drawWebService(c, dst)
		} else {
			w.drawSettings(c, dst)
		}
	}
	if v.rename != nil {
		w.drawRename(c, dst)
	}
	w.drawHyperlink(c, dst)
	w.drawServerRestart(c, dst)
	w.drawWorkspaceClose(c, dst)
	w.drawDisconnectConfirm(c, dst)
	if w.updateVisible {
		w.drawUpdate(c, dst)
	}
}

func (w *EbitengineWindow) drawIcon(dst *ebiten.Image, r image.Rectangle, kind automationHitKind, clr color.NRGBA) {
	if dst == nil {
		return
	}
	cx, cy := float32((r.Min.X+r.Max.X)/2), float32((r.Min.Y+r.Max.Y)/2)
	s := float32(w.dp(6))
	stroke := float32(w.dp(1))
	if kind == hitSettings {
		for i := 0; i < 3; i++ {
			y := cy + float32(i-1)*s*.8
			x := cx - s*.4
			if i == 1 {
				x = cx + s*.4
			}
			vector.StrokeLine(dst, cx-s, y, x-s*.22, y, stroke, clr, true)
			vector.StrokeLine(dst, x+s*.22, y, cx+s, y, stroke, clr, true)
			vector.StrokeCircle(dst, x, y, s*.22, stroke, clr, true)
		}
		return
	}
	vector.StrokeRect(dst, cx-s, cy-s, 2*s, 2*s, stroke, clr, true)
	if kind == hitSplitRight {
		vector.StrokeLine(dst, cx, cy-s, cx, cy+s, stroke, clr, true)
	} else {
		vector.StrokeLine(dst, cx-s, cy, cx+s, cy, stroke, clr, true)
	}
}

func (w *EbitengineWindow) layoutNativePane(c *WorkspaceClient, dst *ebiten.Image, node *paneTree, tab gomodel.TabDump, r image.Rectangle, path []bool) {
	if node == nil || r.Empty() {
		return
	}
	v := w.view(c)
	cfg := c.currentConfig()
	if node.Type == "split" {
		vertical := node.Axis == "vertical"
		span := r.Dx()
		if vertical {
			span = r.Dy()
		}
		gap := min(span, w.dp(float64(cfg.UI.PaneMargin)))
		ratio := node.Ratio
		if !(ratio >= .05 && ratio <= .95) {
			ratio = .5
		}
		name := fmt.Sprintf("%s:%v", tab.ID, path)
		if w.drag != nil && w.drag.kind == hitDivider && w.drag.hit.Label == name {
			ratio = w.drag.split.ratio
		}
		first := int(float32(span-gap) * ratio)
		a, b, divider := r, r, r
		if vertical {
			a.Max.Y = r.Min.Y + first
			divider.Min.Y = a.Max.Y
			divider.Max.Y = a.Max.Y + gap
			b.Min.Y = divider.Max.Y
		} else {
			a.Max.X = r.Min.X + first
			divider.Min.X = a.Max.X
			divider.Max.X = a.Max.X + gap
			b.Min.X = divider.Max.X
		}
		v.splits[name] = nativeSplit{r, vertical, tab.ID, append([]bool{}, path...), ratio}
		hitDividerRect := divider
		if vertical {
			hitDividerRect.Min.Y -= w.dp(3)
			hitDividerRect.Max.Y += w.dp(3)
		} else {
			hitDividerRect.Min.X -= w.dp(3)
			hitDividerRect.Max.X += w.dp(3)
		}
		w.layoutNativePane(c, dst, node.First, tab, a, append(append([]bool{}, path...), false))
		w.layoutNativePane(c, dst, node.Second, tab, b, append(append([]bool{}, path...), true))
		if w.isFocused() && (w.mouse.In(hitDividerRect) || w.drag != nil && w.drag.hit.Label == name) {
			guide := divider
			half := w.dp(float64(cfg.UI.PaneDividerWidth)) / 2
			if vertical {
				mid := (divider.Min.Y + divider.Max.Y) / 2
				guide.Min.Y = mid - half
				guide.Max.Y = mid + max(1, half)
			} else {
				mid := (divider.Min.X + divider.Max.X) / 2
				guide.Min.X = mid - half
				guide.Max.X = mid + max(1, half)
			}
			nativeRect(dst, guide, configColor(cfg.Theme.ActivePaneBorder, 0x45454a))
		}
		w.hit(c, hitDividerRect, hitDivider, tab.ID, name)
		return
	}
	paneFocused := tab.ActivePane == node.PaneID && !w.chatPanelHasFocus()
	border := configColor(cfg.Theme.InactivePaneBorder, 0x292f35)
	if paneFocused {
		border = configColor(cfg.Theme.ActivePaneBorder, 0x35483f)
	}
	radius := w.dp(float64(cfg.UI.PaneCornerRadius))
	if len(path) > 0 {
		w.round(dst, r, radius, border)
		w.round(dst, r.Inset(1), max(0, radius-1), configColor(cfg.Theme.PaneBackground, 0x1e1e20))
	} else {
		w.round(dst, r, radius, configColor(cfg.Theme.PaneBackground, 0x1e1e20))
	}
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	muted := mixColor(configColor(cfg.Theme.ChromeBackground, 0x171b20), fg, .5)
	if node.Terminal == nil {
		w.label(dst, c, r.Inset(w.dp(12)), c.tr("Empty pane"), 12, muted, false)
		return
	}
	summary := node.Terminal.Summary
	content := r.Inset(w.dp(float64(cfg.UI.PanePadding)))
	c.mu.RLock()
	term := c.terminals[summary.TerminalID]
	attachError := c.terminalErrors[summary.TerminalID]
	c.mu.RUnlock()
	if term == nil {
		message := c.tr("Attaching terminal…")
		if attachError != "" {
			message = attachError
		}
		w.label(dst, c, content, message, 12, muted, false)
		return
	}
	applyViewConfig(term.view, cfg)
	cursorChanged := syncTerminalCursor(term, cfg)
	if syncTerminalColors(term) {
		go c.flushVTResponses(term)
	}
	viewRefreshed := ensureTerminalView(term)
	cell := measureNativeCell(w.terminalFaces(c), w.dp(float64(cfg.Terminal.LineHeight)))
	cw, lh := cell.width, cell.height
	// Keep the terminal grid centered within the remaining fraction of a cell.
	// Initial window geometry has no remainder; arbitrary resizing stays balanced.
	content = fittedTerminalGrid(content, cw, lh)
	v.panes[node.PaneID] = nativePane{content, term, node.PaneID, cw, lh}
	w.updateTerminalMetrics(term, content)
	w.hit(c, content, hitPane, node.PaneID, "")
	resized := w.resizeTerminal(c, term, content, cw, lh)
	if dst == nil && (cursorChanged || viewRefreshed || resized) {
		// Maintenance can finish a deferred snapshot refresh without drawing.
		// Request a frame now, even if the next output has the same content.
		w.invalidateOutput()
	}
	if dst != nil {
		w.drawTerminal(c, dst, term, content, cw, lh, paneFocused && w.isFocused())
		term.mu.RLock()
		paneError := term.outputError
		if term.inputError != "" {
			if paneError != "" {
				paneError += "; "
			}
			paneError += term.inputError
		}
		term.mu.RUnlock()
		if paneError != "" {
			bar := image.Rect(content.Min.X, content.Max.Y-w.dp(24), content.Max.X, content.Max.Y)
			w.round(dst, bar, w.dp(4), configColor(cfg.Theme.ChromeBackground, 0x171b20))
			w.label(dst, c, bar.Inset(w.dp(6)), paneError, 11, configColor("#ef766f", 0), false)
		}
		if cfg.UI.DimInactivePanes && !paneFocused {
			w.round(dst, r, radius, color.NRGBA{A: 55})
		}
	}
}

func (w *EbitengineWindow) layoutAgentTerminalPane(c *WorkspaceClient, dst *ebiten.Image, sess *protocolSession, r image.Rectangle) {
	if sess == nil || r.Empty() {
		return
	}
	cfg := c.currentConfig()
	v := w.view(c)
	radius := w.dp(float64(cfg.UI.PaneCornerRadius))
	w.round(dst, r, radius, configColor(cfg.Theme.PaneBackground, 0x1e1e20))

	content := r.Inset(w.dp(float64(cfg.UI.PanePadding)))
	term := sess.ensureTermClient(cfg)
	applyViewConfig(term.view, cfg)
	syncTerminalCursor(term, cfg)
	cell := measureNativeCell(w.terminalFaces(c), w.dp(float64(cfg.Terminal.LineHeight)))
	cw, lh := cell.width, cell.height
	content = fittedTerminalGrid(content, cw, lh)
	cols := max(20, content.Dx()/max(1, cw))
	rows := max(5, content.Dy()/max(1, lh))
	sess.resizePTY(cols, rows)

	v.panes[sess.id] = nativePane{content, term, sess.id, cw, lh}
	w.hit(c, content, hitPane, sess.id, "agent-pty")
	if dst != nil {
		paneFocused := !w.chatFocused && w.isFocused()
		w.drawTerminal(c, dst, term, content, cw, lh, paneFocused)
	}
}

func (w *EbitengineWindow) overlay(c *WorkspaceClient, dst *ebiten.Image, width, height int) image.Rectangle {
	return w.overlayPanel(c, dst, width, height, !c.settings.visible)
}

func (w *EbitengineWindow) overlayPanel(c *WorkspaceClient, dst *ebiten.Image, width, height int, dim bool) image.Rectangle {
	width = min(width, w.size.X-w.dp(32))
	height = min(height, w.size.Y-w.dp(96))
	r := image.Rect((w.size.X-width)/2, (w.size.Y-height)/2, (w.size.X+width)/2, (w.size.Y+height)/2)
	w.overlayBounds = r
	if dim {
		nativeRect(dst, image.Rect(0, w.titleHeight(c), w.size.X, w.size.Y), color.NRGBA{A: 130})
	}
	w.round(dst, r, w.dp(10), mixColor(configColor(c.currentConfig().Theme.ChromeBackground, 0x171b20), configColor(c.currentConfig().Theme.UIForeground, 0xe6eaea), .15))
	w.round(dst, r.Inset(1), w.dp(10), configColor(c.currentConfig().Theme.ChromeBackground, 0x171b20))
	kept := c.hitRegions[:0]
	for _, h := range c.hitRegions {
		if h.Label == "sidebar-background" {
			continue
		}
		if h.Kind == hitWindowClose || h.Kind == hitWindowMinimize || h.Kind == hitWindowMaximize || h.Kind == hitTitlebar {
			kept = append(kept, h)
		}
	}
	c.hitRegions = kept
	w.hit(c, image.Rect(0, w.titleHeight(c), w.size.X, w.size.Y), hitSettingsControl, uuid.Nil, "scrim")
	return r
}
func (w *EbitengineWindow) field(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, value string, focused bool, editors ...*widget.Editor) {
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	bg := configColor(cfg.Theme.ChromeBackground, 0x171b20)
	border := mixColor(bg, fg, .13)
	if focused {
		border = configColor(cfg.Theme.Accent, 0x72d6ab)
	}
	w.round(dst, r, w.dp(5), border)
	w.round(dst, r.Inset(1), w.dp(4), mixColor(bg, fg, .025))
	content := r.Inset(w.dp(10))
	if dst != nil && !content.Intersect(dst.Bounds()).Empty() {
		dst = dst.SubImage(image.Rect(content.Min.X, r.Min.Y, content.Max.X, r.Max.Y).Intersect(dst.Bounds())).(*ebiten.Image)
	}
	offset := 0.0
	// Caret geometry is computed while focused and drawn after the text so
	// the block style can invert the covered glyph, like the terminal.
	var (
		caretOn   bool
		caretX    int
		caretTop  int
		caretBot  int
		caretW    float64
		caretAdv  float64
		caretY    float64
		caretFace text.Face
		caretChar string
	)
	if focused && len(editors) > 0 {
		editor := editors[0]
		runes := []rune(editor.Text())
		caret, anchor := editor.Selection()
		anchor = min(max(0, anchor), len(runes))
		caret = min(max(0, caret), len(runes))
		start, end := min(anchor, caret), max(anchor, caret)
		face := w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(float64(cfg.UI.UIFontSize))), false, false, false)
		before, _ := text.Measure(string(runes[:start]), face, 0)
		after, _ := text.Measure(string(runes[:end]), face, 0)
		prefix, _ := text.Measure(string(runes[:caret]), face, 0)
		if w.fieldEditor != editor {
			w.fieldEditor, w.fieldScroll = editor, 0
		}
		full, _ := text.Measure(value, face, 0)
		available := float64(max(1, content.Dx()-1))
		w.fieldScroll = min(max(0, full-available), max(0, w.fieldScroll))
		if prefix < w.fieldScroll {
			w.fieldScroll = prefix
		} else if prefix > w.fieldScroll+available {
			w.fieldScroll = prefix - available
		}
		offset = w.fieldScroll
		x := content.Min.X - int(offset)
		if w.composition == "" && start != end {
			clr := configColor(cfg.Theme.Accent, 0x72d6ab)
			clr.A = 65
			nativeRect(dst, image.Rect(x+int(before), r.Min.Y+w.dp(5), min(r.Max.X-w.dp(8), x+int(after)), r.Max.Y-w.dp(5)), clr)
		}
		if w.composition != "" {
			value = string(runes[:start]) + w.composition + string(runes[end:])
			preeditWidth, _ := text.Measure(w.composition, face, 0)
			nativeRect(dst, image.Rect(x+int(before), r.Max.Y-w.dp(5), min(r.Max.X-w.dp(8), x+int(before+preeditWidth)), r.Max.Y-w.dp(5)+1), fg)
			prefix = before + preeditWidth
		}
		// Editor fields follow the same cursor_style and cursor_blink
		// preferences as the terminal cursor, in the shared blink phase.
		if !cfg.Terminal.CursorBlink || time.Now().UnixMilli()%1000 < 600 {
			caretOn = true
			caretX = min(r.Max.X-w.dp(8), x+int(prefix))
			caretAdv = float64(x) + prefix
			metrics := face.Metrics()
			// text.Draw anchors the line box's upper-left at the origin, so
			// reuse the main text's translate value; the block spans the full
			// line box, the same way the terminal block spans its cell.
			caretY = float64(r.Min.Y) + (float64(r.Dy())-metrics.HAscent-metrics.HDescent)/2
			caretTop = int(caretY)
			caretBot = int(caretY + metrics.HAscent + metrics.HDescent)
			caretFace = face
			if w.composition == "" && caret < len(runes) {
				caretChar = string(runes[caret : caret+1])
				caretW, _ = text.Measure(caretChar, face, 0)
			} else if len(runes) > 0 {
				caretW, _ = text.Measure(string(runes[len(runes)-1:]), face, 0)
			} else {
				caretW, _ = text.Measure("0", face, 0)
			}
		}
	}
	if dst != nil && value != "" {
		face := w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(float64(cfg.UI.UIFontSize))), false, false, false)
		op := &text.DrawOptions{}
		metrics := face.Metrics()
		y := float64(r.Min.Y) + (float64(r.Dy())-metrics.HAscent-metrics.HDescent)/2
		op.GeoM.Translate(float64(content.Min.X)-offset, y)
		op.ColorScale.ScaleWithColor(fg)
		text.Draw(dst, value, face, op)
	}
	if caretOn && dst != nil {
		clr := configColor(cfg.Theme.CursorBackground, 0xe4e4e4)
		switch cfg.Terminal.CursorStyle {
		case "bar":
			nativeRect(dst, image.Rect(caretX, caretTop, min(caretX+w.dp(2), r.Max.X-w.dp(4)), caretBot), clr)
		case "underline":
			nativeRect(dst, image.Rect(caretX, caretBot-w.dp(2), min(caretX+int(caretW), r.Max.X-w.dp(4)), caretBot), clr)
		default:
			nativeRect(dst, image.Rect(caretX, caretTop, min(caretX+int(caretW), r.Max.X-w.dp(4)), caretBot), clr)
			if caretChar != "" {
				op := &text.DrawOptions{}
				op.GeoM.Translate(caretAdv, caretY)
				op.ColorScale.ScaleWithColor(configColor(cfg.Theme.CursorForeground, 0x2c2c2c))
				text.Draw(dst, caretChar, caretFace, op)
			}
		}
	}
}
func (w *EbitengineWindow) drawSettings(c *WorkspaceClient, dst *ebiten.Image) {
	s := &c.settings
	r := w.overlayPanel(c, dst, w.dp(820), w.dp(660), true)
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	muted := mixColor(configColor(cfg.Theme.ChromeBackground, 0x171b20), fg, .52)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(20), r.Max.X-w.dp(24), r.Min.Y+w.dp(44)), c.tr("Settings"), 16, fg, true)
	if w.updates != nil {
		w.button(dst, c, image.Rect(r.Max.X-w.dp(190), r.Min.Y+w.dp(16), r.Max.X-w.dp(24), r.Min.Y+w.dp(46)), "Software update", hitSettingsControl, uuid.Nil, false)
		c.hitRegions[len(c.hitRegions)-1].Label = "update:open"
	}
	groups := settingsGroups
	path := c.settingsConfigPath()
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(50), r.Max.X-w.dp(176), r.Min.Y+w.dp(76)), path, 10, muted, false)
	w.button(dst, c, image.Rect(r.Max.X-w.dp(168), r.Min.Y+w.dp(48), r.Max.X-w.dp(24), r.Min.Y+w.dp(78)), "Open config folder", hitSettingsControl, uuid.Nil, false)
	c.hitRegions[len(c.hitRegions)-1].Label = "open-config-folder"
	top := r.Min.Y + w.dp(90)
	tabWidth := (r.Dx() - w.dp(48)) / len(groups)
	w.round(dst, image.Rect(r.Min.X+w.dp(24), top-w.dp(3), r.Max.X-w.dp(24), top+w.dp(33)), w.dp(8), mixColor(configColor(cfg.Theme.ChromeBackground, 0), fg, .045))
	webState := c.ServerPanelState()
	webRunning := webState.Server.Web != nil && webState.Server.Web.State == "running"
	for i, name := range groups {
		tr := image.Rect(r.Min.X+w.dp(24)+i*tabWidth, top, r.Min.X+w.dp(24)+(i+1)*tabWidth-w.dp(8), top+w.dp(32))
		if i == settingsGroupWeb {
			w.settingsWebTabButton(dst, c, tr, name, s.group == i, webRunning)
		} else {
			w.button(dst, c, tr, name, hitSettingsControl, uuid.Nil, s.group == i)
		}
		c.hitRegions[len(c.hitRegions)-1].Label = "category:" + name
	}
	listTop := top + w.dp(52)
	footer := r.Max.Y - w.dp(72)
	if s.group == settingsGroupAgents {
		w.drawAgentSettings(c, dst, r, listTop, footer)
		return
	}
	if s.group == settingsGroupServer {
		w.drawServerSettings(c, dst, r, listTop, footer)
		return
	}
	if s.group == settingsGroupWeb {
		w.drawWebSettingsTab(c, dst, r, listTop, footer)
		return
	}
	rowHeight := w.dp(44)
	rows := settingsRows(s)
	original := dst
	viewport := image.Rect(r.Min.X+w.dp(24), listTop, r.Max.X-w.dp(36), footer-w.dp(20))
	dst, offset := w.beginSettingsScroll(c, dst, viewport, len(rows)*rowHeight)
	for j := max(0, offset/rowHeight); j < len(rows); j++ {
		y := listTop + j*rowHeight - offset
		if y >= viewport.Max.Y {
			break
		}
		row := rows[j]
		if row.field < 0 {
			heading := image.Rect(r.Min.X+w.dp(24), y+w.dp(8), r.Max.X-w.dp(36), y+w.dp(32))
			w.label(dst, c, heading, c.tr(row.section), 12, configColor(cfg.Theme.Accent, 0x72d6ab), true)
			nativeRect(dst, image.Rect(heading.Min.X, heading.Max.Y+w.dp(6), heading.Max.X, heading.Max.Y+w.dp(6)+1), mixColor(configColor(cfg.Theme.ChromeBackground, 0), fg, .08))
			continue
		}
		i := row.field
		f := &s.fields[i]
		labelR := image.Rect(r.Min.X+w.dp(24), y+w.dp(3), r.Min.X+r.Dx()*42/100-w.dp(8), y+w.dp(22))
		fr := image.Rect(r.Min.X+r.Dx()*42/100, y, r.Max.X-w.dp(36), y+w.dp(34))
		w.label(dst, c, labelR, localizedField(c.language(), *f), 11, fg, false)
		w.label(dst, c, image.Rect(labelR.Min.X, y+w.dp(23), labelR.Max.X, y+rowHeight), c.tr(settingsApplyKind(*f)), 9, muted, false)
		if choices := sidebarSettingChoices(*f); len(choices) > 0 {
			for j, choice := range choices {
				br := image.Rect(fr.Min.X+j*fr.Dx()/len(choices), fr.Min.Y, fr.Min.X+(j+1)*fr.Dx()/len(choices)-w.dp(8), fr.Max.Y)
				w.button(dst, c, br, choice.label, hitSettingsControl, uuid.Nil, f.editor.Text() == choice.value)
				c.hitRegions[len(c.hitRegions)-1].Label = "choice:" + f.name + ":" + choice.value
			}
		} else if f.group == "UI" && f.name == "Language" {
			for n, choice := range []struct{ code, title string }{{"en", "English"}, {"zh-Hans", "简体中文"}} {
				br := image.Rect(fr.Min.X+n*fr.Dx()/2, fr.Min.Y, fr.Min.X+(n+1)*fr.Dx()/2-w.dp(8), fr.Max.Y)
				w.button(dst, c, br, choice.title, hitSettingsControl, uuid.Nil, f.editor.Text() == choice.code)
				c.hitRegions[len(c.hitRegions)-1].Label = "language:" + choice.code
			}
		} else if f.kind == reflect.Bool {
			w.drawSettingsToggle(c, dst, fr, f.toggle.Value)
		} else {
			w.field(c, dst, fr, f.editor.Text(), s.focus == i, &f.editor)
			if f.group == "Theme" {
				w.round(dst, image.Rect(fr.Max.X-w.dp(27), fr.Min.Y+w.dp(7), fr.Max.X-w.dp(9), fr.Min.Y+w.dp(25)), w.dp(3), configColor(f.editor.Text(), 0x555555))
			}
		}
		if f.name != "Language" && len(sidebarSettingChoices(*f)) == 0 {
			w.hit(c, fr, hitSettingsControl, uuid.Nil, "field:"+f.group+"."+f.name)
		}
	}
	dst = original
	w.endSettingsScroll(c, dst)
	message := s.message
	messageColor := configColor("#ef766f", 0)
	if message == "Settings saved" {
		messageColor = configColor(cfg.Theme.Accent, 0x72d6ab)
	}
	if font := w.fonts.resolution(fontKey{family: cfg.Terminal.FontFamily}); message == "" && font["status"] == "fallback" {
		message = c.trf("Font unavailable: %s. Using Go Mono.", cfg.Terminal.FontFamily)
		messageColor = muted
	}
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), footer-w.dp(16), r.Max.X-w.dp(24), footer+w.dp(12)), c.tr(message), 10, messageColor, false)
	nativeRect(dst, image.Rect(r.Min.X+w.dp(24), footer+w.dp(7), r.Max.X-w.dp(24), footer+w.dp(7)+1), mixColor(configColor(cfg.Theme.ChromeBackground, 0), fg, .08))
	for i, item := range []struct{ label, name string }{{"Save", "save"}, {"Cancel", "cancel"}, {"Reset defaults", "defaults"}} {
		if item.name == "cancel" && s.confirmDiscard {
			item.label = "Discard changes"
		}
		x := r.Max.X - w.dp(112)
		width := w.dp(88)
		if i == 1 {
			x -= w.dp(104)
		}
		if i == 2 {
			x = r.Min.X + w.dp(24)
			width = w.dp(134)
		}
		br := image.Rect(x, footer+w.dp(24), x+width, footer+w.dp(52))
		if i == 0 {
			w.settingsPrimaryButton(dst, c, br, item.label)
			c.hitRegions[len(c.hitRegions)-1].Label = item.name
		} else {
			w.button(dst, c, br, item.label, hitSettingsControl, uuid.Nil, false)
			c.hitRegions[len(c.hitRegions)-1].Label = item.name
		}
	}
}

// diagnosticLines wraps every rune without eliding diagnostic output.
func diagnosticLines(value string, fits func(string) bool) []string {
	var lines []string
	for _, line := range strings.Split(value, "\n") {
		current := ""
		for _, r := range line {
			next := current + string(r)
			if current != "" && !fits(next) {
				lines = append(lines, current)
				current = string(r)
			} else {
				current = next
			}
		}
		lines = append(lines, current)
	}
	return lines
}

func (w *EbitengineWindow) drawSidebarToggleGlyph(dst *ebiten.Image, r image.Rectangle, clr color.NRGBA, active bool) {
	if dst == nil || r.Empty() {
		return
	}
	box := r.Inset(w.dp(4))
	if box.Dx() < 6 || box.Dy() < 6 {
		return
	}
	stroke := float32(max(1, int(w.scale+.5)))
	vector.StrokeRect(dst, float32(box.Min.X), float32(box.Min.Y), float32(box.Dx()), float32(box.Dy()), stroke, clr, false)
	divX := float32(box.Min.X) + float32(box.Dx())*0.35
	if active {
		vector.FillRect(dst, float32(box.Min.X), float32(box.Min.Y), divX-float32(box.Min.X), float32(box.Dy()), mixColor(clr, color.NRGBA{A: 255}, .55), false)
	}
	vector.StrokeLine(dst, divX, float32(box.Min.Y), divX, float32(box.Max.Y), stroke, clr, false)
}

func (w *EbitengineWindow) drawChatToggleGlyph(dst *ebiten.Image, r image.Rectangle, clr color.NRGBA, active bool) {
	if dst == nil || r.Empty() {
		return
	}
	box := r.Inset(w.dp(4))
	if box.Dx() < 6 || box.Dy() < 6 {
		return
	}
	stroke := float32(max(1, int(w.scale+.5)))
	vector.StrokeRect(dst, float32(box.Min.X), float32(box.Min.Y), float32(box.Dx()), float32(box.Dy()), stroke, clr, false)
	divX := float32(box.Max.X) - float32(box.Dx())*0.35
	if active {
		vector.FillRect(dst, divX, float32(box.Min.Y), float32(box.Max.X)-divX, float32(box.Dy()), mixColor(clr, color.NRGBA{A: 255}, .55), false)
	}
	vector.StrokeLine(dst, divX, float32(box.Min.Y), divX, float32(box.Max.Y), stroke, clr, false)
}

func (w *EbitengineWindow) drawRemote(c *WorkspaceClient, dst *ebiten.Image) {
	r := w.overlay(c, dst, w.dp(640), w.dp(490))
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	c.connectionMu.Lock()
	message, connecting, auth, scroll := c.remoteError, c.remoteConnecting, c.remoteAuthReply != nil, c.remoteDiagnosticScroll
	prompt := c.remoteAuthPrompt
	c.connectionMu.Unlock()
	title := "Connect to a remote"
	if auth {
		title = "SSH authentication"
	}
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(24), r.Max.X-w.dp(24), r.Max.Y), c.tr(title), 20, fg, true)
	subtitle := c.tr("SSH destination")
	if auth {
		subtitle = prompt
	}
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(60), r.Max.X-w.dp(24), r.Max.Y), subtitle, 11, fg, false)
	fr := image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(94), r.Max.X-w.dp(24), r.Min.Y+w.dp(134))
	if auth {
		// Never pass the secret to field(), whose caret bookkeeping retains text.
		value := strings.Repeat("•", len([]rune(c.remoteAuthEditor.Text())))
		w.round(dst, fr, w.dp(5), configColor(cfg.Theme.ChromeBackground, 0x171b20))
		w.label(dst, c, fr.Inset(w.dp(10)), value, 12, fg, false)
	} else {
		value := c.remoteEditor.Text()
		if value == "" {
			value = "user@host"
		}
		w.field(c, dst, fr, value, w.view(c).remoteFocused, &c.remoteEditor)
	}
	w.hit(c, fr, hitRemoteField, uuid.Nil, "")
	if connecting && !auth {
		message = c.tr("Connecting…")
	}
	area := image.Rect(fr.Min.X, fr.Max.Y+w.dp(14), fr.Max.X, r.Max.Y-w.dp(84))
	face := w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(11)), false, false, false)
	lines := diagnosticLines(message, func(value string) bool { width, _ := text.Measure(value, face, 0); return width <= float64(area.Dx()) })
	height := w.dp(17)
	visible := max(1, area.Dy()/height)
	scroll = min(max(0, scroll), max(0, len(lines)-visible))
	c.connectionMu.Lock()
	c.remoteDiagnosticScroll = scroll
	c.connectionMu.Unlock()
	for i := scroll; i < min(len(lines), scroll+visible); i++ {
		y := area.Min.Y + (i-scroll)*height
		w.label(dst, c, image.Rect(area.Min.X, y, area.Max.X, y+height), lines[i], 11, fg, false)
	}
	if len(lines) > visible {
		w.label(dst, c, image.Rect(area.Min.X, area.Max.Y, area.Max.X, area.Max.Y+w.dp(18)), fmt.Sprintf("%d–%d / %d · Scroll for details", scroll+1, min(len(lines), scroll+visible), len(lines)), 10, fg, false)
	}
	submit := "Connect"
	if auth {
		submit = "Continue"
	}
	w.button(dst, c, image.Rect(fr.Min.X, r.Max.Y-w.dp(58), fr.Min.X+w.dp(120), r.Max.Y-w.dp(24)), submit, hitRemoteSubmit, uuid.Nil, true)
	w.button(dst, c, image.Rect(fr.Min.X+w.dp(136), r.Max.Y-w.dp(58), fr.Min.X+w.dp(240), r.Max.Y-w.dp(24)), "Cancel", hitRemoteCancel, uuid.Nil, false)
}
func (w *EbitengineWindow) drawHyperlink(c *WorkspaceClient, dst *ebiten.Image) {
	c.hyperlinkMu.Lock()
	defer c.hyperlinkMu.Unlock()
	p := c.hyperlinkPrompt
	if p == nil {
		return
	}
	r := w.overlay(c, dst, w.dp(500), w.dp(230))
	fg := configColor(c.currentConfig().Theme.UIForeground, 0xe6eaea)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(24), r.Max.X-w.dp(24), r.Max.Y), c.tr("Download this file?"), 20, fg, true)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(68), r.Max.X-w.dp(24), r.Max.Y), p.URI, 11, fg, false)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(104), r.Max.X-w.dp(24), r.Max.Y), c.tr(p.Error), 10, fg, false)
	w.button(dst, c, image.Rect(r.Min.X+w.dp(24), r.Max.Y-w.dp(58), r.Min.X+w.dp(150), r.Max.Y-w.dp(24)), "Download", hitHyperlinkConfirm, uuid.Nil, true)
	w.button(dst, c, image.Rect(r.Min.X+w.dp(166), r.Max.Y-w.dp(58), r.Min.X+w.dp(280), r.Max.Y-w.dp(24)), "Cancel", hitHyperlinkCancel, uuid.Nil, false)
}
