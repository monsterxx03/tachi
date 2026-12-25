package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"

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

// ComputerBarStateVO 是状态浮条要画的一帧：正在操作谁、哪一步、是否被暂停，以及急停键、
// 语音输入状态、当前会话的 agent 运行态与待插入 steer 队列。
type ComputerBarStateVO struct {
	Mode             bool      `json:"mode"`
	Active           bool      `json:"active"`
	Lingering        bool      `json:"lingering"`
	App              string    `json:"app"`
	Action           string    `json:"action"`
	Paused           bool      `json:"paused"`
	Handoff          bool      `json:"handoff"`
	Reason           string    `json:"reason"`
	StopHotkey       string    `json:"stopHotkey"`
	PauseHotkey      string    `json:"pauseHotkey"`
	CanBackground    bool      `json:"canBackground"`
	BackgroundMode   bool      `json:"backgroundMode"`
	OnVirtualDisplay bool      `json:"onVirtualDisplay"`
	SessionID        string    `json:"sessionId"`
	AgentRunning     bool      `json:"agentRunning"`
	AgentStatus      string    `json:"agentStatus"`
	AgentDetail      string    `json:"agentDetail"`
	AgentWaiting     string    `json:"agentWaiting"`
	PendingAsk       *AskEvent `json:"pendingAsk,omitempty"`
	QueuedSteers     []string  `json:"queuedSteers"`
	VoiceAvailable   bool      `json:"voiceAvailable"`
	VoiceState       string    `json:"voiceState"`
	VoiceHotkey      string    `json:"voiceHotkey"`
	// VoiceListen 是电脑模式常驻语音监听的四个状态（off/starting/listening/speaking）；
	// VoiceListenMuted 是用户手动关掉过监听（浮条上那个「听」按钮变灰）。
	VoiceListen      string `json:"voiceListen"`
	VoiceListenMuted bool   `json:"voiceListenMuted"`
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
		PauseHotkey:      computerPauseHotkeyLabel(),
		CanBackground:    computer.VirtualDisplayAvailable(),
		BackgroundMode:   computer.LiveBackgroundMode(false),
		OnVirtualDisplay: onVirtual,
		VoiceHotkey:      computerVoiceHotkeyLabel(),
	}
}

func (d *desktopApp) computerBarStateVO(st computer.State) ComputerBarStateVO {
	vo := computerStateVO(st)
	if d == nil {
		return vo
	}
	d.mu.Lock()
	sid := d.computerModeSession
	if sid == "" {
		sid = d.activeID
	}
	vo.SessionID = sid
	if sid != "" {
		if r := d.ownerOfLocked(sid); r != nil {
			vo.AgentRunning = r.running
			vo.AgentStatus = string(r.state.Status)
			vo.AgentDetail = r.state.Detail
			vo.AgentWaiting = r.state.Waiting
			if r.running {
				vo.PendingAsk = d.pendingAskUserLocked(sid)
			}
			if len(r.pendingSteers) > 0 {
				vo.QueuedSteers = append([]string(nil), r.pendingSteers...)
			}
		}
	}
	d.mu.Unlock()
	vo.VoiceAvailable = d.voiceInputAvailable()
	vo.VoiceState = d.currentVoiceState()
	vo.VoiceListen, vo.VoiceListenMuted = d.voiceListenInfo()
	return vo
}

// ComputerService 是浮条窗口的按钮与初始状态，以及右侧「电脑画面」面板要的围观流地址。
type ComputerService struct {
	desk *desktopApp
}

func (s *ComputerService) State() ComputerBarStateVO {
	return s.desk.computerBarStateVO(computer.CurrentState())
}
func (s *ComputerService) Pause() {
	if s.desk != nil {
		s.desk.blurComputerBar()
	}
	computer.Pause("你点了暂停")
}
func (s *ComputerService) Resume() {
	if s.desk != nil {
		s.desk.blurComputerBar()
	}
	computer.Resume()
}
func (s *ComputerService) Stop() {
	if s.desk != nil {
		s.desk.blurComputerBar()
	}
	computer.Stop()
}
func (s *ComputerService) Correct(text string) {
	if s.desk != nil {
		s.desk.blurComputerBar()
	}
	computer.Correct(text)
}

// Send submits text typed into the floating bar's collapsible input box: starts a turn when
// idle, queues a steer (without interrupting the current tool) when running, or corrects a
// paused/handoff computer operation.
func (s *ComputerService) Send(text string) string {
	if s.desk == nil {
		return "桌面端不可用"
	}
	s.desk.blurComputerBar()
	return s.desk.submitComputerBarMessage(text)
}

// ClearQueuedSteers drops any pending computer-bar steers waiting for the next steer point.
func (s *ComputerService) ClearQueuedSteers() {
	if s.desk == nil {
		return
	}
	s.desk.clearComputerBarSteers()
}

// ToggleVoiceListen starts or stops the hands-free listener that runs while Computer Mode is on.
func (s *ComputerService) ToggleVoiceListen() {
	if s.desk == nil {
		return
	}
	s.desk.toggleVoiceListen()
}

// ToggleVoiceInput starts or stops voice input routed directly to the computer-mode session
// (as a steer when running, or a new turn when idle).
func (s *ComputerService) ToggleVoiceInput() error {
	if s.desk == nil {
		return errors.New("桌面端不可用")
	}
	return s.desk.toggleComputerBarVoice()
}

// StopTurn stops both any active computer action and the computer-mode session's running turn.
func (s *ComputerService) StopTurn() {
	computer.Stop()
	if s.desk == nil {
		return
	}
	sid := s.desk.computerBarSessionID()
	if sid != "" {
		s.desk.stopSessionTurn(sid)
	}
}

// ResizeBar adjusts the floating bar window height (anchored at the bottom of the screen) so
// the live text feed and collapsible input box fit without clipping.
func (s *ComputerService) ResizeBar(height int) {
	if s.desk != nil {
		s.desk.resizeComputerBar(height)
	}
}

// FocusBar gives the non-activating floating bar panel key focus for typing without restoring
// or activating Tachi's main window.
func (s *ComputerService) FocusBar() {
	if s.desk != nil {
		s.desk.focusComputerBar()
	}
}

// BlurBar resigns key-window focus from the non-activating floating bar panel so keyboard
// input returns immediately to the frontmost app while the bar stays visible on screen.
func (s *ComputerService) BlurBar() {
	if s.desk != nil {
		s.desk.blurComputerBar()
	}
}

// ResetBarPosition clears any dragged custom position and snaps the floating bar back to its
// default bottom-centre placement on the primary screen.
func (s *ComputerService) ResetBarPosition() {
	if s.desk != nil {
		s.desk.resetComputerBarPosition()
	}
}

// RevealMainWindow un-minimises and brings Tachi's main window to the front (e.g. to answer
// a permission or question card).
func (s *ComputerService) RevealMainWindow() {
	if s.desk != nil {
		s.desk.revealMainWindow()
	}
}

// AnswerQuestion delivers answers chosen directly in the floating bar's inline question card
// and immediately returns keyboard focus to the frontmost app.
func (s *ComputerService) AnswerQuestion(sessionID string, answers map[string]string) string {
	if s.desk == nil {
		return "桌面端不可用"
	}
	s.desk.blurComputerBar()
	if err := s.desk.answerAskUser(sessionID, answers, nil); err != nil {
		return err.Error()
	}
	return "ok"
}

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

// afterAskAnswered runs after a pending question or permission is answered: refreshes the
// floating bar and, when this session is in foreground Computer Mode with no remaining waits,
// automatically re-minimises the main window so Computer Mode resumes seamlessly.
func (d *desktopApp) afterAskAnswered(sessionID, answeredToolID string) {
	if !d.isComputerModeSession(sessionID) {
		return
	}
	if d.refreshComputerBar != nil {
		d.refreshComputerBar()
	}
	if d.hasPendingAskExcluding(sessionID, answeredToolID) {
		return
	}
	if d.computerViewActive() || computer.LiveBackgroundMode(false) {
		return
	}
	d.minimiseMainForComputerMode()
}

func (d *desktopApp) computerBarSessionID() string {
	d.mu.Lock()
	sid := d.computerModeSession
	if sid == "" {
		sid = d.activeID
	}
	d.mu.Unlock()
	return sid
}

func (d *desktopApp) computerBarSessionRunning() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	sid := d.computerModeSession
	if sid == "" {
		sid = d.activeID
	}
	if sid == "" {
		return false
	}
	r := d.ownerOfLocked(sid)
	return r != nil && r.running
}

// submitComputerBarMessage routes text from the floating bar (voice or expanded input box):
//   - while paused / handoff **and a turn is actually running**: hands it to computer.Correct so
//     the blocked tool wakes up (a paused state with no running turn — e.g. leftover linger or a
//     voice-confirmed pause after the turn ended — is released instead, and the text falls
//     through to the idle branch: a correction with no waiter would only be dropped);
//   - while a turn is running: delivers immediately if parked at a steer point, otherwise
//     queues on the run so the next AgentEventSteerCheck injects it without interrupting
//     the active tool;
//   - while idle: starts a new turn in the computer-mode session.
func (d *desktopApp) submitComputerBarMessage(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	sid := d.computerBarSessionID()
	if sid == "" {
		return "请先打开一个会话"
	}

	d.mu.Lock()
	r := d.ownerOfLocked(sid)
	running := r != nil && r.running
	parked := r != nil && r.steerPoint != nil && !r.steerPoint.answered
	d.mu.Unlock()

	st := computer.CurrentState()
	if st.Paused && (st.Active || st.Lingering) {
		if running {
			// 真有一轮在跑（WaitWhilePaused 正等着）：这句话是「插一句话纠正」，会交给模型。
			computer.Correct(text)
			return "corrected"
		}
		// 没有在跑的一轮：这个暂停只是余辉/语音留下的状态，纠正没有调用者会读——塞进去只会被
		// 下一条用户消息的 ClearPendingStop 清掉。松开暂停，下面当普通一句话开新一轮。
		computer.Resume()
	}

	if !running {
		res := d.startTurnFrom(sid, text, text, originComputerBar)
		if res == "ok" {
			return "sent"
		}
		if res != refuseTurnRunning {
			return res
		}
		// 竞态：刚判断完空闲就有新一轮启动了，落到下面的 steer 路径。
	} else if parked {
		if d.steerFrom(sid, text, text, originComputerBar) == steerOK {
			return "steered"
		}
	}

	d.mu.Lock()
	r = d.ownerOfLocked(sid)
	if r != nil && r.running {
		r.pendingSteers = append(r.pendingSteers, text)
		d.mu.Unlock()
		if d.refreshComputerBar != nil {
			d.refreshComputerBar()
		}
		return "queued"
	}
	d.mu.Unlock()

	// 上一轮在加锁间隙刚好结束了：直接开新一轮。
	if res := d.startTurnFrom(sid, text, text, originComputerBar); res == "ok" {
		return "sent"
	} else {
		return res
	}
}

func (d *desktopApp) clearComputerBarSteers() {
	sid := d.computerBarSessionID()
	if sid == "" {
		return
	}
	d.mu.Lock()
	changed := false
	if r := d.ownerOfLocked(sid); r != nil && len(r.pendingSteers) > 0 {
		r.pendingSteers = nil
		changed = true
	}
	d.mu.Unlock()
	if changed && d.refreshComputerBar != nil {
		d.refreshComputerBar()
	}
}

func (d *desktopApp) isComputerModeMCPEnabled(name string) bool {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return false
	}
	d.mu.Lock()
	on := d.computerModeMCP[key]
	d.mu.Unlock()
	return on
}

func (d *desktopApp) setComputerModeMCPEnabled(name string, enabled bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return
	}
	d.mu.Lock()
	if enabled {
		if d.computerModeMCP == nil {
			d.computerModeMCP = make(map[string]bool)
		}
		d.computerModeMCP[key] = true
	} else {
		delete(d.computerModeMCP, key)
	}
	d.mu.Unlock()
}

func (d *desktopApp) computerModeMCPServers() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.computerModeMCP) == 0 {
		return nil
	}
	out := make([]string, 0, len(d.computerModeMCP))
	for name, on := range d.computerModeMCP {
		if on {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (d *desktopApp) enterComputerMode(id string) {
	wasSkip := d.skipApprovalFor(id)
	autoSkip := false
	if !wasSkip {
		if err := d.setSkipApprovalFor(id, true); err == nil {
			autoSkip = true
		}
	}
	d.mu.Lock()
	d.computerModeSession = id
	d.computerModeAutoSkip = autoSkip
	d.computerModeMCP = nil
	d.mu.Unlock()
	d.enableComputerVoiceHotkey()
	d.enableVoiceListenForComputerMode()
	computer.SetMode(true)
	d.emitMCPReady()
	d.notifyMobileComputerState()
	if d.refreshComputerBar != nil {
		d.refreshComputerBar()
	}
}

func (d *desktopApp) exitComputerMode() {
	d.mu.Lock()
	prevID := d.computerModeSession
	autoSkip := d.computerModeAutoSkip
	d.computerModeSession = ""
	d.computerModeAutoSkip = false
	d.computerModeMCP = nil
	d.mu.Unlock()
	if autoSkip && prevID != "" && d.skipApprovalFor(prevID) {
		_ = d.setSkipApprovalFor(prevID, false)
	}
	if prevID != "" {
		if r := d.runOf(prevID); r != nil && r.agent != nil {
			r.agent.NotifyDeferredToolsAdded()
		}
	}
	d.disableComputerVoiceHotkey()
	d.disableVoiceListen()
	computer.SetMode(false)
	d.emitMCPReady()
	d.notifyMobileComputerState()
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
