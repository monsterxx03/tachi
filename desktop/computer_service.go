package main

import (
	"errors"
	"fmt"

	"github.com/monsterxx03/tachi/computer"
)

// uiOpenComputerViewEventName tells the main window to switch to chat view and open the
// right-side 「电脑画面」 panel (triggered by the floating bar's 「切后台」 button).
// uiCloseComputerViewEventName closes that panel when switching back to foreground mode.
// Neither is registered in main.go init: they carry no payload, matching ui:new_session.
const (
	uiOpenComputerViewEventName  = "ui:open_computer_view"
	uiCloseComputerViewEventName = "ui:close_computer_view"
)

// ComputerBarStateVO 是状态浮条要画的一帧：正在操作谁、哪一步、是否被暂停，以及急停键。
type ComputerBarStateVO struct {
	Mode             bool   `json:"mode"`
	Active           bool   `json:"active"`
	Lingering        bool   `json:"lingering"`
	App              string `json:"app"`
	Action           string `json:"action"`
	Paused           bool   `json:"paused"`
	Handoff          bool   `json:"handoff"`
	Reason           string `json:"reason"`
	StopHotkey       string `json:"stopHotkey"`
	CanBackground    bool   `json:"canBackground"`
	BackgroundMode   bool   `json:"backgroundMode"`
	OnVirtualDisplay bool   `json:"onVirtualDisplay"`
}

// EnterComputerModeResultVO 是进入「电脑模式」的检查结果：权限齐就直接进入，缺哪项就指明哪项。
type EnterComputerModeResultVO struct {
	OK                   bool   `json:"ok"`
	Message              string `json:"message,omitempty"`
	MissingAccessibility bool   `json:"missingAccessibility,omitempty"`
	MissingScreenCapture bool   `json:"missingScreenCapture,omitempty"`
}

func computerStateVO(st computer.State) ComputerBarStateVO {
	onVirtual := computer.WindowOnVirtualDisplay(st.Window) || computer.VirtualDisplayOccupied()
	return ComputerBarStateVO{
		Mode:             st.Mode,
		Active:           st.Active,
		Lingering:        st.Lingering,
		App:              st.App,
		Action:           st.Action,
		Paused:           st.Paused,
		Handoff:          st.Handoff,
		Reason:           st.PauseReason,
		StopHotkey:       computerStopHotkeyLabel(),
		CanBackground:    computer.VirtualDisplayAvailable(),
		BackgroundMode:   computer.LiveBackgroundMode(false),
		OnVirtualDisplay: onVirtual,
	}
}

// ComputerService 是浮条窗口的按钮与初始状态，以及右侧「电脑画面」面板要的围观流地址。
type ComputerService struct {
	desk *desktopApp
}

func (s *ComputerService) State() ComputerBarStateVO { return computerStateVO(computer.CurrentState()) }
func (s *ComputerService) Pause()                    { computer.Pause("你点了暂停") }
func (s *ComputerService) Resume()                   { computer.Resume() }
func (s *ComputerService) Stop()                     { computer.Stop() }
func (s *ComputerService) Correct(text string)       { computer.Correct(text) }

// EnterMode checks platform support and macOS permissions, then puts the current session into
// 「电脑模式」 so the bottom floating bar appears immediately and turns use the focused
// computer-use tool set.
func (s *ComputerService) EnterMode() EnterComputerModeResultVO {
	if s.desk == nil || !computer.Available() {
		return EnterComputerModeResultVO{OK: false, Message: "当前设备不支持电脑模式（仅 macOS 桌面端可用）"}
	}
	st := computer.Status()
	if !st.Accessibility || !st.ScreenCapture {
		var msg string
		switch {
		case !st.Accessibility && !st.ScreenCapture:
			msg = "进入电脑模式前，需要先授权「辅助功能」和「屏幕录制」"
		case !st.Accessibility:
			msg = "进入电脑模式前，需要先授权「辅助功能」"
		default:
			msg = "进入电脑模式前，需要先授权「屏幕录制」"
		}
		return EnterComputerModeResultVO{
			OK:                   false,
			Message:              msg,
			MissingAccessibility: !st.Accessibility,
			MissingScreenCapture: !st.ScreenCapture,
		}
	}
	sid := s.desk.currentID()
	if sid == "" {
		return EnterComputerModeResultVO{OK: false, Message: "请先打开一个会话"}
	}
	s.desk.enterComputerMode(sid)
	return EnterComputerModeResultVO{OK: true}
}

// ExitMode leaves 「电脑模式」: stops any running computer action, brings stranded virtual-screen
// windows back to the main screen, closes the computer-view panel, and hides the floating bar.
func (s *ComputerService) ExitMode() {
	if s.desk == nil {
		computer.SetMode(false)
		return
	}
	s.desk.exitComputerMode()
}

func (d *desktopApp) isComputerModeSession(id string) bool {
	if id == "" {
		return false
	}
	d.mu.Lock()
	on := d.computerModeSession == id
	d.mu.Unlock()
	return on
}

func (d *desktopApp) enterComputerMode(id string) {
	d.mu.Lock()
	d.computerModeSession = id
	d.mu.Unlock()
	computer.SetMode(true)
	if d.refreshComputerBar != nil {
		d.refreshComputerBar()
	}
}

func (d *desktopApp) exitComputerMode() {
	d.mu.Lock()
	d.computerModeSession = ""
	d.mu.Unlock()
	computer.SetMode(false)
	for _, w := range computer.VirtualDisplayWindows() {
		_, _ = computer.MoveWindowFromVirtualDisplay(w)
	}
	if d.hasUI() {
		d.emit(uiCloseComputerViewEventName, nil)
	}
	if d.refreshComputerBar != nil {
		d.refreshComputerBar()
	}
}

func (d *desktopApp) exitComputerModeOnSwitch(nextID string) {
	d.mu.Lock()
	was := d.computerModeSession
	d.mu.Unlock()
	if was == "" || was == nextID {
		return
	}
	d.exitComputerMode()
}

// SwitchToBackground turns on background-only mode immediately (and persists it to config),
// moves the currently operated window onto the virtual desktop, brings Tachi's main window
// back, and opens the right-side 「电脑画面」 panel.
func (s *ComputerService) SwitchToBackground() error {
	if s.desk == nil {
		return errors.New("后台模式切换只在桌面端可用")
	}
	if !computer.VirtualDisplayAvailable() {
		return errors.New("当前系统不支持虚拟屏幕")
	}
	if _, err := computer.StartVirtualDisplay(); err != nil {
		return err
	}

	// 立刻生效并停掉前台键鼠监听（不必等本轮对话结束后延迟 ReloadTools），同时持久化到配置。
	computer.SetBackgroundMode(true)
	if cfg := s.desk.config(); cfg != nil && !cfg.Computer.BackgroundOnly {
		(&AgentService{desk: s.desk}).SaveSettings(map[string]any{"computer.background_only": true}, nil, nil)
	}

	st := computer.CurrentState()
	if st.Window.ID != 0 {
		target := st.Window
		found := true
		if wins, err := computer.Windows(); err == nil {
			found = false
			for _, w := range wins {
				if w.ID == st.Window.ID {
					target = w
					found = true
					break
				}
			}
		}
		if found && !computer.WindowOnVirtualDisplay(target) {
			moved, err := computer.MoveWindowToVirtualDisplay(target)
			if err != nil {
				return err
			}
			movedWin := target
			movedWin.X, movedWin.Y, movedWin.Width, movedWin.Height = moved.X, moved.Y, moved.Width, moved.Height
			notice := fmt.Sprintf(
				"The user switched computer use to background-only mode and moved %s (window_id=%d) onto the virtual desktop (new bounds: %d,%d %dx%d). Take a fresh ComputerSnapshot to get the updated coordinates on the virtual desktop before acting again.",
				movedWin.App, movedWin.ID, int(moved.X), int(moved.Y), int(moved.Width), int(moved.Height),
			)
			computer.WindowMovedToVirtualDisplay(movedWin, notice)
		} else if st.Paused && !st.Handoff {
			computer.Resume()
		}
	} else if st.Paused && !st.Handoff {
		computer.Resume()
	}

	if s.desk.revealForComputerView != nil {
		s.desk.revealForComputerView()
	}
	if s.desk.hasUI() {
		s.desk.emit(uiOpenComputerViewEventName, nil)
	}
	if s.desk.refreshComputerBar != nil {
		s.desk.refreshComputerBar()
	}
	return nil
}

// SwitchToForeground turns off background-only mode immediately (and persists it to config),
// moves any windows on the virtual desktop back onto the main screen, brings the operated
// window to the front, and closes the right-side 「电脑画面」 panel.
func (s *ComputerService) SwitchToForeground() error {
	if s.desk == nil {
		return errors.New("前台模式切换只在桌面端可用")
	}

	// 立刻关掉后台模式，同时持久化到配置。
	computer.SetBackgroundMode(false)
	if cfg := s.desk.config(); cfg != nil && cfg.Computer.BackgroundOnly {
		(&AgentService{desk: s.desk}).SaveSettings(map[string]any{"computer.background_only": false}, nil, nil)
	}

	st := computer.CurrentState()
	movedIDs := map[uint32]bool{}
	var activateTarget *computer.Window

	if st.Window.ID != 0 {
		target := st.Window
		found := true
		if wins, err := computer.Windows(); err == nil {
			found = false
			for _, w := range wins {
				if w.ID == st.Window.ID {
					target = w
					found = true
					break
				}
			}
		}
		if found && computer.WindowOnVirtualDisplay(target) {
			moved, err := computer.MoveWindowFromVirtualDisplay(target)
			if err != nil {
				return err
			}
			movedIDs[target.ID] = true
			movedWin := target
			movedWin.X, movedWin.Y, movedWin.Width, movedWin.Height = moved.X, moved.Y, moved.Width, moved.Height
			activateTarget = &movedWin
			notice := fmt.Sprintf(
				"The user switched computer use back to foreground mode and moved %s (window_id=%d) back onto the main screen (new bounds: %d,%d %dx%d). Take a fresh ComputerSnapshot to get the updated coordinates on the main screen before acting again.",
				movedWin.App, movedWin.ID, int(moved.X), int(moved.Y), int(moved.Width), int(moved.Height),
			)
			computer.WindowMovedToVirtualDisplay(movedWin, notice)
		}
	}

	// 虚拟屏幕上可能还停着别的窗口（比如之前后台打开的应用）：一并搬回主屏，这样关闭右侧面板后
	// 虚拟屏就能干净回收，不会有窗口被留在看不见的屏幕里。
	for _, w := range computer.VirtualDisplayWindows() {
		if movedIDs[w.ID] {
			continue
		}
		if moved, err := computer.MoveWindowFromVirtualDisplay(w); err == nil {
			movedIDs[w.ID] = true
			if activateTarget == nil {
				mw := w
				mw.X, mw.Y, mw.Width, mw.Height = moved.X, moved.Y, moved.Width, moved.Height
				activateTarget = &mw
			}
		}
	}

	if s.desk.hasUI() {
		s.desk.emit(uiCloseComputerViewEventName, nil)
	}
	if activateTarget != nil {
		_ = computer.Activate(*activateTarget)
	}
	if s.desk.refreshComputerBar != nil {
		s.desk.refreshComputerBar()
	}
	return nil
}

// ViewStreamURL is the Wails binding the 「电脑画面」 panel calls to open its loopback
// websocket to the virtual desktop stream (see computer_view.go).
func (s *ComputerService) ViewStreamURL() (string, error) {
	if s.desk == nil {
		return "", errors.New("电脑画面面板只在桌面端可用")
	}
	return s.desk.computerViewStreamURL()
}
