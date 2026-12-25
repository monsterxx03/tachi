//go:build headless

package main

// 无头宿主没有浮条窗口、全局语音快捷键或本机麦克风，这些电脑模式浮条专用钩子全部为空操作。

func (d *desktopApp) enableComputerVoiceHotkey()    {}
func (d *desktopApp) disableComputerVoiceHotkey()   {}
func (d *desktopApp) voiceInputAvailable() bool     { return false }
func (d *desktopApp) currentVoiceState() string     { return "" }
func (d *desktopApp) toggleComputerBarVoice() error { return nil }
func (d *desktopApp) resizeComputerBar(height int)  {}
func (d *desktopApp) focusComputerBar()             {}
func (d *desktopApp) blurComputerBar()              {}
func (d *desktopApp) resetComputerBarPosition()     {}
func (d *desktopApp) revealMainWindow()             {}
func (d *desktopApp) minimiseMainForComputerMode()  {}
