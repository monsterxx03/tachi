//go:build !headless

package main

import (
	"math"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/monsterxx03/tachi/computer"
)

// 电脑操作的状态浮条 + 主窗口避让。
//
// 浮条是同一个进程的第三个窗口（和启动器一样的不抢焦点置顶面板）：它只在一轮动作
// 进行时出现，显示正在操作谁、哪一步，并带「暂停 / 停止」两个按钮。主窗口避让是同一
// 位观察者的另一半：动手前 Tachi 主窗口若和目标窗口重叠，就把它最小化，结束再还原
// ——要是 AI 点到 Tachi 自己，它点到的就是自己这个应用的界面。
//
// 两个读者都是 computer.State（computer/control.go）：工具在每一步改它，浮条画它。
const (
	computerBarWindowName   = "computer-bar"
	computerBarURL          = "/?window=computerbar"
	computerBarWidth        = 760
	computerBarHeight       = 44
	computerBarCornerRadius = 22.0
	computerBarMaxHeight    = 540
	computerBarBottomInset  = 12
	// 暂停/接管时的那句提示可以是一整句中文——按长度换行并加高窗口，而不是截成省略号。
	computerBarLineHeight = 22
	computerBarMaxLines   = 4
	computerBarLineUnits  = 26.0 // 一行大约放得下多少个「全角字符」（760 宽减去按钮等之后）
	// computerBarEventName 把最新一帧推给浮条页（computer:bar）。注册在 main.go 的 init。
	computerBarEventName = "computer:bar"

	// 点击前的高亮圈：一个小透明窗（忽略鼠标），在落点闪一下就算完。三个数一起决定那一闪。
	computerCueWindowName = "computer-cue"
	computerCueURL        = "/?window=computercue"
	computerCueSize       = 56
	computerCueHold       = 240 * time.Millisecond
	computerCueEventName  = "computer:cue"
)

// computerUI 是浮条窗口和主窗口避让的持有者。所有 Wails 窗口调用都在 pump 这一个
// goroutine 上串行发生，所以别的线程只在它自己的状态上打一个「最新一帧」的标记。
type computerUI struct {
	app  *application.App
	desk *desktopApp
	bar  *application.WebviewWindow
	cue  *application.WebviewWindow

	// cueMu guards the cue window's show/hide bookkeeping: the timer that hides it runs
	// on its own goroutine and must not hide a newer cue.
	cueMu  sync.Mutex
	cueGen int

	// pending 只有一格：浮条只画最新状态，来不及吃的旧帧丢掉就好（工具每步都会发）。
	pending    chan computer.State
	resizeCh   chan struct{}
	movedCh    chan struct{}
	resetPosCh chan struct{}

	mu             sync.Mutex
	shown          bool
	glassApplied   bool
	avoided        bool // 主窗口是我们最小化的（结束才还原，用户自己最小化的不动）
	inMode         bool // 上一帧是否已处于电脑模式（用于在进入瞬间最小化主窗口）
	wasPanelActive bool // 上一帧右侧电脑画面面板是否开着（切回前台时重新最小化主窗口）
	mainFocused    bool // 主窗口当前是否在前台获焦（获焦时自动隐藏浮条，避免压在主窗口上挡点击）
	barX           int  // 上次记录的窗口左上角坐标（用来区分用户拖动和程序自身重排）
	barY           int
	barW           int // 当前窗口尺寸（变化时重设并按锚点重排）
	barH           int
	requestedH     int             // 前端按内容高度（动态文字区 + 展开输入框）请求的窗口高度
	customPos      *computerBarPos // 用户拖出来的锚点位置（左边界 + 底边界）；nil = 默认贴底居中
	posGen         uint64          // 每次拖动/还原递增，防止过期防抖定时器把刚还原的位置写回
	savePosTimer   *time.Timer
	savePosMu      sync.Mutex // 串行化位置落盘，避免定时保存与还原并发乱序覆盖
}

func newComputerUI() *computerUI {
	return &computerUI{
		pending:    make(chan computer.State, 1),
		resizeCh:   make(chan struct{}, 1),
		movedCh:    make(chan struct{}, 1),
		resetPosCh: make(chan struct{}, 1),
	}
}

// install 建出隐藏的浮条窗口并接上观察者。它在主窗口和启动器之后调用（窗口顺序）。
func (u *computerUI) install(app *application.App, desk *desktopApp) {
	u.app, u.desk = app, desk
	if pos, ok := startupComputerBarPos(); ok {
		u.customPos = &pos
	}
	u.bar = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:                  computerBarWindowName,
		Title:                 "Tachi 电脑操作",
		Width:                 computerBarWidth,
		Height:                computerBarHeight,
		Frameless:             true,
		DisableResize:         true,
		AlwaysOnTop:           true,
		Hidden:                true,
		IgnoreMouseEvents:     true,
		MinimiseButtonState:   application.ButtonDisabled,
		MaximiseButtonState:   application.ButtonDisabled,
		FullscreenButtonState: application.ButtonDisabled,
		BackgroundType:        application.BackgroundTypeTransparent,
		BackgroundColour:      application.NewRGBA(0, 0, 0, 0),
		URL:                   computerBarURL,
		Mac: application.MacWindow{
			TitleBar:     application.MacTitleBarHidden,
			Appearance:   application.NSAppearanceNameAqua,
			CornerRadius: computerBarCornerRadius,
			// 与启动器同一条理由：非激活面板拿键盘/点击而不激活本应用，浮条只是压在桌面
			// 上的一条状态带，不应该把用户正用的应用顶掉。
			WindowClass: application.MacWindowClassPanel,
			PanelPreferences: application.MacPanelPreferences{
				FloatingPanel: true,
				NonActivating: true,
			},
			CollectionBehavior: application.MacWindowCollectionBehaviorCanJoinAllSpaces |
				application.MacWindowCollectionBehaviorFullScreenAuxiliary,
		},
	})
	u.bar.OnWindowEvent(events.Common.WindowDidMove, func(*application.WindowEvent) {
		u.notifyMoved()
	})
	// NSPanel 的默认 Esc（cancelOperation: → performClose:）和 ⌘W 会触发 WindowClosing，
	// Wails 的默认监听会直接销毁窗口（之后 Show 永久失效）。非应用退出时一律取消销毁：
	// 空闲时顺势干净退出电脑模式（隐藏浮条并还原主窗口），执行中则保持浮条可见。
	u.bar.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if desk != nil && desk.quitting.Load() {
			return
		}
		e.Cancel()
		if desk != nil && u.canExitModeOnClose(computer.CurrentState()) {
			go desk.exitComputerMode()
		}
	})
	// 点击前的高亮圈（cue）：一个永远忽略鼠标的透明小窗，只在提示的那 240ms 出现。
	u.cue = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:              computerCueWindowName,
		Title:             computer.CueWindowTitle,
		Width:             computerCueSize,
		Height:            computerCueSize,
		Frameless:         true,
		DisableResize:     true,
		AlwaysOnTop:       true,
		Hidden:            true,
		IgnoreMouseEvents: true,
		BackgroundType:    application.BackgroundTypeTransparent,
		BackgroundColour:  windowBgDark,
		URL:               computerCueURL,
		Mac: application.MacWindow{
			TitleBar:    application.MacTitleBarHidden,
			Appearance:  application.NSAppearanceNameDarkAqua,
			WindowClass: application.MacWindowClassPanel,
			PanelPreferences: application.MacPanelPreferences{
				FloatingPanel: true,
				NonActivating: true,
			},
			CollectionBehavior: application.MacWindowCollectionBehaviorCanJoinAllSpaces |
				application.MacWindowCollectionBehaviorFullScreenAuxiliary,
		},
	})
	u.cue.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if desk != nil && desk.quitting.Load() {
			return
		}
		u.cue.Hide()
		e.Cancel()
	})

	computer.SetObserver(u.observe)
	computer.SetCueObserver(u.showCue)
	computer.SetBeginHook(u.avoidNow)
	if desk != nil && desk.window != nil {
		w := desk.window
		u.mu.Lock()
		u.mainFocused = w.IsVisible() && !w.IsMinimised() && w.IsFocused()
		u.mu.Unlock()
		w.OnWindowEvent(events.Common.WindowFocus, func(*application.WindowEvent) {
			u.setMainFocused(true)
		})
		w.OnWindowEvent(events.Common.WindowLostFocus, func(*application.WindowEvent) {
			u.setMainFocused(false)
		})
		w.OnWindowEvent(events.Common.WindowMinimise, func(*application.WindowEvent) {
			u.setMainFocused(false)
		})
		w.OnWindowEvent(events.Common.WindowHide, func(*application.WindowEvent) {
			u.setMainFocused(false)
		})
		w.OnWindowEvent(events.Common.WindowUnMinimise, func(*application.WindowEvent) {
			u.syncMainFocused()
		})
		w.OnWindowEvent(events.Common.WindowShow, func(*application.WindowEvent) {
			u.syncMainFocused()
		})
	}
	go u.pump()
}

// showCue flashes the highlight ring at a click point, right before the click is posted.
// It is called synchronously from the tool goroutine — the ring must be up before the
// click it announces — so it does the Wails calls inline and hands the hide to a timer.
func (u *computerUI) showCue(x, y float64) {
	if u.cue == nil {
		return
	}
	u.cueMu.Lock()
	u.cueGen++
	gen := u.cueGen
	u.cueMu.Unlock()
	u.cue.SetPosition(int(x)-computerCueSize/2, int(y)-computerCueSize/2)
	u.cue.Show()
	u.desk.emit(computerCueEventName, "")
	time.AfterFunc(computerCueHold, func() {
		u.cueMu.Lock()
		defer u.cueMu.Unlock()
		if u.cueGen == gen {
			u.cue.Hide()
		}
	})
}

// observe is the computer package's callback: it runs on a tool goroutine, so it only
// leaves the latest state in the one-slot channel and returns.
func (u *computerUI) observe(st computer.State) {
	select {
	case <-u.pending:
	default:
	}
	select {
	case u.pending <- st:
	default:
	}
}

func (u *computerUI) pump() {
	for {
		select {
		case st, ok := <-u.pending:
			if !ok {
				return
			}
			u.apply(st)
		case <-u.resizeCh:
			u.applyResize()
		case <-u.movedCh:
			u.applyMove()
		case <-u.resetPosCh:
			u.applyResetPosition()
		}
	}
}

// apply is the one place the bar window and the main window are touched, on one goroutine.
func (u *computerUI) apply(st computer.State) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.desk.emit(computerBarEventName, u.desk.computerBarStateVO(st))
	u.desk.notifyMobileComputerStateFor(st)
	// 浮条在「电脑模式开启」或「活跃期」（Active / Lingering）都显示；
	// 进电脑模式后自动最小化 Tachi 主窗口并保持最小化，直到退出电脑模式或切到后台围观面板。
	if st.Mode || st.Active || st.Lingering {
		panelActive := u.viewPanelActive()
		justEnteredMode := st.Mode && (!u.inMode || u.wasPanelActive)
		// 刚进入电脑模式（或从后台画面切回前台）时先最小化主窗口，避免被当前仍聚焦的主窗口拦住。
		if !panelActive && justEnteredMode {
			u.minimiseLocked()
		}
		// 右侧「电脑画面」面板开着，或主窗口正停在最前面时，浮条先躲起来，避免压在主窗口上挡点击。
		if panelActive || u.mainWindowFrontLocked() {
			if u.shown {
				u.syncMovedLocked()
				u.bar.SetIgnoreMouseEvents(true)
				u.bar.Hide()
				u.shown = false
				u.requestedH = 0
			}
			u.inMode = st.Mode
			u.wasPanelActive = panelActive
			if st.Active || st.Lingering {
				u.avoid(st.Window)
			} else if !st.Mode {
				u.restore()
			}
			return
		}
		u.inMode = st.Mode
		u.wasPanelActive = false
		w, h := u.effectiveBarSizeLocked(st)
		if !u.shown || !u.bar.IsVisible() {
			if !u.glassApplied {
				u.glassApplied = applyComputerBarGlass(u.bar, computerBarCornerRadius)
			}
			u.placeSize(w, h)
			u.bar.SetIgnoreMouseEvents(false)
			u.bar.Show()
			u.shown = true
		} else if u.barW != w || u.barH != h {
			u.syncMovedLocked()
			u.placeSize(w, h)
		}
		if st.Active || st.Lingering {
			u.avoid(st.Window)
		} else if !st.Mode {
			u.restore()
		}
		return
	}
	u.inMode = false
	u.wasPanelActive = false
	u.requestedH = 0
	if u.shown {
		u.syncMovedLocked()
		u.bar.SetIgnoreMouseEvents(true)
		u.bar.Hide()
		u.shown = false
	}
	u.restore()
}

func (u *computerUI) canExitModeOnClose(st computer.State) bool {
	if !st.Mode || st.Active || st.Paused {
		return false
	}
	if u.desk != nil && u.desk.computerBarSessionRunning() {
		return false
	}
	return true
}

func (u *computerUI) applyResize() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.shown {
		return
	}
	u.syncMovedLocked()
	w, h := u.effectiveBarSizeLocked(computer.CurrentState())
	if u.barW != w || u.barH != h {
		u.placeSize(w, h)
	}
}

func (u *computerUI) notifyMoved() {
	select {
	case u.movedCh <- struct{}{}:
	default:
	}
}

func (u *computerUI) applyMove() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.syncMovedLocked()
}

// syncMovedLocked reads the live bar bounds on the pump goroutine and records any
// user-initiated drag (position differs from our last programmatic placement).
func (u *computerUI) syncMovedLocked() {
	if !u.shown || u.bar == nil {
		return
	}
	rect := u.bar.Bounds()
	if rect.Width <= 0 || rect.Height <= 0 {
		return
	}
	if rect.X == u.barX && rect.Y == u.barY {
		return
	}
	u.barX, u.barY = rect.X, rect.Y
	pos := computerBarPos{X: rect.X, Bottom: rect.Y + rect.Height}
	u.customPos = &pos
	u.scheduleSavePosLocked()
}

func (u *computerUI) scheduleSavePosLocked() {
	if u.desk == nil {
		return
	}
	u.posGen++
	gen := u.posGen
	if u.savePosTimer != nil {
		u.savePosTimer.Stop()
	}
	u.savePosTimer = time.AfterFunc(frameSaveDelay, func() {
		u.persistPosIfCurrent(gen)
	})
}

// persistPosIfCurrent writes the current customPos to desktop_ui.json only if gen
// is still the latest position generation, preventing a racing debounce timer from
// overwriting a newer drag or a ResetBarPosition call.
func (u *computerUI) persistPosIfCurrent(gen uint64) {
	u.savePosMu.Lock()
	defer u.savePosMu.Unlock()
	u.mu.Lock()
	if u.posGen != gen || u.desk == nil {
		u.mu.Unlock()
		return
	}
	var pos *computerBarPos
	if u.customPos != nil {
		p := *u.customPos
		pos = &p
	}
	desk := u.desk
	u.mu.Unlock()
	desk.SetComputerBarPos(pos)
}

func (u *computerUI) resetPosition() {
	select {
	case u.resetPosCh <- struct{}{}:
	default:
	}
}

func (u *computerUI) applyResetPosition() {
	u.mu.Lock()
	if u.savePosTimer != nil {
		u.savePosTimer.Stop()
		u.savePosTimer = nil
	}
	u.customPos = nil
	u.posGen++
	gen := u.posGen
	if u.shown {
		w, h := u.effectiveBarSizeLocked(computer.CurrentState())
		u.placeSize(w, h)
	}
	u.mu.Unlock()
	u.persistPosIfCurrent(gen)
}

func (u *computerUI) effectiveBarSizeLocked(st computer.State) (int, int) {
	w, h := barSizeFor(st)
	if u.requestedH > h {
		h = u.requestedH
	}
	if h < computerBarHeight {
		h = computerBarHeight
	}
	if h > computerBarMaxHeight {
		h = computerBarMaxHeight
	}
	return w, h
}

// resizeHeight records the frontend's requested bar height (for the expandable input box and
// live intermediate-output feed) and schedules a resize on the pump goroutine.
func (u *computerUI) resizeHeight(h int) {
	if h < 0 {
		h = 0
	}
	if h > computerBarMaxHeight {
		h = computerBarMaxHeight
	}
	u.mu.Lock()
	if u.requestedH == h {
		u.mu.Unlock()
		return
	}
	u.requestedH = h
	u.mu.Unlock()
	select {
	case u.resizeCh <- struct{}{}:
	default:
	}
}

// focusBar gives the non-activating floating bar panel key focus (so the user can type into
// the expanded input box without un-minimising or activating the main Tachi window).
func (u *computerUI) focusBar() {
	u.mu.Lock()
	visible := u.shown
	bar := u.bar
	u.mu.Unlock()
	if visible && bar != nil {
		bar.Focus()
	}
}

// blurBar resigns key-window focus from the non-activating floating bar panel so keyboard
// input returns immediately to the frontmost app while the bar stays visible on screen.
func (u *computerUI) blurBar() bool {
	u.mu.Lock()
	bar := u.bar
	u.mu.Unlock()
	if bar == nil {
		return false
	}
	return blurComputerBar(bar)
}

// viewPanelActive reports whether the right-side computer-view panel is open (a viewer is
// connected). Called from apply, which holds u.mu; the view host never calls back into u.mu.
func (u *computerUI) viewPanelActive() bool {
	return u.desk != nil && u.desk.computerViewActive()
}

// refresh re-applies the current state — the view panel's open/closed transition calls it so
// the floating bar yields to the panel and returns when the panel closes.
func (u *computerUI) refresh() {
	u.observe(computer.CurrentState())
}

// placeSize places the bar at the user's dragged position (clamped to the screen's work
// area with its bottom edge anchored so upward growth keeps the capsule still), or at the
// default bottom centre of the main screen's work area when never dragged / off-screen.
func (u *computerUI) placeSize(w, h int) {
	screens := launcherScreens()
	if len(screens) == 0 {
		return
	}
	x, y, validCustom := barPositionFor(screens, u.customPos, w, h)
	if u.customPos != nil && !validCustom {
		// Remembered display was disconnected or position is off every screen; fall back.
		u.customPos = nil
	}
	u.bar.SetSize(w, h)
	u.bar.SetPosition(x, y)
	if actual := u.bar.Bounds(); actual.Width > 0 && actual.Height > 0 {
		u.barX, u.barY = actual.X, actual.Y
	} else {
		u.barX, u.barY = x, y
	}
	u.barW, u.barH = w, h
}

// barPositionFor resolves a w×h bar's top-left (x, y) across the attached screens.
// When custom is set and its bottom capsule still overlaps at least one screen's bounds,
// it stays on the screen with the largest overlap, bottom-anchored at custom.Bottom and
// clamped to that screen's usable work area; otherwise it falls back to bottom-centre of
// screens[0].Work and reports validCustom = false.
func barPositionFor(screens []launcherScreenArea, custom *computerBarPos, w, h int) (x, y int, validCustom bool) {
	if len(screens) == 0 {
		return 0, 0, false
	}
	if custom == nil {
		x, y = barPosition(screens[0].Work, w, h)
		return x, y, false
	}
	const (
		minOverlapW = 80
		minOverlapH = 16
	)
	capsuleTop := custom.Bottom - computerBarHeight
	bestIdx := -1
	bestArea := 0
	for i, s := range screens {
		ow := minInt(custom.X+w, s.Bounds.X+s.Bounds.Width) - maxInt(custom.X, s.Bounds.X)
		oh := minInt(custom.Bottom, s.Bounds.Y+s.Bounds.Height) - maxInt(capsuleTop, s.Bounds.Y)
		if ow < minOverlapW || oh < minOverlapH {
			continue
		}
		if area := ow * oh; area > bestArea {
			bestArea = area
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		x, y = barPosition(screens[0].Work, w, h)
		return x, y, false
	}
	work := screens[bestIdx].Work
	x = custom.X
	if w <= work.Width {
		if x < work.X {
			x = work.X
		} else if maxX := work.X + work.Width - w; x > maxX {
			x = maxX
		}
	} else {
		x = work.X
	}
	y = custom.Bottom - h
	if h <= work.Height {
		if y < work.Y {
			y = work.Y
		} else if maxY := work.Y + work.Height - h; y > maxY {
			y = maxY
		}
	} else {
		y = work.Y
	}
	return x, y, true
}

// barPosition places a w×h bar at the bottom centre of work area, leaving computerBarBottomInset
// above its bottom edge. Growing h (multi-line pause text) extends upward so the bar never
// dips behind the Dock.
func barPosition(area launcherArea, w, h int) (int, int) {
	x := area.X + (area.Width-w)/2
	y := area.Y + area.Height - h - computerBarBottomInset
	return x, y
}

// barSizeFor picks the strip's window size for a state: one line while running, taller (up
// to computerBarMaxLines) when a paused / handoff prompt is long — the prompt is a whole
// sentence and must not be clipped to an ellipsis.
func barSizeFor(st computer.State) (int, int) {
	w, h := computerBarWidth, computerBarHeight
	if !st.Paused {
		return w, h
	}
	text := st.PauseReason
	if st.Handoff {
		text = "需要你处理：" + text
	}
	units := 0.0
	for _, r := range text {
		if r > 127 {
			units += 1
		} else {
			units += 0.55
		}
	}
	lines := int(math.Ceil(units / computerBarLineUnits))
	if lines < 1 {
		lines = 1
	}
	if lines > computerBarMaxLines {
		lines = computerBarMaxLines
	}
	return w, computerBarHeight + (lines-1)*computerBarLineHeight
}

// setMainFocused records whether Tachi's main window is currently frontmost and refreshes
// the floating bar so it automatically hides while the user is interacting with the main
// window and returns once they leave or minimise it.
func (u *computerUI) setMainFocused(focused bool) {
	u.mu.Lock()
	changed := u.mainFocused != focused
	needHide := focused && u.shown
	needShow := !focused && !u.shown && u.inMode && !u.wasPanelActive
	u.mainFocused = focused
	u.mu.Unlock()
	if changed || needHide || needShow {
		u.refresh()
	}
}

func (u *computerUI) syncMainFocused() {
	if u.desk == nil || u.desk.window == nil {
		return
	}
	w := u.desk.window
	u.setMainFocused(w.IsVisible() && !w.IsMinimised() && w.IsFocused())
}

func (u *computerUI) mainWindowFrontLocked() bool {
	if !u.mainFocused {
		return false
	}
	if u.desk == nil || u.desk.window == nil {
		return true
	}
	w := u.desk.window
	return w.IsVisible() && !w.IsMinimised()
}

// minimiseLocked minimises Tachi's main window when entering Computer Mode so the desktop
// stays unobstructed. Caller holds u.mu.
func (u *computerUI) minimiseLocked() bool {
	if u.desk == nil || u.desk.window == nil {
		return false
	}
	if !u.desk.window.IsVisible() || u.desk.window.IsMinimised() {
		u.mainFocused = false
		return false
	}
	u.desk.window.Minimise()
	u.avoided = true
	u.mainFocused = false
	return true
}

// minimiseForComputerMode returns the desktop to Computer Mode (e.g. right after answering a
// question or permission card in the main window): minimises the main window if it is up and
// refreshes the floating bar so it immediately reappears.
func (u *computerUI) minimiseForComputerMode() {
	u.mu.Lock()
	did := u.minimiseLocked()
	u.mu.Unlock()
	if did {
		u.refresh()
	}
}

// avoid minimises Tachi's main window when it overlaps the window being operated, so the
// agent cannot click its own app (and the user can watch the operated app instead).
func (u *computerUI) avoid(win computer.Window) {
	u.avoidLocked(win)
}

// avoidLocked minimises Tachi's main window when it overlaps the window being operated.
// Caller holds u.mu. Returns whether it minimised just now.
func (u *computerUI) avoidLocked(win computer.Window) bool {
	if u.desk == nil || u.desk.window == nil || win.Width <= 0 || win.Height <= 0 {
		return false
	}
	if computer.WindowOnVirtualDisplay(win) {
		return false
	}
	if !u.desk.window.IsVisible() || u.desk.window.IsMinimised() {
		return false
	}
	if !rectsOverlap(u.desk.window.Bounds(), win) {
		return false
	}
	u.desk.window.Minimise()
	u.avoided = true
	u.mainFocused = false
	return true
}

// avoidNow is the synchronous begin-hook (computer.SetBeginHook): the tool goroutine calls it
// before the first action, so that action cannot race the async pump and find Tachi's own
// window still covering the click point, or the non-activating floating bar still holding
// macOS key-window focus and swallowing synthetic keystrokes meant for the frontmost app.
func (u *computerUI) avoidNow(win computer.Window) {
	blurred := u.blurBar()
	u.mu.Lock()
	did := u.avoidLocked(win)
	u.mu.Unlock()
	if did {
		u.refresh()
	}
	if blurred {
		st := computer.CurrentState()
		if !computer.LiveBackgroundMode(false) && !st.Handoff && win.PID > 0 {
			_ = computer.Activate(win)
		}
	}
	if did || blurred {
		time.Sleep(60 * time.Millisecond)
	}
}

func (u *computerUI) restore() {
	if !u.avoided || u.desk == nil || u.desk.window == nil {
		return
	}
	u.desk.window.UnMinimise()
	u.avoided = false
}

// restoreForBackground brings Tachi's main window back when the user switches computer use
// onto the virtual desktop (and wants to watch it in the right-side panel) or asks to view
// the main window during Computer Mode.
func (u *computerUI) restoreForBackground() {
	u.blurBar()
	u.mu.Lock()
	u.restore()
	desk := u.desk
	u.mu.Unlock()
	if desk != nil && desk.window != nil {
		desk.window.UnMinimise()
		desk.revealWindow()
	}
	u.mu.Lock()
	u.mainFocused = true
	u.mu.Unlock()
	u.refresh()
}

func (d *desktopApp) resizeComputerBar(height int) {
	if d.computerBar != nil {
		d.computerBar.resizeHeight(height)
	}
}

func (d *desktopApp) focusComputerBar() {
	if d.computerBar != nil {
		d.computerBar.focusBar()
	}
}

func (d *desktopApp) blurComputerBar() {
	if d.computerBar != nil {
		d.computerBar.blurBar()
	}
}

func (d *desktopApp) resetComputerBarPosition() {
	if d.computerBar != nil {
		d.computerBar.resetPosition()
	}
}

func (d *desktopApp) revealMainWindow() {
	if d.computerBar != nil {
		d.computerBar.restoreForBackground()
		return
	}
	if d.window != nil {
		d.window.UnMinimise()
		d.revealWindow()
	}
}

func (d *desktopApp) minimiseMainForComputerMode() {
	if d.computerBar != nil {
		d.computerBar.minimiseForComputerMode()
	}
}

func rectsOverlap(b application.Rect, win computer.Window) bool {
	return float64(b.X) < win.X+win.Width && win.X < float64(b.X+b.Width) &&
		float64(b.Y) < win.Y+win.Height && win.Y < float64(b.Y+b.Height)
}
