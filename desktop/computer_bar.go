//go:build !headless

package main

import (
	"math"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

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
	computerBarWindowName  = "computer-bar"
	computerBarURL         = "/?window=computerbar"
	computerBarWidth       = 760
	computerBarHeight      = 44
	computerBarBottomInset = 12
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
	pending chan computer.State

	mu      sync.Mutex
	shown   bool
	avoided bool // 主窗口是我们最小化的（结束才还原，用户自己最小化的不动）
	barW    int  // 当前窗口尺寸（变化时重设并重新居中）
	barH    int
}

func newComputerUI() *computerUI {
	return &computerUI{pending: make(chan computer.State, 1)}
}

// install 建出隐藏的浮条窗口并接上观察者。它在主窗口和启动器之后调用（窗口顺序）。
func (u *computerUI) install(app *application.App, desk *desktopApp) {
	u.app, u.desk = app, desk
	u.bar = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             computerBarWindowName,
		Title:            "Tachi 电脑操作",
		Width:            computerBarWidth,
		Height:           computerBarHeight,
		Frameless:        true,
		DisableResize:    true,
		AlwaysOnTop:      true,
		Hidden:           true,
		BackgroundType:   application.BackgroundTypeTransparent,
		BackgroundColour: windowBgLight,
		URL:              computerBarURL,
		Mac: application.MacWindow{
			TitleBar:   application.MacTitleBarHidden,
			Appearance: application.NSAppearanceNameAqua,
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

	computer.SetObserver(u.observe)
	computer.SetCueObserver(u.showCue)
	computer.SetBeginHook(u.avoidNow)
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
	for st := range u.pending {
		u.apply(st)
	}
}

// apply is the one place the bar window and the main window are touched, on one goroutine.
func (u *computerUI) apply(st computer.State) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.desk.emit(computerBarEventName, computerStateVO(st))
	// 浮条在「电脑模式开启」或「活跃期」（Active / Lingering）都显示；
	// 主窗口避让只在真正动手或余辉期触发，待命时把主窗口还原方便用户继续输入。
	if st.Mode || st.Active || st.Lingering {
		// 右侧「电脑画面」面板开着时，状态/按钮/纠正都在面板自己的顶栏上——不再另弹一条浮条。
		if u.viewPanelActive() {
			if u.shown {
				u.bar.Hide()
				u.shown = false
			}
			if st.Active || st.Lingering {
				u.avoid(st.Window)
			} else {
				u.restore()
			}
			return
		}
		w, h := barSizeFor(st)
		if !u.shown {
			u.placeSize(w, h)
			u.bar.Show()
			u.shown = true
		} else if u.barW != w || u.barH != h {
			u.placeSize(w, h)
		}
		if st.Active || st.Lingering {
			u.avoid(st.Window)
		} else {
			u.restore()
		}
		return
	}
	if u.shown {
		u.bar.Hide()
		u.shown = false
	}
	u.restore()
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

// placeSize puts the bar at the bottom centre of the main screen's work area (just above
// the Dock; same AppKit-backed screen list the launcher places from — never Wails' cached one).
func (u *computerUI) placeSize(w, h int) {
	screens := launcherScreens()
	if len(screens) == 0 {
		return
	}
	x, y := barPosition(screens[0].Work, w, h)
	u.bar.SetSize(w, h)
	u.bar.SetPosition(x, y)
	u.barW, u.barH = w, h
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

// avoid minimises Tachi's main window when it overlaps the window being operated, so the
// agent cannot click its own app (and the user can watch the operated app instead).
func (u *computerUI) avoid(win computer.Window) {
	u.avoidLocked(win)
}

// avoidLocked minimises Tachi's main window when it overlaps the window being operated.
// Caller holds u.mu. Returns whether it minimised just now.
func (u *computerUI) avoidLocked(win computer.Window) bool {
	if u.avoided || u.desk == nil || u.desk.window == nil || win.Width <= 0 || win.Height <= 0 {
		return false
	}
	if computer.WindowOnVirtualDisplay(win) {
		return false
	}
	if !u.desk.window.IsVisible() {
		return false
	}
	if !rectsOverlap(u.desk.window.Bounds(), win) {
		return false
	}
	u.desk.window.Minimise()
	u.avoided = true
	return true
}

// avoidNow is the synchronous begin-hook (computer.SetBeginHook): the tool goroutine calls it
// before the first action, so that action cannot race the async pump and find Tachi's own
// window still covering the click point. Minimise() is synchronous; the short sleep lets the
// window server drop the window from the on-screen order before TopWindowAt looks again.
func (u *computerUI) avoidNow(win computer.Window) {
	u.mu.Lock()
	did := u.avoidLocked(win)
	u.mu.Unlock()
	if did {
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
// onto the virtual desktop (and wants to watch it in the right-side panel).
func (u *computerUI) restoreForBackground() {
	u.mu.Lock()
	u.restore()
	desk := u.desk
	u.mu.Unlock()
	if desk != nil && desk.window != nil {
		desk.window.UnMinimise()
		desk.revealWindow()
	}
}

func rectsOverlap(b application.Rect, win computer.Window) bool {
	return float64(b.X) < win.X+win.Width && win.X < float64(b.X+b.Width) &&
		float64(b.Y) < win.Y+win.Height && win.Y < float64(b.Y+b.Height)
}
