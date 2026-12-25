package stt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelManagerEnsureSyncMirrorFallbackAndAtomicWrite(t *testing.T) {
	var goodHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad":
			http.Error(w, "nope", http.StatusServiceUnavailable)
		case "/vad":
			goodHits.Add(1)
			_, _ = w.Write([]byte("fake-vad-bytes"))
		case "/tokens":
			goodHits.Add(1)
			_, _ = w.Write([]byte("fake-tokens"))
		case "/model":
			goodHits.Add(1)
			_, _ = w.Write([]byte("fake-sensevoice-model-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	mgr := &modelManager{
		customDir: dir,
		client:    srv.Client(),
		progress:  DownloadProgress{Phase: DownloadIdle},
		assets: []modelAsset{
			{
				relPath:     sileroVADRelPath,
				label:       "Silero VAD",
				approxBytes: 14,
				urls:        []string{srv.URL + "/bad", srv.URL + "/vad"},
			},
			{
				relPath:     senseVoiceTokenRelPath,
				label:       "Tokens",
				approxBytes: 11,
				urls:        []string{srv.URL + "/tokens"},
			},
			{
				relPath:     senseVoiceModelRelPath,
				label:       "SenseVoice",
				approxBytes: 27,
				urls:        []string{srv.URL + "/model"},
			},
		},
	}

	if mgr.ready() {
		t.Fatal("下载前不应 ready")
	}

	var events []DownloadProgress
	if err := mgr.ensureSync(context.Background(), func(p DownloadProgress) {
		events = append(events, p)
	}); err != nil {
		t.Fatalf("ensureSync 失败: %v", err)
	}
	if !mgr.ready() {
		t.Fatal("下载后应 ready")
	}
	if len(events) == 0 {
		t.Fatal("期望收到下载进度回调")
	}
	if goodHits.Load() != 3 {
		t.Errorf("命中次数 = %d, want 3", goodHits.Load())
	}

	// 验证 .part 临时文件没有残留
	for _, rel := range []string{sileroVADRelPath, senseVoiceTokenRelPath, senseVoiceModelRelPath} {
		if _, err := os.Stat(filepath.Join(dir, rel+".part")); !os.IsNotExist(err) {
			t.Errorf("残留临时文件: %s.part", rel)
		}
	}

	// 二次调用不应重复下载
	if err := mgr.ensureSync(context.Background(), nil); err != nil {
		t.Fatalf("二次 ensureSync 失败: %v", err)
	}
	if goodHits.Load() != 3 {
		t.Errorf("重复下载了文件，命中次数 = %d, want 3", goodHits.Load())
	}
}

func TestModelManagerEnsureAsyncSingleFlight(t *testing.T) {
	gate := make(chan struct{})
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		<-gate
		_, _ = w.Write([]byte("model-data"))
	}))
	defer srv.Close()

	mgr := &modelManager{
		customDir: t.TempDir(),
		client:    srv.Client(),
		progress:  DownloadProgress{Phase: DownloadIdle},
		assets: []modelAsset{
			{
				relPath:     sileroVADRelPath,
				label:       "Silero VAD",
				approxBytes: 10,
				urls:        []string{srv.URL + "/vad"},
			},
		},
	}

	doneCh1 := make(chan DownloadProgress, 8)
	doneCh2 := make(chan DownloadProgress, 8)

	if ready := mgr.ensureAsync(func(p DownloadProgress) { doneCh1 <- p }); ready {
		t.Fatal("首次调用应返回 ready=false")
	}
	if ready := mgr.ensureAsync(func(p DownloadProgress) { doneCh2 <- p }); ready {
		t.Fatal("下载中再次调用应返回 ready=false")
	}

	close(gate)

	waitReady := func(ch <-chan DownloadProgress) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case p := <-ch:
				if p.Phase == DownloadReady {
					return
				}
				if p.Phase == DownloadError {
					t.Fatalf("下载出错: %v", p.Err)
				}
			case <-deadline:
				t.Fatal("等待 DownloadReady 超时")
			}
		}
	}
	waitReady(doneCh1)
	waitReady(doneCh2)

	if reqCount.Load() != 1 {
		t.Errorf("单飞失效：实际发起了 %d 次请求, want 1", reqCount.Load())
	}

	// 已就绪后再次调用应直接返回 true，不再触发回调
	var mu sync.Mutex
	called := false
	if ready := mgr.ensureAsync(func(DownloadProgress) {
		mu.Lock()
		called = true
		mu.Unlock()
	}); !ready {
		t.Fatal("已就绪后应返回 ready=true")
	}
	mu.Lock()
	if called {
		t.Error("已就绪后不应再次触发进度回调")
	}
	mu.Unlock()
}
