//go:build !headless

package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/desktop/stt"
)

// 这个文件测的是常驻语音监听（voice_listen.go）的判定：开口就按住、说完是杂音就松开、
// 听到「停」就定住、是指令就纠正/交给电脑模式会话，以及停监听能真的释放麦克风。
//
// 真麦克风、真 VAD、真识别只能手测（进入电脑模式直接说话），所以这里换掉 io 那一层：
// VAD 用一个能编的假的，识别结果用一句话给出。判定本身走的还是生产代码
// （voiceListenTick / handleVoiceListenSegment / start/stopVoiceListen）。

// fakeVAD 是一个可以编 speaking / segments 的假 VAD。
type fakeVAD struct {
	speaking bool
	segments [][]float32
	closed   bool
}

func (f *fakeVAD) Accept([]int16) {}
func (f *fakeVAD) IsSpeech() bool { return f.speaking }
func (f *fakeVAD) Close()         { f.closed = true }
func (f *fakeVAD) PopSegment() []float32 {
	if len(f.segments) == 0 {
		return nil
	}
	s := f.segments[0]
	f.segments = f.segments[1:]
	return s
}

// fakeListenIO 记下常驻监听对外做的每个动作，也能编一句识别结果。
type fakeListenIO struct {
	mu          sync.Mutex
	paused      int
	resumed     int
	confirmed   int
	confirmWhy  string
	corrected   []string
	submitted   []string
	submitRes   string
	pauseResult bool
	// turnRunning 是 io.turnRunning 的答案：有正在跑的一轮吗（纠正有人接吗、要不要按住）。
	turnRunning bool
	// pausedByPause / pauseWhy / pauseOk：没有在跑的一轮时听到「停」走 io.pause 的记录。
	pausedByPause int
	pauseWhy      string
	pauseOk       bool
	text          string
	stopCalls     int
	drainDead     bool
}

func (f *fakeListenIO) io() voiceListenIO {
	return voiceListenIO{
		available:    func() bool { return true },
		ensureModels: func(func(stt.DownloadProgress)) bool { return true },
		start:        func() error { return nil },
		stop: func() ([]int16, int, error) {
			f.mu.Lock()
			f.stopCalls++
			f.mu.Unlock()
			return nil, 16000, nil
		},
		drain: func() ([]int16, bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.drainDead {
				return nil, false
			}
			return nil, true
		},
		openVAD: func() (voiceVAD, error) { return &fakeVAD{}, nil },
		transcribe: func([]float32) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.text, nil
		},
		pauseForVoice: func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.paused++
			return f.pauseResult
		},
		resumeVoice: func() {
			f.mu.Lock()
			f.resumed++
			f.mu.Unlock()
		},
		confirmVoice: func(reason string) {
			f.mu.Lock()
			f.confirmed++
			f.confirmWhy = reason
			f.mu.Unlock()
		},
		correct: func(text string) {
			f.mu.Lock()
			f.corrected = append(f.corrected, text)
			f.mu.Unlock()
		},
		submit: func(text string) string {
			f.mu.Lock()
			f.submitted = append(f.submitted, text)
			res := f.submitRes
			f.mu.Unlock()
			return res
		},
		turnRunning: func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.turnRunning
		},
		pause: func(reason string) bool {
			f.mu.Lock()
			f.pausedByPause++
			f.pauseWhy = reason
			ok := f.pauseOk
			f.mu.Unlock()
			return ok
		},
	}
}

// listenTestApp 造一个 gen 已经对齐、状态是「一直在听」的 app，好直接调 tick。
func listenTestApp() *desktopApp {
	d := newTestApp()
	d.voiceListen.gen = 1
	d.voiceListen.state = voiceListenListening
	return d
}

// speakAndFinish 让假 VAD 先开口（一拍），再把一句话吐出来（下一拍）。
func speakAndFinish(t *testing.T, d *desktopApp, f *fakeListenIO, transcript string) voiceListenSession {
	t.Helper()
	f.mu.Lock()
	f.text = transcript
	f.mu.Unlock()
	io := f.io()
	vad := &fakeVAD{speaking: true}
	var sess voiceListenSession
	if !d.voiceListenTick(1, io, vad, &sess) {
		t.Fatal("开口那一拍，tick 报采集断了")
	}
	vad.speaking = false
	vad.segments = [][]float32{{0.1, 0.2, 0.3}}
	if !d.voiceListenTick(1, io, vad, &sess) {
		t.Fatal("说完那一拍，tick 报采集断了")
	}
	return sess
}

// TestVoiceListenHoldsThenCorrects：一开口先按住（不等识别完）；说完是指令就纠正它。
func TestVoiceListenHoldsThenCorrects(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{pauseResult: true, turnRunning: true}
	f.text = "点左边那个"
	io := f.io()
	vad := &fakeVAD{speaking: true}
	var sess voiceListenSession

	if !d.voiceListenTick(1, io, vad, &sess) {
		t.Fatal("tick 报采集断了")
	}
	if f.paused != 1 {
		t.Fatalf("开口时 pauseForVoice 调用 = %d, want 1", f.paused)
	}
	if st, _ := d.voiceListenInfo(); st != string(voiceListenSpeaking) {
		t.Errorf("开口后监听状态 = %q, want %q", st, voiceListenSpeaking)
	}
	if !sess.held {
		t.Fatal("这次按住应当记为语音按的")
	}

	vad.speaking = false
	vad.segments = [][]float32{{0.1, 0.2}}
	if !d.voiceListenTick(1, io, vad, &sess) {
		t.Fatal("tick 报采集断了")
	}
	if len(f.corrected) != 1 || f.corrected[0] != "点左边那个" {
		t.Errorf("corrected = %v, want [点左边那个]", f.corrected)
	}
	if len(f.submitted) != 0 {
		t.Errorf("纠正不该再走 submit：%v", f.submitted)
	}
	if sess.held {
		t.Error("纠正之后不该还按着")
	}
	if st, _ := d.voiceListenInfo(); st != string(voiceListenListening) {
		t.Errorf("说完后监听状态 = %q, want %q", st, voiceListenListening)
	}
}

// TestVoiceListenHeldThenTurnFinishedStartsNewTurn：开口时那一轮还在跑（所以按住了），但说完之前
// 它结束了——没有在跑的一轮去接纠正，这时先松开按住、把这句话当普通消息发出去（开新一轮）。
func TestVoiceListenHeldThenTurnFinishedStartsNewTurn(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{pauseResult: true, turnRunning: true, submitRes: "sent"}
	f.text = "另一个在播放的视频给暂停"
	io := f.io()
	vad := &fakeVAD{speaking: true}
	var sess voiceListenSession
	d.voiceListenTick(1, io, vad, &sess)
	if f.paused != 1 || !sess.held {
		t.Fatalf("有一轮在跑时开口应该按住：paused=%d held=%v", f.paused, sess.held)
	}
	// 说完之前那一轮结束了。
	f.mu.Lock()
	f.turnRunning = false
	f.mu.Unlock()
	vad.speaking = false
	vad.segments = [][]float32{{0.1, 0.2}}
	d.voiceListenTick(1, io, vad, &sess)
	if f.resumed != 1 {
		t.Errorf("没有在跑的一轮时要先松开按住：resumed = %d, want 1", f.resumed)
	}
	if len(f.corrected) != 0 {
		t.Errorf("没有在跑的一轮不该走纠正：%v", f.corrected)
	}
	if len(f.submitted) != 1 || f.submitted[0] != "另一个在播放的视频给暂停" {
		t.Errorf("submitted = %v, want [另一个在播放的视频给暂停]", f.submitted)
	}
	if sess.held {
		t.Error("松开后不该还记着语音按住")
	}
}

// TestVoiceListenDoesNotHoldWithoutRunningTurn：没有在跑的一轮（操作刚结束、只剩浮条余辉）时一开口，
// 根本不去按住——没有 WaitWhilePaused 会来等它，按了只会留个假暂停；这句话直接当普通消息发出去。
func TestVoiceListenDoesNotHoldWithoutRunningTurn(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{pauseResult: true, turnRunning: false, submitRes: "sent"}
	sess := speakAndFinish(t, d, f, "另一个在播放的视频给暂停")
	if f.paused != 0 {
		t.Errorf("没有在跑的一轮不该去按住：paused = %d, want 0", f.paused)
	}
	if f.pausedByPause != 0 || f.resumed != 0 {
		t.Errorf("不应有暂停/松开：pausedByPause=%d resumed=%d", f.pausedByPause, f.resumed)
	}
	if len(f.corrected) != 0 {
		t.Errorf("不该走纠正：%v", f.corrected)
	}
	if len(f.submitted) != 1 || f.submitted[0] != "另一个在播放的视频给暂停" {
		t.Errorf("submitted = %v, want [另一个在播放的视频给暂停]", f.submitted)
	}
	if sess.held {
		t.Error("没按住时不该记着语音按住")
	}
}

// TestVoiceListenStopWordWithoutRunningTurn：没有在跑的一轮时听到「停」——不能当成一条新消息
// 发给模型；电脑还停在余辉里就顺手按住（有真暂停才提示「已暂停」）。
func TestVoiceListenStopWordWithoutRunningTurn(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{turnRunning: false, pauseOk: true}
	sess := speakAndFinish(t, d, f, "停")
	if f.pausedByPause != 1 {
		t.Errorf("应在余辉里按住一次：pausedByPause = %d, want 1", f.pausedByPause)
	}
	if len(f.submitted) != 0 || len(f.corrected) != 0 || f.confirmed != 0 {
		t.Errorf("不该提交/纠正/确认语音暂停：submitted=%v corrected=%v confirmed=%d", f.submitted, f.corrected, f.confirmed)
	}
	if sess.held {
		t.Error("没按住过就不该记着语音按住")
	}
}

// TestVoiceListenNoiseReleasesTheHold：空话/单字语气词当作没说话：松开按住，也不发给模型。
func TestVoiceListenNoiseReleasesTheHold(t *testing.T) {
	for _, transcript := range []string{"", "   ", "嗯", "啊。"} {
		d := listenTestApp()
		f := &fakeListenIO{pauseResult: true, turnRunning: true}
		sess := speakAndFinish(t, d, f, transcript)
		if f.resumed != 1 {
			t.Errorf("%q: resumeVoice 调用 = %d, want 1", transcript, f.resumed)
		}
		if len(f.corrected) != 0 || len(f.submitted) != 0 {
			t.Errorf("%q: 不应纠正/提交：corrected=%v submitted=%v", transcript, f.corrected, f.submitted)
		}
		if sess.held {
			t.Errorf("%q: 松开后不该还按着", transcript)
		}
		if st, _ := d.voiceListenInfo(); st != string(voiceListenListening) {
			t.Errorf("%q: 状态 = %q, want %q", transcript, st, voiceListenListening)
		}
	}
}

// TestVoiceListenStopWordKeepsPause：「停 / 别动 / 等一下」把按住定住成普通暂停，不交给模型。
func TestVoiceListenStopWordKeepsPause(t *testing.T) {
	for _, transcript := range []string{"停", "停。", "等一下！", "别动了"} {
		d := listenTestApp()
		f := &fakeListenIO{pauseResult: true, turnRunning: true}
		sess := speakAndFinish(t, d, f, transcript)
		if f.confirmed != 1 {
			t.Errorf("%q: confirmVoice 调用 = %d, want 1", transcript, f.confirmed)
		}
		if !strings.Contains(f.confirmWhy, "停") && !strings.Contains(f.confirmWhy, "动") && !strings.Contains(f.confirmWhy, "等") {
			t.Errorf("%q: 暂停原因 = %q，应当说明听到了什么", transcript, f.confirmWhy)
		}
		if f.resumed != 0 {
			t.Errorf("%q: 「停」不该被松开（resumed=%d）", transcript, f.resumed)
		}
		if len(f.corrected) != 0 || len(f.submitted) != 0 {
			t.Errorf("%q: 不应纠正/提交：corrected=%v submitted=%v", transcript, f.corrected, f.submitted)
		}
		if sess.held {
			t.Errorf("%q: 定住后不该还记着语音按住", transcript)
		}
	}
}

// TestVoiceListenUnsolicitedCommandGoesToSubmit：没按住（比如它根本没在操作）时，一句话照常
// 交给电脑模式会话（新开一轮 / 插话排队）。
func TestVoiceListenUnsolicitedCommandGoesToSubmit(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{pauseResult: false, turnRunning: true, submitRes: "queued"}
	sess := speakAndFinish(t, d, f, "打开浏览器")
	if f.paused != 1 {
		t.Errorf("开口时仍应问一下能不能按住：paused = %d", f.paused)
	}
	if len(f.corrected) != 0 {
		t.Errorf("没按住不该走 correct：%v", f.corrected)
	}
	if len(f.submitted) != 1 || f.submitted[0] != "打开浏览器" {
		t.Errorf("submitted = %v, want [打开浏览器]", f.submitted)
	}
	if sess.held {
		t.Error("pauseForVoice 返回 false 时不该记成语音按住")
	}
}

// TestVoiceListenSilenceGraceReleasesWhenNoSegment：人声结束但 VAD 始终没吐句子时，不能一直
// 按着不放：过了宽限期自动松开。
func TestVoiceListenSilenceGraceReleasesWhenNoSegment(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{pauseResult: true, turnRunning: true}
	io := f.io()
	vad := &fakeVAD{speaking: true}
	var sess voiceListenSession

	d.voiceListenTick(1, io, vad, &sess)
	vad.speaking = false
	d.voiceListenTick(1, io, vad, &sess)
	if f.resumed != 0 {
		t.Fatalf("刚结束说话的宽限期内不该立刻松开（resumed=%d）", f.resumed)
	}
	// 把「开始安静」的时刻拨到宽限期之前。
	sess.silentSince = time.Now().Add(-voiceListenSilenceGrace - 100*time.Millisecond)
	d.voiceListenTick(1, io, vad, &sess)
	if f.resumed != 1 {
		t.Errorf("过了宽限期自动松开：resumed = %d, want 1", f.resumed)
	}
	if sess.held {
		t.Error("松开后 held 应为 false")
	}
}

// TestVoiceListenDiedCaptureReleasesMic：采集断了（设备被拔走）要如实收尾，不应该继续空转。
func TestVoiceListenDiedCaptureReleasesMic(t *testing.T) {
	d := listenTestApp()
	f := &fakeListenIO{pauseResult: true, drainDead: true}
	if d.voiceListenTick(1, f.io(), &fakeVAD{}, &voiceListenSession{}) {
		t.Fatal("采集断了 tick 应该返回 false")
	}
}

// TestVoiceListenStartStopAndMute：进入电脑模式自动开、停监听会真的释放麦克风、静音后不再自己开、
// 再点一次又开起来。
func TestVoiceListenStartStopAndMute(t *testing.T) {
	d := newTestApp()
	f := &fakeListenIO{pauseResult: true}
	io := f.io()
	d.voiceListen.io = &io

	waitState := func(want voiceListenState) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if st, _ := d.voiceListenInfo(); st == string(want) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		st, _ := d.voiceListenInfo()
		t.Fatalf("等监听状态 %q 超时，当前 %q", want, st)
	}

	d.enableVoiceListenForComputerMode()
	waitState(voiceListenListening)

	d.toggleVoiceListen()
	if st, muted := d.voiceListenInfo(); st != string(voiceListenOff) || !muted {
		t.Fatalf("点关闭后 = %q muted=%v, want off/true", st, muted)
	}
	if f.stopCalls == 0 {
		t.Error("停监听后没有释放麦克风（StopRecording 没被调用）")
	}

	// 静音着再进一次电脑模式（复位静音是 enter 的动作；这里直接调 start 不该开）
	d.startVoiceListen()
	time.Sleep(50 * time.Millisecond)
	if st, _ := d.voiceListenInfo(); st != string(voiceListenOff) {
		t.Errorf("静音着 startVoiceListen 不该开起来，当前 %q", st)
	}

	d.toggleVoiceListen() // 再点一次：取消静音并开始
	waitState(voiceListenListening)

	d.disableVoiceListen()
	if st, muted := d.voiceListenInfo(); st != string(voiceListenOff) || muted {
		t.Errorf("退出电脑模式后 = %q muted=%v, want off/false", st, muted)
	}
}

// TestVoiceListenCorrectionSurvivesTurnEnd：模型正在输出最后一句（不再调电脑工具）时落下的纠正，
// 这一轮正常结束（endTurn "complete"）时必须被带走并自动开下一轮，而不是留在 ctl.correction 里
// 被下一条用户消息的 ClearPendingStop 清掉；且其它会话结束或本轮被中断时不能误抢/误发。
func TestVoiceListenCorrectionSurvivesTurnEnd(t *testing.T) {
	d := newTestApp()
	d.enterComputerMode("s1")
	t.Cleanup(func() {
		d.stopSimulatedTurn()
		computer.EndOperation()
		d.exitComputerMode()
	})

	if !computer.BeginOperation(computer.Window{ID: 1, App: "Notes"}, false) {
		t.Fatal("BeginOperation returned false")
	}
	computer.EndOperation() // 最后一步操作已结束，进入余辉（模型正输出最后一句）
	computer.Correct("把这个视频暂停")
	if !computer.PendingCorrection() {
		t.Fatal("setup: 纠正应当挂起")
	}

	// 其它会话正常结束，绝不能抢走电脑模式会话的纠正。
	d.endTurn("other", "complete")
	if !computer.PendingCorrection() {
		t.Fatal("其它会话 endTurn 不该抢走电脑模式会话的纠正")
	}

	// 本会话被手动中断时，不该自动接着发新回合。
	d.endTurn("s1", "interrupted")
	if !computer.PendingCorrection() {
		t.Fatal("interrupted endTurn 不该消费纠正")
	}

	// 本会话正常结束：带走没被取走的纠正并自动开新一轮（无配置时走模拟回合）。
	d.endTurn("s1", "complete")
	if computer.PendingCorrection() {
		t.Error("complete endTurn 应当把未消费的纠正带走")
	}
	deadline := time.Now().Add(2 * time.Second)
	started := false
	for time.Now().Before(deadline) {
		d.mu.Lock()
		started = d.simCh != nil
		d.mu.Unlock()
		if started {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !started {
		t.Error("endTurn 带走纠正后应当自动开启新一轮")
	}
}
