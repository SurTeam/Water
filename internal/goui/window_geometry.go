package goui

import (
	"image"
	"math"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/hajimehoshi/ebiten/v2"
)

func windowGridSize(cfg goconfig.AppConfig, scale float64, cell nativeCellMetrics, columns, rows int) image.Point {
	dp := func(value float32) int { return int(float64(value)*scale + .5) }
	padding := dp(cfg.UI.WindowPadding)
	left := padding
	if cfg.UI.SidebarVisible {
		left = dp(cfg.UI.SidebarWidth) - padding + dp(cfg.UI.SidebarResizeHandleWidth)
	}
	width := columns*cell.width + left + padding + 2*dp(cfg.UI.PanePadding)
	title := dp(titlebarHeight(cfg.UI))
	height := rows*cell.height + title + 2*padding + 2*dp(cfg.UI.PanePadding)
	return image.Pt(int(math.Ceil(float64(width)/scale)), int(math.Ceil(float64(height)/scale)))
}

func titlebarBaseHeight(u goconfig.UIConfig) float32 {
	return u.TitlebarHeight
}
func titlebarHeight(u goconfig.UIConfig) float32 {
	return titlebarBaseHeight(u)
}

// Called before RunGame, after startup font resolution, using the same physical
// cell metrics and chrome geometry as Draw. DPI rounding leaves at most one
// logical pixel to distribute around the fitted grid.
func (w *EbitengineWindow) InitialWindowSize() image.Point {
	w.refreshDisplayScale()
	c := w.active()
	cell := measureNativeCell(w.terminalFaces(c), w.dp(float64(w.cfg.Terminal.LineHeight)))
	size := windowGridSize(w.cfg, w.scale, cell, w.cfg.Startup.WindowColumns, w.cfg.Startup.WindowRows)
	if w.isChatVisible() {
		size.X += int(math.Ceil(float64(w.currentChatWidth())))
	}
	return size
}

func (w *EbitengineWindow) refreshDisplayScale() {
	if monitor := ebiten.Monitor(); monitor != nil {
		w.scale = monitor.DeviceScaleFactor()
		if hz := monitor.RefreshRate(); hz > 0 {
			clamped := int32(min(max(hz, 30), 240))
			if prev := w.displayRefreshHz.Swap(clamped); prev != clamped {
				// Seed or update the smoothed display period immediately when
				// starting up or moving to a display with a different refresh rate.
				w.frameIntervalNanos.Store(int64(time.Second / time.Duration(clamped)))
			}
		}
	}
	// macOS may temporarily expose no monitor while its display is asleep.
	// Preserve the last scale until the monitor becomes available again.
	w.scale = max(1, w.scale)
}
func (w *EbitengineWindow) MinimumWindowSize() image.Point {
	c := w.active()
	cfg := c.currentConfig()
	cell := measureNativeCell(w.terminalFaces(c), w.dp(float64(cfg.Terminal.LineHeight)))
	return windowGridSize(cfg, w.scale, cell, cfg.Startup.WindowMinColumns, cfg.Startup.WindowMinRows)
}

func fittedTerminalGrid(r image.Rectangle, cw, lh int) image.Rectangle {
	width, height := r.Dx()/cw*cw, r.Dy()/lh*lh
	if width == 0 || height == 0 {
		return r
	}
	left, top := (r.Dx()-width)/2, (r.Dy()-height)/2
	return image.Rect(r.Min.X+left, r.Min.Y+top, r.Min.X+left+width, r.Min.Y+top+height)
}

// Legacy Gio headless captures have no native window/font resolver. Their
// fallback canvas still follows the grid config; live captures use frameSize.
func fallbackWindowSize(cfg goconfig.AppConfig) image.Point {
	return windowGridSize(cfg, 1, nativeCellMetrics{width: max(1, int(cfg.Terminal.FontSize*.6)), height: max(1, int(cfg.Terminal.LineHeight))}, cfg.Startup.WindowColumns, cfg.Startup.WindowRows)
}
