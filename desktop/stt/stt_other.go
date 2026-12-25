//go:build !((darwin || linux) && cgo && !headless)

// 没有 cgo 或 headless 无窗口宿主构建走这里，确保 CGO_ENABLED=0 静态编译不引入 sherpa-onnx。
package stt

// EngineNote 返回空串——未链接本地语音引擎。
func EngineNote() string { return "" }

// Transcribe 在无 cgo / headless 构建下不可用。
func Transcribe(_ []int16, _ int) (Result, error) {
	return Result{}, ErrUnavailable
}

// TranscribeSpeech 在无 cgo / headless 构建下不可用。
func TranscribeSpeech(_ []float32) (string, error) { return "", ErrUnavailable }

func resetLoadedEngines() {}
