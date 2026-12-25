//go:build headless

package main

// 无头宿主没有浮条窗口、全局语音快捷键或本机麦克风，这些电脑模式浮条专用钩子全部为空操作。

func (d *desktopApp) enableComputerVoiceHotkey()    {}
func (d *desktopApp) disableComputerVoiceHotkey()   {}
func (d *desktopApp) voiceInputAvailable() bool     { return false }
func (d *desktopApp) currentVoiceState() string     { return "" }
func (d *desktopApp) toggleComputerBarVoice() error { return nil }

// 常驻语音监听（voice_listen.go）在无头宿主上不存在：状态恒为 off，开/关/切换都是空操作。
func (d *desktopApp) voiceListenInfo() (string, bool)   { return "off", false }
func (d *desktopApp) enableVoiceListenForComputerMode() {}
func (d *desktopApp) disableVoiceListen()               {}
func (d *desktopApp) toggleVoiceListen()                {}
func (d *desktopApp) resizeComputerBar(height int)      {}
func (d *desktopApp) focusComputerBar()                 {}
func (d *desktopApp) blurComputerBar()                  {}
func (d *desktopApp) resetComputerBarPosition()         {}
func (d *desktopApp) revealMainWindow()                 {}
func (d *desktopApp) minimiseMainForComputerMode()      {}
