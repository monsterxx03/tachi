package main

import (
	"errors"

	"github.com/monsterxx03/tachi/computer"
)

// ComputerBarStateVO 是状态浮条要画的一帧：正在操作谁、哪一步、是否被暂停，以及急停键。
type ComputerBarStateVO struct {
	Active     bool   `json:"active"`
	Lingering  bool   `json:"lingering"`
	App        string `json:"app"`
	Action     string `json:"action"`
	Paused     bool   `json:"paused"`
	Handoff    bool   `json:"handoff"`
	Reason     string `json:"reason"`
	StopHotkey string `json:"stopHotkey"`
}

func computerStateVO(st computer.State) ComputerBarStateVO {
	return ComputerBarStateVO{
		Active:     st.Active,
		Lingering:  st.Lingering,
		App:        st.App,
		Action:     st.Action,
		Paused:     st.Paused,
		Handoff:    st.Handoff,
		Reason:     st.PauseReason,
		StopHotkey: computerStopHotkeyLabel(),
	}
}

// ComputerService 是浮条窗口的三个按钮与初始状态，以及右侧「电脑画面」面板要的围观流地址。
type ComputerService struct {
	desk *desktopApp
}

func (s *ComputerService) State() ComputerBarStateVO { return computerStateVO(computer.CurrentState()) }
func (s *ComputerService) Pause()                    { computer.Pause("你在浮条上点了暂停") }
func (s *ComputerService) Resume()                   { computer.Resume() }
func (s *ComputerService) Stop()                     { computer.Stop() }
func (s *ComputerService) Correct(text string)       { computer.Correct(text) }

// ViewStreamURL is the Wails binding the 「电脑画面」 panel calls to open its loopback
// websocket to the virtual desktop stream (see computer_view.go).
func (s *ComputerService) ViewStreamURL() (string, error) {
	if s.desk == nil {
		return "", errors.New("电脑画面面板只在桌面端可用")
	}
	return s.desk.computerViewStreamURL()
}
