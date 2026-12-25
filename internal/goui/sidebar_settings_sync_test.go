package goui

import (
	"image"
	"image/color"
	"path/filepath"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
)

func TestSidebarLayoutRespectsUIConfigHeightsAndGaps(t *testing.T) {
	cfg := goconfig.Default()
	cfg.UI.SidebarHostHeaderHeight = 32
	cfg.UI.SidebarHeaderHeight = 64
	cfg.UI.SidebarCardGap = 12
	cfg.UI.SidebarAgentRowHeight = 36

	manager := NewMultiWorkspaceClient(nil)
	defer manager.Close()

	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	model := gomodel.New()
	ws1 := model.CreateWorkspace("ws-1")
	_, paneID, err := model.CreateTab(ws1, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	termID := uuid.New()
	if err := model.InstallTerminal(paneID, gomodel.TerminalMeta{TerminalID: termID, ProcessName: "zsh"}); err != nil {
		t.Fatal(err)
	}
	model.SetTerminalForeground(termID, "claude")
	emu := govt.New(80, 24, 10)
	defer emu.Close()
	emu.Write([]byte("\x1b]9;4;3;0\x07"))
	view.terminals[termID] = &terminalClient{id: termID, emu: emu}

	ws2 := model.CreateWorkspace("ws-2")
	_, _, _ = model.CreateTab(ws2, "shell", true)
	ws3 := model.CreateWorkspace("ws-3")
	_, _, _ = model.CreateTab(ws3, "shell", true)

	view.state = model.Dump()
	connID := uuid.New()
	if err := manager.AddConnection(ConnectionEntry{ID: connID, Name: "Local", Kind: "local", Status: "connected"}, view, nil, true); err != nil {
		t.Fatal(err)
	}

	w := &EbitengineWindow{multi: manager, scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	w.drawSidebar(view, nil, image.Rect(0, 0, 260, 800), color.NRGBA{A: 255})

	var hostHits, wsHits, agentHits []automationHit
	for _, h := range view.hitRegions {
		switch h.Kind {
		case hitSidebarHostFilter:
			hostHits = append(hostHits, h)
		case hitWorkspace:
			wsHits = append(wsHits, h)
		case hitAgent:
			agentHits = append(agentHits, h)
		}
	}

	if len(hostHits) == 0 || hostHits[0].Rect.Dy() != 32 {
		t.Fatalf("expected host pill height 32 from SidebarHostHeaderHeight, got %v", hostHits)
	}
	if len(wsHits) < 3 {
		t.Fatalf("expected at least 3 workspace hits, got %d", len(wsHits))
	}
	if wsHits[0].Rect.Dy() != 64 {
		t.Fatalf("expected workspace card height 64 from SidebarHeaderHeight, got %d", wsHits[0].Rect.Dy())
	}
	if gap := wsHits[2].Rect.Min.Y - wsHits[0].Rect.Max.Y; gap != 12 {
		t.Fatalf("expected workspace vertical card gap 12 from SidebarCardGap, got %d", gap)
	}
	if len(agentHits) == 0 || agentHits[0].Rect.Dy() != 36 {
		t.Fatalf("expected agent row height 36 from SidebarAgentRowHeight, got %v", agentHits)
	}
}

func TestWorkspaceCardTextRectsCenteringWhenSubtitleHidden(t *testing.T) {
	card := image.Rect(10, 100, 130, 152)

	titleWithSub, sub := workspaceCardTextRects(card, 48, 124, true, 5, 1, 4)
	if sub.Empty() {
		t.Fatal("expected non-empty subtitle rect when showSubtitle=true")
	}
	if titleWithSub.Max.Y > sub.Min.Y+1 {
		t.Fatalf("expected title above subtitle, got title=%v sub=%v", titleWithSub, sub)
	}

	titleCentered, emptySub := workspaceCardTextRects(card, 48, 124, false, 5, 1, 4)
	if !emptySub.Empty() {
		t.Fatalf("expected empty subtitle rect when showSubtitle=false, got %v", emptySub)
	}
	if topGap, bottomGap := titleCentered.Min.Y-card.Min.Y, card.Max.Y-titleCentered.Max.Y; topGap != bottomGap {
		t.Fatalf("expected vertically centered title rect in card, got topGap=%d bottomGap=%d title=%v card=%v", topGap, bottomGap, titleCentered, card)
	}
}

func TestSaveSettingsWakesWindowImmediately(t *testing.T) {
	cfg := goconfig.Default()
	view := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	view.SetConfigPath(filepath.Join(t.TempDir(), "config.json"))
	view.SetSettingsStore(NewSettingsStore(cfg))
	view.openSettings()

	w := &EbitengineWindow{
		frameWake: make(chan struct{}, 1),
		views:     map[*WorkspaceClient]*nativeView{},
	}
	beforeRev := w.frameRevision.Load()
	w.saveSettings(view)

	select {
	case <-w.frameWake:
	case <-time.After(2 * time.Second):
		t.Fatal("expected saveSettings completion to wake frame scheduler immediately")
	}
	if w.frameRevision.Load() <= beforeRev {
		t.Fatalf("expected frameRevision to advance after saveSettings completion (before=%d after=%d)", beforeRev, w.frameRevision.Load())
	}

	view.pollSettingsSave()
	if view.settings.saving {
		t.Fatal("expected settings.saving to be false after pollSettingsSave")
	}
	if view.settings.message != "Settings saved" {
		t.Fatalf("expected 'Settings saved' message, got %q", view.settings.message)
	}
}
