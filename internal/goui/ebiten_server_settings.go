package goui

import (
	"fmt"
	"image"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/SurTeam/Water/internal/goprotocol"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

func (w *EbitengineWindow) drawServerSettings(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, top, footer int) {
	w.drawServerContent(c, dst, r, top, footer, false)
}

func (w *EbitengineWindow) drawWebSettingsTab(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, top, footer int) {
	w.drawServerContent(c, dst, r, top, footer, true)
}

func (w *EbitengineWindow) settingsWebTabButton(dst *ebiten.Image, c *WorkspaceClient, r image.Rectangle, title string, selected, running bool) {
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	chrome := configColor(cfg.Theme.ChromeBackground, 0x171b20)
	if selected {
		w.round(dst, r, w.dp(7), configColor(cfg.Theme.SidebarWorkspaceActiveBackground, 0x353539))
	} else {
		border := mixColor(chrome, fg, .28)
		w.round(dst, r, w.dp(5), border)
		fill := chrome
		if w.mouse.In(r) {
			fill = mixColor(fill, fg, .08)
		}
		w.round(dst, r.Inset(max(1, w.dp(1))), w.dp(4), fill)
	}
	label := c.tr(title)
	fontSize := float64(cfg.UI.UIFontSize)
	dotRadius := float32(max(3, w.dp(3.5)))
	dotGap := w.dp(5)
	face := w.fonts.face(cfg.UI.UIFontFamily, float64(w.dp(fontSize)), false, selected, false)
	tw, _ := text.Measure(label, face, 0)
	totalW := int(dotRadius*2) + dotGap + int(tw+.5)
	startX := r.Min.X + max(w.dp(6), (r.Dx()-totalW)/2)
	dotColor := mixColor(chrome, fg, .35)
	if running {
		dotColor = configColor("#3fc972", 0x3fc972)
	}
	if dst != nil {
		vector.FillCircle(dst, float32(startX)+dotRadius, float32(r.Min.Y+r.Max.Y)/2, dotRadius, dotColor, true)
	}
	textRect := image.Rect(startX+int(dotRadius*2)+dotGap, r.Min.Y, r.Max.X-w.dp(4), r.Max.Y)
	w.centeredLabel(dst, c, textRect, label, fontSize, fg, selected)
	w.hit(c, r, hitSettingsControl, uuid.Nil, "")
}

func (w *EbitengineWindow) drawWebService(c *WorkspaceClient, dst *ebiten.Image) {
	state := c.ServerPanelState()
	height := 400
	if state.WebConfigVisible {
		height = 350
		for _, f := range c.settings.fields {
			if f.group == "Web" && f.name == "TLS" && f.toggle.Value {
				height = 490
				break
			}
		}
	} else if state.PairingExpiresAt != nil || state.DevicesVisible || state.CapabilitiesVisible {
		height = 540
	}
	r := w.overlayPanel(c, dst, w.dp(660), w.dp(float64(height)), true)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(16), r.Max.X-w.dp(24), r.Min.Y+w.dp(40)), c.tr("Web service"), 16, configColor(c.currentConfig().Theme.UIForeground, 0xe6eaea), true)
	w.drawServerContent(c, dst, r, r.Min.Y+w.dp(52), r.Max.Y-w.dp(72), true)
}

func (w *EbitengineWindow) drawServerContent(c *WorkspaceClient, dst *ebiten.Image, r image.Rectangle, top, footer int, web bool) {
	state := c.ServerPanelState()
	if picker, ok := w.platform.(interface{ ChooseFile(string) (string, error) }); ok {
		c.server.mu.Lock()
		c.server.chooseFile = picker.ChooseFile
		c.server.mu.Unlock()
	}
	if !web {
		state.WebConfigVisible = false
		state.DevicesVisible = false
	}
	if state.PairQR == nil {
		c.server.mu.Lock()
		if c.server.pairTexture != nil {
			c.server.pairTexture.Deallocate()
			c.server.pairTexture = nil
			c.server.pairTextureSource = nil
		}
		c.server.mu.Unlock()
	}
	cfg := c.currentConfig()
	fg := configColor(cfg.Theme.UIForeground, 0xe6eaea)
	chrome := configColor(cfg.Theme.ChromeBackground, 0x171b20)
	muted := mixColor(chrome, fg, .65)
	label := func(y int, text string, small bool) {
		size := 11.
		if small {
			size = 10
		}
		clr := fg
		if small {
			clr = muted
		}
		w.label(dst, c, image.Rect(r.Min.X+w.dp(24), y, r.Max.X-w.dp(24), y+w.dp(22)), text, size, clr, false)
	}
	button := func(x, y, width int, title, action string) {
		br := image.Rect(x, y, x+width, y+w.dp(30))
		if action == "web-configure" || action == "web-start" {
			w.settingsPrimaryButton(dst, c, br, title)
		} else {
			w.button(dst, c, br, title, hitSettingsControl, uuid.Nil, false)
		}
		c.hitRegions[len(c.hitRegions)-1].Label = "server:" + action
	}
	left := r.Min.X + w.dp(24)
	connection := "Local"
	if c.remoteDestination != "" {
		connection = c.remoteDestination
	}
	label(top, c.trf("Connection: %s", connection), false)
	y := top + w.dp(34)
	if !web {
		label(top+w.dp(24), fmt.Sprintf("GUI %s · Server %s · %s · PID %d", state.Client.Version, state.Server.ServerVersion, state.Server.BuildVariant, state.Server.ServerPID), true)
		label(top+w.dp(48), c.tr(state.Compatibility.Reason), true)
		if !state.Busy {
			button(r.Max.X-w.dp(120), top, w.dp(96), "Capabilities", "web-capabilities")
		}
		y = top + w.dp(80)
	}
	if state.CapabilitiesVisible {
		label(y, c.trf("Server revision: %s", state.Server.ServerRevision), true)
		y += w.dp(24)
		label(y, c.tr("Capability · GUI / Server"), false)
		y += w.dp(26)
		values := map[string]bool{}
		for _, list := range [][]string{state.Client.Capabilities, state.Client.RequiredCapabilities, state.Server.Capabilities, state.Server.RequiredCapabilities} {
			for _, v := range list {
				values[v] = true
			}
		}
		var keys []string
		for v := range values {
			keys = append(keys, v)
		}
		sort.Strings(keys)
		describe := func(d goprotocol.Descriptor, key string) string {
			var parts []string
			if goprotocol.HasCapability(d.Capabilities, key) {
				parts = append(parts, c.tr("Provided"))
			}
			if goprotocol.HasCapability(d.RequiredCapabilities, key) {
				parts = append(parts, c.tr("Required"))
			}
			if len(parts) == 0 {
				return "—"
			}
			return strings.Join(parts, " / ")
		}
		for _, key := range keys {
			if y > footer-w.dp(80) {
				break
			}
			label(y, key+" · "+describe(state.Client, key)+" / "+describe(state.Server.Descriptor, key), true)
			y += w.dp(24)
		}
		if !state.Busy {
			button(left, footer-w.dp(72), w.dp(90), "Back", "web-close")
		}
	} else if state.WebConfigVisible {
		label(y, c.tr("Web settings belong to this server. Stop Web before applying."), true)
		y += w.dp(24)
		tls := false
		count := 0
		for i, f := range c.settings.fields {
			if f.group == "Web" && f.name == "TLS" {
				tls = f.toggle.Value
			}
			if webSettingsFieldVisible(c.settings.fields, i) {
				count++
			}
		}
		if tls {
			for _, text := range []string{
				"HTTPS needs both a PEM certificate chain (.pem/.crt) and its key.",
				"Key: unencrypted PEM (.pem/.key), RSA / EC / PKCS#8; not .p12/.pfx.",
				"Choose both files locally; Apply imports them to this server.",
			} {
				label(y, c.tr(text), true)
				y += w.dp(18)
			}
			y += w.dp(4)
		} else {
			label(y, c.tr("HTTP service: enter a listen IP/hostname and a fixed port separately."), true)
			y += w.dp(28)
		}
		step := w.dp(40)
		ifaceRows := 0
		if len(state.WebInterfaces) > 0 {
			ifaceRows = (len(state.WebInterfaces) + 1) / 2
		}
		ifaceHeaderH := 0
		if ifaceRows > 0 {
			ifaceHeaderH = w.dp(28) + ifaceRows*w.dp(34)
		}
		viewport := image.Rect(left, y, r.Max.X-w.dp(40), max(y, footer-w.dp(34)))
		originalDst := dst
		dst, scroll := w.beginSettingsScroll(c, dst, viewport, count*step+ifaceHeaderH)
		y -= scroll
		selectedAddrs := map[string]bool{}
		for i := range c.settings.fields {
			f := &c.settings.fields[i]
			if f.group == "Web" && f.name == "ListenAddress" {
				for _, raw := range strings.Split(f.editor.Text(), ",") {
					if addr := strings.ToLower(strings.TrimSpace(raw)); addr != "" {
						selectedAddrs[addr] = true
					}
				}
			}
		}
		for i := range c.settings.fields {
			f := &c.settings.fields[i]
			if !webSettingsFieldVisible(c.settings.fields, i) {
				continue
			}
			if y+step <= viewport.Min.Y || y >= viewport.Max.Y {
				y += step
				continue
			}
			fr := image.Rect(r.Min.X+r.Dx()*40/100, y, viewport.Max.X-w.dp(14), y+w.dp(32))
			w.label(dst, c, image.Rect(left, y+w.dp(6), fr.Min.X-w.dp(12), fr.Max.Y), localizedField(c.language(), *f), 11, fg, false)
			if f.kind == reflect.Bool {
				w.drawSettingsToggle(c, dst, fr, f.toggle.Value)
			} else {
				if f.name == "TLSCertFile" || f.name == "TLSKeyFile" {
					br := image.Rect(fr.Max.X-w.dp(76), fr.Min.Y, fr.Max.X, fr.Max.Y)
					fr.Max.X = br.Min.X - w.dp(8)
					if !state.Busy {
						w.button(dst, c, br, "Choose…", hitSettingsControl, uuid.Nil, false)
						action := "server:web-select-cert"
						if f.name == "TLSKeyFile" {
							action = "server:web-select-key"
						}
						c.hitRegions[len(c.hitRegions)-1].Label = action
					}
				}
				w.field(c, dst, fr, f.editor.Text(), c.settings.focus == i, &f.editor)
			}
			w.hit(c, fr, hitSettingsControl, uuid.Nil, "field:Web."+f.name)
			y += step
		}
		if len(state.WebInterfaces) > 0 {
			y += w.dp(4)
			if y+w.dp(22) > viewport.Min.Y && y < viewport.Max.Y {
				w.label(dst, c, image.Rect(left, y, viewport.Max.X-w.dp(14), y+w.dp(20)), c.tr("Listen interfaces"), 10, muted, true)
			}
			y += w.dp(24)
			colGap := w.dp(8)
			colW := max(w.dp(120), (viewport.Max.X-w.dp(14)-left-colGap)/2)
			for idx, iface := range state.WebInterfaces {
				row := idx / 2
				col := idx % 2
				cy := y + row*w.dp(34)
				if cy+w.dp(28) <= viewport.Min.Y || cy >= viewport.Max.Y {
					continue
				}
				cx := left + col*(colW+colGap)
				chipR := image.Rect(cx, cy, cx+colW, cy+w.dp(28))
				selected := selectedAddrs[strings.ToLower(iface.Address)]
				name := iface.Name
				if iface.Kind == "all" {
					name = c.tr("All interfaces")
				}
				prefix := "○ "
				if selected {
					prefix = "● "
				}
				chipLabel := prefix + name + " · " + iface.Address
				w.buttonWithFontSize(dst, c, chipR, chipLabel, hitSettingsControl, uuid.Nil, selected, 10)
				if !state.Busy {
					c.hitRegions[len(c.hitRegions)-1].Label = "server:web-toggle-iface:" + iface.Address
				}
			}
		}
		w.endSettingsScroll(c, originalDst)
		dst = originalDst
	} else if state.DevicesVisible {
		label(y, c.tr("Paired browsers"), false)
		y += w.dp(26)
		viewport := image.Rect(left, y, r.Max.X-w.dp(40), max(y, footer-w.dp(38)))
		originalDst := dst
		dst, scroll := w.beginSettingsScroll(c, dst, viewport, len(state.Devices)*w.dp(42))
		startY := y
		if len(state.Devices) == 0 {
			label(y, c.tr("No paired browsers"), true)
		}
		for i, d := range state.Devices {
			y = startY + i*w.dp(42) - scroll
			if y+w.dp(34) <= viewport.Min.Y || y >= viewport.Max.Y {
				continue
			}
			w.round(dst, image.Rect(left, y, viewport.Max.X-w.dp(14), y+w.dp(34)), w.dp(5), mixColor(chrome, fg, .04))
			w.label(dst, c, image.Rect(left+w.dp(10), y+w.dp(6), r.Max.X-w.dp(140), y+w.dp(30)), d.Name, 11, fg, false)
			if !state.Busy {
				button(viewport.Max.X-w.dp(110), y+w.dp(2), w.dp(88), "Revoke", "web-revoke:"+d.ID)
			}
		}
		w.endSettingsScroll(c, originalDst)
		dst = originalDst
		if !state.Busy && !web {
			button(left, footer-w.dp(72), w.dp(90), "Back", "web-close")
		}
	} else if web && goprotocol.HasCapability(state.Server.Capabilities, goprotocol.WebCapability) {
		// Inline controls render only inside the Web modal.
		{
			webStatus := state.Server.Web
			running := webStatus != nil && webStatus.State == "running"
			text := "Web: stopped"
			if webStatus != nil {
				text = "Web: " + webStatus.State
				if webStatus.PublicURL != "" {
					text += " · " + webStatus.PublicURL
				}
				if len(webStatus.ListenAddresses) > 1 {
					text += fmt.Sprintf(" (+%d)", len(webStatus.ListenAddresses)-1)
				}
			}
			statusRect := image.Rect(left, y, r.Max.X-w.dp(24), y+w.dp(44))
			w.round(dst, statusRect, w.dp(7), mixColor(chrome, fg, .06))
			statusColor := muted
			if running {
				statusColor = configColor(cfg.Theme.Accent, 0x72d6ab)
			}
			w.round(dst, image.Rect(left+w.dp(12), y+w.dp(17), left+w.dp(22), y+w.dp(27)), w.dp(5), statusColor)
			w.label(dst, c, image.Rect(left+w.dp(34), y+w.dp(12), statusRect.Max.X-w.dp(12), statusRect.Max.Y), text, 11, fg, true)
			y += w.dp(56)
			if !state.Busy {
				action, title := "web-start", "Start Web"
				if running {
					action, title = "web-stop", "Stop Web"
				}
				button(left, y, w.dp(100), title, action)
				button(left+w.dp(108), y, w.dp(112), "Web settings", "web-settings")
				button(left+w.dp(228), y, w.dp(90), "Devices", "web-devices")
				if running {
					button(left+w.dp(326), y, w.dp(110), "Pair device", "web-pair")
				}
			}
			y += w.dp(42)
			fr := image.Rect(r.Min.X+r.Dx()*42/100, y, r.Max.X-w.dp(36), y+w.dp(34))
			w.label(dst, c, image.Rect(left, y+w.dp(3), fr.Min.X-w.dp(8), y+w.dp(22)), c.tr("Start Web with server"), 11, fg, false)
			w.drawSettingsToggle(c, dst, fr, state.WebEnabled)
			if !state.Busy {
				w.hit(c, fr, hitSettingsControl, uuid.Nil, "server:web-autostart")
			}
			y += w.dp(40)
			if state.PairingExpiresAt != nil {
				if state.PairQR != nil {
					size := min(w.dp(176), footer-y-w.dp(35))
					c.server.mu.Lock()
					if c.server.pairTextureSource != state.PairQR {
						if c.server.pairTexture != nil {
							c.server.pairTexture.Deallocate()
						}
						c.server.pairTexture = newUnmanagedImageFromImage(state.PairQR)
						c.server.pairTextureSource = state.PairQR
					}
					texture := c.server.pairTexture
					c.server.mu.Unlock()
					if dst != nil && size > 0 {
						op := &ebiten.DrawImageOptions{}
						op.GeoM.Scale(float64(size)/float64(texture.Bounds().Dx()), float64(size)/float64(texture.Bounds().Dy()))
						op.GeoM.Translate(float64(left), float64(y))
						dst.DrawImage(texture, op)
					}
					text := c.trf("Expires at %s", state.PairingExpiresAt.Local().Format("15:04:05"))
					w.label(dst, c, image.Rect(left+size+w.dp(16), y, r.Max.X-w.dp(24), y+w.dp(22)), text, 10, fg, false)
					w.label(dst, c, image.Rect(left+size+w.dp(16), y+w.dp(24), r.Max.X-w.dp(24), y+w.dp(46)), c.tr("Scan QR or copy pairing string (E2EE enabled)."), 10, muted, false)
					if state.PairingCode != "" {
						preview := state.PairingCode
						if len(preview) > 36 {
							preview = preview[:18] + "…" + preview[len(preview)-14:]
						}
						codeRect := image.Rect(left+size+w.dp(16), y+w.dp(50), r.Max.X-w.dp(24), y+w.dp(76))
						w.round(dst, codeRect, w.dp(5), mixColor(chrome, fg, .06))
						w.label(dst, c, image.Rect(codeRect.Min.X+w.dp(8), codeRect.Min.Y+w.dp(4), codeRect.Max.X-w.dp(8), codeRect.Max.Y), preview, 10, fg, false)
					}
					if !state.Busy {
						button(left+size+w.dp(16), y+w.dp(84), w.dp(120), "Copy link", "web-copy-pair")
						button(left+size+w.dp(144), y+w.dp(84), w.dp(110), "Copy code", "web-copy-code")
						button(left+size+w.dp(16), y+w.dp(122), w.dp(120), "Cancel pairing", "web-close")
					}
				} else if time.Now().After(*state.PairingExpiresAt) {
					label(y, c.tr("Pairing expired. Create a new invitation."), true)
				}
			}
		}
	} else if web {
		label(y, c.tr("This server does not support Web access. Upgrade the server to enable it."), true)
	}
	message := state.Message
	if c.settings.serverConfirm {
		message = c.tr("Restart restores layout and directories. Running tasks will end.")
	}
	if message != "" {
		label(footer-w.dp(26), c.tr(message), true)
	}
	if !state.Busy {
		if state.WebConfigVisible {
			button(left, footer+w.dp(24), w.dp(150), "Apply Web settings", "web-configure")
			button(left+w.dp(162), footer+w.dp(24), w.dp(90), "Back", "web-close")
		} else if web && state.DevicesVisible {
			button(left, footer+w.dp(24), w.dp(90), "Back", "web-close")
		} else if web {
			button(left, footer+w.dp(24), w.dp(92), "Refresh", "inspect")
		} else if c.settings.serverConfirm {
			button(left, footer+w.dp(24), w.dp(210), "Save layout and restart", "restart")
			button(left+w.dp(222), footer+w.dp(24), w.dp(100), "Cancel", "cancel-restart")
		} else {
			button(left, footer+w.dp(24), w.dp(92), "Refresh", "inspect")
			if goprotocol.HasCapability(state.Server.Capabilities, "recovery/v1") {
				button(left+w.dp(100), footer+w.dp(24), w.dp(105), "Save layout", "backup")
				button(left+w.dp(213), footer+w.dp(24), w.dp(115), "Restart server", "restart")
				button(left+w.dp(336), footer+w.dp(24), w.dp(105), "Retry restore", "restore")
			}
		}
	}
	br := image.Rect(r.Max.X-w.dp(98), footer+w.dp(24), r.Max.X-w.dp(24), footer+w.dp(54))
	w.button(dst, c, br, "Close", hitSettingsControl, uuid.Nil, false)
	if web && state.WebVisible {
		c.hitRegions[len(c.hitRegions)-1].Label = "server:web-dismiss"
	} else {
		c.hitRegions[len(c.hitRegions)-1].Label = "cancel"
	}
}
