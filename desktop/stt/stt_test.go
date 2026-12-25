//go:build darwin && cgo && !headless

package stt

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// TestEngineNoteCrossesEveryLayer 验证 Go → cgo → sherpa-onnx 动态库链路打通。
func TestEngineNoteCrossesEveryLayer(t *testing.T) {
	note := EngineNote()
	if note == "" {
		t.Fatal("EngineNote 是空的：sherpa-onnx 未正确链接")
	}
	t.Logf("引擎现状: %s", note)

	for _, want := range []string{"engine=sherpa-onnx(", "ort=", "models_ready=", "dir="} {
		if !strings.Contains(note, want) {
			t.Errorf("EngineNote 少了 %q：%s", want, note)
		}
	}
}

func TestAvailableTrueOnDarwin(t *testing.T) {
	if !Available() {
		t.Fatal("macOS 桌面端使用本地 sherpa-onnx，Available() 应为 true")
	}
}

// TestRecordLevelIdleIsZero：未录音时实时音量必须报 0（界面用 0 画一条空的音量条）。
func TestRecordLevelIdleIsZero(t *testing.T) {
	if got := RecordLevel(); got != 0 {
		t.Errorf("未录音时 RecordLevel = %v, want 0", got)
	}
}

// TestMicStatusCrossesEveryLayer 验证 Go → cgo → Swift(libtachi_stt.a) → AVFoundation 链路。
func TestMicStatusCrossesEveryLayer(t *testing.T) {
	switch got := micStatus(); got {
	case micUnasked, micGranted, micDenied:
		t.Logf("麦克风授权状态: %d（0 没问过 / 1 有 / 2 被拒）", got)
	default:
		t.Errorf("micStatus 返回了异常值 %d：垫片未链上或符号不匹配", got)
	}
}

func TestTranscribeEmptyInputReturnsEmptyWithoutModels(t *testing.T) {
	got, err := Transcribe(nil, 16000)
	if err != nil {
		t.Fatalf("空输入不应报错: %v", err)
	}
	if got.Text != "" {
		t.Errorf("空输入文本 = %q, want empty", got.Text)
	}
}

func TestJoinTranscriptParts(t *testing.T) {
	cases := []struct {
		parts []string
		want  string
	}{
		{nil, ""},
		{[]string{"你好", "世界"}, "你好世界"},
		{[]string{"hello", "world"}, "hello world"},
		{[]string{"打开", "Chrome", "浏览器"}, "打开Chrome浏览器"},
		{[]string{"step1", "done"}, "step1 done"},
	}
	for _, tc := range cases {
		if got := joinTranscriptParts(tc.parts); got != tc.want {
			t.Errorf("joinTranscriptParts(%v) = %q, want %q", tc.parts, got, tc.want)
		}
	}
}

func TestResampleLinear(t *testing.T) {
	in := []float32{0, 0.5, 1.0, 0.5}
	got := resampleLinear(in, 8000, 16000)
	if len(got) != 8 {
		t.Fatalf("len = %d, want 8", len(got))
	}
	if got[0] != 0 || got[2] != 0.5 {
		t.Errorf("resampleLinear 结果异常: %v", got)
	}
}

func TestOpenVADWithoutModelsReturnsDownloading(t *testing.T) {
	origDir := defaultModels.dir()
	origAssets := defaultModels.assets
	t.Cleanup(func() {
		defaultModels.mu.Lock()
		defaultModels.assets = origAssets
		defaultModels.mu.Unlock()
		SetModelDir(origDir)
	})

	// 指向临时空目录，并置空下载地址让后台尝试快速结束而不访问外网。
	SetModelDir(t.TempDir())
	defaultModels.mu.Lock()
	defaultModels.assets = []modelAsset{
		{relPath: sileroVADRelPath, label: "vad", approxBytes: 10, urls: nil},
	}
	defaultModels.mu.Unlock()

	_, err := OpenVAD()
	if !errors.Is(err, ErrModelsDownloading) {
		t.Fatalf("OpenVAD err = %v, want ErrModelsDownloading", err)
	}
}

// TestTranscribeRealWAV 是手工端到端验证：仅在设置 TACHI_STT_E2E_WAV（16 kHz 单声道 WAV）时运行。
func TestTranscribeRealWAV(t *testing.T) {
	wavPath := os.Getenv("TACHI_STT_E2E_WAV")
	if wavPath == "" {
		t.Skip("set TACHI_STT_E2E_WAV to run real Silero VAD + SenseVoice end-to-end test")
	}
	raw, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("读 WAV 失败: %v", err)
	}
	pcm, hz := parsePCM16WAV(t, raw)

	t0 := time.Now()
	if err := EnsureModels(context.Background(), func(p DownloadProgress) {
		t.Logf("download: phase=%s file=%s pct=%d%% (%d/%d)", p.Phase, p.File, p.Percent, p.DownloadedBytes, p.TotalBytes)
	}); err != nil {
		t.Fatalf("EnsureModels 失败: %v", err)
	}
	t.Logf("models ready in %v (%s)", time.Since(t0), EngineNote())

	t1 := time.Now()
	got, err := Transcribe(pcm, hz)
	if err != nil {
		t.Fatalf("Transcribe 失败: %v", err)
	}
	t.Logf("1st Transcribe (含模型冷加载): %v -> %q", time.Since(t1), got.Text)

	t2 := time.Now()
	got2, err := Transcribe(pcm, hz)
	if err != nil {
		t.Fatalf("2nd Transcribe 失败: %v", err)
	}
	t.Logf("2nd Transcribe (热推理): %v -> %q", time.Since(t2), got2.Text)

	if strings.TrimSpace(got2.Text) == "" {
		t.Fatal("转写结果为空")
	}
}

func parsePCM16WAV(t *testing.T, data []byte) ([]int16, int) {
	t.Helper()
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		t.Fatal("不是合法 WAV 文件")
	}
	hz := 16000
	offset := 12
	for offset+8 <= len(data) {
		id := string(data[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		bodyStart := offset + 8
		bodyEnd := bodyStart + size
		if bodyEnd > len(data) {
			break
		}
		if id == "fmt " && size >= 16 {
			hz = int(binary.LittleEndian.Uint32(data[bodyStart+4 : bodyStart+8]))
		} else if id == "data" {
			n := size / 2
			out := make([]int16, n)
			for i := range n {
				out[i] = int16(binary.LittleEndian.Uint16(data[bodyStart+i*2 : bodyStart+i*2+2]))
			}
			return out, hz
		}
		offset = bodyEnd
		if size%2 == 1 {
			offset++
		}
	}
	t.Fatal("WAV 里没找到 data chunk")
	return nil, 0
}
