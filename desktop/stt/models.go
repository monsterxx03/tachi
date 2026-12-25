package stt

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// modelDirEnv 允许覆盖默认模型存放目录（~/.tachi/models/stt）。
	modelDirEnv = "TACHI_STT_MODEL_DIR"

	// 模型相对路径（位于 ModelDir 下）。
	sileroVADRelPath       = "silero_vad.onnx"
	senseVoiceModelRelPath = "sensevoice/model.int8.onnx"
	senseVoiceTokenRelPath = "sensevoice/tokens.txt"

	// 各文件大致字节数，仅用于在服务器未返回 Content-Length 或尚未请求后续文件时估算总进度。
	sileroVADApproxBytes       int64 = 1_807_522
	senseVoiceTokenApproxBytes int64 = 315_894
	senseVoiceModelApproxBytes int64 = 239_233_841

	downloadHeaderTimeout = 20 * time.Second
	downloadCopyBufBytes  = 64 * 1024
	progressEmitInterval  = 1500 * time.Millisecond
	progressEmitStepPct   = 5
	downloadUserAgent     = "Tachi-Desktop/1.0"
)

// modelAsset 描述一个需要下载到本地的模型文件。
type modelAsset struct {
	relPath     string
	label       string
	approxBytes int64
	urls        []string
}

func defaultModelAssets() []modelAsset {
	return []modelAsset{
		{
			relPath:     sileroVADRelPath,
			label:       "Silero VAD",
			approxBytes: sileroVADApproxBytes,
			urls: []string{
				"https://hf-mirror.com/csukuangfj/vad/resolve/main/silero_vad.onnx",
				"https://huggingface.co/csukuangfj/vad/resolve/main/silero_vad.onnx",
				"https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx",
			},
		},
		{
			relPath:     senseVoiceTokenRelPath,
			label:       "SenseVoice 词表",
			approxBytes: senseVoiceTokenApproxBytes,
			urls: []string{
				"https://hf-mirror.com/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/main/tokens.txt",
				"https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/main/tokens.txt",
			},
		},
		{
			relPath:     senseVoiceModelRelPath,
			label:       "SenseVoice 语音模型",
			approxBytes: senseVoiceModelApproxBytes,
			urls: []string{
				"https://hf-mirror.com/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/main/model.int8.onnx",
				"https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/main/model.int8.onnx",
			},
		},
	}
}

type modelManager struct {
	mu          sync.Mutex
	customDir   string
	assets      []modelAsset
	client      *http.Client
	downloading bool
	progress    DownloadProgress
	subscribers []func(DownloadProgress)
}

var defaultModels = &modelManager{
	assets:   defaultModelAssets(),
	progress: DownloadProgress{Phase: DownloadIdle},
}

// ModelDir 返回本地语音模型的存放目录（默认 ~/.tachi/models/stt）。
func ModelDir() string {
	return defaultModels.dir()
}

// SetModelDir 覆盖模型存放目录（单测或自定义路径用）。切目录会重置已缓存的下载状态。
func SetModelDir(dir string) {
	defaultModels.mu.Lock()
	defaultModels.customDir = dir
	defaultModels.progress = DownloadProgress{Phase: DownloadIdle}
	defaultModels.mu.Unlock()
	resetLoadedEngines()
}

func (m *modelManager) dir() string {
	m.mu.Lock()
	custom := m.customDir
	m.mu.Unlock()
	if custom != "" {
		return custom
	}
	if env := os.Getenv(modelDirEnv); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "tachi-stt-models")
	}
	return filepath.Join(home, ".tachi", "models", "stt")
}

func (m *modelManager) paths() (vadPath, modelPath, tokensPath string) {
	root := m.dir()
	return filepath.Join(root, sileroVADRelPath),
		filepath.Join(root, senseVoiceModelRelPath),
		filepath.Join(root, senseVoiceTokenRelPath)
}

func (m *modelManager) httpClient() *http.Client {
	m.mu.Lock()
	c := m.client
	m.mu.Unlock()
	if c != nil {
		return c
	}
	tr, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		cloned := tr.Clone()
		cloned.ResponseHeaderTimeout = downloadHeaderTimeout
		return &http.Client{Transport: cloned}
	}
	return &http.Client{}
}

func fileReady(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// ModelsReady 回答 Silero VAD 和 SenseVoice 所需文件是否都已就位。
func ModelsReady() bool {
	return defaultModels.ready()
}

func (m *modelManager) ready() bool {
	root := m.dir()
	m.mu.Lock()
	assets := m.assets
	m.mu.Unlock()
	for _, a := range assets {
		if !fileReady(filepath.Join(root, a.relPath)) {
			return false
		}
	}
	return true
}

// DownloadState 返回当前模型下载状态的快照。
func DownloadState() DownloadProgress {
	if defaultModels.ready() {
		return DownloadProgress{Phase: DownloadReady, Percent: 100}
	}
	defaultModels.mu.Lock()
	defer defaultModels.mu.Unlock()
	return defaultModels.progress
}

// EnsureModelsAsync 检查模型是否已就位；未就位则在后台发起单飞下载，并通过 onProgress 推送进度。
// 返回 true 表示模型此刻已经就绪；返回 false 表示正在后台下载中。
func EnsureModelsAsync(onProgress func(DownloadProgress)) bool {
	return defaultModels.ensureAsync(onProgress)
}

func (m *modelManager) ensureAsync(onProgress func(DownloadProgress)) bool {
	if m.ready() {
		return true
	}

	m.mu.Lock()
	if onProgress != nil {
		m.subscribers = append(m.subscribers, onProgress)
	}
	if m.downloading {
		cur := m.progress
		m.mu.Unlock()
		if onProgress != nil {
			onProgress(cur)
		}
		return false
	}
	m.downloading = true
	m.progress = DownloadProgress{Phase: DownloadDownloading, Percent: 0}
	initProg := m.progress
	subs := append([]func(DownloadProgress){}, m.subscribers...)
	m.mu.Unlock()

	for _, fn := range subs {
		fn(initProg)
	}

	go func() {
		err := m.ensureSync(context.Background(), func(p DownloadProgress) {
			m.broadcast(p)
		})
		if err != nil {
			m.finish(DownloadProgress{Phase: DownloadError, Err: err})
			return
		}
		m.finish(DownloadProgress{Phase: DownloadReady, Percent: 100})
	}()
	return false
}

func (m *modelManager) broadcast(p DownloadProgress) {
	m.mu.Lock()
	m.progress = p
	subs := append([]func(DownloadProgress){}, m.subscribers...)
	m.mu.Unlock()
	for _, fn := range subs {
		fn(p)
	}
}

func (m *modelManager) finish(p DownloadProgress) {
	m.mu.Lock()
	m.downloading = false
	m.progress = p
	subs := m.subscribers
	m.subscribers = nil
	m.mu.Unlock()
	for _, fn := range subs {
		fn(p)
	}
}

// EnsureModels 同步确保所有本地模型文件已下载完毕。
func EnsureModels(ctx context.Context, onProgress func(DownloadProgress)) error {
	return defaultModels.ensureSync(ctx, onProgress)
}

func (m *modelManager) ensureSync(ctx context.Context, onProgress func(DownloadProgress)) error {
	root := m.dir()
	m.mu.Lock()
	assets := append([]modelAsset(nil), m.assets...)
	m.mu.Unlock()

	var missing []modelAsset
	var totalBytes int64
	for _, a := range assets {
		dst := filepath.Join(root, a.relPath)
		if fileReady(dst) {
			continue
		}
		missing = append(missing, a)
		totalBytes += a.approxBytes
	}
	if len(missing) == 0 {
		return nil
	}

	client := m.httpClient()
	var completedBytes int64
	lastPct := -1
	lastEmit := time.Time{}

	emit := func(file string, downloaded, total int64, force bool) {
		if onProgress == nil {
			return
		}
		pct := 0
		if total > 0 {
			pct = int(downloaded * 100 / total)
			if pct > 99 {
				pct = 99
			}
		}
		now := time.Now()
		if !force && pct-lastPct < progressEmitStepPct && now.Sub(lastEmit) < progressEmitInterval {
			return
		}
		lastPct = pct
		lastEmit = now
		onProgress(DownloadProgress{
			Phase:           DownloadDownloading,
			File:            file,
			DownloadedBytes: downloaded,
			TotalBytes:      total,
			Percent:         pct,
		})
	}

	for _, asset := range missing {
		dst := filepath.Join(root, asset.relPath)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("stt: 创建模型目录失败: %w", err)
		}
		emit(asset.label, completedBytes, totalBytes, true)

		gotSize, err := downloadAssetWithMirrors(ctx, client, asset, dst, func(fileDone, fileTotal int64) {
			estTotal := totalBytes
			if fileTotal > 0 {
				estTotal = totalBytes - asset.approxBytes + fileTotal
			}
			emit(asset.label, completedBytes+fileDone, estTotal, false)
		})
		if err != nil {
			return err
		}
		if gotSize > 0 {
			totalBytes = totalBytes - asset.approxBytes + gotSize
			completedBytes += gotSize
		} else {
			completedBytes += asset.approxBytes
		}
	}
	return nil
}

func downloadAssetWithMirrors(
	ctx context.Context,
	client *http.Client,
	asset modelAsset,
	dst string,
	onChunk func(done, total int64),
) (int64, error) {
	var lastErr error
	for _, url := range asset.urls {
		size, err := downloadSingleFile(ctx, client, url, dst, onChunk)
		if err == nil {
			return size, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
	}
	return 0, fmt.Errorf("stt: 下载 %s 失败: %w", asset.label, lastErr)
}

func downloadSingleFile(
	ctx context.Context,
	client *http.Client,
	url string,
	dst string,
	onChunk func(done, total int64),
) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", downloadUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d (%s)", resp.StatusCode, url)
	}

	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()

	buf := make([]byte, downloadCopyBufBytes)
	var written int64
	total := resp.ContentLength
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return 0, werr
			}
			written += int64(n)
			if onChunk != nil {
				onChunk(written, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return 0, rerr
		}
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	if written == 0 {
		return 0, fmt.Errorf("下载内容为空 (%s)", url)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return 0, err
	}
	cleanup = false
	return written, nil
}
