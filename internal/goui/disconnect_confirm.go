package goui

import (
	"image"
	"strings"

	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
)

// Owned by layoutMu, like workspaceClosePrompt and other native modal state.
type disconnectPrompt struct {
	ID   uuid.UUID
	Name string
}

func (w *EbitengineWindow) requestDisconnectConnection(c *WorkspaceClient, id uuid.UUID) {
	if w == nil || id == uuid.Nil || w.disconnectConfirm != nil {
		return
	}
	var name string
	var isRemote bool
	for _, host := range w.hosts() {
		if host.entry.ID == id {
			name = host.entry.Name
			isRemote = host.entry.Kind == "remote"
			break
		}
	}
	if !isRemote {
		return
	}
	if name == "" {
		name = id.String()
	}
	w.contextMenu = nil
	w.chatMenu = nil
	w.disconnectConfirm = &disconnectPrompt{ID: id, Name: name}
	w.invalidateOutput()
}

func (w *EbitengineWindow) confirmDisconnectConnection(c *WorkspaceClient) {
	prompt := w.disconnectConfirm
	w.disconnectConfirm = nil
	if prompt == nil {
		return
	}
	if c != nil {
		_, remove := c.connectionActions()
		if remove != nil {
			go remove(prompt.ID)
			return
		}
	}
	if w.multi != nil {
		go w.multi.RemoveConnection(prompt.ID)
	}
}

func (w *EbitengineWindow) handleDisconnectConfirmKey(c *WorkspaceClient, spec string) bool {
	switch strings.ToLower(spec) {
	case "escape":
		w.disconnectConfirm = nil
	case "enter", "return":
		w.confirmDisconnectConnection(c)
	}
	// Consume every key while the destructive confirmation is visible.
	return true
}

func (w *EbitengineWindow) drawDisconnectConfirm(c *WorkspaceClient, dst *ebiten.Image) {
	p := w.disconnectConfirm
	if p == nil || c == nil {
		return
	}
	r := w.overlay(c, dst, w.dp(500), w.dp(230))
	fg := configColor(c.currentConfig().Theme.UIForeground, 0xe6eaea)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(24), r.Max.X-w.dp(24), r.Max.Y), c.tr("Disconnect remote host"), 20, fg, true)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(68), r.Max.X-w.dp(24), r.Max.Y), p.Name, 13, fg, false)
	w.label(dst, c, image.Rect(r.Min.X+w.dp(24), r.Min.Y+w.dp(104), r.Max.X-w.dp(24), r.Max.Y), c.tr("Disconnect from this remote host?"), 12, fg, false)
	w.button(dst, c, image.Rect(r.Min.X+w.dp(24), r.Max.Y-w.dp(58), r.Min.X+w.dp(220), r.Max.Y-w.dp(24)), "Disconnect", hitDisconnectConfirm, p.ID, true)
	w.button(dst, c, image.Rect(r.Min.X+w.dp(236), r.Max.Y-w.dp(58), r.Max.X-w.dp(24), r.Max.Y-w.dp(24)), "Cancel", hitDisconnectCancel, p.ID, false)
}
