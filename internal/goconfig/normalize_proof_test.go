package goconfig

import (
	"reflect"
	"testing"
)

// Exhaustively exercise AppConfig.Normalized() at runtime across integer,
// float, string, cursor, language, and alignment boundaries, proving exact
// clamping and idempotence (Normalized().Normalized() == Normalized()).
func TestConfigNormalizeIdempotenceProof(t *testing.T) {
	intVals := []int{-100, -1, 0, 1, 2, 5, 100, 256, 512, 10000, 100000}
	for _, wCols := range []int{-5, 0, 1, 80, 9999} {
		for _, wRows := range []int{-5, 0, 1, 24, 9999} {
			for _, minCols := range []int{0, 2, 40, 600} {
				for _, minRows := range []int{0, 1, 10, 400} {
					cfg := Default()
					cfg.Startup.WindowColumns = wCols
					cfg.Startup.WindowRows = wRows
					cfg.Startup.WindowMinColumns = minCols
					cfg.Startup.WindowMinRows = minRows
					cfg.Startup.WindowWidth = 999
					cfg.Startup.WindowHeight = 999
					cfg.Server.Detached = true
					cfg.Server.DetachOnQuit = true
					n := cfg.Normalized()
					wantMinC := clamp(minCols, 2, 512)
					wantMinR := clamp(minRows, 1, 256)
					wantC := clamp(wCols, wantMinC, 512)
					wantR := clamp(wRows, wantMinR, 256)
					if n.Startup.WindowMinColumns != wantMinC || n.Startup.WindowMinRows != wantMinR ||
						n.Startup.WindowColumns != wantC || n.Startup.WindowRows != wantR ||
						n.Terminal.DefaultColumns != wantC || n.Terminal.DefaultLines != wantR {
						t.Fatalf("geometry clamp mismatch: got=%+v", n.Startup)
					}
					if n.Startup.WindowWidth != 0 || n.Startup.WindowHeight != 0 || n.Server.Detached || n.Server.DetachOnQuit {
						t.Fatal("deprecated fields not cleared")
					}
					if !reflect.DeepEqual(n, n.Normalized()) {
						t.Fatal("Normalized() is not idempotent on geometry")
					}
				}
			}
		}
	}

	for _, active := range intVals {
		for _, inactive := range intVals {
			cfg := Default()
			cfg.Terminal.ScrollbackLines = active
			cfg.Terminal.InactiveScrollbackLines = inactive
			cfg.UI.AgentLongRunNotificationSeconds = active
			cfg.UI.ShellLongRunNotificationSeconds = inactive
			n := cfg.Normalized()
			wantActive := clamp(active, 1, MaxScrollbackLines)
			wantInactive := min(clamp(inactive, 1, MaxScrollbackLines), wantActive)
			if n.Terminal.ScrollbackLines != wantActive || n.Terminal.InactiveScrollbackLines != wantInactive {
				t.Fatalf("scrollback clamp mismatch: active=%d inactive=%d got=(%d,%d)",
					active, inactive, n.Terminal.ScrollbackLines, n.Terminal.InactiveScrollbackLines)
			}
			if n.UI.AgentLongRunNotificationSeconds != clamp(active, 0, 86400) ||
				n.UI.ShellLongRunNotificationSeconds != clamp(inactive, 0, 86400) {
				t.Fatalf("notification clamp mismatch: %+v", n.UI)
			}
			if !reflect.DeepEqual(n, n.Normalized()) {
				t.Fatal("Normalized() is not idempotent on scrollback/notifications")
			}
		}
	}

	// Float, string, cursor, language, and UI alignment normalization + idempotence.
	for _, tc := range []struct {
		cursor, wantCursor string
		lang, wantLang     string
		mode, wantMode     string
		agent, wantAgent   string
		align, wantAlign   string
		font, wantFont     float32
		line, wantLine     float32
	}{
		{" BAR ", "bar", "ZH-CN", "zh-Hans", "split", "split", "claude", "claude", "left", "left", 1, 8, 1, 8},
		{"UNDERLINE", "underline", "zh", "zh-Hans", "other", "workspace", "codex", "codex", "right", "right", 99, 48, 99, 64},
		{"bogus", "block", "fr", "en", "", "workspace", "bogus", "pi", "bogus", "center", 16, 16, 18, 18},
	} {
		cfg := Default()
		cfg.Terminal.CursorStyle = tc.cursor
		cfg.Terminal.FontFamily = "   "
		cfg.Terminal.FontSize = tc.font
		cfg.Terminal.LineHeight = tc.line
		cfg.UI.Language = tc.lang
		cfg.UI.SidebarAgentMode = tc.mode
		cfg.UI.ChatDefaultAgent = tc.agent
		cfg.UI.SidebarHostAlignment = tc.align
		cfg.UI.SidebarMinWidth = 1000
		cfg.UI.SidebarMaxWidth = 100
		cfg.UI.SidebarWidth = 50
		cfg.UI.TitlebarHeight = 20
		cfg.UI.TabHeight = 50
		n := cfg.Normalized()
		if n.Terminal.CursorStyle != tc.wantCursor || n.Terminal.FontFamily != "Sarasa Term SC" ||
			n.Terminal.FontSize != tc.wantFont || n.Terminal.LineHeight != tc.wantLine ||
			n.UI.Language != tc.wantLang || n.UI.SidebarAgentMode != tc.wantMode ||
			n.UI.ChatDefaultAgent != tc.wantAgent || n.UI.SidebarHostAlignment != tc.wantAlign {
			t.Fatalf("normalization mismatch for %+v: got term=%+v ui=%+v", tc, n.Terminal, n.UI)
		}
		if n.UI.SidebarMinWidth != 800 || n.UI.SidebarMaxWidth != 800 || n.UI.SidebarWidth != 800 || n.UI.TabHeight != 20 {
			t.Fatalf("coupled float clamps failed: %+v", n.UI)
		}
		if !reflect.DeepEqual(n, n.Normalized()) {
			t.Fatal("Normalized() is not idempotent on UI/float/string fields")
		}
	}
}
