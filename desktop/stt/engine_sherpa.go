//go:build (darwin || linux) && cgo && !headless

package stt

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"unicode"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/sherpa_onnx"
)

const (
	targetSampleRate     = 16000
	senseVoiceFeatureDim = 80
	minRecognizerThreads = 2
	maxRecognizerThreads = 4

	vadThreshold         float32 = 0.50
	vadMinSilenceSeconds float32 = 0.30
	vadMinSpeechSeconds  float32 = 0.10
	vadMaxSpeechSeconds  float32 = 30.0
	vadWindowSamples             = 512
	vadLeadPadWindows            = 6 // ~192ms 前置静音，避免用户一开口就在第 0 毫秒被吃掉首字
	vadBufferSeconds     float32 = 60.0
	int16Scale                   = 32768.0
)

type localEngine struct {
	mu         sync.Mutex
	modelDir   string
	recognizer *sherpa.OfflineRecognizer
	vad        *sherpa.VoiceActivityDetector
}

var sharedEngine = &localEngine{}

func resetLoadedEngines() {
	sharedEngine.close()
}

func (e *localEngine) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.recognizer != nil {
		sherpa.DeleteOfflineRecognizer(e.recognizer)
		e.recognizer = nil
	}
	if e.vad != nil {
		sherpa.DeleteVoiceActivityDetector(e.vad)
		e.vad = nil
	}
	e.modelDir = ""
}

func recognizerThreads() int {
	n := runtime.NumCPU() / 2
	if n < minRecognizerThreads {
		return minRecognizerThreads
	}
	if n > maxRecognizerThreads {
		return maxRecognizerThreads
	}
	return n
}

func (e *localEngine) ensureLoadedLocked() error {
	dir := defaultModels.dir()
	if e.recognizer != nil && e.vad != nil && e.modelDir == dir {
		return nil
	}
	if e.recognizer != nil {
		sherpa.DeleteOfflineRecognizer(e.recognizer)
		e.recognizer = nil
	}
	if e.vad != nil {
		sherpa.DeleteVoiceActivityDetector(e.vad)
		e.vad = nil
	}

	vadPath, modelPath, tokensPath := defaultModels.paths()
	recCfg := &sherpa.OfflineRecognizerConfig{
		FeatConfig: sherpa.FeatureConfig{
			SampleRate: targetSampleRate,
			FeatureDim: senseVoiceFeatureDim,
		},
		ModelConfig: sherpa.OfflineModelConfig{
			SenseVoice: sherpa.OfflineSenseVoiceModelConfig{
				Model:                       modelPath,
				Language:                    "",
				UseInverseTextNormalization: 1,
			},
			Tokens:     tokensPath,
			NumThreads: recognizerThreads(),
			Provider:   "cpu",
			Debug:      0,
		},
		DecodingMethod: "greedy_search",
	}
	rec := sherpa.NewOfflineRecognizer(recCfg)
	if rec == nil {
		return fmt.Errorf("stt: 加载 SenseVoice 模型失败（%s）", modelPath)
	}

	vadCfg := &sherpa.VadModelConfig{
		SileroVad: sherpa.SileroVadModelConfig{
			Model:              vadPath,
			Threshold:          vadThreshold,
			MinSilenceDuration: vadMinSilenceSeconds,
			MinSpeechDuration:  vadMinSpeechSeconds,
			WindowSize:         vadWindowSamples,
			MaxSpeechDuration:  vadMaxSpeechSeconds,
		},
		SampleRate: targetSampleRate,
		NumThreads: 1,
		Provider:   "cpu",
		Debug:      0,
	}
	vad := sherpa.NewVoiceActivityDetector(vadCfg, vadBufferSeconds)
	if vad == nil {
		sherpa.DeleteOfflineRecognizer(rec)
		return fmt.Errorf("stt: 加载 Silero VAD 模型失败（%s）", vadPath)
	}

	e.recognizer = rec
	e.vad = vad
	e.modelDir = dir
	return nil
}

// EngineNote 返回当前本地语音引擎的状态摘要（用于日志和自检）。
func EngineNote() string {
	ready := 0
	if ModelsReady() {
		ready = 1
	}
	return fmt.Sprintf(
		"engine=sherpa-onnx(%s) ort=%s models_ready=%d dir=%s",
		sherpa.GetVersion(),
		sherpa.GetOnnxruntimeVersion(),
		ready,
		ModelDir(),
	)
}

// Transcribe 使用本地 Silero VAD 切分语音段，再交给 SenseVoice-Small 转写为文本。
// 若模型文件尚未下载，会自动触发后台下载并返回 ErrModelsDownloading。
func Transcribe(samples []int16, sampleRate int) (Result, error) {
	if len(samples) == 0 || sampleRate <= 0 {
		return Result{}, nil
	}
	if !ModelsReady() {
		EnsureModelsAsync(nil)
		return Result{}, ErrModelsDownloading
	}

	floatSamples := int16ToFloat32(samples)
	if sampleRate != targetSampleRate {
		floatSamples = resampleLinear(floatSamples, sampleRate, targetSampleRate)
	}
	if len(floatSamples) == 0 {
		return Result{}, nil
	}

	sharedEngine.mu.Lock()
	defer sharedEngine.mu.Unlock()

	if err := sharedEngine.ensureLoadedLocked(); err != nil {
		return Result{}, err
	}

	segments := extractSpeechSegments(sharedEngine.vad, floatSamples)
	if len(segments) == 0 {
		return Result{}, nil
	}

	var parts []string
	for _, seg := range segments {
		if len(seg) == 0 {
			continue
		}
		text := decodeSegment(sharedEngine.recognizer, seg)
		if text != "" {
			parts = append(parts, text)
		}
	}
	return Result{Text: joinTranscriptParts(parts)}, nil
}

// TranscribeSpeech 直接解码一段已经是人声的音频（16 kHz，[-1,1] float32），不再过 VAD。
// 常驻监听那条路已经由它自己的 Silero VAD 切好句了：再切一次既慢、又可能把很短的一句
// （"停"）丢掉。
func TranscribeSpeech(samples []float32) (string, error) {
	if len(samples) == 0 {
		return "", nil
	}
	if !ModelsReady() {
		EnsureModelsAsync(nil)
		return "", ErrModelsDownloading
	}
	sharedEngine.mu.Lock()
	defer sharedEngine.mu.Unlock()
	if err := sharedEngine.ensureLoadedLocked(); err != nil {
		return "", err
	}
	return decodeSegment(sharedEngine.recognizer, samples), nil
}

func extractSpeechSegments(vad *sherpa.VoiceActivityDetector, samples []float32) [][]float32 {
	vad.Reset()
	zeros := make([]float32, vadWindowSamples)
	for range vadLeadPadWindows {
		vad.AcceptWaveform(zeros)
	}
	for offset := 0; offset < len(samples); offset += vadWindowSamples {
		end := offset + vadWindowSamples
		if end > len(samples) {
			padded := make([]float32, vadWindowSamples)
			copy(padded, samples[offset:])
			vad.AcceptWaveform(padded)
		} else {
			vad.AcceptWaveform(samples[offset:end])
		}
	}
	vad.Flush()

	var segments [][]float32
	for !vad.IsEmpty() {
		seg := vad.Front()
		vad.Pop()
		if seg != nil && len(seg.Samples) > 0 {
			segments = append(segments, seg.Samples)
		}
	}
	return segments
}

func decodeSegment(rec *sherpa.OfflineRecognizer, samples []float32) string {
	stream := sherpa.NewOfflineStream(rec)
	defer sherpa.DeleteOfflineStream(stream)
	stream.AcceptWaveform(targetSampleRate, samples)
	rec.Decode(stream)
	res := stream.GetResult()
	if res == nil {
		return ""
	}
	return strings.TrimSpace(res.Text)
}

func int16ToFloat32(samples []int16) []float32 {
	out := make([]float32, len(samples))
	for i, s := range samples {
		out[i] = float32(s) / int16Scale
	}
	return out
}

func resampleLinear(samples []float32, srcRate, dstRate int) []float32 {
	if srcRate == dstRate || len(samples) == 0 {
		return samples
	}
	dstLen := int(math.Round(float64(len(samples)) * float64(dstRate) / float64(srcRate)))
	if dstLen <= 0 {
		return nil
	}
	out := make([]float32, dstLen)
	ratio := float64(srcRate) / float64(dstRate)
	lastIdx := len(samples) - 1
	for i := range dstLen {
		pos := float64(i) * ratio
		lo := int(pos)
		if lo >= lastIdx {
			out[i] = samples[lastIdx]
			continue
		}
		frac := float32(pos - float64(lo))
		out[i] = samples[lo]*(1-frac) + samples[lo+1]*frac
	}
	return out
}

// joinTranscriptParts 拼接多段 VAD 切出的文本：英文/数字相接时补空格，中文相接直接拼。
func joinTranscriptParts(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			prev := lastRune(parts[i-1])
			next := firstRune(p)
			if isLatinOrDigit(prev) && isLatinOrDigit(next) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(p)
	}
	return strings.TrimSpace(b.String())
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

func isLatinOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || unicode.IsDigit(r)
}

// VAD 是面向后续常驻监听模式的 Silero VAD 独立实例封装。
type VAD struct {
	mu  sync.Mutex
	vad *sherpa.VoiceActivityDetector
}

// OpenVAD 打开一个独立的 Silero VAD 实例（调用方负责 Close）。
func OpenVAD() (*VAD, error) {
	if !ModelsReady() {
		EnsureModelsAsync(nil)
		return nil, ErrModelsDownloading
	}
	vadPath, _, _ := defaultModels.paths()
	cfg := &sherpa.VadModelConfig{
		SileroVad: sherpa.SileroVadModelConfig{
			Model:              vadPath,
			Threshold:          vadThreshold,
			MinSilenceDuration: vadMinSilenceSeconds,
			MinSpeechDuration:  vadMinSpeechSeconds,
			WindowSize:         vadWindowSamples,
			MaxSpeechDuration:  vadMaxSpeechSeconds,
		},
		SampleRate: targetSampleRate,
		NumThreads: 1,
		Provider:   "cpu",
		Debug:      0,
	}
	v := sherpa.NewVoiceActivityDetector(cfg, vadBufferSeconds)
	if v == nil {
		return nil, fmt.Errorf("stt: 加载 Silero VAD 模型失败（%s）", vadPath)
	}
	return &VAD{vad: v}, nil
}

// Accept 喂入一段 16 kHz Int16 音频。
func (v *VAD) Accept(samples []int16) {
	if len(samples) == 0 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vad == nil {
		return
	}
	v.vad.AcceptWaveform(int16ToFloat32(samples))
}

// IsSpeech 报告当前是否正在检测到人声。
func (v *VAD) IsSpeech() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.vad != nil && v.vad.IsSpeech()
}

// PopSegment 取出一段已完成的人声片段（16 kHz float32）；无片段返回 nil。
func (v *VAD) PopSegment() []float32 {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vad == nil || v.vad.IsEmpty() {
		return nil
	}
	seg := v.vad.Front()
	v.vad.Pop()
	if seg == nil {
		return nil
	}
	return seg.Samples
}

// Flush 把缓冲区里未结束的语音冲出。
func (v *VAD) Flush() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vad != nil {
		v.vad.Flush()
	}
}

// Reset 重置内部状态。
func (v *VAD) Reset() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vad != nil {
		v.vad.Reset()
	}
}

// Close 释放底层资源。
func (v *VAD) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vad != nil {
		sherpa.DeleteVoiceActivityDetector(v.vad)
		v.vad = nil
	}
}
