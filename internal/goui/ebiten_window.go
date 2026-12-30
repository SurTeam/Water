package goui

import (
	"encoding/json"
	"errors"
	"fmt"
	"gioui.org/widget"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goupdate"
	"github.com/SurTeam/Water/internal/govt"
	"github.com/google/uuid"
	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/exp/textinput"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
	"golang.design/x/clipboard"
)

type nativeRequest struct {
	view    *WorkspaceClient
	method  string
	params  json.RawMessage
	reply   chan nativeReply
	expires time.Time
}
type nativeReply struct {
	value any
	err   error
}
type nativeSplit struct {
	rect     image.Rectangle
	vertical bool
	tab      uuid.UUID
	path     []bool
	ratio    float32
}
type nativePane struct {
	rect   image.Rectangle
	term   *terminalClient
	id     uuid.UUID
	cw, lh int
}
type tabMeasureKey struct {
	fontFamily     string
	fontSize       float32
	scale          float64
	fontGeneration uint64
}
type nativeView struct {
	tabTitles                                      map[uuid.UUID]string
	tabTitleRevision                               uint64
	tabMeasureKey                                  tabMeasureKey
	tabTextWidths                                  map[string]int
	panes                                          map[uuid.UUID]nativePane
	splits                                         map[string]nativeSplit
	settingsScroll, sidebarScroll, tabScroll       int
	settingsOffset                                 float64
	settingsScrollRow, settingsScrollGroup         int
	settingsViewport, settingsTrack, settingsThumb image.Rectangle
	settingsContentHeight, settingsHitStart        int
	agentShelfScroll                               int
	agentShelfRect                                 image.Rectangle
	remoteFocused                                  bool
	lastActiveTab                                  uuid.UUID
	sidebarWidth                                   float32
	lastUI                                         goconfig.UIConfig
	sidebarRect, tabRect                           image.Rectangle
	sidebarContentHeight                           int
	sidebarHostsRect                               image.Rectangle
	sidebarHostsScroll                             int
	sidebarHostsContentHeight                      int
	sidebarWorkspacesRect                          image.Rectangle
	sidebarWorkspacesScroll                        int
	sidebarWorkspacesContentHeight                 int
	sidebarAgentsRect                              image.Rectangle
	sidebarAgentsScroll                            int
	sidebarAgentsContentHeight                     int
	tabOverflowLeft, tabOverflowRight              bool
	tabMaxScroll                                   int
	rename                                         *nativeRename
}

// The last geometry applied to the platform IME view. Repositioning is a
// synchronous main-thread call, so identical geometry is skipped instead of
// coupling every frame to AppKit.
type textInputFrame struct {
	x, y, width, height, scale float64
	valid                      bool
}

type nativeDrag struct {
	editor                          *widget.Editor
	sidebarWidth                    float32
	sidebarAgentsRatio              float64
	chatWidth                       float32
	kind                            automationHitKind
	hit                             automationHit
	split                           nativeSplit
	pane                            nativePane
	start                           image.Point
	windowX, windowY, width, height int
	edges                           int
	hyperlink                       string
	selecting                       bool
	moved                           bool
}

type inputTargetID struct {
	client *WorkspaceClient
	kind   uint8 // 0: terminal, 1: rename, 2: settings, 3: remote, 4: chat
	id     uuid.UUID
	focus  int
}

// EbitengineWindow owns rendering, input and window chrome. Transport requests
// enter the bounded queue; GPU and window APIs run only in Update/Draw.
type EbitengineWindow struct {
	multi                   *MultiWorkspaceClient
	cfg                     goconfig.AppConfig
	testInstance            string
	queue                   chan nativeRequest
	done                    chan struct{}
	once                    sync.Once
	views                   map[*WorkspaceClient]*nativeView
	fonts                   *nativeFonts
	textures                map[uuid.UUID]*nativeTerminalTexture
	cornerShader            *ebiten.Shader
	scale                   float64
	size                    image.Point
	mouse                   image.Point
	lastMouse               image.Point
	drag                    *nativeDrag
	pressed                 *automationHit
	lastClick               time.Time
	lastClickPoint          image.Point
	clickCount              int
	closing                 bool
	windowConfigured        bool
	shots                   []nativeRequest
	composer                textinput.Composer
	composition             string
	inputTargetKey          inputTargetID
	inputTargetSet          bool
	inputCaret              image.Rectangle
	clipboardReady          bool
	fieldEditor             *widget.Editor
	fieldScroll             float64
	platform                nativePlatform
	notificationAgents      map[string]nativeAgent
	notificationConnections map[uuid.UUID]string
	notificationShellRuns   map[string]notificationRun
	longRunObservations     map[longRunKey]longRunObservation
	longRunTabs             map[longRunLocation]int
	longRunWorkspaces       map[longRunLocation]int
	menuEvents              chan string
	sidebarHostFilter          uuid.UUID
	sidebarWorkspacesExpanded  bool
	sidebarNeedsYouExpanded    bool
	sidebarWorkspaceOrder      []sidebarWorkspaceKey
	sidebarWorkspaceCards      []sidebarWorkspaceCardLayout
	sidebarWorkspaceCols       int
	sidebarWorkspaceGridRect   image.Rectangle
	sidebarHostsScroll         int
	sidebarWorkspacesScroll    int
	sidebarAgentsScroll        int
	sidebarRevealWorkspace     sidebarWorkspaceKey
	sidebarRevealPending       bool
	sidebarWorkspacesCollapsed bool
	sidebarAgentsCollapsed     bool
	sidebarAgentsManualState   bool
	sidebarAgentsHadItems      bool
	sidebarAgentsRatio         float64
	sidebarBodyRect            image.Rectangle
	sidebarSectionSepGap       int
	sidebarWidthOverride       float32
	disconnectConfirm         *disconnectPrompt
	chatInitialized           bool
	chatVisible               bool
	workspaceChatVisible      map[uuid.UUID]bool
	chatWidth                 float32
	chatFocused               bool
	chatScroll                int
	chatContentHeight         int
	chatRect                  image.Rectangle
	chatListRect              image.Rectangle
	chatInputRect             image.Rectangle
	chatEditor                widget.Editor
	chatMu                    sync.Mutex
	chatProvider              string
	chatSessions              map[uuid.UUID]*protocolSession
	chatSessionOrder          []uuid.UUID
	workspaceActiveAgent      map[uuid.UUID]uuid.UUID
	workspaceActiveAgentTab   map[uuid.UUID]uuid.UUID
	rightPanelTab             string
	chatMenu                  *chatDropdownMenu
	contextMenu               *paneContextMenu
	rightFiles                *rightFilesState
	rightFilesWatchCancel     func()
	pinchMu                   sync.Mutex
	pendingPinches            []previewPinchEvent
	quitServer              func() error
	newWindow               func() error
	windowResult            chan error
	quitResult              chan error
	quitError               string
	updates                 *goupdate.Manager
	updateVisible           bool
	updateRestartAllowed    atomic.Bool
	updateResult            chan error
	updating                atomic.Bool
	beforeUpdateInstall     func()
	lastWindowFrame         atomic.Pointer[gomodel.RecoveryWindow]
	pendingWindowFrame      atomic.Pointer[gomodel.RecoveryWindow]
	startupAcknowledged     bool
	startupFrameDrawn       bool
	frameRevision           atomic.Uint64
	presentedRevision       atomic.Uint64
	continuousInput         atomic.Bool
	cursorBlink             atomic.Bool
	frameWake               chan struct{}
	frameActivity           atomic.Int64
	displayRefreshHz        atomic.Int32
	frameIntervalNanos      atomic.Int64
	lastDrawAt              time.Time
	lastEventDrawAt         time.Time
	frameStartedAt          time.Time
	presentMisses           atomic.Int64
	imeFrame                textInputFrame
	imeCommitted            bool
	echoTimer               *time.Timer
	echoWaitMisses          int
	echoWaitArmed           bool
	echoWaitDisabledUntil   time.Time
	visibleTerminals        atomic.Pointer[map[uuid.UUID]struct{}]
	keyRepeat               nativeKeyRepeater
	layoutRevision          uint64
	drawnRevision           uint64
	tickSeen                bool
	lastDrawnScreenSize     image.Point
	lastLayout              time.Time
	overlayBounds           image.Rectangle
	lastFrameSize           image.Point
	lastFrameScale          float64
	lastFocus               bool
	lastBlink               bool
	lastFontGeneration      uint64
	wasInvisible            bool
	invisibleSince          time.Time
	invisibleReclaimed      bool
	catchingUp              bool
	rasterPending           bool
	rasterDeadline          time.Time
	lastPacingVisible       bool
	revealHold              int
	titlebarZoom            atomic.Bool
	dragTargets             atomic.Pointer[dragTargetList]
	fitWindowSeen           bool
	fitWindowX              int
	fitWindowY              int
	fitWindowW              int
	fitWindowH              int
	fitMonitor              *ebiten.MonitorType
	fileDropText            string // pending file-drop text to insert into the terminal
	frameStateValid         bool
	frameFocused            bool
	frameMinimized          bool
	frameFullscreen         bool
	lastOutsideWidth        int
	lastOutsideHeight       int
	lastScaleCheck          time.Time
	lastWindowStateCheck    time.Time
	lastFitCheck            time.Time
	lastPlatformUpdate      time.Time
	lastPlatformConfig      goconfig.AppConfig
	lastPlatformFocused     bool
	platformUpdated         bool
	lastNotifyCheck         time.Time
	notifyFingerprint       uint64
	cursorLayoutRevision    uint64
	cursorMouse             image.Point
	cursorSize              image.Point
	cursorValid             bool
	pressedKeys             []ebiten.Key
	inputChars              []rune
}

func (w *EbitengineWindow) isFocused() bool {
	if w.frameStateValid {
		return w.frameFocused
	}
	return ebiten.IsFocused()
}

func (w *EbitengineWindow) isMinimized() bool {
	if w.frameStateValid {
		return w.frameMinimized
	}
	return ebiten.IsWindowMinimized()
}

func (w *EbitengineWindow) isFullscreen() bool {
	if w.frameStateValid {
		return w.frameFullscreen
	}
	return ebiten.IsFullscreen()
}

// Invalidate coalesces worker updates without doing graphics work off-thread.
func (w *EbitengineWindow) Invalidate() {
	countNativeInvalidation()
	w.frameActivity.Store(time.Now().UnixNano())
	w.invalidateOutput()
}

// Output publication has its own bounded cadence. It must not turn on the
// display-rate input loop merely because a PTY keeps producing bytes.
func (w *EbitengineWindow) invalidateOutput() {
	w.frameRevision.Add(1)
	select {
	case w.frameWake <- struct{}{}:
	default:
	}
}

// notePresentedFrame keeps a bounded estimate of the display frame period and
// counts frames that missed a presentation. The publication cadence and the
// bounded echo wait both use this instead of a hardcoded 60Hz. Gaps from an
// idle (event-driven) window are ignored so they do not look like slow frames.
func (w *EbitengineWindow) notePresentedFrame(now time.Time) {
	if !w.lastDrawAt.IsZero() {
		gapLimit := 4 * w.frameInterval()
		if interval := now.Sub(w.lastDrawAt); interval > 0 && interval < gapLimit {
			previous := w.frameIntervalNanos.Load()
			if previous <= 0 {
				w.frameIntervalNanos.Store(int64(interval))
			} else {
				w.frameIntervalNanos.Store((previous*3 + int64(interval)) / 4)
			}
			sampleNativeLatency("present.interval", interval)
			if interval > w.frameInterval()*3/2 {
				w.presentMisses.Add(1)
				countNativeWork("count.present_miss", 1)
				if w.echoWaitArmed {
					// A frame that waited for its echo and still missed the
					// presentation counts against the wait, so a slow or busy
					// display disables it instead of paying the budget forever.
					w.echoWaitMisses++
					if w.echoWaitMisses >= echoWaitMissLimit {
						w.echoWaitMisses = 0
						w.echoWaitDisabledUntil = now.Add(echoWaitBackoff)
					}
				}
			}
		}
	}
	w.lastDrawAt = now
	w.echoWaitArmed = false
}

// frameInterval reports the smoothed display period, clamped to a plausible
// range so a stalled or hidden window cannot distort the cadence.
func (w *EbitengineWindow) frameInterval() time.Duration {
	value := w.frameIntervalNanos.Load()
	if value <= 0 {
		if hz := w.displayRefreshHz.Load(); hz > 0 {
			return min(max(time.Second/time.Duration(hz), time.Second/240), time.Second/30)
		}
		return time.Second / 60
	}
	return min(max(time.Duration(value), time.Second/240), time.Second/30)
}

const (
	// echoDrawSlack is the delay between the wait ending and Draw reading the
	// terminal snapshot. An echo published inside this slack still lands in
	// this frame, so it is part of the usable budget.
	echoDrawSlack = 500 * time.Microsecond
	// echoWaitOverhead covers the IME session rebuild and one snapshot build
	// that share the frame with the wait.
	echoWaitOverhead = 200 * time.Microsecond
	// After this many consecutive misses the wait backs off for a while. A
	// shell that does not echo would otherwise pay the budget on every key.
	echoWaitMissLimit = 8
	echoWaitBackoff   = 2 * time.Second
	// echoFixedOffsets is the fixed part of the inclusion test: the write
	// offset, the IME rebuild and the Draw snapshot delay that separate the
	// PTY write from the snapshot read.
	echoFixedOffsets = 600 * time.Microsecond
)

// syncEchoWait blocks for at most one budget so the first output after a
// keystroke is published before this frame draws. The budget follows the
// measured frame period and echo latency: a frame without headroom or a shell
// whose echo is slower than the budget skips the wait instead of stretching
// the frame. The pump signals non-blockingly; no lock is held while waiting.
func (w *EbitengineWindow) syncEchoWait(c *WorkspaceClient) {
	countNativeWork("count.echo_wait_enter", 1)
	term := c.echoWaitTerm.Swap(nil)
	if term == nil || term.closed.Load() {
		return
	}
	// The owned test fixture runs without window focus; the wait itself only
	// depends on frame timing, so it stays measurable there.
	focused := w.isFocused() || w.testUnfocused()
	if !echoWaitAllowed(focused, windowChromeVisible(w), w.catchingUp || w.rasterPending, w.closing) {
		countNativeWork("count.echo_wait_skip_focus", 1)
		return
	}
	now := time.Now()
	if !w.echoWaitDisabledUntil.IsZero() && now.Before(w.echoWaitDisabledUntil) {
		return
	}
	period := w.frameInterval()
	budget := echoWaitBudget(period, time.Duration(term.echoLatency.Load()))
	if budget <= 0 {
		countNativeWork("count.echo_wait_skip_budget", 1)
		return
	}
	if !w.frameStartedAt.IsZero() {
		if remaining := period - now.Sub(w.frameStartedAt); remaining <= budget+echoWaitOverhead {
			return
		}
	}
	// Drop a token left by an earlier publish, then re-check: the echo may have
	// arrived before this frame reached the wait.
	select {
	case <-term.echoSignal:
	default:
	}
	if !term.echoBypass(now) {
		w.echoWaitMisses = 0
		return
	}
	if w.echoTimer == nil {
		w.echoTimer = time.NewTimer(time.Hour)
		w.echoTimer.Stop()
	}
	countNativeWork("count.echo_wait_run", 1)
	w.echoTimer.Reset(budget)
	w.echoWaitArmed = true
	select {
	case <-term.echoSignal:
		w.echoWaitMisses = 0
		sampleNativeLatency("input.echo_wait", time.Since(now))
	case <-w.echoTimer.C:
		w.echoWaitMisses++
		if w.echoWaitMisses >= echoWaitMissLimit {
			w.echoWaitMisses = 0
			w.echoWaitDisabledUntil = now.Add(echoWaitBackoff)
		}
	}
}

// echoWaitBudget returns the bounded wait for one keystroke frame. It is zero
// until an echo latency has actually been measured. The cap is the frame
// budget left after the IME restart and one snapshot build (P/6), and the wait
// is only enabled when the measured latency can still land in this frame,
// i.e. latency <= U+R+budget+delta-epsilon (0.9ms of fixed offsets here).
// That keeps the frame-occupancy bound while adapting the hard limit to the
// measured latency instead of a fixed 2.3ms.
// echoWaitAllowed keeps the bounded wait on the focused, visible, idle path
// only: an unfocused, hidden or closing window must never block a frame.
func echoWaitAllowed(focused, visible, catchingUp, closing bool) bool {
	return focused && visible && !catchingUp && !closing
}

func echoWaitBudget(period, latency time.Duration) time.Duration {
	if latency <= 0 {
		return 0
	}
	budget := min(period/6-echoWaitOverhead, 2*latency)
	if budget <= 0 {
		return 0
	}
	// Only wait when the measured write-to-publish latency can still land in
	// this frame. The frame budget left after the fixed offsets is what makes
	// an echo of B milliseconds includable; a slower echo never waits.
	if latency > echoFixedOffsets+budget {
		return 0
	}
	return budget
}

func NewEbitengineWindow(multi *MultiWorkspaceClient, cfg goconfig.AppConfig) *EbitengineWindow {
	w := &EbitengineWindow{multi: multi, cfg: cfg, queue: make(chan nativeRequest, 128), done: make(chan struct{}), menuEvents: make(chan string, 16), views: map[*WorkspaceClient]*nativeView{}, textures: map[uuid.UUID]*nativeTerminalTexture{}, scale: 1}
	w.fonts = newNativeFonts(cfg)
	w.frameWake = make(chan struct{}, 1)
	w.clipboardReady = clipboard.Init() == nil
	w.initComposer()
	textCommandWindow.Store(w)
	w.Invalidate()
	go w.scheduleFrames()
	return w
}

// Minimum FPS mode wakes for native input. Workers coalesce their invalidations
// here at display cadence; periodic maintenance covers native menus, visibility,
// settings completion and cursor blink without a permanent 60 Hz frame loop.
func (w *EbitengineWindow) scheduleFrames() {
	timer := time.NewTimer(0)
	defer timer.Stop()
	retrying := false
	for {
		select {
		case <-w.done:
			return
		case <-w.frameWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			retrying = false
		case <-timer.C:
			if retrying {
				pending := len(w.queue) > 0 || w.continuousInput.Load() || w.frameRevision.Load() != w.presentedRevision.Load()
				if !pending {
					retrying = false
					timer.Reset(frameScheduleDelay(time.Now(), false, w.cursorBlink.Load(), w.frameInterval()))
					continue
				}
			}
			countNativeWork("count.frame_timer", 1)
		}
		ebiten.ScheduleFrame()
		// Draw can precede the Update that consumes queued input, so keep
		// retrying pending work at display cadence. Idle windows only need
		// maintenance and transitions of an actually visible blinking cursor.
		pending := len(w.queue) > 0 || w.continuousInput.Load() || w.frameRevision.Load() != w.presentedRevision.Load()
		retrying = pending
		timer.Reset(frameScheduleDelay(time.Now(), pending, w.cursorBlink.Load(), w.frameInterval()))
	}
}

// SetTestInstance names the owned test fixture that launched this window.
func (w *EbitengineWindow) SetTestInstance(instance string) { w.testInstance = instance }
func (w *EbitengineWindow) SetBeforeUpdateInstall(fn func()) { w.beforeUpdateInstall = fn }
func (w *EbitengineWindow) CaptureWindowFrame() *gomodel.RecoveryWindow {
	frame := w.lastWindowFrame.Load()
	if frame == nil {
		return nil
	}
	copy := *frame
	return &copy
}
func (w *EbitengineWindow) QueueRestoreWindowFrame(frame *gomodel.RecoveryWindow) {
	if frame == nil || frame.Validate() != nil {
		return
	}
	copy := *frame
	w.pendingWindowFrame.Store(&copy)
	w.Invalidate()
}
func (w *EbitengineWindow) applyPendingWindowFrame() {
	frame := w.pendingWindowFrame.Swap(nil)
	if frame == nil || frame.Validate() != nil {
		return
	}
	minimum := w.MinimumWindowSize()
	width := max(minimum.X, frame.Width)
	height := max(minimum.Y, frame.Height)
	if frame.Maximized {
		ebiten.SetWindowSize(width, height)
		ebiten.SetWindowPosition(frame.X, frame.Y)
		ebiten.MaximizeWindow()
	} else {
		if ebiten.IsWindowMaximized() {
			ebiten.RestoreWindow()
		}
		ebiten.SetWindowSize(width, height)
		ebiten.SetWindowPosition(frame.X, frame.Y)
	}
	copy := *frame
	copy.Width, copy.Height = width, height
	w.lastWindowFrame.Store(&copy)
}

// testUnfocused is true when WATER_TEST_UNFOCUSED=1: the window started
// InitUnfocused and the regression runner drives all input via the control
// API. Separate from WATER_TEST_INSTANCE (which also names the title and is
// set by manual single-script runs that keep the focused startup).
func (w *EbitengineWindow) testUnfocused() bool {
	return os.Getenv("WATER_TEST_UNFOCUSED") == "1"
}
func (w *EbitengineWindow) windowTitle() string {
	if w.testInstance != "" {
		return "Water Test"
	}
	return "Water"
}
func (w *EbitengineWindow) Attach(c *WorkspaceClient) { c.native.Store(w) }
func (w *EbitengineWindow) Close() {
	w.once.Do(func() { w.closeAllChatSessions(); close(w.done); w.fonts.close() })
}
func (w *EbitengineWindow) active() *WorkspaceClient {
	w.multi.mu.RLock()
	defer w.multi.mu.RUnlock()
	if c := w.multi.connections[w.multi.active]; c != nil {
		return c.view
	}
	return nil
}
func (w *EbitengineWindow) view(c *WorkspaceClient) *nativeView {
	if w.views == nil {
		w.views = make(map[*WorkspaceClient]*nativeView)
	}
	v := w.views[c]
	if v == nil {
		v = &nativeView{panes: map[uuid.UUID]nativePane{}, splits: map[string]nativeSplit{}}
		w.views[c] = v
	}
	return v
}
func (w *EbitengineWindow) dp(n float64) int { return int(n*w.scale + .5) }
func (w *EbitengineWindow) Layout(outsideWidth, outsideHeight int) (int, int) {
	now := time.Now()
	if w.scale <= 0 || outsideWidth != w.lastOutsideWidth || outsideHeight != w.lastOutsideHeight || now.Sub(w.lastScaleCheck) >= 500*time.Millisecond {
		w.refreshDisplayScale()
		w.lastScaleCheck = now
	}
	w.lastOutsideWidth, w.lastOutsideHeight = outsideWidth, outsideHeight
	w.size = image.Pt(max(1, w.dp(float64(outsideWidth))), max(1, w.dp(float64(outsideHeight))))
	return w.size.X, w.size.Y
}

func (w *EbitengineWindow) request(c *WorkspaceClient, method string, params json.RawMessage) (any, error) {
	r := nativeRequest{view: c, method: method, params: params, reply: make(chan nativeReply, 1), expires: time.Now().Add(5 * time.Second)}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case w.queue <- r:
		if method == "ui.wheel" {
			w.invalidateOutput()
		} else {
			w.Invalidate()
		}
		// Control input is latency-sensitive; wake the native event loop now
		// rather than waiting for the next output coalescing tick.
		ebiten.ScheduleFrame()
	case <-w.done:
		return nil, errors.New("window closed")
	case <-timer.C:
		return nil, errors.New("window input queue busy")
	}
	select {
	case result := <-r.reply:
		return result.value, result.err
	case <-w.done:
		return nil, errors.New("window closed")
	case <-timer.C:
		return nil, errors.New("window request timed out")
	}
}

// deliverFileDrop inserts shell-quoted absolute paths from a file drop.
// It must run while the window is unfocused: ebiten exposes DroppedFiles for
// only the Update that follows the drop.
func (w *EbitengineWindow) deliverFileDrop(c *WorkspaceClient) {
	if paths := pathsFromDroppedFS(ebiten.DroppedFiles()); len(paths) > 0 {
		text := c.fileDropText(paths)
		if w.fileDropText != "" {
			text = w.fileDropText + " " + text
		}
		w.fileDropText = text
	}
	if w.fileDropText == "" {
		return
	}
	text := w.fileDropText
	w.fileDropText = ""
	id, ok := c.activeTerminalID()
	if !ok {
		return
	}
	c.mu.RLock()
	term := c.terminals[id]
	c.mu.RUnlock()
	if term == nil {
		return
	}
	term.mu.RLock()
	snap := term.snapshot
	term.mu.RUnlock()
	data := []byte(text)
	if snap.BracketedPaste && c.currentConfig().Features.BracketedPaste {
		data = append(append([]byte("\x1b[200~"), data...), []byte("\x1b[201~")...)
	}
	term.input.emit(data)
}

func (w *EbitengineWindow) Update() error {
	now := time.Now()
	w.tickSeen = true
	w.frameStartedAt = now
	w.frameFocused = ebiten.IsFocused()
	if !w.frameStateValid || w.size != w.lastFrameSize || w.frameFocused != w.lastFocus || now.Sub(w.lastWindowStateCheck) >= 250*time.Millisecond {
		w.frameMinimized = ebiten.IsWindowMinimized()
		w.frameFullscreen = ebiten.IsFullscreen()
		w.lastWindowStateCheck = now
		wx, wy := ebiten.WindowPosition()
		if ww, wh := ebiten.WindowSize(); ww > 0 && wh > 0 {
			w.lastWindowFrame.Store(&gomodel.RecoveryWindow{
				X: wx, Y: wy, Width: ww, Height: wh, Maximized: ebiten.IsWindowMaximized(),
			})
		}
	}
	w.frameStateValid = true
	w.pressedKeys = inpututil.AppendPressedKeys(w.pressedKeys[:0])
	defer w.updateFramePacing()
	defer func() {
		blinking := w.focusedCursorBlinks(w.active())
		if w.cursorBlink.Swap(blinking) != blinking {
			// Re-arm the scheduler after Update publishes a focus, visibility
			// or cursor-mode change, including when no revision is pending.
			select {
			case w.frameWake <- struct{}{}:
			default:
			}
		}
	}()
	noteLiveWindow(w)
	ensureWindowDragHook()
	if w.consumeTitlebarZoom() {
		w.toggleMaximize()
	}
	if w.drainPinchEvents() {
		w.invalidateOutput()
	}
	ensureTextCommandHook()
	applySystemKeyRepeat(&w.keyRepeat)
	if end := traceNativeWork("native.update"); end != nil {
		defer end()
	}
	defer func() {
		// Moving the window is handled outside the frame loop. Keeping a
		// titlebar drag "active" would turn vsync on and redraw every tick,
		// which is what makes the window lag the cursor.
		w.continuousInput.Store(len(w.pressedKeys) > 0 || windowDragNeedsFrames(w.drag) || w.composition != "")
	}()
	if !w.windowConfigured {
		// Apply decoration to the live native window too: platform startup can
		// alter its initial style while setting up resizability and focus.
		ebiten.SetWindowDecorated(false)
		platform, err := newNativePlatform(func(action string) {
			select {
			case <-w.done:
				return
			default:
			}
			select {
			case w.menuEvents <- action:
				w.Invalidate()
			default:
			}
		}, func() {
			select {
			case <-w.done:
				return
			default:
			}
			w.invalidateOutput()
		}, w.quitServer != nil)
		if err != nil {
			return err
		}
		w.platform = platform
		w.windowConfigured = true
		// Drag delivery comes from ebiten.DroppedFiles (GLFW already accepts the
		// drop). RegisterFileDrop does not receive AppKit callbacks on macOS.
		w.platform.RegisterFileDrop(nil)
	}
	w.applyPendingWindowFrame()
	c := w.active()
	if c == nil {
		return nil
	}
	select {
	case paths := <-finderFolderRequests:
		for _, path := range paths {
			w.menuAction("open-folder:" + path)
		}
	default:
	}
		if w.startupFrameDrawn && !w.startupAcknowledged {
			w.startupAcknowledged = true
			// An in-app update keeps the local server across GUI replacement. After
			// the first-frame ACK releases that protection, restart an outdated
			// local server so new shells are not stuck on a pre-update supervisor
			// that lost macOS Full Disk Access / Downloads permission.
			preserved := goupdate.PreserveServer()
			go func() {
				goupdate.AcknowledgeStartup()
				if preserved && w.multi != nil {
					w.multi.RestartOutdatedLocalServersAfterUpdate()
				}
			}()
		}
	if w.quitResult != nil {
		select {
		case err := <-w.quitResult:
			w.quitResult = nil
			if err == nil {
				w.closing = true
			} else {
				w.quitError = c.trf("Server shutdown failed: %s", err.Error())
			}
		default:
		}
	}
	if w.windowResult != nil {
		select {
		case err := <-w.windowResult:
			w.windowResult = nil
			if err != nil {
				w.quitError = c.trf("New window failed: %s", err.Error())
			}
		default:
		}
	}
	for n := 0; n < 16; n++ {
		select {
		case action := <-w.menuEvents:
			w.menuAction(action)
			w.Invalidate()
		default:
			n = 16
		}
	}
	if w.updateResult != nil {
		select {
		case err := <-w.updateResult:
			w.updateResult = nil
			if err == nil {
				w.updating.Store(true)
				w.closing = true
			} else {
				w.updating.Store(false)
			}
			w.Invalidate()
		default:
		}
	}
	if w.closing || ebiten.IsWindowBeingClosed() {
		wx, wy := ebiten.WindowPosition()
		if ww, wh := ebiten.WindowSize(); ww > 0 && wh > 0 {
			w.lastWindowFrame.Store(&gomodel.RecoveryWindow{
				X: wx, Y: wy, Width: ww, Height: wh, Maximized: ebiten.IsWindowMaximized(),
			})
		}
		return ebiten.Termination
	}
	x, y := ebiten.CursorPosition()
	w.mouse = image.Pt(x, y)
	focused := w.frameFocused
	blink := now.UnixMilli()%1000 < 600
	fontGeneration := w.fonts.generation.Load()
	sizeChanged := w.size != w.lastFrameSize
	focusChanged := focused != w.lastFocus
	if sizeChanged || windowDragNeedsFrames(w.drag) {
		w.Invalidate()
	} else if nativeHoverChanged(c.hitRegions, w.lastMouse, w.mouse) || w.scale != w.lastFrameScale || focusChanged || fontGeneration != w.lastFontGeneration {
		w.invalidateOutput()
	}
	if blink != w.lastBlink && w.focusedCursorBlinks(c) {
		w.frameRevision.Add(1)
	}
	w.lastFrameSize, w.lastFrameScale, w.lastFocus, w.lastBlink, w.lastFontGeneration = w.size, w.scale, focused, blink, fontGeneration
	// Active keys retain the 60 Hz input/repeat clock. Keyboard and pointer
	// edits can be purely local; idle windows need no display-rate polling.
	if len(w.pressedKeys) > 0 || inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft) || inpututil.IsMouseButtonJustReleased(ebiten.MouseButtonLeft) || inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonRight) {
		w.Invalidate()
	}
	if dx, dy := ebiten.Wheel(); dx != 0 || dy != 0 {
		w.invalidateOutput()
	}
	platformConfig := c.currentConfig()
	if w.frameFullscreen {
		platformConfig.UI.WindowCornerRadius = 0
	}
	if !w.platformUpdated || focusChanged || w.lastPlatformFocused != focused ||
		platformConfig.Shortcuts != w.lastPlatformConfig.Shortcuts ||
		platformConfig.UI.Language != w.lastPlatformConfig.UI.Language ||
		platformConfig.UI.WindowCornerRadius != w.lastPlatformConfig.UI.WindowCornerRadius ||
		now.Sub(w.lastPlatformUpdate) >= 500*time.Millisecond {
		w.platform.Update(platformConfig)
		w.platformUpdated = true
		w.lastPlatformUpdate = now
		w.lastPlatformConfig = platformConfig
		w.lastPlatformFocused = focused
	}
	if sizeChanged || focusChanged || !w.fitWindowSeen || now.Sub(w.lastFitCheck) >= 500*time.Millisecond {
		w.maybeFitWindowHeight()
		w.lastFitCheck = now
	}
	if fp := w.notificationStateFingerprint(); w.notificationAgents == nil || fp != w.notifyFingerprint || now.Sub(w.lastNotifyCheck) >= time.Second {
		w.processNotificationsAt(c, focused, now)
		w.notifyFingerprint = fp
		w.lastNotifyCheck = now
	}
	w.processTerminalReports()
	w.syncLiveViews(c, focused)
	revision := w.frameRevision.Load()
	if revision != w.layoutRevision {
		w.layout(c, nil)
		w.layoutRevision, w.lastLayout = revision, now
	}
	processed := false
	for n := 0; n < 128; n++ {
		select {
		case r := <-w.queue:
			w.handleRequest(r)
			processed = true
		default:
			n = 128
		}
	}
	if w.closing {
		return nil
	}
	// A connection switch from either input path takes effect immediately.
	c = w.active()
	if c == nil {
		return nil
	}
	// Drops arrive on an unfocused window too. Reading them after the focus
	// return drops the only frame ebiten reports DroppedFiles.
	w.deliverFileDrop(c)
	if !w.frameFocused {
		w.keyRepeat = nativeKeyRepeater{}
		w.composer.Cancel()
		// In the owned test fixture the window starts InitUnfocused and the
		// control API drives input, so key events (incl. IME-confirmed native
		// text) are still delivered without activating the app.
		if !w.testUnfocused() {
			// Drop any echo wait recorded before focus was lost.
			w.syncEchoWait(c)
			return nil
		}
	}
	// Keyboard and IME input runs before the post-queue layout: the PTY write
	// starts the echo latency chain, and the layout that follows observes any
	// state change the input produced.
	if err := w.handleFrameInput(c); err != nil {
		return err
	}
	if processed || w.frameRevision.Load() != w.layoutRevision {
		w.layout(c, nil)
		w.layoutRevision = w.frameRevision.Load()
	}
	w.nativePointer(c)
	w.updateCursor(c)
	// Wait (bounded) for the echo of this frame's keystroke so it can be drawn
	// in this frame instead of the next one. Skipped when the frame has no
	// headroom, when the window is not focused, or after repeated misses.
	w.syncEchoWait(c)
	return nil
}

// handleFrameInput dispatches keyboard, IME and control input for one frame.
// It is called before the post-queue layout so a keystroke is written to the
// PTY as early as possible; the layout that follows observes any state change.
func (w *EbitengineWindow) handleFrameInput(c *WorkspaceClient) error {
	w.keyRepeat.observeReleases(ebiten.IsKeyPressed)
	// Command chords must not be swallowed or turned into text by the IME.
	// Active composition remains owned by the input method until it commits.
	if w.composition == "" && (ebiten.IsKeyPressed(ebiten.KeyControl) || ebiten.IsKeyPressed(ebiten.KeyMeta) || ebiten.IsKeyPressed(ebiten.KeyAlt)) {
		w.composer.Cancel()
		if w.applyTextCommands(c) {
			w.Invalidate()
		}
		w.nativeKeys(c)
		return nil
	}
	previousComposition := w.composition
	end := traceNativeWork("input.frame")
	// input.ime covers Composer.Update, which consumes IME commits and, after
	// each commit, synchronously rebuilds the platform text session.
	imeEnd := traceNativeWork("input.ime")
	imeStarted := time.Now()
	w.imeCommitted = false
	handled, err := w.updateComposer(c)
	if imeEnd != nil {
		imeEnd()
	}
	if w.imeCommitted {
		// This Update consumed a commit and synchronously rebuilt the platform
		// text session; report the whole call so the rebuild cost is visible.
		w.imeCommitted = false
		sampleNativeLatency("input.ime_commit", time.Since(imeStarted))
	}
	if handled || previousComposition != w.composition {
		w.Invalidate()
	}
	if err != nil {
		if end != nil {
			end()
		}
		return err
	}
	return w.finishFrameInput(c, handled, previousComposition, end)
}

// finishFrameInput applies queued editing keys, the physical-key fallback and
// the key-repeat bookkeeping shared by the timed and untimed IME paths.
func (w *EbitengineWindow) finishFrameInput(c *WorkspaceClient, handled bool, previousComposition string, end func()) error {
	// Editing keys arrive as text-command events while the IME view owns the
	// responder chain. Apply them before the physical-key fallback.
	ensureTextCommandHook()
	if w.applyTextCommands(c) {
		handled = true
		// The IME view consumed these editing keys before GLFW, so the
		// pressed-key sampling in Update never sees them and cannot wake a
		// frame. Invalidate, or a purely local edit (caret move, backspace
		// in a dialog or settings field) stays on the stale screen until
		// the next unrelated keystroke.
		w.Invalidate()
	}
	if handled || previousComposition != "" {
		w.keyRepeat.consumePressed(w.pressedKeys)
	}
	if !handled {
		w.nativeKeys(c)
	}
	if end != nil {
		end()
	}
	return nil
}

// applyTextCommands applies editing commands queued by the platform view.
// Commands the input method declined while it owned marked text are skipped
// while composition is active; commands addressed to the application still
// apply if composition is marked.
func (w *EbitengineWindow) applyTextCommands(c *WorkspaceClient) bool {
	specs := takeTextCommands(w.composition != "")
	if len(specs) == 0 {
		return false
	}
	for _, spec := range specs {
		w.key(c, spec)
	}
	return true
}

func (w *EbitengineWindow) Draw(screen *ebiten.Image) {
	if end := traceNativeWork("native.draw"); end != nil {
		defer end()
	}
	drawNow := time.Now()
	if ebiten.FPSMode() == ebiten.FPSModeVsyncOn {
		w.notePresentedFrame(drawNow)
		w.lastEventDrawAt = drawNow
	} else {
		if !w.lastEventDrawAt.IsZero() {
			if interval := drawNow.Sub(w.lastEventDrawAt); interval > 0 && interval < 4*w.frameInterval() {
				sampleNativeLatency("present.interval", interval)
			}
		}
		w.lastEventDrawAt = drawNow
		w.lastDrawAt = time.Time{}
		w.echoWaitArmed = false
	}
	revision := w.frameRevision.Load()
	w.presentedRevision.Store(revision)
	// Ebitengine does not swap buffers for hidden or fully occluded windows.
	// Continuing to draw accumulates graphics commands until restore, including automatic
	// screen clears. Leave the retained frame untouched while Update and the
	// terminal workers keep running. Explicit screenshots still render once.
	if !windowChromeVisible(w) && len(w.shots) == 0 {
		w.wasInvisible = true
		if w.invisibleSince.IsZero() {
			w.invisibleSince = drawNow
		} else if !w.invisibleReclaimed && drawNow.Sub(w.invisibleSince) >= 3*time.Second {
			// Release large offscreen terminal render targets while the window
			// is hidden or minimized; they rebuild cleanly within the raster
			// deadline on restore.
			for id, cache := range w.textures {
				if cache.surface != nil {
					cache.surface.Deallocate()
				}
				for _, tex := range cache.images {
					tex.Deallocate()
				}
				delete(w.textures, id)
			}
			if c := w.active(); c != nil {
				c.mu.RLock()
				for _, term := range c.terminals {
					if term != nil && term.view != nil {
						term.view.mu.Lock()
						term.view.cache = map[int]preparedRow{}
						term.view.mu.Unlock()
					}
				}
				c.mu.RUnlock()
			}
			w.invisibleReclaimed = true
			go debug.FreeOSMemory()
		}
		return
	}
	w.invisibleSince = time.Time{}
	w.invisibleReclaimed = false
	// A wake can produce a zero-tick frame: Ebitengine's clock is not due for
	// the next Update yet, so Draw runs without Update. Update is the only path
	// that drains queued control requests and applies frame input (keys, IME
	// text commands, shortcuts). Without a follow-up wake that input would wait
	// for the 1 s idle maintenance timer, which reads as a ~1 s freeze after
	// typing or switching panes. Invalidate so the scheduler retries at display
	// cadence until an Update tick lands.
	if !w.tickSeen {
		w.invalidateOutput()
	}
	w.tickSeen = false
	screenSize := screen.Bounds().Size()
	sizeChanged := screenSize != w.lastDrawnScreenSize
	resizingOrDragging := (w.drag != nil && w.drag.edges != 0) || isNativeWindowDragging()
	if revision == w.drawnRevision && !sizeChanged && !resizingOrDragging && !w.wasInvisible && !w.catchingUp && len(w.shots) == 0 {
		return
	}
	// Acknowledge consumption after rendering: the worker may publish the next
	// view immediately, without another timer or a request on the next Update.
	defer func() {
		if c := w.active(); c != nil {
			select {
			case c.snapshotWake <- struct{}{}:
			default:
			}
		}
	}()
	if w.wasInvisible {
		// The frame that shows the window again used to rasterize every dirty
		// row and then wait on a newly enabled display link. That stalls the
		// main thread long enough for the beachball. Paint within a budget and
		// finish on later ticks.
		w.catchingUp = true
	}
	w.wasInvisible = false
	w.rasterPending = false
	if len(w.shots) == 0 {
		w.rasterDeadline = time.Now().Add(min(w.frameInterval()/2, 8*time.Millisecond))
	} else {
		w.rasterDeadline = time.Time{}
		w.catchingUp = false
	}
	w.drawnRevision = revision
	w.lastDrawnScreenSize = screenSize
	if end := traceNativeWork("native.present"); end != nil {
		defer end()
	}
	screen.Clear()
	if c := w.active(); c != nil {
		w.layout(c, screen)
		visible := map[uuid.UUID]bool{}
		for _, pane := range w.view(c).panes {
			visible[pane.term.id] = true
		}
		for id, cache := range w.textures {
			if !visible[id] {
				if cache.surface != nil {
					cache.surface.Deallocate()
				}
				for _, tex := range cache.images {
					tex.Deallocate()
				}
				delete(w.textures, id)
				c.mu.RLock()
				term := c.terminals[id]
				c.mu.RUnlock()
				if term != nil && term.view != nil {
					term.view.mu.Lock()
					term.view.cache = map[int]preparedRow{}
					term.view.mu.Unlock()
				}
			}
		}
		if st := w.rightFiles; st != nil {
			st.mu.Lock()
			dropPreviewTextures := st.previewPath == "" || (st.previewTexturesDirty && st.previewKind != previewKindImage && st.previewKind != previewKindPDF)
			if dropPreviewTextures {
				st.previewPages = nil
				st.previewTexturesDirty = false
			}
			st.mu.Unlock()
			if dropPreviewTextures && len(st.previewTextures) > 0 {
				for _, tex := range st.previewTextures {
					if tex != nil {
						tex.Deallocate()
					}
				}
				st.previewTextures = nil
			}
		}
	}
	w.rasterDeadline = time.Time{}
	if w.rasterPending {
		w.invalidateOutput()
	} else {
		w.catchingUp = false
	}
	w.maskWindow(screen)
	w.startupFrameDrawn = true
	if len(w.shots) > 0 {
		img := image.NewRGBA(screen.Bounds())
		screen.ReadPixels(img.Pix)
		shots := w.shots
		w.shots = nil
		// PNG encoding and filesystem I/O must not block the frame loop.
		go func() {
			for _, r := range shots {
				var p struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(r.params, &p)
				value, err := saveNativeScreenshot(img, p.Path)
				r.reply <- nativeReply{value, err}
			}
		}()
	}
}

func saveNativeScreenshot(img *image.RGBA, path string) (any, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "target/water-screenshot.png"
	}
	if filepath.Ext(path) == "" {
		path += ".png"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	err = png.Encode(f, img)
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "width": img.Bounds().Dx(), "height": img.Bounds().Dy(), "renderer": "ebitengine"}, nil
}

func (w *EbitengineWindow) handleRequest(r nativeRequest) {
	if time.Now().After(r.expires) {
		r.reply <- nativeReply{err: errors.New("window request expired")}
		return
	}
	var p struct {
		Action                 string `json:"action"`
		Keystroke              string `json:"keystroke"`
		X, Y, ToX, ToY, DX, DY float32
		ClickCount             int  `json:"click_count"`
		Shift                  bool `json:"shift"`
	}
	// JSON's snake-case coordinates are separate from Go field names.
	var coords struct {
		ToX float32 `json:"to_x"`
		ToY float32 `json:"to_y"`
	}
	if err := json.Unmarshal(r.params, &p); err != nil {
		r.reply <- nativeReply{err: err}
		return
	}
	_ = json.Unmarshal(r.params, &coords)
	p.ToX, p.ToY = coords.ToX, coords.ToY
	c := r.view
	if active := w.active(); active != nil {
		c = active
	}
	var value any
	var err error
	switch r.method {
	case "ui.snapshot":
		value = c.uiSnapshot()
		state := value.(map[string]any)
		wx, wy := ebiten.WindowPosition()
		ww, wh := ebiten.WindowSize()
		state["renderer"] = "ebitengine"
		state["test_instance"] = w.testInstance
		state["window_id"] = c.session.WindowID
		state["update_visible"] = w.updateVisible
		state["update_restart_allowed"] = w.updateRestartAllowed.Load()
		if w.updates != nil {
			state["update"] = w.updates.Snapshot()
		}
		state["window_decorated"] = ebiten.IsWindowDecorated()
		state["window_position"] = []int{wx, wy}
		state["window_size"] = []int{ww, wh}
		state["display_scale"] = w.scale
		state["display_refresh_rate"] = int(w.displayRefreshHz.Load())
		state["overlay_bounds"] = []int{w.overlayBounds.Min.X, w.overlayBounds.Min.Y, w.overlayBounds.Max.X, w.overlayBounds.Max.Y}
		state["ime_caret_bounds"] = []int{w.inputCaret.Min.X, w.inputCaret.Min.Y, w.inputCaret.Max.X, w.inputCaret.Max.Y}
		if monitor := ebiten.Monitor(); monitor != nil {
			sw, sh := monitor.Size()
			state["screen_size_pixels"] = []int{w.dp(float64(sw)), w.dp(float64(sh))}
		}
		state["window_maximized"] = ebiten.IsWindowMaximized()
		state["window_minimized"] = ebiten.IsWindowMinimized()
		// In unfocused-test mode (WATER_TEST_UNFOCUSED=1) the window starts
		// InitUnfocused, so ebiten.IsFocused() is the real answer and no
		// override is needed. The window is genuinely not focused.
		state["window_focused"] = ebiten.IsFocused()
		state["custom_titlebar"] = true
		state["native_menu"] = w.platform.Snapshot()
		state["application_hidden"] = w.platform.Snapshot()["hidden"]
		state["window_occluded"] = w.platform.Snapshot()["occluded"]
		state["quit_error"] = w.quitError
		state["quitting_server"] = w.quitResult != nil
		state["titlebar_height"] = w.titleHeight(c)
		state["ui_language"] = c.language()
		state["ui_strings"] = map[string]string{"settings": c.tr("Settings"), "save": c.tr("Save"), "connect_remote": c.tr("+  Connect remote")}
		grids := []map[string]any{}
		for id, pane := range w.view(c).panes {
			pane.term.mu.RLock()
			directory := pane.term.snapshot.WorkingDirectoryURI
			yBase, yDisp := pane.term.snapshot.YBase, pane.term.snapshot.YDisp
			cursorX, cursorY := pane.term.snapshot.CursorX, pane.term.snapshot.CursorY
			cursorStyle, cursorBlink := pane.term.snapshot.CursorStyle, pane.term.snapshot.CursorBlink
			selection := pane.term.selection
			images := []map[string]any{}
			for _, img := range pane.term.snapshot.Images {
				images = append(images, map[string]any{"id": img.ID, "row": img.Row, "column": img.Column, "width": img.Width, "height": img.Height, "pixel_width": img.PixelWidth, "pixel_height": img.PixelHeight})
			}
			pane.term.mu.RUnlock()
			pane.term.mu.RLock()
			columns, rows := pane.term.cols, pane.term.rows
			pane.term.mu.RUnlock()
			grids = append(grids, map[string]any{"pane_id": id, "rect": []int{pane.rect.Min.X, pane.rect.Min.Y, pane.rect.Max.X, pane.rect.Max.Y}, "columns": pane.rect.Dx() / pane.cw, "rows": pane.rect.Dy() / pane.lh, "terminal_columns": columns, "terminal_rows": rows, "cell_width": pane.cw, "cell_height": pane.lh, "working_directory_uri": directory, "y_base": yBase, "y_disp": yDisp, "cursor_x": cursorX, "cursor_y": cursorY, "cursor_style": cursorStyle, "cursor_blink": cursorBlink})
			grids[len(grids)-1]["selection"] = selection
			grids[len(grids)-1]["images"] = images
		}
		state["terminal_grids"] = grids
		state["ui_config"] = c.currentConfig().UI
		sidebarAgents := []map[string]any{}
		for _, host := range w.hosts() {
			for _, a := range host.view.sidebarAgents(host.state) {
				status := a.status
				if host.entry.Status != "" && host.entry.Status != "connected" && host.entry.Status != "online" {
					status = "Offline"
				}
				sidebarAgents = append(sidebarAgents, map[string]any{"pane_id": a.pane, "connection_id": host.entry.ID, "workspace_id": a.workspace, "workspace_name": a.workspaceName, "title": a.label, "title_source": a.titleSource, "status": status, "status_label": c.tr(status)})
			}
		}
		state["sidebar_agents"] = sidebarAgents
		state["sidebar_width"] = w.dp(float64(w.view(c).sidebarWidth))
		state["sidebar_visible"] = !c.sidebarHidden
		state["sidebar_host_filter"] = w.sidebarHostFilter
		state["chat_visible"] = w.isChatVisible()
		state["chat_width"] = w.dp(float64(w.currentChatWidth()))
		state["rename_visible"] = w.view(c).rename != nil
		state["server_status"] = c.ServerPanelState()
		if c.settings.visible {
			state["settings_category"] = settingsGroups[c.settings.group]
			v := w.view(c)
			state["settings_scroll"] = map[string]any{"offset": v.settingsOffset, "content_height": v.settingsContentHeight, "viewport": v.settingsViewport, "track": v.settingsTrack, "thumb": v.settingsThumb}
			a := &c.settings.agents
			state["agent_settings"] = map[string]any{"loaded": a.loaded, "busy": a.busy, "message": a.message, "selected": a.selected, "diagnostic": a.diagnostic, "dirty": c.settings.agentDirty(), "rules": cloneAgentRules(a.rules)}
			if e := a.rulesEditor; e != nil {
				state["agent_rules_editor"] = map[string]any{"rule": e.rule, "condition": e.condition, "rules": e.rules, "message": e.message, "sampling": e.sampling}
			}
			fields := make([]map[string]any, 0, len(c.settings.fields))
			for group := 0; group < len(settingsGroups); group++ {
				panel := settingsPanel{fields: c.settings.fields}
				panel.group = group
				for _, row := range settingsRows(&panel) {
					if row.field < 0 {
						continue
					}
					f := panel.fields[row.field]
					fields = append(fields, map[string]any{"name": f.group + "." + f.name, "label": localizedField(c.language(), f), "apply": c.tr(settingsApplyKind(f)), "section": c.tr(row.section)})
				}
			}
			state["settings_fields"] = fields
			if i := c.settings.focus; i >= 0 && i < len(c.settings.fields) {
				f := &c.settings.fields[i]
				caret, anchor := f.editor.Selection()
				state["settings_editor"] = map[string]any{"name": f.group + "." + f.name, "text": f.editor.Text(), "caret": caret, "anchor": anchor}
			}
			sections := []string{}
			for _, row := range settingsRows(&c.settings) {
				if row.field < 0 {
					sections = append(sections, c.tr(row.section))
				}
			}
			state["settings_sections"] = sections
		}
		state["tab_font_size"] = c.currentConfig().UI.TabFontSize
		state["gui_pid"] = os.Getpid()
		cfg := c.currentConfig()
		state["terminal_font"] = w.fonts.resolution(fontKey{family: cfg.Terminal.FontFamily})
		state["terminal_font_styles"] = map[string]any{
			"bold":        w.fonts.resolution(fontKey{family: cfg.Terminal.FontFamily, bold: true}),
			"italic":      w.fonts.resolution(fontKey{family: cfg.Terminal.FontFamily, italic: true}),
			"bold_italic": w.fonts.resolution(fontKey{family: cfg.Terminal.FontFamily, bold: true, italic: true}),
		}
	case "ui.keystroke":
		value = map[string]any{"handled": w.key(c, p.Keystroke), "window_count": 1, "keystroke": p.Keystroke}
	case "ui.menu":
		if p.Action == "new-window" {
			w.startNewWindow()
			value = map[string]any{"handled": true, "action": p.Action}
		} else {
			err = w.platform.Invoke(p.Action)
			value = map[string]any{"handled": err == nil, "action": p.Action}
		}
	case "ui.click":
		point := image.Pt(int(p.X), int(p.Y))
		handled := w.pointerDown(c, point, max(1, p.ClickCount), p.Shift)
		w.pointerUp(c, point)
		value = map[string]any{"handled": handled, "window_count": 1, "has_active_window": true}
	case "ui.drag":
		from, to := image.Pt(int(p.X), int(p.Y)), image.Pt(int(p.ToX), int(p.ToY))
		handled := w.pointerDown(c, from, 1)
		if w.drag == nil {
			handled = false
		} else {
			w.pointerMove(c, to)
			w.pointerUp(c, to)
		}
		value = map[string]any{"handled": handled, "window_count": 1}
	case "ui.wheel":
		handled := w.wheel(c, image.Pt(int(p.X), int(p.Y)), float64(p.DX), float64(p.DY))
		value = map[string]any{"default_prevented": handled, "propagate": !handled}
	case "ui.screenshot":
		w.shots = append(w.shots, r)
		return
	default:
		err = fmt.Errorf("unsupported Ebitengine UI method %q", r.method)
	}
	r.reply <- nativeReply{value, err}
}

func (w *EbitengineWindow) minimize() {
	w.lastWindowStateCheck = time.Time{}
	ebiten.MinimizeWindow()
}

func (w *EbitengineWindow) nativePointer(c *WorkspaceClient) {
	if inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft) {
		now := time.Now()
		if now.Sub(w.lastClick) < 400*time.Millisecond && w.mouse.Sub(w.lastClickPoint).X*w.mouse.Sub(w.lastClickPoint).X+w.mouse.Sub(w.lastClickPoint).Y*w.mouse.Sub(w.lastClickPoint).Y < w.dp(5)*w.dp(5) {
			w.clickCount = w.clickCount%3 + 1
		} else {
			w.clickCount = 1
		}
		w.lastClick, w.lastClickPoint = now, w.mouse
		w.pointerDown(c, w.mouse, w.clickCount)
	}
	if ebiten.IsMouseButtonPressed(ebiten.MouseButtonLeft) {
		w.pointerMove(c, w.mouse)
	}
	if inpututil.IsMouseButtonJustReleased(ebiten.MouseButtonLeft) {
		w.pointerUp(c, w.mouse)
	}
	for _, button := range []struct {
		native   ebiten.MouseButton
		terminal govt.MouseButton
	}{{ebiten.MouseButtonMiddle, govt.MouseMiddle}, {ebiten.MouseButtonRight, govt.MouseRight}} {
		if inpututil.IsMouseButtonJustPressed(button.native) {
			if button.native == ebiten.MouseButtonRight && w.tryOpenContextMenu(c, w.mouse) {
				continue
			}
			w.reportPointer(c, w.mouse, govt.MouseDown, button.terminal)
		}
		if inpututil.IsMouseButtonJustReleased(button.native) {
			w.reportPointer(c, w.mouse, govt.MouseUp, button.terminal)
		}
	}
	if w.mouse != w.lastMouse && w.drag == nil {
		w.reportPointer(c, w.mouse, govt.MouseMove, govt.MouseNone)
	}
	w.lastMouse = w.mouse
	dx, dy := ebiten.Wheel()
	if dx != 0 || dy != 0 {
		w.wheel(c, w.mouse, -dx*40, -dy*40)
	}
}
