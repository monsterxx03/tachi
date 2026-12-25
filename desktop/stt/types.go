package stt

import "errors"

// Result 是一次本机语音转写的结果。
type Result struct {
	// Text 是转写出来的那句话。空文本不是错误——多半是按下了但没说话，或只有环境噪声。
	Text string
}

// DownloadPhase 表示本地语音模型文件的下载阶段。
type DownloadPhase string

const (
	DownloadIdle        DownloadPhase = "idle"
	DownloadDownloading DownloadPhase = "downloading"
	DownloadReady       DownloadPhase = "ready"
	DownloadError       DownloadPhase = "error"
)

// DownloadProgress 描述一次模型下载的实时进度，用于向界面推送进度提示。
type DownloadProgress struct {
	Phase           DownloadPhase
	File            string
	DownloadedBytes int64
	TotalBytes      int64
	Percent         int
	Err             error
}

var (
	// ErrUnavailable 表示当前平台或构建配置未启用本机语音识别（例如 headless 无 cgo 构建）。
	ErrUnavailable = errors.New("本机语音识别不可用")
	// ErrModelsDownloading 表示本地语音模型尚未就绪、正在后台下载。
	ErrModelsDownloading = errors.New("正在后台下载本地语音模型")
	// ErrMicUnasked 表示系统麦克风授权弹窗仍在等待用户点击。
	ErrMicUnasked = errors.New("麦克风授权还没有结果")
	// ErrMicDenied 表示用户拒绝了麦克风权限（或被系统策略拦截），需要去系统设置里打开。
	ErrMicDenied = errors.New("麦克风权限被拒绝")
	// ErrMicUnavailable 表示有权限但麦克风起不来（无输入设备或被独占）。
	ErrMicUnavailable = errors.New("麦克风起不来")
	// ErrNotRecording 表示当前没有在采集。
	ErrNotRecording = errors.New("当前没有在录音")
)
