//go:build !(darwin && cgo && !headless)

package stt

// Available 报告桌面麦克风采集在当前平台/构建下是否可用（非 macOS 桌面暂未接麦克风采集）。
func Available() bool { return false }

// StartRecording 在当前平台/构建下不可用。
func StartRecording() error { return ErrMicUnavailable }

// StopRecording 在当前平台/构建下不可用。
func StopRecording() ([]int16, int, error) { return nil, 0, ErrNotRecording }

// DrainRecording 在当前平台/构建下不可用。
func DrainRecording() ([]int16, bool) { return nil, false }

// RecordLevel 在当前平台/构建下恒为 0。
func RecordLevel() float64 { return 0 }

// PlayReadyChime 在当前平台/构建下为空操作。
func PlayReadyChime() {}
