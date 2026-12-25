//go:build !headless

package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/desktop/stt"
)

// 电脑模式里的常驻语音监听：不用按键，一直听着；你一开口先把电脑操作按住，说完再决定
// 是插话纠正、是「停」，还是没听清就松开。
//
// 它和「按一下麦克风说一句」（voice.go）是两套东西：
//   - voice.go 是一次性的录音（点一下开始、再点一下结束），节奏由用户按；
//   - 这里由本地的 Silero VAD 自己切句（stt.OpenVAD），一段就是一句，说完自动交出去。
//
// 两者共用同一个麦克风采集会话（desktop/stt 只有一条）：单次录音开始前会 suspendVoiceListen
// 把监听停掉，单次录音收尾后再恢复。

// 四个状态：浮条上画的（voice:listen 事件 + ComputerBarStateVO 的 voiceListen 字段）。
type voiceListenState string

const (
	// voiceListenOff：没在监听（不在电脑模式、被用户关了、或起不来）。
	voiceListenOff voiceListenState = "off"
	// voiceListenStarting：正在起 VAD / 等麦克风就绪（首次可能要等授权或模型下载）。
	voiceListenStarting voiceListenState = "starting"
	// voiceListenListening：一直在听，等你开口。
	voiceListenListening voiceListenState = "listening"
	// voiceListenSpeaking：听到你在说话（电脑操作已被按住）。
	voiceListenSpeaking voiceListenState = "speaking"
)

// voiceListenEvent 把状态推给浮条页与主窗口。
const voiceListenEvent = "voice:listen"

// voiceListenTick 是轮询采集缓冲、喂给 VAD 的间隔。80ms 比 VAD 一帧（32ms）长、比人感觉到的
// 「开口就停」上限短，也不会把 CPU 占满。
const voiceListenTick = 80 * time.Millisecond

// voiceListenStopWait 是停监听时等它退出（释放麦克风）的上限。正常情况下下一拍就退；
// 这个上限只是为了不让一次卡住的采集把整个切换冻住。
const voiceListenStopWait = 4 * time.Second

// voiceListenSilenceGrace 是「VAD 说人声没了」之后等句子落地的宽限：Silero 要静音满
// MinSilenceDuration（0.3s）才把句子推出来，在那之前别急着松开按住；超过这个时长还没
// 句子，才当作没听出内容松开。
const voiceListenSilenceGrace = 1500 * time.Millisecond

// voiceVAD 是本机 Silero VAD 实例需要的那几个动作（*stt.VAD 满足它）；接口是为了单测能换一个假的。
type voiceVAD interface {
	Accept(samples []int16)
	IsSpeech() bool
	PopSegment() []float32
	Close()
}

// voiceListenIO 是常驻监听碰到的全部外部动作。默认走真的 stt / computer；
// 单测换掉这一组就能在没有麦克风的机器上验它整个判定过程。
type voiceListenIO struct {
	available     func() bool
	ensureModels  func(func(stt.DownloadProgress)) bool
	start         func() error
	stop          func() ([]int16, int, error)
	drain         func() ([]int16, bool)
	openVAD       func() (voiceVAD, error)
	transcribe    func([]float32) (string, error)
	pauseForVoice func() bool
	resumeVoice   func()
	confirmVoice  func(reason string)
	correct       func(text string)
	submit        func(text string) string
	// pause 是「没有在跑的一轮时听到的停」：电脑操作还停在余辉里就把它按住，返回有没有真的停住。
	pause func(reason string) bool
	// turnRunning 回答电脑模式那个会话的一轮是不是真的在跑——纠正（Correct）只有跑着的一轮
	// 才会有人接（停在 WaitWhilePaused 的工具调用）；已经结束、只剩余辉时纠正进去的话没人读。
	// 按住（PauseForVoice）也只在有在跑的一轮时才做。
	turnRunning func() bool
}

// voiceListen 是这台机器上常驻监听的状态。自己的锁：它的循环 goroutine 一直跑着，
// 绝不能和 app 级那把锁互相等。
type voiceListen struct {
	mu     sync.Mutex
	state  voiceListenState
	muted  bool // 用户在这次电脑模式里按了关闭
	active bool // 一次监听会话正在跑（含 starting）
	// gen 是这一场监听的代次：每次 start/stop 都 +1，旧 goroutine 看到代次变了就不再改状态。
	gen  uint64
	stop chan struct{}
	done chan struct{}
	// io 只有单测会换；写入在任何监听开始之前，所以读取不必进锁。
	io *voiceListenIO
}

// voiceListenSession 是一次监听循环里跨拍子的几个事实。
type voiceListenSession struct {
	speaking    bool
	held        bool // 这次「按住」是语音按的（PauseForVoice 返回 true）
	silentSince time.Time
}

// defaultVoiceListenIO 是这台机器上真的那组动作。
func (d *desktopApp) defaultVoiceListenIO() voiceListenIO {
	return voiceListenIO{
		available:     stt.Available,
		ensureModels:  stt.EnsureModelsAsync,
		start:         stt.StartRecording,
		stop:          stt.StopRecording,
		drain:         stt.DrainRecording,
		openVAD:       func() (voiceVAD, error) { return stt.OpenVAD() },
		transcribe:    stt.TranscribeSpeech,
		pauseForVoice: computer.PauseForVoice,
		resumeVoice:   computer.ResumeVoicePause,
		confirmVoice:  computer.ConfirmVoicePause,
		correct:       computer.Correct,
		submit:        d.submitComputerBarMessage,
		pause: func(reason string) bool {
			computer.Pause(reason)
			return computer.CurrentState().Paused
		},
		turnRunning: d.computerBarSessionRunning,
	}
}

func (d *desktopApp) voiceListenIO() voiceListenIO {
	if d.voiceListen.io != nil {
		return *d.voiceListen.io
	}
	return d.defaultVoiceListenIO()
}

// voiceListeningAllowed：只有真的有窗口的进程才开麦。单测的 app 没有窗口（d.app 为 nil），
// 让 enterComputerMode 去碰真麦克风/真模型文件是不行的——除非测试自己换了一份 io。
func (d *desktopApp) voiceListeningAllowed() bool {
	if d.voiceListen.io != nil {
		return true
	}
	return d.hasUI()
}

// voiceListenInfo 读给浮条画的那份状态（off/starting/listening/speaking + 是否静音）。
func (d *desktopApp) voiceListenInfo() (string, bool) {
	d.voiceListen.mu.Lock()
	defer d.voiceListen.mu.Unlock()
	st := d.voiceListen.state
	if st == "" {
		st = voiceListenOff
	}
	return string(st), d.voiceListen.muted
}

// startVoiceListen 开始常驻监听（进入电脑模式、取消静音、模型下载完时调用）。
// 被静音着、已经在跑、或者这台机器/这份构建没有麦克风采集时什么都不做。
func (d *desktopApp) startVoiceListen() {
	if !d.voiceListeningAllowed() {
		return
	}
	if demoEnabled() {
		// 冒烟/演示模式绝不碰麦克风、也不下模型：和单次录音那条 TACHI_DEMO_VOICE_TEXT 同一个理由。
		return
	}
	io := d.voiceListenIO()
	if io.available != nil && !io.available() {
		return
	}
	d.voiceListen.mu.Lock()
	if d.voiceListen.muted || d.voiceListen.active {
		d.voiceListen.mu.Unlock()
		return
	}
	d.voiceListen.mu.Unlock()

	// 模型没就位就先下模型、不占麦克风；下载完成（onVoiceModelProgress）会再走一遍这里。
	if io.ensureModels != nil && !io.ensureModels(d.onVoiceModelProgress) {
		d.voiceListen.mu.Lock()
		gen := d.voiceListen.gen
		d.voiceListen.mu.Unlock()
		d.setVoiceListenStateFor(gen, voiceListenOff)
		return
	}

	d.voiceListen.mu.Lock()
	if d.voiceListen.muted || d.voiceListen.active {
		d.voiceListen.mu.Unlock()
		return
	}
	d.voiceListen.active = true
	d.voiceListen.gen++
	gen := d.voiceListen.gen
	stop := make(chan struct{})
	done := make(chan struct{})
	d.voiceListen.stop = stop
	d.voiceListen.done = done
	d.voiceListen.mu.Unlock()

	d.setVoiceListenStateFor(gen, voiceListenStarting)
	go d.runVoiceListen(gen, stop, done, io)
}

// runVoiceListen 是常驻监听的循环：起 VAD → 开麦 → 每拍取新样本喂 VAD → 切出一句就交出去。
func (d *desktopApp) runVoiceListen(gen uint64, stop <-chan struct{}, done chan<- struct{}, io voiceListenIO) {
	defer close(done)

	vad, err := io.openVAD()
	if err != nil {
		d.voiceListenFailed(gen, err)
		return
	}
	defer vad.Close()

	if err := io.start(); err != nil {
		d.voiceListenFailed(gen, err)
		return
	}
	// 起麦期间被停掉了（退出电脑模式 / 单次录音抢先）：先把麦克风还回去再走。
	select {
	case <-stop:
		_, _, _ = io.stop()
		return
	default:
	}
	d.setVoiceListenStateFor(gen, voiceListenListening)

	ticker := time.NewTicker(voiceListenTick)
	defer ticker.Stop()
	var sess voiceListenSession
	for {
		select {
		case <-stop:
			_, _, _ = io.stop()
			return
		case <-ticker.C:
			if !d.voiceListenTick(gen, io, vad, &sess) {
				_, _, _ = io.stop()
				d.voiceListenFailed(gen, errors.New("麦克风采集断了"))
				return
			}
		}
	}
}

// voiceListenTick 跑一拍：喂音频、看 VAD 有没有开口、取切好的句子。
// 返回 false 表示采集已经没了（设备拔掉/被别的程序抢走）。
func (d *desktopApp) voiceListenTick(gen uint64, io voiceListenIO, vad voiceVAD, sess *voiceListenSession) bool {
	samples, alive := io.drain()
	if !alive {
		return false
	}
	if len(samples) > 0 {
		vad.Accept(samples)
	}

	nowSpeaking := vad.IsSpeech()
	if nowSpeaking && !sess.speaking {
		// 一开口先把电脑操作按住——不等整句识别完。但只有**真的有一轮在跑**时才按：操作刚结束、
		// 只剩浮条余辉的那几秒里按住没有意义（没有 WaitWhilePaused 会来等它），只会留下一个
		// 假暂停，把后面的话吞成没人读的「纠正」。
		sess.speaking = true
		sess.silentSince = time.Time{}
		if io.turnRunning == nil || io.turnRunning() {
			sess.held = io.pauseForVoice()
		} else {
			sess.held = false
		}
		d.setVoiceListenStateFor(gen, voiceListenSpeaking)
	}
	if !nowSpeaking && sess.speaking {
		sess.speaking = false
		sess.silentSince = time.Now()
	}

	for {
		seg := vad.PopSegment()
		if seg == nil {
			break
		}
		sess.silentSince = time.Time{}
		d.handleVoiceListenSegment(io, seg, sess)
	}

	// 人声结束了、宽限期过了还没等到句子：当作没听清，松开按住。
	if !sess.speaking && sess.held && !sess.silentSince.IsZero() &&
		time.Since(sess.silentSince) > voiceListenSilenceGrace {
		io.resumeVoice()
		sess.held = false
	}

	// 说完并按住了结（或根本没按住）之后回到「一直在听」；还按着时先不回去。
	if !sess.speaking && !sess.held {
		d.setVoiceListenStateFor(gen, voiceListenListening)
	}
	return true
}

// handleVoiceListenSegment 处理 VAD 切出来的一句话：认字，然后决定是纠正 / 「停」/ 放开。
func (d *desktopApp) handleVoiceListenSegment(io voiceListenIO, seg []float32, sess *voiceListenSession) {
	text, err := io.transcribe(seg)
	if err != nil {
		badgeLog().Warn(context.Background(), "desktop voice listen: 识别失败", "err", err)
		d.releaseVoiceHold(io, sess)
		return
	}
	norm := normalizeVoiceCommand(text)
	if norm == "" {
		d.releaseVoiceHold(io, sess)
		return
	}
	if isVoiceStopCommand(norm) {
		if sess.held {
			io.confirmVoice("听到你说「" + strings.TrimSpace(text) + "」，已暂停")
			sess.held = false
			d.voiceNotice("已暂停")
			return
		}
		// 没有按住它：真有一轮在跑（比如已经在暂停/接管里）就照常当一句话交给会话；
		// 没有在跑的一轮就没什么可停的。
		if io.turnRunning != nil && io.turnRunning() {
			if msg := voiceSubmitNotice(io.submit(strings.TrimSpace(text)), strings.TrimSpace(text)); msg != "" {
				d.voiceNotice(msg)
			}
			return
		}
		// 电脑操作还停在余辉里就顺手按住（防止它接着做），腾空了就什么都不做——
		// 决不要把「停」当成一条新消息发给模型。
		if io.pause != nil && io.pause("听到你说「"+strings.TrimSpace(text)+"」，已暂停") {
			d.voiceNotice("已暂停")
		}
		return
	}
	if len([]rune(norm)) <= 1 {
		// 单个字（嗯/啊/哦）多半是语气词，或者根本没认出来。
		d.releaseVoiceHold(io, sess)
		return
	}
	if sess.held {
		if io.turnRunning == nil || io.turnRunning() {
			io.correct(strings.TrimSpace(text))
			sess.held = false
			d.voiceNotice("已插话：" + strings.TrimSpace(text))
			return
		}
		// 已经没有在跑的一轮（电脑操作做完了、只剩 8 秒余辉）：纠正没人会读，塞进 ctl.correction
		// 只会被下一条用户消息的 ClearPendingStop 清掉。先松开刚才的按住，再当普通一句话交给
		// 电脑模式会话（空闲 → 开新一轮）。
		io.resumeVoice()
		sess.held = false
	}
	if msg := voiceSubmitNotice(io.submit(strings.TrimSpace(text)), strings.TrimSpace(text)); msg != "" {
		d.voiceNotice(msg)
	}
}

// releaseVoiceHold 松开语音按住的暂停（如果这次按住是语音按的）。
func (d *desktopApp) releaseVoiceHold(io voiceListenIO, sess *voiceListenSession) {
	if !sess.held {
		return
	}
	io.resumeVoice()
	sess.held = false
}

// voiceListenFailed 把一场起不来的监听如实收尾：状态回 off，说一句为什么。
func (d *desktopApp) voiceListenFailed(gen uint64, err error) {
	d.voiceListen.mu.Lock()
	if d.voiceListen.gen != gen {
		d.voiceListen.mu.Unlock()
		return
	}
	d.voiceListen.active = false
	d.voiceListen.stop = nil
	d.voiceListen.done = nil
	d.voiceListen.mu.Unlock()

	d.setVoiceListenStateFor(gen, voiceListenOff)
	if errors.Is(err, stt.ErrModelsDownloading) {
		d.voiceNotice("正在后台下载本地语音模型，下载完成后会自动开始监听")
		return
	}
	badgeLog().Warn(context.Background(), "desktop voice listen: 起不来", "err", err)
	d.voiceNotice("语音监听没开起来：" + voiceStartError(err).Error())
}

// stopVoiceListen 停掉常驻监听并记下静音状态（mute=true 是用户点了关闭）。
// 等它退出（释放麦克风）再返回，好让紧接着的单次录音能拿到采集会话。
func (d *desktopApp) stopVoiceListen(mute bool) {
	d.voiceListen.mu.Lock()
	wasMuted := d.voiceListen.muted
	d.voiceListen.muted = mute
	d.voiceListen.mu.Unlock()
	d.haltVoiceListen()
	if wasMuted != mute {
		d.emitVoiceListenSnapshot()
	}
}

// suspendVoiceListen 在「点一下麦克风说一句」开始前先把常驻监听停掉（不动静音标记）。
// 同一台机器只有一条麦克风采集会话：两边都开着会互相抢走对方的样本。
// 单次录音回到 idle 后由 maybeResumeVoiceListen 恢复。
func (d *desktopApp) suspendVoiceListen() {
	d.haltVoiceListen()
}

// haltVoiceListen 停掉正在跑的那场监听并等它释放麦克风。
func (d *desktopApp) haltVoiceListen() {
	d.voiceListen.mu.Lock()
	active := d.voiceListen.active
	d.voiceListen.active = false
	var stop, done chan struct{}
	if active {
		d.voiceListen.gen++
		stop, done = d.voiceListen.stop, d.voiceListen.done
		d.voiceListen.stop, d.voiceListen.done = nil, nil
	}
	gen := d.voiceListen.gen
	d.voiceListen.mu.Unlock()

	if stop != nil {
		close(stop)
	}
	d.setVoiceListenStateFor(gen, voiceListenOff)
	if done != nil {
		select {
		case <-done:
		case <-time.After(voiceListenStopWait):
		}
	}
}

// toggleVoiceListen 是浮条上那个「听」按钮：开着就关（记住静音），关着就开。
func (d *desktopApp) toggleVoiceListen() {
	d.voiceListen.mu.Lock()
	muted := d.voiceListen.muted
	d.voiceListen.mu.Unlock()
	if muted {
		d.voiceListen.mu.Lock()
		d.voiceListen.muted = false
		d.voiceListen.mu.Unlock()
		d.startVoiceListen()
	} else {
		d.stopVoiceListen(true)
	}
	d.emitVoiceListenSnapshot()
}

// maybeResumeVoiceListen：单次录音结束 / 模型下载完了之后，电脑模式还开着就把监听接回来。
func (d *desktopApp) maybeResumeVoiceListen() {
	if !d.computerModeActive() {
		return
	}
	d.startVoiceListen()
}

// enableVoiceListenForComputerMode 进入电脑模式：清掉上次的静音并开始监听。
func (d *desktopApp) enableVoiceListenForComputerMode() {
	d.voiceListen.mu.Lock()
	d.voiceListen.muted = false
	d.voiceListen.mu.Unlock()
	d.startVoiceListen()
}

// disableVoiceListen 退出电脑模式：停掉监听、静音标记复位（下次进电脑模式自动开）。
func (d *desktopApp) disableVoiceListen() {
	d.stopVoiceListen(false)
}

// computerModeActive 回答「现在是电脑模式吗」（进过 enterComputerMode 且没退出）。
func (d *desktopApp) computerModeActive() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.computerModeSession != ""
}

// setVoiceListenStateFor 推进状态并推给界面（同值不重推；代次变了就什么都不做）。
func (d *desktopApp) setVoiceListenStateFor(gen uint64, state voiceListenState) {
	d.voiceListen.mu.Lock()
	if d.voiceListen.gen != gen {
		d.voiceListen.mu.Unlock()
		return
	}
	if d.voiceListen.state == state {
		d.voiceListen.mu.Unlock()
		return
	}
	d.voiceListen.state = state
	d.voiceListen.mu.Unlock()
	d.emitVoiceListenSnapshot()
}

// emitVoiceListenSnapshot 把当前（状态 + 静音）推给界面。
func (d *desktopApp) emitVoiceListenSnapshot() {
	state, muted := d.voiceListenInfo()
	d.emitVoice(voiceListenEvent, map[string]any{"state": state, "muted": muted})
}

// voiceStopCommands 是「听到就保持暂停」的短话（已经去掉标点、转小写）。
var voiceStopCommands = map[string]bool{
	"停": true, "停下": true, "停止": true, "停下来": true, "停下吧": true, "先停": true, "先停下": true,
	"别动": true, "不要动": true, "不要动了": true, "别动了": true, "先别动": true, "先别动了": true,
	"等一下": true, "等下": true, "等等": true, "等一等": true, "先等等": true,
	"暂停": true, "暂停一下": true, "停一下": true,
	"stop": true, "wait": true, "pause": true, "hold on": true, "hang on": true, "cancel": true,
}

// normalizeVoiceCommand 把一句话规整成判断用的样子：小写、去首尾空白、去末尾标点。
func normalizeVoiceCommand(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	text = strings.TrimRight(text, "。！？!?.,，、…~～")
	return strings.TrimSpace(text)
}

// isVoiceStopCommand 判断这句话是不是「停 / 别动 / 等一下」。
func isVoiceStopCommand(norm string) bool {
	return voiceStopCommands[norm]
}

// voiceSubmitNotice 把 submitComputerBarMessage 的结果翻译成浮条/输入框上方那句话。
func voiceSubmitNotice(res, text string) string {
	switch res {
	case "queued":
		return "已排队，将在下一步插入：" + text
	case "steered":
		return "已插入：" + text
	case "corrected":
		return "已纠正：" + text
	case "sent":
		return "已发送：" + text
	default:
		return res
	}
}
