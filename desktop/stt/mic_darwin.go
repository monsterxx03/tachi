//go:build darwin && cgo && !headless

// Package stt 提供本机麦克风采集（macOS AVCaptureSession）与本地离线语音识别
// （Silero VAD + SenseVoice-Small，经 sherpa-onnx 跑在 CPU 上，不联网、不依赖 macOS 26）。
//
//go:generate ./build_shim.sh
package stt

/*
#cgo LDFLAGS: -L${SRCDIR} ${SRCDIR}/libtachi_stt.a -framework AVFoundation -framework CoreMedia -framework AppKit -framework Foundation
#include <stdint.h>
#include <stdlib.h>

int32_t tachi_stt_mic_status(void);
int32_t tachi_stt_mic_ask(double timeout_seconds);
int32_t tachi_stt_record_start(void);
int32_t tachi_stt_record_stop(int16_t **samples, size_t *count, double *rate);
int32_t tachi_stt_record_drain(int16_t **samples, size_t *count);
float tachi_stt_record_level(void);
void tachi_stt_play_ready_chime(void);
void tachi_stt_free_samples(int16_t *samples);
*/
import "C"

import (
	"time"
	"unsafe"
)

// micAskTimeout 是等用户点击系统麦克风授权弹窗的上限。
const micAskTimeout = 30 * time.Second

type micPermission int32

const (
	micUnasked micPermission = 0
	micGranted micPermission = 1
	micDenied  micPermission = 2
)

// Available 回答这台机器是否支持桌面麦克风语音输入。
// 本地模型方案不再依赖 macOS 26 的 Speech.framework，macOS 12+ 均可用。
func Available() bool {
	return true
}

// StartRecording 开始采集，拿到的样本为 16 kHz 单声道 Int16。
// 首次使用会弹出系统麦克风授权窗并等待用户点完（最多 micAskTimeout）。
func StartRecording() error {
	switch micStatus() {
	case micUnasked:
		if status := micPermission(C.tachi_stt_mic_ask(C.double(micAskTimeout.Seconds()))); status != micGranted {
			return micAskError(status)
		}
	case micDenied:
		return ErrMicDenied
	}
	if C.tachi_stt_record_start() != 1 {
		return ErrMicUnavailable
	}
	return nil
}

// StopRecording 结束采集并交回样本与采样率。
func StopRecording() ([]int16, int, error) {
	var samples *C.int16_t
	var count C.size_t
	var rate C.double
	if C.tachi_stt_record_stop(&samples, &count, &rate) != 1 {
		return nil, 0, ErrNotRecording
	}
	hz := int(rate)
	if samples == nil || count == 0 {
		return nil, hz, nil
	}
	defer C.tachi_stt_free_samples(samples)
	out := make([]int16, int(count))
	copy(out, unsafe.Slice((*int16)(unsafe.Pointer(samples)), int(count)))
	return out, hz, nil
}

// DrainRecording 取走自上次调用以来新采集的样本（不停止录音），给常驻监听轮询用。
// 未在录音时返回 nil（调用方据此知道采集已经不在了）。
func DrainRecording() ([]int16, bool) {
	var samples *C.int16_t
	var count C.size_t
	if C.tachi_stt_record_drain(&samples, &count) != 1 {
		return nil, false
	}
	if samples == nil || count == 0 {
		return nil, true
	}
	defer C.tachi_stt_free_samples(samples)
	out := make([]int16, int(count))
	copy(out, unsafe.Slice((*int16)(unsafe.Pointer(samples)), int(count)))
	return out, true
}

// RecordLevel 返回当前麦克风实时音量（0.0..1.0），未在录音时返回 0。
func RecordLevel() float64 {
	return float64(C.tachi_stt_record_level())
}

// PlayReadyChime 播一声轻柔提示音，告知用户麦克风已经开始收音。
func PlayReadyChime() {
	C.tachi_stt_play_ready_chime()
}

func micStatus() micPermission {
	return micPermission(C.tachi_stt_mic_status())
}

func micAskError(status micPermission) error {
	if status == micDenied {
		return ErrMicDenied
	}
	return ErrMicUnasked
}
