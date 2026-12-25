package goui

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"unicode"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

type nativeHost struct {
	entry ConnectionEntry
	view  *WorkspaceClient
	state gomodel.StateDump
}
type nativeAgent struct {
	profile                            *goagent.Profile
	run                                *goagent.Process
	kind, label, cwd                   string
	workspace, tab, pane               uuid.UUID
	active, running                    bool
	terminal                           uuid.UUID
	workspaceName, status, titleSource string
}

func nativeUUID(value any) uuid.UUID {
	if id, ok := value.(uuid.UUID); ok {
		return id
	}
	id, _ := uuid.Parse(fmt.Sprint(value))
	return id
}
func sidebarAgents(state gomodel.StateDump) []nativeAgent {
	var agents []nativeAgent
	for _, raw := range state.Agents {
		a, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		label, _ := a["label"].(string)
		titleSource := "kind"
		if custom, ok := a["custom_label"].(string); ok && custom != "" {
			label = custom
			titleSource = "custom"
		}
		if custom, ok := a["custom_label"].(*string); ok && custom != nil && *custom != "" {
			label = *custom
			titleSource = "custom"
		}
		kind := fmt.Sprint(a["kind"])
		active, _ := a["active"].(bool)
		status, running := agentNotificationStatus(a["status"])
		profile, run := agentMetadata(a)
		cwd, _ := a["cwd"].(string)
		agents = append(agents, nativeAgent{profile: profile, run: run, kind: kind, label: label, cwd: cwd, workspace: nativeUUID(a["workspace_id"]), tab: nativeUUID(a["tab_id"]), pane: nativeUUID(a["pane_id"]), terminal: nativeUUID(a["terminal_id"]), active: active, running: running, status: status, titleSource: titleSource})
	}
	return agents
}

// OSC 0/2 titles are parsed by the client emulator, including inactive panes
// and remote replay/live streams. They never mutate server-owned model state.
func (c *WorkspaceClient) sidebarAgents(state gomodel.StateDump) []nativeAgent {
	agents := c.cachedBaseAgents(state)
	for i := range agents {
		a := &agents[i]
		if a.running && a.profile != nil && a.profile.StatusSource == "osc" {
			a.status = "Unknown"
		}
		c.mu.RLock()
		term := c.terminals[a.terminal]
		c.mu.RUnlock()
		if term == nil {
			continue
		}
		useOSC := a.running && (a.profile == nil || a.profile.StatusSource != "process")
		if !term.parseMu.TryLock() {
			// Parser is busy (for example while scrolling). Keep the last OSC
			// status so Unknown -> Completed is not synthesized as a new event.
			if useOSC && term.lastOSCStatus != "" {
				a.status = term.lastOSCStatus
			}
			continue
		}
		term.mu.RLock()
		var title string
		oscStatus := ""
		if term.emu != nil {
			title = term.emu.Title()
			if state, reported := term.emu.ProgressState(); reported && useOSC {
				oscStatus = agentMappedStatus(a.profile, state)
			}
			profileName := ""
			profileOSCApp := ""
			if a.profile != nil {
				profileName = a.profile.Name
				profileOSCApp = a.profile.OSCApp
			}
			if state, app, reported := term.emu.ProgramStatus(); reported && useOSC && agentProgramStatusApp(a.kind, profileName, profileOSCApp, app) {
				oscStatus = agentProgramStatus(state)
			}
		}
		term.mu.RUnlock()
		term.lastOSCStatus = oscStatus
		if useOSC {
			if oscStatus != "" {
				a.status = oscStatus
			} else if a.profile != nil && a.profile.StatusSource == "osc" {
				a.status = "Unknown"
			}
		}
		term.parseMu.Unlock()
		title = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, title))
		if title != "" && a.titleSource != "custom" {
			a.label = string([]rune(title)[:min(256, len([]rune(title)))])
			a.titleSource = "osc"
		}
	}
	return agents
}
func agentProgressStatus(state int) string {
	switch state {
	case 0:
		return "Idle"
	case 1, 3:
		return "Running"
	case 2:
		return "Error"
	case 4:
		return "Paused"
	default:
		return "Running"
	}
}

func agentStatusIconBounds(row image.Rectangle, pad, width int) image.Rectangle {
	return image.Rect(row.Min.X+pad, row.Min.Y, row.Min.X+pad+width, row.Max.Y)
}

func drawAgentStatusIcon(dst *ebiten.Image, bounds image.Rectangle, status string, clr color.NRGBA, scale float64) {
	if dst == nil || bounds.Empty() {
		return
	}
	cx, cy := float32(bounds.Min.X+bounds.Max.X)/2, float32(bounds.Min.Y+bounds.Max.Y)/2
	radius := float32(min(bounds.Dx(), bounds.Dy())) * .3
	stroke := max(1, int(scale+.5))
	vector.StrokeCircle(dst, cx, cy, radius, float32(stroke), clr, true)
	switch status {
	case "Running":
		vector.FillCircle(dst, cx, cy, radius*.26, clr, true)
	case "Paused":
		vector.StrokeLine(dst, cx, cy-radius*.34, cx, cy+radius*.34, float32(stroke*2), clr, true)
	case "Error":
		vector.StrokeLine(dst, cx, cy-radius*.38, cx, cy+radius*.08, float32(stroke)*1.5, clr, true)
		vector.FillCircle(dst, cx, cy+radius*.38, float32(stroke), clr, true)
	case "Completed":
		vector.StrokeLine(dst, cx-radius*.4, cy, cx-radius*.08, cy+radius*.3, float32(stroke)*1.5, clr, true)
		vector.StrokeLine(dst, cx-radius*.08, cy+radius*.3, cx+radius*.42, cy-radius*.3, float32(stroke)*1.5, clr, true)
	case "Offline":
		vector.StrokeLine(dst, cx-radius*.35, cy, cx+radius*.35, cy, float32(stroke), clr, true)
	}
}

func (w *EbitengineWindow) hosts() []nativeHost {
	w.multi.mu.RLock()
	var hosts []nativeHost
	for _, id := range w.multi.order {
		if m := w.multi.connections[id]; m != nil {
			hosts = append(hosts, nativeHost{entry: m.entry, view: m.view})
		}
	}
	w.multi.mu.RUnlock()
	for i := range hosts {
		hosts[i].view.mu.RLock()
		hosts[i].state = hosts[i].view.state
		if hosts[i].view.connectionError != "" && hosts[i].entry.Status != "reconnecting" {
			hosts[i].entry.Status = "disconnected"
		}
		hosts[i].view.mu.RUnlock()
	}
	return hosts
}
func (w *EbitengineWindow) connectionView(id uuid.UUID) *WorkspaceClient {
	w.multi.mu.RLock()
	defer w.multi.mu.RUnlock()
	if m := w.multi.connections[id]; m != nil {
		return m.view
	}
	return nil
}
type sidebarWorkspaceKey struct {
	connID uuid.UUID
	wsID   uuid.UUID
}

type sidebarWorkspaceCardLayout struct {
	key  sidebarWorkspaceKey
	rect image.Rectangle
}

type sidebarWorkspaceItem struct {
	host          nativeHost
	ws            gomodel.WorkspaceDump
	hostColor     color.NRGBA
	runningAgents int
	longRuns      int
	selected      bool
	offline       bool
}

type sidebarAgentItem struct {
	host       nativeHost
	agent      nativeAgent
	hostColor  color.NRGBA
	focused    bool
	offline    bool
	managedID  uuid.UUID // unique managed Agent session ID
	managedWS  uuid.UUID // non-nil when backed by a Water-managed TUI session
	managedSub string
}

func workspaceMonogram(title string) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return "W"
	}
	runes := []rune(trimmed)
	if len(runes) == 1 {
		return strings.ToUpper(string(runes[0]))
	}
	return strings.ToUpper(string(runes[:1]))
}

func workspaceCardTextRects(card image.Rectangle, textMinX, textMaxX int, showSubtitle bool, vertPad, titleExtra, centeredPad int) (titleRect, subRect image.Rectangle) {
	maxX := max(textMinX, textMaxX)
	if !showSubtitle {
		return image.Rect(textMinX, card.Min.Y+centeredPad, maxX, card.Max.Y-centeredPad), image.Rectangle{}
	}
	midY := card.Min.Y + card.Dy()/2
	titleRect = image.Rect(textMinX, card.Min.Y+vertPad, maxX, midY+titleExtra)
	subRect = image.Rect(textMinX, midY, maxX, card.Max.Y-vertPad)
	return titleRect, subRect
}

var remoteHostPalette = []color.NRGBA{
	{R: 0xe0, G: 0xa4, B: 0x58, A: 0xff}, // warm amber
	{R: 0xb5, G: 0x89, B: 0xe6, A: 0xff}, // violet
	{R: 0x4e, G: 0xc9, B: 0xb0, A: 0xff}, // teal
	{R: 0xe5, G: 0x7b, B: 0x9b, A: 0xff}, // rose
	{R: 0x7d, G: 0xc4, B: 0xe4, A: 0xff}, // sky cyan
	{R: 0xc9, G: 0xb4, B: 0x58, A: 0xff}, // olive gold
	{R: 0xf0, G: 0x8c, B: 0x6c, A: 0xff}, // coral
	{R: 0x95, G: 0x99, B: 0xf5, A: 0xff}, // indigo
}

func configuredRemoteHostPalette(t goconfig.ThemeConfig) []color.NRGBA {
	palette := make([]color.NRGBA, 0, len(remoteHostPalette))
	palette = append(palette,
		configColor(t.SidebarWorkspaceRemoteColor1, 0xe0a458),
		configColor(t.SidebarWorkspaceRemoteColor2, 0xb589e6),
		configColor(t.SidebarWorkspaceRemoteColor3, 0x4ec9b0),
		configColor(t.SidebarWorkspaceRemoteColor4, 0xe57b9b),
	)
	palette = append(palette, remoteHostPalette[4:]...)
	return palette
}

func buildHostPalette(hosts []nativeHost, t goconfig.ThemeConfig) map[uuid.UUID]color.NRGBA {
	palette := make(map[uuid.UUID]color.NRGBA, len(hosts))
	localColor := configColor(t.SidebarWorkspaceLocalColor, 0x7aa2f7)
	remoteColors := configuredRemoteHostPalette(t)
	remoteIdx := 0
	for _, host := range hosts {
		if host.entry.Kind != "remote" {
			palette[host.entry.ID] = localColor
			continue
		}
		palette[host.entry.ID] = remoteColors[remoteIdx%len(remoteColors)]
		remoteIdx++
	}
	return palette
}

func hostAccentColor(entry ConnectionEntry, palette map[uuid.UUID]color.NRGBA, offline bool, t goconfig.ThemeConfig) color.NRGBA {
	if offline {
		return configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
	}
	if clr, ok := palette[entry.ID]; ok {
		return clr
	}
	if entry.Kind == "remote" {
		return configColor(t.SidebarWorkspaceRemoteColor1, 0xe0a458)
	}
	return configColor(t.SidebarWorkspaceLocalColor, 0x7aa2f7)
}

func orderSidebarWorkspaces(items []sidebarWorkspaceItem, order []sidebarWorkspaceKey) []sidebarWorkspaceItem {
	if len(order) == 0 || len(items) <= 1 {
		return items
	}
	byKey := make(map[sidebarWorkspaceKey]sidebarWorkspaceItem, len(items))
	for _, item := range items {
		byKey[sidebarWorkspaceKey{connID: item.host.entry.ID, wsID: item.ws.ID}] = item
	}
	ordered := make([]sidebarWorkspaceItem, 0, len(items))
	used := make(map[sidebarWorkspaceKey]bool, len(items))
	for _, key := range order {
		if item, ok := byKey[key]; ok && !used[key] {
			ordered = append(ordered, item)
			used[key] = true
		}
	}
	for _, item := range items {
		key := sidebarWorkspaceKey{connID: item.host.entry.ID, wsID: item.ws.ID}
		if !used[key] {
			ordered = append(ordered, item)
		}
	}
	return ordered
}

// workspaceDropSlot resolves a pointer position during a workspace drag to an
// insertion slot in [0..len(cards)], handling 1- and 2-column grids as well as
// gaps and top/bottom edges of the workspace section.
func workspaceDropSlot(cards []sidebarWorkspaceCardLayout, gridRect image.Rectangle, p image.Point, cols int) (int, bool) {
	if len(cards) == 0 {
		return 0, false
	}
	if !gridRect.Empty() {
		// Allow slight vertical slack above the first row and below the last row.
		if p.X < gridRect.Min.X || p.X > gridRect.Max.X || p.Y < gridRect.Min.Y-28 || p.Y > gridRect.Max.Y+28 {
			return 0, false
		}
	}
	if p.Y < cards[0].rect.Min.Y {
		return 0, true
	}
	if p.Y > cards[len(cards)-1].rect.Max.Y {
		return len(cards), true
	}
	bestIdx := 0
	bestDist := int(^uint(0) >> 1)
	for i, card := range cards {
		if p.In(card.rect) {
			bestIdx = i
			bestDist = 0
			break
		}
		cx := (card.rect.Min.X + card.rect.Max.X) / 2
		cy := (card.rect.Min.Y + card.rect.Max.Y) / 2
		dx := p.X - cx
		dy := p.Y - cy
		// Weight vertical row alignment slightly higher than horizontal offset.
		dist := dx*dx + dy*dy*2
		if dist < bestDist {
			bestDist = dist
			bestIdx = i
		}
	}
	card := cards[bestIdx].rect
	if cols > 1 {
		if p.X < card.Min.X+card.Dx()/2 {
			return bestIdx, true
		}
		return bestIdx + 1, true
	}
	if p.Y < card.Min.Y+card.Dy()/2 {
		return bestIdx, true
	}
	return bestIdx + 1, true
}

func workspaceMoveIndex(oldIdx, insertSlot, count int) int {
	if count <= 1 {
		return 0
	}
	finalIdx := insertSlot
	if insertSlot > oldIdx {
		finalIdx = insertSlot - 1
	}
	if finalIdx < 0 {
		return 0
	}
	if finalIdx >= count {
		return count - 1
	}
	return finalIdx
}

func (w *EbitengineWindow) finishWorkspaceDrag(c *WorkspaceClient, d *nativeDrag, p image.Point) {
	if c == nil || d == nil {
		return
	}
	draggedKey := sidebarWorkspaceKey{connID: nativeUUID(d.hit.Label), wsID: d.hit.ID}
	c.layoutMu.Lock()
	cards := append([]sidebarWorkspaceCardLayout(nil), w.sidebarWorkspaceCards...)
	gridRect := w.sidebarWorkspaceGridRect
	cols := w.sidebarWorkspaceCols
	inAllMode := w.sidebarHostFilter == uuid.Nil
	oldIdx := -1
	for i, card := range cards {
		if card.key == draggedKey {
			oldIdx = i
			break
		}
	}
	insertSlot, ok := workspaceDropSlot(cards, gridRect, p, cols)
	if !ok || oldIdx < 0 {
		c.layoutMu.Unlock()
		return
	}
	finalIdx := workspaceMoveIndex(oldIdx, insertSlot, len(cards))
	if finalIdx == oldIdx {
		c.layoutMu.Unlock()
		return
	}
	visibleKeys := make([]sidebarWorkspaceKey, 0, len(cards))
	for i, card := range cards {
		if i != oldIdx {
			visibleKeys = append(visibleKeys, card.key)
		}
	}
	visibleKeys = append(visibleKeys, sidebarWorkspaceKey{})
	copy(visibleKeys[finalIdx+1:], visibleKeys[finalIdx:])
	visibleKeys[finalIdx] = draggedKey

	// Compute the dragged workspace's new index within its own host.
	withinHostIdx := 0
	for i := 0; i < finalIdx; i++ {
		if visibleKeys[i].connID == draggedKey.connID {
			withinHostIdx++
		}
	}

	if inAllMode {
		// Merge any folded/hidden workspaces after the reordered visible set.
		seen := make(map[sidebarWorkspaceKey]bool, len(visibleKeys))
		merged := make([]sidebarWorkspaceKey, 0, len(visibleKeys)+len(w.sidebarWorkspaceOrder))
		for _, k := range visibleKeys {
			merged = append(merged, k)
			seen[k] = true
		}
		for _, k := range w.sidebarWorkspaceOrder {
			if !seen[k] {
				merged = append(merged, k)
				seen[k] = true
			}
		}
		if w.multi != nil {
			for _, host := range w.hosts() {
				for _, ws := range host.state.Workspaces {
					k := sidebarWorkspaceKey{connID: host.entry.ID, wsID: ws.ID}
					if !seen[k] {
						merged = append(merged, k)
						seen[k] = true
					}
				}
			}
		}
		w.sidebarWorkspaceOrder = merged
	} else if len(w.sidebarWorkspaceOrder) > 0 {
		// Keep All-mode custom order consistent with single-host reorders.
		visSet := make(map[sidebarWorkspaceKey]bool, len(visibleKeys))
		for _, k := range visibleKeys {
			visSet[k] = true
		}
		nextVis := 0
		for i, k := range w.sidebarWorkspaceOrder {
			if visSet[k] && nextVis < len(visibleKeys) {
				w.sidebarWorkspaceOrder[i] = visibleKeys[nextVis]
				nextVis++
			}
		}
	}
	c.layoutMu.Unlock()

	if w.multi != nil {
		if view := w.connectionView(draggedKey.connID); view != nil && view.session != nil {
			view.mu.RLock()
			currentIdx := -1
			for i, ws := range view.state.Workspaces {
				if ws.ID == draggedKey.wsID {
					currentIdx = i
					break
				}
			}
			view.mu.RUnlock()
			if currentIdx != withinHostIdx {
				_ = view.session.DispatchAsync(map[string]any{"type": "workspace.reorder", "workspace_id": draggedKey.wsID, "index": withinHostIdx})
			}
		}
	}
	w.invalidateOutput()
}

func (w *EbitengineWindow) measureUIText(family string, size float64, bold bool, value string) int {
	if value == "" {
		return 0
	}
	if w.fonts == nil {
		return len([]rune(value)) * max(1, w.dp(size*0.6))
	}
	face := w.fonts.face(family, float64(w.dp(size)), false, bold, false)
	tw, _ := text.Measure(value, face, 0)
	return int(tw)
}

const (
	defaultSidebarAgentsRatio = 0.44
	minSidebarAgentsRatio     = 0.15
	maxSidebarAgentsRatio     = 0.85
)

func (w *EbitengineWindow) effectiveSidebarAgentsRatio() float64 {
	r := w.sidebarAgentsRatio
	if r <= 0 {
		r = defaultSidebarAgentsRatio
	}
	return min(maxSidebarAgentsRatio, max(minSidebarAgentsRatio, r))
}

// effectiveSidebarAgentsCollapsed resolves whether the Agents section is
// currently collapsed. When there are no agents and the user has not manually
// toggled the section, it auto-docks (collapses) at the bottom; when agents
// appear again, it auto-restores to the saved proportion.
func (w *EbitengineWindow) effectiveSidebarAgentsCollapsed(hasAgents, split bool) bool {
	if split {
		return false
	}
	if !w.sidebarAgentsHadItems && hasAgents {
		w.sidebarAgentsHadItems = true
		w.sidebarAgentsManualState = false
		w.sidebarAgentsCollapsed = false
	} else if w.sidebarAgentsHadItems && !hasAgents {
		w.sidebarAgentsHadItems = false
		w.sidebarAgentsManualState = false
		w.sidebarAgentsCollapsed = true
	} else if !hasAgents && !w.sidebarAgentsManualState {
		w.sidebarAgentsCollapsed = true
	}
	return w.sidebarAgentsCollapsed
}

// allocateSidebarHeights caps Hosts, Workspaces, and Agents at 1:5:4 maximum
// shares (10% / 50% / 40%) of usableH. Sections with less content shrink to
// their actual height, and no section ever exceeds its maximum share.
func allocateSidebarHeights(usableH int, needs [3]int) [3]int {
	if usableH <= 0 {
		return [3]int{}
	}
	caps := [3]int{usableH * 1 / 10, usableH * 5 / 10, 0}
	caps[2] = max(0, usableH-caps[0]-caps[1])

	var h [3]int
	for i := 0; i < 3; i++ {
		if needs[i] > 0 {
			h[i] = min(needs[i], caps[i])
		}
	}
	return h
}

// allocateSidebarAccordion divides totalH (from sectionsTop to sectionsBottom)
// into Hosts (top, capped at 10%), Workspaces, and Agents (collapsible
// accordion with a draggable split ratio when both are expanded).
// Returned pairs are [minY, maxY] offsets relative to sectionsTop.
func allocateSidebarAccordion(totalH, hostsNeedH, headerH, sepGap, minExpandedBodyH int, wsCollapsed, agentsCollapsed bool, agentsRatio float64) (hostsY, wsY, agentsY [2]int, showSash bool) {
	if totalH <= 0 {
		return [2]int{}, [2]int{}, [2]int{}, false
	}
	hostsMaxH := totalH / 10
	hostsH := min(max(0, hostsNeedH), hostsMaxH)
	hostsY = [2]int{0, hostsH}

	bodyTop := min(totalH, hostsH+sepGap)
	bodyH := max(0, totalH-bodyTop)
	if bodyH == 0 {
		return hostsY, [2]int{bodyTop, bodyTop}, [2]int{bodyTop, bodyTop}, false
	}
	avail := max(0, bodyH-sepGap)
	switch {
	case !wsCollapsed && agentsCollapsed:
		agentsH := min(headerH, avail)
		wsH := max(0, avail-agentsH)
		wsY = [2]int{bodyTop, bodyTop + wsH}
		agentsY = [2]int{totalH - agentsH, totalH}
		return hostsY, wsY, agentsY, false
	case wsCollapsed && !agentsCollapsed:
		wsH := min(headerH, avail)
		wsY = [2]int{bodyTop, bodyTop + wsH}
		agentsTop := min(totalH, bodyTop+wsH+sepGap)
		agentsY = [2]int{agentsTop, totalH}
		return hostsY, wsY, agentsY, false
	case wsCollapsed && agentsCollapsed:
		wsH := min(headerH, avail)
		agentsH := min(headerH, max(0, avail-wsH))
		wsY = [2]int{bodyTop, bodyTop + wsH}
		agentsTop := min(totalH, bodyTop+wsH+sepGap)
		agentsY = [2]int{agentsTop, min(totalH, agentsTop+agentsH)}
		return hostsY, wsY, agentsY, false
	default:
		ratio := agentsRatio
		if ratio <= 0 {
			ratio = defaultSidebarAgentsRatio
		}
		ratio = min(maxSidebarAgentsRatio, max(minSidebarAgentsRatio, ratio))
		minSecH := min(avail/2, headerH+max(0, minExpandedBodyH))
		agentsH := int(math.Round(float64(avail) * ratio))
		agentsH = min(max(agentsH, minSecH), max(minSecH, avail-minSecH))
		wsH := max(0, avail-agentsH)
		wsY = [2]int{bodyTop, bodyTop + wsH}
		agentsTop := min(totalH, bodyTop+wsH+sepGap)
		agentsY = [2]int{agentsTop, min(totalH, agentsTop+agentsH)}
		return hostsY, wsY, agentsY, avail > 2*headerH
	}
}

func drawSectionChevron(dst *ebiten.Image, center image.Point, size int, expanded bool, clr color.NRGBA, scale float64) {
	if dst == nil || size <= 0 {
		return
	}
	cx, cy := float32(center.X), float32(center.Y)
	half := float32(size) * 0.45
	stroke := float32(max(1.2, scale*1.15))
	if expanded {
		// Downward chevron: v
		vector.StrokeLine(dst, cx-half, cy-half*0.5, cx, cy+half*0.55, stroke, clr, true)
		vector.StrokeLine(dst, cx, cy+half*0.55, cx+half, cy-half*0.5, stroke, clr, true)
	} else {
		// Rightward chevron: >
		vector.StrokeLine(dst, cx-half*0.45, cy-half, cx+half*0.55, cy, stroke, clr, true)
		vector.StrokeLine(dst, cx+half*0.55, cy, cx-half*0.45, cy+half, stroke, clr, true)
	}
}

func (w *EbitengineWindow) drawSidebar(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, bg color.NRGBA) {
	cfg := c.currentConfig()
	u := cfg.UI
	t := cfg.Theme
	v := w.view(c)
	// Controls added below take precedence over the blank draggable surface.
	w.hit(c, r, hitTitlebar, uuid.Nil, "sidebar-background")
	fg := configColor(t.UIForeground, 0xececef)
	muted := mixColor(bg, fg, .48)
	subtle := mixColor(bg, fg, .34)
	hairline := mixColor(bg, fg, .10)
	accent := configColor(t.Accent, 0x8eaeed)

	nativeRect(dst, r, bg)
	nativeRect(dst, image.Rect(r.Max.X-1, r.Min.Y, r.Max.X, r.Max.Y), hairline)

	padX := w.dp(float64(u.SidebarMargin))
	hosts := w.hosts()
	hostPalette := buildHostPalette(hosts, t)
	activeID := w.multi.ActiveConnectionID()

	// Validate host filter against live hosts.
	if w.sidebarHostFilter != uuid.Nil {
		found := false
		for _, h := range hosts {
			if h.entry.ID == w.sidebarHostFilter {
				found = true
				break
			}
		}
		if !found {
			w.sidebarHostFilter = uuid.Nil
		}
	}

	// Footer pinned at the bottom of sidebar: + Connect remote & + New workspace (respecting configured button heights).
	remoteHeight := w.dp(float64(u.SidebarRemoteButtonHeight))
	workspaceHeight := w.dp(float64(u.SidebarWorkspaceButtonHeight))
	buttonGap := w.dp(8)
	bottom := r.Max.Y - w.dp(8)
	footerTop := bottom - workspaceHeight - buttonGap - remoteHeight

	sectionsTop := r.Min.Y + w.dp(6)
	sectionsBottom := max(sectionsTop, footerTop-w.dp(8))
	sepGap := w.dp(float64(u.SidebarHostWorkspaceGap))

	drawOverflowIndicators := func(secRect image.Rectangle, scroll, maxScroll int, sectionName string) {
		if secRect.Empty() || maxScroll <= 0 {
			return
		}
		indH := w.dp(14)
		pillW := w.dp(34)
		cx := (secRect.Min.X + secRect.Max.X) / 2
		triSize := max(6, w.dp(7))
		if scroll > 0 {
			upRect := image.Rect(cx-pillW/2, secRect.Min.Y+w.dp(1), cx+pillW/2, min(secRect.Max.Y, secRect.Min.Y+w.dp(1)+indH))
			pillBg := mixColor(bg, fg, .12)
			triClr := mixColor(bg, fg, .78)
			if w.mouse.In(upRect) {
				pillBg = mixColor(bg, fg, .20)
				triClr = fg
			}
			w.round(dst, upRect, w.dp(5), pillBg)
			drawScrollTriangle(dst, image.Pt(cx, (upRect.Min.Y+upRect.Max.Y)/2), triSize, "up", triClr)
			w.hit(c, upRect, hitSidebarScrollUp, uuid.Nil, sectionName)
		}
		if scroll < maxScroll {
			downRect := image.Rect(cx-pillW/2, max(secRect.Min.Y, secRect.Max.Y-w.dp(1)-indH), cx+pillW/2, secRect.Max.Y-w.dp(1))
			pillBg := mixColor(bg, fg, .12)
			triClr := mixColor(bg, fg, .78)
			if w.mouse.In(downRect) {
				pillBg = mixColor(bg, fg, .20)
				triClr = fg
			}
			w.round(dst, downRect, w.dp(5), pillBg)
			drawScrollTriangle(dst, image.Pt(cx, (downRect.Min.Y+downRect.Max.Y)/2), triSize, "down", triClr)
			w.hit(c, downRect, hitSidebarScrollDown, uuid.Nil, sectionName)
		}
	}

	// Pre-layout Host switcher pills to measure Hosts content height.
	pillH := w.dp(float64(u.SidebarHostHeaderHeight))
	pillRadius := w.dp(float64(u.SidebarCardRadius))
	pillGap := w.dp(4)
	maxX := r.Max.X - padX

	type hostPill struct {
		id      uuid.UUID
		label   string
		kind    string
		color   color.NRGBA
		offline bool
		remote  bool
		rect    image.Rectangle
	}
	pills := make([]hostPill, 0, len(hosts)+1)
	pills = append(pills, hostPill{id: uuid.Nil, label: c.tr("All"), kind: "all"})
	for _, host := range hosts {
		name := host.entry.Name
		if host.entry.Kind == "local" {
			name = c.tr("Local")
		}
		offline := host.entry.Status != "" && host.entry.Status != "connected" && host.entry.Status != "online"
		pills = append(pills, hostPill{
			id:      host.entry.ID,
			label:   name,
			kind:    host.entry.Kind,
			color:   hostAccentColor(host.entry, hostPalette, offline, t),
			offline: offline,
			remote:  host.entry.Kind == "remote",
		})
	}
	px := r.Min.X + padX
	py := 0
	for i := range pills {
		pill := &pills[i]
		tw := w.measureUIText(u.UIFontFamily, float64(u.SidebarHostFontSize), true, pill.label)
		pw := tw + w.dp(16)
		if pill.offline {
			pw += w.dp(10)
		}
		if pill.remote {
			pw += w.dp(14)
		}
		pw = min(pw, max(w.dp(44), maxX-(r.Min.X+padX)))
		if px > r.Min.X+padX && px+pw > maxX {
			px = r.Min.X + padX
			py += pillH + pillGap
		}
		pill.rect = image.Rect(px, py, min(maxX, px+pw), py+pillH)
		px = pill.rect.Max.X + pillGap
	}
	hostsContentH := py + pillH + w.dp(4)

	split := u.SidebarAgentMode == "split"

	// Collect visible hosts according to filter.
	visibleHosts := hosts
	if w.sidebarHostFilter != uuid.Nil {
		visibleHosts = nil
		for _, h := range hosts {
			if h.entry.ID == w.sidebarHostFilter {
				visibleHosts = append(visibleHosts, h)
				break
			}
		}
	}
	inAllMode := w.sidebarHostFilter == uuid.Nil

	// Flatten workspaces and partition agents across visibleHosts.
	var wsItems []sidebarWorkspaceItem
	var needsYou, working, otherAgents []sidebarAgentItem
	for _, host := range visibleHosts {
		offline := host.entry.Status != "" && host.entry.Status != "connected" && host.entry.Status != "online"
		hostClr := hostAccentColor(host.entry, hostPalette, offline, t)
		agents := host.view.sidebarAgents(host.state)
		for _, ws := range host.state.Workspaces {
			runCount := 0
			for _, a := range agents {
				if a.workspace == ws.ID && a.running {
					runCount++
				}
			}
			selected := host.entry.ID == activeID && host.state.ActiveWorkspace != nil && *host.state.ActiveWorkspace == ws.ID
			wsItems = append(wsItems, sidebarWorkspaceItem{
				host:          host,
				ws:            ws,
				hostColor:     hostClr,
				runningAgents: runCount,
				longRuns:      w.longRunWorkspaces[longRunLocation{connection: host.entry.ID, workspace: ws.ID}],
				selected:      selected,
				offline:       offline,
			})
		}
		if !split {
			for _, a := range agents {
				focused := host.entry.ID == activeID && host.state.FocusedPane != nil && *host.state.FocusedPane == a.pane
				item := sidebarAgentItem{host: host, agent: a, hostColor: hostClr, focused: focused, offline: offline}
				effStatus := a.status
				if offline {
					effStatus = "Offline"
				}
				switch effStatus {
				case "Paused", "Error":
					needsYou = append(needsYou, item)
				case "Running":
					working = append(working, item)
				default:
					otherAgents = append(otherAgents, item)
				}
			}
		}
	}

	// Also include persisted Water-managed TUI sessions as Agents in the sidebar.
	if !split {
		w.chatMu.Lock()
		type managedSnap struct {
			id          uuid.UUID
			wsID        uuid.UUID
			provider    string
			snap        protocolSnapshot
			isSelected  bool
		}
		var managed []managedSnap
		for _, id := range w.chatSessionOrder {
			sess := w.chatSessions[id]
			if sess != nil && sess.isActive() {
				sel := w.workspaceActiveAgent != nil && w.workspaceActiveAgent[sess.workspaceID] == id
				managed = append(managed, managedSnap{
					id:         id,
					wsID:       sess.workspaceID,
					provider:   sess.provider,
					snap:       sess.snapshot(),
					isSelected: sel,
				})
			}
		}
		w.chatMu.Unlock()
		for _, ms := range managed {
			var host nativeHost
			var wsTitle string
			matchedHost := false
			for _, h := range visibleHosts {
				for _, ws := range h.state.Workspaces {
					if ws.ID == ms.wsID {
						host = h
						wsTitle = ws.Title
						matchedHost = true
						break
					}
				}
				if matchedHost {
					break
				}
			}
			if !matchedHost {
				continue
			}
			label := chatProviderDisplayName(ms.provider)
			if ms.snap.model != "" {
				m := ms.snap.model
				if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
					m = m[idx+1:]
				}
				label += " · " + m
			}
			status := "Idle"
			switch ms.snap.phase {
			case tuiPhaseWaitingUser:
				status = "Paused"
			case tuiPhaseRunning, tuiPhaseSubmitting:
				status = "Running"
			case tuiPhaseBooting, tuiPhaseReady:
				status = "Idle"
			case tuiPhaseExited:
				status = "Offline"
			}
			focused := ms.isSelected && w.isChatVisible() && w.currentRightPanelTab() == "agent" && host.state.ActiveWorkspace != nil && *host.state.ActiveWorkspace == ms.wsID
			item := sidebarAgentItem{
				host:      host,
				hostColor: hostAccentColor(host.entry, hostPalette, false, t),
				agent: nativeAgent{
					kind:          ms.provider,
					label:         label,
					workspace:     ms.wsID,
					workspaceName: wsTitle,
					status:        status,
					running:       status == "Running" || status == "Paused",
				},
				focused:    focused,
				managedID:  ms.id,
				managedWS:  ms.wsID,
				managedSub: wsTitle,
			}
			switch status {
			case "Paused", "Error":
				needsYou = append(needsYou, item)
			case "Running":
				working = append(working, item)
			default:
				otherAgents = append(otherAgents, item)
			}
		}
	}

	if inAllMode {
		wsItems = orderSidebarWorkspaces(wsItems, w.sidebarWorkspaceOrder)
	}

	// Compute content heights for Workspaces & Agents, then allocate accordion heights.
	visibleWS := wsItems
	sectionW := max(1, r.Dx()-1)
	cols := 2
	if sectionW < w.dp(190) {
		cols = 1
	}
	cardGap := w.dp(float64(u.SidebarCardGap))
	cardH := w.dp(float64(u.SidebarHeaderHeight))
	cardRadius := w.dp(float64(u.SidebarWorkspaceRadius))
	sectionHdrH := w.dp(22)
	hdrPad := w.dp(4)
	agentRowH := w.dp(float64(u.SidebarAgentRowHeight))
	agentRowGap := w.dp(float64(u.SidebarAgentRowGap))
	sectionGap := w.dp(10)

	wsHeaderH := sectionHdrH + hdrPad
	wsRows := (len(visibleWS) + cols - 1) / cols
	wsCardsContentH := 0
	if wsRows > 0 {
		wsCardsContentH = wsRows*cardH + max(0, wsRows-1)*cardGap + w.dp(6)
	}

	totalAgents := len(needsYou) + len(working) + len(otherAgents)
	hasAgents := totalAgents > 0
	agentsHeaderH := sectionHdrH + hdrPad
	agentsRowsContentH := 0
	if !split && hasAgents {
		onlyOther := len(needsYou) == 0 && len(working) == 0
		addGroupHeight := func(count int, withSubHeader bool) {
			if count == 0 {
				return
			}
			if agentsRowsContentH > 0 {
				agentsRowsContentH += sectionGap
			}
			if withSubHeader {
				agentsRowsContentH += sectionHdrH + w.dp(2)
			}
			agentsRowsContentH += count*(agentRowH+agentRowGap)
		}
		addGroupHeight(len(needsYou), true)
		addGroupHeight(len(working), true)
		addGroupHeight(len(otherAgents), !onlyOther)
		agentsRowsContentH += w.dp(6)
	}

	wsCollapsed := w.sidebarWorkspacesCollapsed
	agentsCollapsed := w.effectiveSidebarAgentsCollapsed(hasAgents, split)
	totalH := max(0, sectionsBottom-sectionsTop)
	hostsY, wsY, agentsY, showSash := allocateSidebarAccordion(
		totalH,
		hostsContentH,
		sectionHdrH,
		sepGap,
		w.dp(44),
		wsCollapsed,
		agentsCollapsed,
		w.effectiveSidebarAgentsRatio(),
	)

	hostsRect := image.Rect(r.Min.X, sectionsTop+hostsY[0], r.Max.X-1, sectionsTop+hostsY[1])
	wsRect := image.Rect(r.Min.X, sectionsTop+wsY[0], r.Max.X-1, sectionsTop+wsY[1])
	agentsRect := image.Rect(r.Min.X, sectionsTop+agentsY[0], r.Max.X-1, sectionsTop+agentsY[1])
	w.sidebarBodyRect = image.Rect(r.Min.X, sectionsTop+wsY[0], r.Max.X-1, sectionsBottom)
	w.sidebarSectionSepGap = sepGap

	drawSectionHeader := func(hdrRect image.Rectangle, title string, expanded bool, count int, kind automationHitKind, label string) {
		if hdrRect.Empty() {
			return
		}
		rowRect := image.Rect(hdrRect.Min.X+w.dp(4), hdrRect.Min.Y, hdrRect.Max.X-w.dp(4), hdrRect.Max.Y)
		hovered := w.mouse.In(rowRect)
		if hovered {
			w.round(dst, rowRect, w.dp(5), mixColor(bg, fg, .06))
		}
		chevCenter := image.Pt(hdrRect.Min.X+padX+w.dp(4), (hdrRect.Min.Y+hdrRect.Max.Y)/2)
		chevClr := subtle
		titleClr := subtle
		if hovered {
			chevClr = muted
			titleClr = fg
		}
		drawSectionChevron(dst, chevCenter, w.dp(8), expanded, chevClr, w.scale)
		textMinX := hdrRect.Min.X + padX + w.dp(14)
		textMaxX := hdrRect.Max.X - padX
		if count > 0 && !expanded {
			cntText := fmt.Sprint(count)
			cntW := w.measureUIText(u.UIFontFamily, 9.5, false, cntText) + w.dp(8)
			cntRect := image.Rect(max(textMinX, textMaxX-cntW), hdrRect.Min.Y, textMaxX, hdrRect.Max.Y)
			w.sidebarLabel(dst, c, cntRect, cntText, 9.5, muted, false, "right")
			textMaxX = cntRect.Min.X - w.dp(4)
		}
		w.sidebarLabel(dst, c, image.Rect(textMinX, hdrRect.Min.Y, max(textMinX, textMaxX), hdrRect.Max.Y), title, 10.5, titleClr, false, "left")
		w.hit(c, rowRect, kind, uuid.Nil, label)
	}

	// Section 0 (max 10%): Scrollable Host switcher pills.
	v.sidebarHostsRect = hostsRect
	v.sidebarHostsContentHeight = hostsContentH
	hostsMaxScroll := max(0, hostsContentH-hostsRect.Dy())
	w.sidebarHostsScroll = min(max(0, w.sidebarHostsScroll), hostsMaxScroll)
	v.sidebarHostsScroll = w.sidebarHostsScroll

	var hostsImg *ebiten.Image
	if dst != nil && !hostsRect.Empty() {
		hostsImg = dst.SubImage(hostsRect.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	hostsHitStart := len(c.hitRegions)
	for _, pill := range pills {
		pr := pill.rect.Add(image.Pt(0, hostsRect.Min.Y-w.sidebarHostsScroll))
		if pr.Max.Y < hostsRect.Min.Y || pr.Min.Y > hostsRect.Max.Y {
			continue
		}
		selected := w.sidebarHostFilter == pill.id
		borderW := max(1, w.dp(1))
		if pill.kind != "all" {
			if selected {
				w.roundBordered(hostsImg, pr, pillRadius, borderW, mixColor(bg, pill.color, .75), configColor(t.SidebarConnectionActiveBackground, 0x2a2a2f))
			} else if w.mouse.In(pr) && pr.Overlaps(hostsRect) {
				w.roundBordered(hostsImg, pr, pillRadius, borderW, mixColor(bg, pill.color, .45), mixColor(bg, fg, .06))
			} else {
				w.roundBordered(hostsImg, pr, pillRadius, borderW, mixColor(bg, pill.color, .28), configColor(t.SidebarConnectionBackground, 0x1f1f22))
			}
		} else if selected {
			w.roundBordered(hostsImg, pr, pillRadius, borderW, configColor(t.SidebarConnectionActiveBorder, 0x44444d), configColor(t.SidebarConnectionActiveBackground, 0x2a2a2f))
		} else if w.mouse.In(pr) && pr.Overlaps(hostsRect) {
			w.round(hostsImg, pr, pillRadius, mixColor(bg, fg, .06))
		}
		labelMinX := pr.Min.X + w.dp(7)
		labelMaxX := pr.Max.X - w.dp(7)
		if pill.offline {
			dotClr := configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
			if hostsImg != nil {
				vector.FillCircle(hostsImg, float32(labelMinX+w.dp(3)), float32(pr.Min.Y+pr.Dy()/2), float32(max(2, w.dp(2.5))), dotClr, true)
			}
			labelMinX += w.dp(9)
		}
		if pill.remote {
			labelMaxX -= w.dp(14)
		}
		lblClr := muted
		if pill.offline {
			lblClr = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
		} else if selected {
			lblClr = fg
		} else if pill.kind != "all" {
			lblClr = mixColor(fg, pill.color, .35)
		}
		w.sidebarLabel(hostsImg, c, image.Rect(labelMinX, pr.Min.Y, max(labelMinX, labelMaxX), pr.Max.Y), pill.label, u.SidebarHostFontSize, lblClr, selected, "left")
		w.hit(c, pr, hitSidebarHostFilter, pill.id, pill.kind)
		if pill.remote {
			dr := image.Rect(pr.Max.X-w.dp(18), pr.Min.Y, pr.Max.X-w.dp(2), pr.Max.Y)
			w.centeredLabel(hostsImg, c, dr, "×", 10.5, muted, false)
			w.hit(c, dr, hitDisconnectConnection, pill.id, "")
		}
	}
	for i := hostsHitStart; i < len(c.hitRegions); i++ {
		c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(hostsRect)
	}
	drawOverflowIndicators(hostsRect, w.sidebarHostsScroll, hostsMaxScroll, "hosts")
	nativeRect(dst, image.Rect(r.Min.X+padX, hostsRect.Max.Y+sepGap/2, r.Max.X-padX, hostsRect.Max.Y+sepGap/2+1), hairline)

	// Section 1: Collapsible "Workspaces" header + scrollable 2-column card grid.
	if wsRect.Dy() > 0 {
		wsHdrRect := image.Rect(wsRect.Min.X, wsRect.Min.Y, wsRect.Max.X, min(wsRect.Max.Y, wsRect.Min.Y+sectionHdrH))
		drawSectionHeader(wsHdrRect, c.tr("Workspaces"), !wsCollapsed, len(visibleWS), hitSidebarToggleWorkspaces, "workspaces")
	}
	if !wsCollapsed {
		wsListRect := image.Rect(wsRect.Min.X, min(wsRect.Max.Y, wsRect.Min.Y+wsHeaderH), wsRect.Max.X, wsRect.Max.Y)
		v.sidebarWorkspacesRect = wsListRect
		v.sidebarRect = wsListRect
		v.sidebarWorkspacesContentHeight = wsCardsContentH
		v.sidebarContentHeight = wsCardsContentH
		wsMaxScroll := max(0, wsCardsContentH-wsListRect.Dy())

		if w.sidebarRevealPending {
			w.sidebarRevealPending = false
			if wsListRect.Dy() > 0 {
				for i, item := range visibleWS {
					if item.host.entry.ID == w.sidebarRevealWorkspace.connID && item.ws.ID == w.sidebarRevealWorkspace.wsID {
						rowIdx := i / cols
						cardTop := rowIdx * (cardH + cardGap)
						cardBottom := cardTop + cardH
						if cardTop < w.sidebarWorkspacesScroll {
							w.sidebarWorkspacesScroll = cardTop
						} else if cardBottom > w.sidebarWorkspacesScroll+wsListRect.Dy() {
							w.sidebarWorkspacesScroll = cardBottom - wsListRect.Dy()
						}
						break
					}
				}
			}
		}

		w.sidebarWorkspacesScroll = min(max(0, w.sidebarWorkspacesScroll), wsMaxScroll)
		v.sidebarWorkspacesScroll = w.sidebarWorkspacesScroll
		v.sidebarScroll = w.sidebarWorkspacesScroll

		var wsImg *ebiten.Image
		if dst != nil && !wsListRect.Empty() {
			wsImg = dst.SubImage(wsListRect.Intersect(dst.Bounds())).(*ebiten.Image)
		}
		wsHitStart := len(c.hitRegions)
		y := wsListRect.Min.Y - w.sidebarWorkspacesScroll

		gridW := max(1, wsListRect.Dx()-2*padX)
		cardW := (gridW - (cols-1)*cardGap) / cols
		gridTop := y
		wsCards := make([]sidebarWorkspaceCardLayout, 0, len(visibleWS))
		for i, item := range visibleWS {
			col := i % cols
			rowIdx := i / cols
			cx0 := wsListRect.Min.X + padX + col*(cardW+cardGap)
			cy0 := y + rowIdx*(cardH+cardGap)
			card := image.Rect(cx0, cy0, cx0+cardW, cy0+cardH)
			wsCards = append(wsCards, sidebarWorkspaceCardLayout{
				key:  sidebarWorkspaceKey{connID: item.host.entry.ID, wsID: item.ws.ID},
				rect: card,
			})

			hostClr := item.hostColor
			baseBg := configColor(t.SidebarWorkspaceBackground, 0x202023)
			baseBorder := configColor(t.SidebarConnectionInactiveBorder, 0x28282d)
			cardBg := baseBg
			cardBorder := mixColor(baseBorder, hostClr, .38)
			if item.selected {
				cardBg = configColor(t.SidebarWorkspaceActiveBackground, 0x2a2a2f)
				cardBorder = mixColor(baseBorder, hostClr, .82)
			} else if w.mouse.In(card) && card.Overlaps(wsListRect) {
				cardBg = mixColor(baseBg, fg, .05)
				cardBorder = mixColor(baseBorder, hostClr, .55)
			}
			if item.offline {
				cardBorder = configColor(t.SidebarConnectionOfflineBorder, 0x70444a)
			}
			if w.drag != nil && w.drag.kind == hitWorkspace && w.drag.moved && w.drag.hit.ID == item.ws.ID && w.drag.hit.Label == item.host.entry.ID.String() {
				cardBg = mixColor(cardBg, bg, .40)
			}
			w.roundBordered(wsImg, card, cardRadius, max(1, w.dp(1)), cardBorder, cardBg)

			// Left monogram icon tile tinted with the host's distinct color.
			iconSize := min(w.dp(24), max(w.dp(14), card.Dy()-w.dp(10)))
			iconRect := image.Rect(card.Min.X+w.dp(7), card.Min.Y+(card.Dy()-iconSize)/2, card.Min.X+w.dp(7)+iconSize, card.Min.Y+(card.Dy()+iconSize)/2)
			iconBg := mixColor(cardBg, hostClr, .20)
			w.round(wsImg, iconRect, w.dp(6), iconBg)
			w.centeredLabel(wsImg, c, iconRect, workspaceMonogram(item.ws.Title), 10.5, hostClr, true)

			// Right side: bold high-contrast title on top, optional subtitle (tabs + host tag) below.
			textMinX := iconRect.Max.X + w.dp(7)
			textMaxX := card.Max.X - w.dp(6)
			if item.offline {
				textMaxX -= w.dp(8)
			}
			titleClr := mixColor(cardBg, fg, .94)
			if item.selected {
				titleClr = fg
			}
			titleRect, subRect := workspaceCardTextRects(card, textMinX, textMaxX, u.SidebarShowWorkspaceSubtitle, w.dp(5), w.dp(1), w.dp(4))
			w.sidebarLabel(wsImg, c, titleRect, item.ws.Title, u.SidebarWorkspaceFontSize, titleClr, true, "left")

			if u.SidebarShowWorkspaceSubtitle {
				// Subtitle: tab count + running agents + host distinction in All mode.
				tabCount := len(item.ws.Tabs)
				subText := c.trf("%d tabs", tabCount)
				if tabCount == 1 {
					subText = c.tr("1 tab")
				} else if tabCount == 0 {
					subText = c.tr("0 tabs")
				}
				if u.SidebarShowAgentCount && item.runningAgents > 0 {
					subText += fmt.Sprintf(" · %d", item.runningAgents)
				}
				if inAllMode {
					hostLabel := c.tr("Local")
					if item.host.entry.Kind == "remote" {
						hostLabel = item.host.entry.Name
					}
					subText += " · " + hostLabel
				}
				subClr := muted
				if item.offline {
					subClr = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
				}
				w.sidebarLabel(wsImg, c, subRect, subText, 9.5, subClr, false, "left")
			}

			// Show status indicator dot only on connection error / offline state.
			if item.offline && wsImg != nil {
				errClr := configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
				vector.FillCircle(wsImg, float32(card.Max.X-w.dp(7)), float32(card.Min.Y+w.dp(8)), float32(max(2, w.dp(2.5))), errClr, true)
			}
			if item.longRuns > 0 {
				badge := image.Rect(card.Max.X-w.dp(20), card.Max.Y-w.dp(16), card.Max.X-w.dp(4), card.Max.Y-w.dp(4))
				w.round(wsImg, badge, w.dp(4), mixColor(cardBg, accent, .22))
				w.centeredLabel(wsImg, c, badge, fmt.Sprint(item.longRuns), 8.5, accent, true)
			}

			w.hit(c, card, hitWorkspace, item.ws.ID, item.host.entry.ID.String())
		}
		if wsRows > 0 {
			y += wsRows*cardH + max(0, wsRows-1)*cardGap
		}
		w.sidebarWorkspaceCards = wsCards
		w.sidebarWorkspaceCols = cols
		w.sidebarWorkspaceGridRect = image.Rect(wsListRect.Min.X, gridTop, wsListRect.Max.X, y).Intersect(wsListRect)

		// Clip workspace hit regions to wsListRect.
		for i := wsHitStart; i < len(c.hitRegions); i++ {
			c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(wsListRect)
		}

		// Workspace drag reorder indicator.
		if w.drag != nil && w.drag.kind == hitWorkspace && w.drag.moved && wsImg != nil {
			if slot, ok := workspaceDropSlot(w.sidebarWorkspaceCards, w.sidebarWorkspaceGridRect, w.mouse, w.sidebarWorkspaceCols); ok {
				indClr := configColor(t.SidebarDragIndicatorColor, 0x8eaeed)
				bar := max(2, w.dp(3))
				if w.sidebarWorkspaceCols > 1 {
					if slot < len(w.sidebarWorkspaceCards) {
						cr := w.sidebarWorkspaceCards[slot].rect
						x0 := cr.Min.X - cardGap/2 - bar/2
						nativeRect(wsImg, image.Rect(x0, cr.Min.Y+w.dp(4), x0+bar, cr.Max.Y-w.dp(4)), indClr)
					} else if len(w.sidebarWorkspaceCards) > 0 {
						cr := w.sidebarWorkspaceCards[len(w.sidebarWorkspaceCards)-1].rect
						x0 := cr.Max.X + cardGap/2 - bar/2
						nativeRect(wsImg, image.Rect(x0, cr.Min.Y+w.dp(4), x0+bar, cr.Max.Y-w.dp(4)), indClr)
					}
				} else {
					if slot < len(w.sidebarWorkspaceCards) {
						cr := w.sidebarWorkspaceCards[slot].rect
						y0 := cr.Min.Y - cardGap/2 - bar/2
						nativeRect(wsImg, image.Rect(cr.Min.X+w.dp(4), y0, cr.Max.X-w.dp(4), y0+bar), indClr)
					} else if len(w.sidebarWorkspaceCards) > 0 {
						cr := w.sidebarWorkspaceCards[len(w.sidebarWorkspaceCards)-1].rect
						y0 := cr.Max.Y + cardGap/2 - bar/2
						nativeRect(wsImg, image.Rect(cr.Min.X+w.dp(4), y0, cr.Max.X-w.dp(4), y0+bar), indClr)
					}
				}
			}
		}
		drawOverflowIndicators(wsListRect, w.sidebarWorkspacesScroll, wsMaxScroll, "workspaces")
	} else {
		w.sidebarRevealPending = false
		v.sidebarWorkspacesRect = image.Rectangle{}
		v.sidebarRect = image.Rectangle{}
		v.sidebarWorkspacesContentHeight = 0
		v.sidebarContentHeight = 0
		w.sidebarWorkspaceCards = nil
		w.sidebarWorkspaceGridRect = image.Rectangle{}
	}

	// Separator / draggable sash between Workspaces and Agents.
	if agentsRect.Dy() > 0 {
		sepY := agentsRect.Min.Y - sepGap/2
		if showSash {
			sashRect := image.Rect(r.Min.X, min(wsRect.Max.Y, agentsRect.Min.Y)-w.dp(2), r.Max.X-1, max(wsRect.Max.Y, agentsRect.Min.Y)+w.dp(2))
			sashActive := (w.drag != nil && w.drag.kind == hitSidebarSectionResize) || w.mouse.In(sashRect)
			if sashActive {
				nativeRect(dst, image.Rect(r.Min.X+w.dp(4), sepY, r.Max.X-w.dp(4), sepY+max(2, w.dp(2))), mixColor(bg, accent, .75))
			} else {
				nativeRect(dst, image.Rect(r.Min.X+padX, sepY, r.Max.X-padX, sepY+1), hairline)
			}
			w.hit(c, sashRect, hitSidebarSectionResize, uuid.Nil, "sidebar-section-resize")
		} else {
			nativeRect(dst, image.Rect(r.Min.X+padX, sepY, r.Max.X-padX, sepY+1), hairline)
		}
	}

	// Section 2: Collapsible "Agents" header (docked at bottom when empty) + scrollable Agents list.
	if split {
		v.sidebarAgentsRect = agentsRect
		v.sidebarAgentsContentHeight = 0
		lower := image.Rect(agentsRect.Min.X+padX, agentsRect.Min.Y, agentsRect.Max.X-padX, agentsRect.Max.Y)
		w.drawAgentShelf(c, dst, lower, visibleHosts, bg)
	} else if agentsRect.Dy() > 0 {
		agentsHdrRect := image.Rect(agentsRect.Min.X, agentsRect.Min.Y, agentsRect.Max.X, min(agentsRect.Max.Y, agentsRect.Min.Y+sectionHdrH))
		drawSectionHeader(agentsHdrRect, c.tr("Agents"), !agentsCollapsed, totalAgents, hitSidebarToggleAgents, "agents")
		if !agentsCollapsed {
			agentsListRect := image.Rect(agentsRect.Min.X, min(agentsRect.Max.Y, agentsRect.Min.Y+agentsHeaderH), agentsRect.Max.X, agentsRect.Max.Y)
			v.sidebarAgentsRect = agentsListRect
			v.sidebarAgentsContentHeight = agentsRowsContentH
			agentsMaxScroll := max(0, agentsRowsContentH-agentsListRect.Dy())
			w.sidebarAgentsScroll = min(max(0, w.sidebarAgentsScroll), agentsMaxScroll)
			v.sidebarAgentsScroll = w.sidebarAgentsScroll

			var agentsImg *ebiten.Image
			if dst != nil && !agentsListRect.Empty() {
				agentsImg = dst.SubImage(agentsListRect.Intersect(dst.Bounds())).(*ebiten.Image)
			}
			if !hasAgents {
				if !agentsListRect.Empty() {
					emptyRect := image.Rect(agentsListRect.Min.X+padX+w.dp(4), agentsListRect.Min.Y+w.dp(2), agentsListRect.Max.X-padX, min(agentsListRect.Max.Y, agentsListRect.Min.Y+w.dp(24)))
					w.sidebarLabel(agentsImg, c, emptyRect, c.tr("No active agents"), 10, subtle, false, "left")
				}
			} else {
				agentsHitStart := len(c.hitRegions)
				ay := agentsListRect.Min.Y - w.sidebarAgentsScroll
				firstGroup := true
				onlyOther := len(needsYou) == 0 && len(working) == 0
				drawAgentGroup := func(header string, items []sidebarAgentItem, groupKind string, showSubHeader bool) {
					if !firstGroup {
						ay += sectionGap
					}
					firstGroup = false
					if showSubHeader {
						w.sidebarLabel(agentsImg, c, image.Rect(agentsListRect.Min.X+padX, ay, agentsListRect.Max.X-padX, ay+sectionHdrH), header, 10, subtle, false, "left")
						ay += sectionHdrH + w.dp(2)
					}
					for _, it := range items {
						row := image.Rect(agentsListRect.Min.X+padX, ay, agentsListRect.Max.X-padX, ay+agentRowH)
						rowBg := color.NRGBA{}
						if it.focused {
							rowBg = configColor(t.SidebarAgentActiveBackground, 0x26262b)
						} else if w.mouse.In(row) && row.Overlaps(agentsListRect) {
							rowBg = mixColor(bg, fg, .04)
						}
						if rowBg.A > 0 {
							w.round(agentsImg, row, min(cardRadius, agentRowH/2), rowBg)
						}
						w.drawGroupedAgentRow(c, agentsImg, row, it, groupKind, inAllMode, bg, fg, muted, subtle, accent)
						if it.managedID != uuid.Nil {
							w.hit(c, row, hitManagedAgent, it.managedID, it.host.entry.ID.String()+":"+it.managedWS.String())
						} else {
							w.hit(c, row, hitAgent, it.agent.pane, it.host.entry.ID.String()+":"+it.agent.tab.String())
						}
						ay += agentRowH + agentRowGap
					}
				}
				if len(needsYou) > 0 {
					drawAgentGroup(c.tr("Needs you"), needsYou, "needs", true)
				}
				if len(working) > 0 {
					drawAgentGroup(c.tr("Working"), working, "working", true)
				}
				if len(otherAgents) > 0 {
					drawAgentGroup(c.tr("Other agents"), otherAgents, "other", !onlyOther)
				}
				for i := agentsHitStart; i < len(c.hitRegions); i++ {
					c.hitRegions[i].Rect = c.hitRegions[i].Rect.Intersect(agentsListRect)
				}
				drawOverflowIndicators(agentsListRect, w.sidebarAgentsScroll, agentsMaxScroll, "agents")
			}
		} else {
			v.sidebarAgentsRect = image.Rectangle{}
			v.sidebarAgentsContentHeight = 0
			v.sidebarAgentsScroll = 0
		}
	} else {
		v.sidebarAgentsRect = image.Rectangle{}
		v.sidebarAgentsContentHeight = 0
		v.sidebarAgentsScroll = 0
	}

	// Pinned bottom action buttons: + Connect remote & + New workspace.
	nativeRect(dst, image.Rect(r.Min.X+padX, footerTop-w.dp(5), r.Max.X-padX, footerTop-w.dp(4)), hairline)
	rmBtn := image.Rect(r.Min.X+padX, footerTop, r.Max.X-padX, footerTop+remoteHeight)
	wsBtn := image.Rect(r.Min.X+padX, bottom-workspaceHeight, r.Max.X-padX, bottom)
	drawFooterBtn := func(br image.Rectangle, label string, kind automationHitKind, fontSize float32) {
		btnBg := mixColor(bg, fg, .04)
		if w.mouse.In(br) {
			btnBg = mixColor(bg, fg, .09)
		}
		w.round(dst, br, w.dp(7), mixColor(bg, fg, .11))
		w.round(dst, br.Inset(1), w.dp(6), btnBg)
		w.centeredLabel(dst, c, br.Inset(w.dp(2)), c.tr(label), float64(fontSize), muted, false)
		w.hit(c, br, kind, uuid.Nil, "")
	}
	drawFooterBtn(rmBtn, "+ Connect remote", hitNewRemote, u.SidebarRemoteButtonFontSize)
	drawFooterBtn(wsBtn, "+ New workspace", hitNewWorkspace, u.SidebarWorkspaceButtonFontSize)
}

func (w *EbitengineWindow) drawGroupedAgentRow(c *WorkspaceClient, dst *ebiten.Image, row image.Rectangle, it sidebarAgentItem, groupKind string, inAllMode bool, bg, fg, muted, subtle, accent color.NRGBA) {
	cfg := c.currentConfig()
	u, t := cfg.UI, cfg.Theme
	a := it.agent
	statusColor := configColor(t.AgentColors[a.kind], 0x8eaeed)
	if a.profile != nil && a.profile.Color != "" {
		statusColor = configColor(a.profile.Color, 0x8eaeed)
	}
	effStatus := a.status
	if it.offline {
		effStatus = "Offline"
		statusColor = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
	} else if a.status == "Paused" {
		statusColor = color.NRGBA{R: 0xe5, G: 0x95, B: 0x4b, A: 0xff}
	} else if a.status == "Error" {
		statusColor = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
	} else if !a.running || a.status == "Idle" {
		statusColor = mixColor(statusColor, fg, .45)
	}

	// Left status icon.
	rowPad := min(w.dp(float64(u.SidebarAgentRowPadding)), max(0, row.Dx()/8))
	icon := agentStatusIconBounds(row, rowPad, w.dp(15))
	drawAgentStatusIcon(dst, icon, effStatus, statusColor, w.scale)

	// Right-side badge/metadata.
	rightPad := rowPad
	rightMinX := row.Max.X - rightPad
	switch groupKind {
	case "needs":
		tagText := c.tr("Needs input")
		tagClr := color.NRGBA{R: 0xe5, G: 0x95, B: 0x4b, A: 0xff}
		if effStatus == "Error" {
			tagText = c.tr("Error")
			tagClr = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
		}
		tw := w.measureUIText(u.UIFontFamily, 9.5, false, tagText)
		tagW := min(w.dp(76), tw+w.dp(12))
		tagRect := image.Rect(row.Max.X-rightPad-tagW, row.Min.Y, row.Max.X-rightPad, row.Max.Y)
		if dst != nil {
			vector.FillCircle(dst, float32(tagRect.Min.X+w.dp(3)), float32(row.Min.Y+row.Dy()/2), float32(max(2, w.dp(2.3))), tagClr, true)
		}
		w.sidebarLabel(dst, c, image.Rect(tagRect.Min.X+w.dp(8), row.Min.Y, tagRect.Max.X, row.Max.Y), tagText, 9.5, tagClr, false, "right")
		rightMinX = tagRect.Min.X - w.dp(4)
	case "working":
		tagText := a.workspaceName
		if inAllMode && it.host.entry.Kind == "remote" {
			tagText = it.host.entry.Name
		}
		if tagText == "" {
			tagText = c.tr("Working")
		}
		tagW := min(w.dp(88), row.Dx()*2/5)
		tagRect := image.Rect(row.Max.X-rightPad-tagW, row.Min.Y, row.Max.X-rightPad, row.Max.Y)
		tagClr := mixColor(fg, it.hostColor, .35)
		w.sidebarLabel(dst, c, tagRect, tagText, 10, tagClr, false, "right")
		rightMinX = tagRect.Min.X - w.dp(4)
	default:
		tagText := a.workspaceName
		if inAllMode && it.host.entry.Kind == "remote" {
			tagText = it.host.entry.Name
		}
		if tagText == "" {
			tagText = c.tr(effStatus)
		}
		tagW := min(w.dp(88), row.Dx()*2/5)
		tagRect := image.Rect(row.Max.X-rightPad-tagW, row.Min.Y, row.Max.X-rightPad, row.Max.Y)
		tagClr := mixColor(bg, fg, .76)
		if it.hostColor.A > 0 {
			tagClr = mixColor(tagClr, it.hostColor, .25)
		}
		w.sidebarLabel(dst, c, tagRect, tagText, 10, tagClr, false, "right")
		rightMinX = tagRect.Min.X - w.dp(4)
	}

	// Show status dot in Agent rows only when host is offline / in error state.
	nameMinX := icon.Max.X + w.dp(6)
	if it.offline && dst != nil {
		errClr := configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
		vector.FillCircle(dst, float32(nameMinX+w.dp(2)), float32(row.Min.Y+row.Dy()/2), float32(max(1.5, float64(w.dp(2)))), errClr, true)
		nameMinX += w.dp(8)
	}
	nameRect := image.Rect(nameMinX, row.Min.Y, max(nameMinX, rightMinX), row.Max.Y)
	nameClr := mixColor(bg, fg, .84)
	if it.focused {
		nameClr = fg
	}
	w.sidebarLabel(dst, c, nameRect, a.label, u.SidebarAgentFontSize, nameClr, it.focused, "left")
}

func sidebarRowWidth(r image.Rectangle, width float32) image.Rectangle {
	n := int(float32(r.Dx()) * width)
	r.Min.X += (r.Dx() - n) / 2
	r.Max.X = r.Min.X + n
	return r
}

func (w *EbitengineWindow) sidebarLabel(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, value string, size float32, clr color.NRGBA, bold bool, alignment string) {
	if alignment != "center" && dst != nil && !r.Empty() {
		face := w.fonts.face(c.currentConfig().UI.UIFontFamily, float64(w.dp(float64(size))), false, bold, false)
		width, _ := text.Measure(value, face, 0)
		n := min(r.Dx(), int(width)+1)
		if alignment == "right" {
			r.Min.X = r.Max.X - n
		} else {
			r.Max.X = r.Min.X + n
		}
	}
	w.centeredLabel(dst, c, r, value, float64(size), clr, bold)
}

func (w *EbitengineWindow) drawAgentShelf(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, hosts []nativeHost, bg color.NRGBA) {
	if r.Empty() {
		return
	}
	u, t := c.currentConfig().UI, c.currentConfig().Theme
	v := w.view(c)
	count := 0
	for _, host := range hosts {
		count += len(host.view.sidebarAgents(host.state))
	}
	rowHeight, gap := w.dp(float64(u.SidebarAgentRowHeight)), w.dp(float64(u.SidebarAgentRowGap))
	v.agentShelfRect = r
	v.agentShelfScroll = min(max(0, v.agentShelfScroll), max(0, count*(rowHeight+gap)-r.Dy()))
	var content *ebiten.Image
	if dst != nil {
		content = dst.SubImage(r.Intersect(dst.Bounds())).(*ebiten.Image)
	}
	y := r.Min.Y - v.agentShelfScroll
	for _, host := range hosts {
		for _, a := range host.view.sidebarAgents(host.state) {
			row := image.Rect(r.Min.X, y, r.Max.X, y+rowHeight)
			focused := host.entry.ID == w.multi.ActiveConnectionID() && host.state.FocusedPane != nil && *host.state.FocusedPane == a.pane
			color := configColor(t.SidebarAgentBackground, 0x242426)
			if focused {
				color = configColor(t.SidebarAgentActiveBackground, 0x353539)
			}
			w.round(content, row, w.dp(float64(u.SidebarWorkspaceRadius)), color)
			offline := host.entry.Status != "" && host.entry.Status != "connected" && host.entry.Status != "online"
			w.drawAgentLabel(c, content, row, a, focused, true, offline)
			w.hit(c, row.Intersect(r), hitAgent, a.pane, host.entry.ID.String()+":"+a.tab.String())
			y += rowHeight + gap
		}
	}
}

func (w *EbitengineWindow) drawAgentLabel(c *WorkspaceClient, dst *ebiten.Image, row image.Rectangle, a nativeAgent, focused, shelf, offline bool) {
	u, t := c.currentConfig().UI, c.currentConfig().Theme
	fg := configColor(t.UIForeground, 0xe6eaea)
	statusColor := configColor(t.AgentColors[a.kind], 0x8eaeed)
	if a.profile != nil && a.profile.Color != "" {
		statusColor = configColor(a.profile.Color, 0x8eaeed)
	}
	status := a.status
	if !a.running || a.status == "Idle" {
		statusColor = mixColor(statusColor, fg, .5)
	}
	if a.status == "Paused" {
		statusColor = color.NRGBA{R: 232, G: 183, B: 90, A: 255}
	} else if a.status == "Error" {
		statusColor = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
	}
	if offline {
		status = "Offline"
		statusColor = configColor(t.SidebarConnectionOfflineColor, 0xef7d83)
	}
	pad := min(w.dp(float64(u.SidebarAgentRowPadding)), max(0, row.Dx()/8))
	if !shelf {
		icon := agentStatusIconBounds(row, pad, w.dp(16))
		drawAgentStatusIcon(dst, icon, status, statusColor, w.scale)
		name := image.Rect(icon.Max.X+w.dp(6), row.Min.Y, row.Max.X-pad, row.Max.Y)
		w.sidebarLabel(dst, c, name, a.label, u.SidebarAgentFontSize, fg, focused, u.SidebarAgentAlignment)
		return
	}
	cx, cy := row.Min.X+pad+w.dp(3), (row.Min.Y+row.Max.Y)/2
	if dst != nil {
		vector.FillCircle(dst, float32(cx), float32(cy), float32(min(w.dp(2.5), max(1, row.Dy()/3))), statusColor, true)
	}
	metaWidth := min(w.dp(100), row.Dx()*2/5)
	meta := image.Rect(row.Max.X-pad-metaWidth, row.Min.Y, row.Max.X-pad, row.Max.Y)
	name := image.Rect(cx+w.dp(8), row.Min.Y, meta.Min.X-w.dp(6), row.Max.Y)
	w.sidebarLabel(dst, c, name, a.label, u.SidebarAgentFontSize, fg, focused, u.SidebarAgentAlignment)
	metaSize := max(float32(6), min(u.SidebarAgentFontSize, 10))
	if shelf {
		middle := (row.Min.Y + row.Max.Y) / 2
		w.sidebarLabel(dst, c, image.Rect(meta.Min.X, meta.Min.Y, meta.Max.X, middle), a.workspaceName, metaSize, fg, false, "right")
		meta.Min.Y = middle
	}
	w.sidebarLabel(dst, c, meta, c.tr(status), metaSize, statusColor, false, "right")
}

func (w *EbitengineWindow) activateAgent(c *WorkspaceClient, h automationHit) {
	parts := strings.Split(h.Label, ":")
	if len(parts) != 2 {
		return
	}
	connection := nativeUUID(parts[0])
	tab := nativeUUID(parts[1])
	view := w.connectionView(connection)
	if view == nil {
		return
	}
	w.multi.ActivateConnection(connection)
	_ = view.session.DispatchAsync(map[string]any{"type": "tab.activate", "tab_id": tab})
	_ = view.session.DispatchAsync(map[string]any{"type": "pane.focus", "pane_id": h.ID})
}
