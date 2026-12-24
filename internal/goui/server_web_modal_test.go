package goui

import (
	"image"
	"testing"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/goprotocol"
	"golang.org/x/image/font/gofont/goregular"
)

func TestWebModalIsolatesSettingsAndEscapeReturns(t *testing.T) {
	cfg := goconfig.Default()
	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c.openSettings()
	c.settings.group = settingsGroupServer
	c.server.info.Capabilities = []string{goprotocol.WebCapability, "recovery/v1"}
	w := &EbitengineWindow{scale: 2, views: map[*WorkspaceClient]*nativeView{}, size: image.Pt(1700, 1176), fonts: &nativeFonts{ui: fontSource(goregular.TTF)}}
	r := image.Rect(0, 0, w.dp(680), w.dp(492))

	check := func() {
		c.hitRegions = c.hitRegions[:0]
		w.drawServerSettings(c, nil, r, w.dp(112), r.Max.Y-w.dp(72))
		var labels []string
		for _, h := range c.hitRegions {
			labels = append(labels, h.Label)
			if h.Label == "server:web-open" || h.Label == "server:web-start" || h.Label == "server:web-settings" {
				t.Fatalf("Web control %q should not remain on Server page; all: %v", h.Label, labels)
			}
		}
	}
	check()

	c.server.mu.Lock()
	c.server.capabilitiesVisible = true
	c.server.mu.Unlock()
	check()
	c.server.mu.Lock()
	c.server.capabilitiesVisible = false
	c.server.mu.Unlock()

	c.server.webVisible = true
	w.drawWebService(c, nil)
	for _, h := range c.hitRegions {
		if h.Label == "server:restart" || h.Label == "server:web-open" || h.Label == "cancel" {
			t.Fatalf("underlying input leaked into modal: %s", h.Label)
		}
	}
	c.settings.focus = -1
	if !w.key(c, "escape") {
		t.Fatal("Escape not handled")
	}
	if c.ServerPanelState().WebVisible || !c.settings.visible {
		t.Fatal("Escape should close Web modal and retain Settings")
	}
}

// TestServerTabOmitsWebServiceEntry verifies Web controls live exclusively in
// the top-level Web tab and no longer clutter the Server tab.
func TestServerTabOmitsWebServiceEntry(t *testing.T) {
	cfg := goconfig.Default()
	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c.openSettings()
	c.settings.group = settingsGroupServer
	c.server.info.Capabilities = []string{goprotocol.WebCapability, "recovery/v1"}
	w := &EbitengineWindow{scale: 2, views: map[*WorkspaceClient]*nativeView{}, size: image.Pt(1700, 1176), fonts: &nativeFonts{ui: fontSource(goregular.TTF)}}
	r := image.Rect(0, 0, w.dp(680), w.dp(492))
	c.hitRegions = c.hitRegions[:0]
	w.drawServerSettings(c, nil, r, w.dp(112), r.Max.Y-w.dp(72))
	var labels []string
	for _, h := range c.hitRegions {
		labels = append(labels, h.Label)
		switch h.Label {
		case "server:web-open", "server:web-start", "server:web-settings", "server:web-devices", "server:web-autostart":
			t.Fatalf("Web control %q should not appear on the Server page; all: %v", h.Label, labels)
		}
	}
	if len(c.hitRegions) == 0 || c.hitRegions[0].Label != "server:web-capabilities" {
		t.Fatalf("Capabilities button missing from Server page: %v", labels)
	}
}

func TestWebAutostartPanelPersistsPreference(t *testing.T) {
	c, _, path := webPanelFixture(t, "")
	initial := c.currentConfig()
	store := &SettingsStore{}
	store.value.Store(&initial)
	c.settingsStore = store
	c.settings.base = &initial
	panelAction(t, c, "web-open")
	panelAction(t, c, "web-settings")
	c.layoutMu.Lock()
	for i := range c.settings.fields {
		f := &c.settings.fields[i]
		if f.group == "Web" && f.name == "ListenAddress" {
			f.editor.SetText("127.0.0.1")
		}
		if f.group == "Web" && f.name == "ListenPort" {
			f.editor.SetText("8080")
		}
	}
	c.layoutMu.Unlock()
	panelAction(t, c, "web-configure")
	panelAction(t, c, "web-autostart")
	cfg, err := goconfig.Load(path)
	if err != nil || !cfg.Web.Enabled || cfg.Web.Origin() != "http://127.0.0.1:8080" {
		t.Fatalf("saved config=%+v err=%v", cfg.Web, err)
	}
	if c.settings.base != store.value.Load() {
		t.Fatal("Web save left the underlying Settings base stale")
	}
	if !c.ServerPanelState().WebEnabled {
		t.Fatal("autostart state not projected")
	}
	c.layoutMu.Lock()
	c.webServerAction("web-dismiss")
	c.layoutMu.Unlock()
	if c.ServerPanelState().WebVisible || !c.settings.visible {
		t.Fatal("close did not return to Settings")
	}
}

func TestWebSettingsPromotedTabAndStatusDot(t *testing.T) {
	cfg := goconfig.Default()
	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c.openSettings()
	c.server.info.Capabilities = []string{goprotocol.WebCapability, "recovery/v1"}
	w := &EbitengineWindow{scale: 2, views: map[*WorkspaceClient]*nativeView{}, size: image.Pt(1700, 1176), fonts: &nativeFonts{ui: fontSource(goregular.TTF)}}

	// Startup tab must no longer include Web config fields.
	c.settings.group = settingsGroupStartup
	for _, row := range settingsRows(&c.settings) {
		if row.field >= 0 && c.settings.fields[row.field].group == "Web" {
			t.Fatalf("Web field %s should not remain under Startup tab", c.settings.fields[row.field].name)
		}
	}

	// Switch to top-level Web tab and verify inline controls + running status.
	w.settingsAction(c, "category:Web")
	if c.settings.group != settingsGroupWeb {
		t.Fatalf("expected settingsGroupWeb (%d), got %d", settingsGroupWeb, c.settings.group)
	}
	if c.ServerPanelState().WebVisible {
		t.Fatal("inline Web tab should not open floating modal")
	}

	c.server.mu.Lock()
	c.server.info.Web = &goprotocol.WebStatus{State: "running", PublicURL: "http://127.0.0.1:8080"}
	c.server.mu.Unlock()
	c.hitRegions = c.hitRegions[:0]
	w.drawSettings(c, nil)

	seen := map[string]bool{}
	for _, h := range c.hitRegions {
		seen[h.Label] = true
	}
	for _, want := range []string{"category:Startup", "category:Web", "category:Server", "server:web-stop", "server:web-settings", "server:web-devices", "server:web-pair", "server:web-autostart", "cancel"} {
		if !seen[want] {
			t.Fatalf("missing expected control %q in Web tab", want)
		}
	}
	if seen["server:web-dismiss"] {
		t.Fatal("inline Web tab Close button should close Settings (cancel), not modal dismiss")
	}
}

func TestWebListenInterfaceToggleBehavior(t *testing.T) {
	cfg := goconfig.Default()
	c := NewWorkspaceClientWithConnection(nil, nil, cfg, "")
	c.openSettings()

	readListen := func() string {
		for _, f := range c.settings.fields {
			if f.group == "Web" && f.name == "ListenAddress" {
				return f.editor.Text()
			}
		}
		t.Fatal("Web.ListenAddress field not found")
		return ""
	}

	if got := readListen(); got != "127.0.0.1" {
		t.Fatalf("initial ListenAddress = %q, want 127.0.0.1", got)
	}
	c.toggleWebListenInterface("192.0.2.10")
	if got := readListen(); got != "127.0.0.1,192.0.2.10" {
		t.Fatalf("after adding LAN iface = %q", got)
	}
	c.toggleWebListenInterface("0.0.0.0")
	if got := readListen(); got != "0.0.0.0" {
		t.Fatalf("after selecting all interfaces = %q", got)
	}
	c.toggleWebListenInterface("192.0.2.10")
	if got := readListen(); got != "192.0.2.10" {
		t.Fatalf("selecting specific iface from wildcard = %q", got)
	}
	c.toggleWebListenInterface("192.0.2.10")
	if got := readListen(); got != "127.0.0.1" {
		t.Fatalf("unchecking last iface should fall back to 127.0.0.1, got %q", got)
	}
}
