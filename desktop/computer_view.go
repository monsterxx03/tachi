package main

// 虚拟桌面围观流：把虚拟显示器（computer.VirtualDisplay）的画面拍成 JPEG 帧，经本机
// loopback WebSocket 推给右侧面板。形态跟 browser_stream.go 一样（127.0.0.1 随机端口 +
// 每次启动随机 token，前端从 ComputerService.ViewStreamURL() 拿整条 URL），但只有单向的
// 帧：对电脑的操作走 agent 的工具，暂停/继续/停止走 ComputerService 的既有绑定。
//
// 生命周期按「观看者」：第一个 WS 连上时建虚拟屏 + 开采集，最后一个断开时停采集、收掉
// 虚拟屏（M3 会把「有窗口停在上面时别收」的规则加在这里）。采集自己停了（显示器没了 /
// 连续失败）就把看的人踢掉，下一次连接会重新起。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/monsterxx03/tachi/computer"
)

const (
	computerViewWriteTimeout = 5 * time.Second
	computerViewReadLimit    = 1 << 16

	computerViewProfileStandard = "standard"
	computerViewProfileHD       = "hd"
)

// 围观的两档采集参数：标清是默认（960×540@10，约 105KB/帧），高清给想看清细节的时候
// （1920×1080@15，约 360KB/帧）。面板顶栏一键切换，服务端按新档位重启采集。
var computerViewProfiles = map[string]computer.CaptureOptions{
	computerViewProfileStandard: {Width: 960, Height: 540, FPS: 10, Quality: 60},
	computerViewProfileHD:       {Width: 1920, Height: 1080, FPS: 15, Quality: 60},
}

// computerViewHost 是一个桌面进程唯一的围观流。
type computerViewHost struct {
	ln    net.Listener
	token string
	url   string
	srv   *http.Server

	mu      sync.Mutex
	conns   map[*computerViewConn]struct{}
	vd      *computer.VirtualDisplay
	capture *computer.DisplayCapture
	stop    chan struct{} // 停 pump goroutine；只在 capture 非 nil 时非 nil
	profile string        // 当前采集档位（computerViewProfiles 的键）

	// onViewersChange runs after the first viewer connects or the last one leaves (set by
	// computerViewStreamURL). The desktop uses it to let the floating bar yield to the panel.
	onViewersChange func()
}

// computerViewConn 是一条面板连接。frames 是「最新一帧」槽（1 缓冲，旧帧被新帧替换），
// 慢的客户端丢帧而不是积压。
type computerViewConn struct {
	ws       *websocket.Conn
	frames   chan []byte // 最新一帧 JPEG（1 缓冲、新换旧）
	texts    chan []byte // 偶尔的文本控制消息（profile / error），由 writerLoop 串行发出
	done     chan struct{}
	stopOnce sync.Once
}

func (c *computerViewConn) stop() {
	c.stopOnce.Do(func() {
		close(c.done)
		_ = c.ws.Close(websocket.StatusNormalClosure, "")
	})
}

func (c *computerViewConn) push(frame []byte) {
	select {
	case c.frames <- frame:
		return
	default:
	}
	select {
	case <-c.frames:
	default:
	}
	select {
	case c.frames <- frame:
	default:
	}
}

func (c *computerViewConn) pushText(data []byte) {
	select {
	case c.texts <- data:
		return
	default:
	}
	select {
	case <-c.texts:
	default:
	}
	select {
	case c.texts <- data:
	default:
	}
}

func newComputerViewHost() (*computerViewHost, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token, err := randomToken()
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	h := &computerViewHost{
		ln:      ln,
		token:   token,
		url:     "ws://" + ln.Addr().String() + "/ws?token=" + token,
		conns:   map[*computerViewConn]struct{}{},
		profile: computerViewProfileStandard,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", h.handleWS)
	h.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = h.srv.Serve(ln) }()
	return h, nil
}

// close 关掉服务、踢掉所有观看者、停采集、收掉虚拟屏（应用退出时调）。
func (h *computerViewHost) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	conns := h.takeConnsLocked()
	h.stopCaptureLocked()
	h.mu.Unlock()
	for _, c := range conns {
		c.stop()
	}
	_ = h.srv.Close()
}

func (h *computerViewHost) takeConnsLocked() []*computerViewConn {
	conns := make([]*computerViewConn, 0, len(h.conns))
	for c := range h.conns {
		conns = append(conns, c)
	}
	h.conns = map[*computerViewConn]struct{}{}
	return conns
}

// startCaptureLocked 在第一个观看者到来时建虚拟屏、开采集、起 pump。已有则无事发生。
// 手里那块虚拟屏如果已经不在了（睡眠唤醒 / 显示器重排把它收走），就丢掉重建。
func (h *computerViewHost) startCaptureLocked() error {
	if h.capture != nil {
		return nil
	}
	if !computer.VirtualDisplayAvailable() || !computer.DisplayCaptureAvailable() {
		return errors.New("虚拟桌面围观在这台 Mac 上不可用（需要 macOS 14 或更新，并允许屏幕录制）")
	}
	if h.vd != nil && !h.vd.Alive() {
		_ = h.vd.Close()
		h.vd = nil
	}
	if h.vd == nil {
		vd, err := computer.StartVirtualDisplay()
		if err != nil {
			return err
		}
		h.vd = vd
	}
	capture, err := computer.StartDisplayCapture(h.vd.ID(), h.captureOptionsLocked())
	if err != nil {
		_ = h.vd.Close()
		h.vd = nil
		return err
	}
	h.capture = capture
	h.stop = make(chan struct{})
	go h.pump(capture, h.stop)
	return nil
}

func (h *computerViewHost) captureOptionsLocked() computer.CaptureOptions {
	if o, ok := computerViewProfiles[h.profile]; ok {
		return o
	}
	return computerViewProfiles[computerViewProfileStandard]
}

// stopCaptureOnlyLocked 停掉当前采集，虚拟屏留着（换档位时用）。
func (h *computerViewHost) stopCaptureOnlyLocked() {
	if h.capture == nil {
		return
	}
	if h.stop != nil {
		close(h.stop)
		h.stop = nil
	}
	_ = h.capture.Close()
	h.capture = nil
}

func (h *computerViewHost) stopCaptureLocked() {
	h.stopCaptureOnlyLocked()
	if h.vd != nil {
		// 虚拟屏是共享的：AI 起的应用窗口可能还停在上面，只在没人采集且没窗口时才收。
		if computer.CloseVirtualDisplayIfIdle() {
			h.vd = nil
		}
	}
}

// pump 把采集到的帧发给每个观看者；采集自己停了（显示器没了 / 连续抓失败）就清掉它、
// 踢走观看者——下一次连接（或者下一档位）会重新建。
func (h *computerViewHost) pump(cap *computer.DisplayCapture, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case frame, ok := <-cap.Frames():
			if !ok {
				// 只有「采集自己停了」（h.capture 还是它）才清状态并踢人；主动换档位时
				// 旧 pump 只是退出——它的 h.capture 已经换成新采集，不能连累观看者。
				h.mu.Lock()
				var conns []*computerViewConn
				if h.capture == cap {
					h.capture = nil
					if h.stop != nil {
						close(h.stop)
						h.stop = nil
					}
					conns = h.takeConnsLocked()
				}
				h.mu.Unlock()
				for _, c := range conns {
					c.stop()
				}
				return
			}
			h.broadcast(frame)
		}
	}
}

func (h *computerViewHost) broadcast(frame []byte) {
	h.mu.Lock()
	conns := make([]*computerViewConn, 0, len(h.conns))
	for c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.push(frame)
	}
}

func (h *computerViewHost) attach(c *computerViewConn) error {
	h.mu.Lock()
	if err := h.startCaptureLocked(); err != nil {
		h.mu.Unlock()
		return err
	}
	wasEmpty := len(h.conns) == 0
	h.conns[c] = struct{}{}
	h.mu.Unlock()
	if wasEmpty {
		h.notifyViewers()
	}
	return nil
}

func (h *computerViewHost) detach(c *computerViewConn) {
	h.mu.Lock()
	delete(h.conns, c)
	empty := len(h.conns) == 0
	if empty {
		h.stopCaptureLocked()
	}
	h.mu.Unlock()
	if empty {
		h.notifyViewers()
	}
}

// hasViewers reports whether the side-panel viewer is connected (the panel is open).
func (h *computerViewHost) hasViewers() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.conns) > 0
}

func (h *computerViewHost) notifyViewers() {
	if h.onViewersChange != nil {
		h.onViewersChange()
	}
}

// setProfile 换采集档位（standard / hd）：正在采集就按新档位重启（虚拟屏不动）。
// 重启失败就把观看者踢掉，让他们重连时重新来过。
func (h *computerViewHost) setProfile(level string) error {
	if _, ok := computerViewProfiles[level]; !ok {
		return fmt.Errorf("unknown quality level %q (want standard or hd)", level)
	}
	h.mu.Lock()
	if h.profile == level {
		h.mu.Unlock()
		return nil
	}
	h.profile = level
	var restartErr error
	var dead []*computerViewConn
	if h.capture != nil {
		h.stopCaptureOnlyLocked()
		if restartErr = h.startCaptureLocked(); restartErr != nil {
			dead = h.takeConnsLocked()
		}
	}
	h.mu.Unlock()
	for _, c := range dead {
		c.stop()
	}
	return restartErr
}

// sendText 把一条 JSON 文本消息排进该连接的文本队列（由 writerLoop 串行发出——coder/websocket
// 同一时刻只允许一个写者）。
func (h *computerViewHost) sendText(c *computerViewConn, v any) {
	if data, err := json.Marshal(v); err == nil {
		c.pushText(data)
	}
}

func (h *computerViewHost) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("token") != h.token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// InsecureSkipVerify：Wails 页面在 macOS 上的 origin 是 wails://localhost（或 null），
	// 和 r.Host（127.0.0.1:<随机端口>）对不上，默认的 authenticateOrigin 会把握手 403 掉。
	// 同 browser_stream.go 的选择：token 每次启动随机、只听 127.0.0.1，Origin 校验在这里
	// 挡不住什么。
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	ws.SetReadLimit(computerViewReadLimit)

	c := &computerViewConn{ws: ws, frames: make(chan []byte, 1), texts: make(chan []byte, 4), done: make(chan struct{})}
	if err := h.attach(c); err != nil {
		if msg, jerr := json.Marshal(map[string]string{"type": "error", "message": err.Error()}); jerr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), computerViewWriteTimeout)
			_ = ws.Write(ctx, websocket.MessageText, msg)
			cancel()
		}
		_ = ws.Close(websocket.StatusInternalError, "computer view unavailable")
		return
	}
	defer h.detach(c)

	// 告诉面板当前档位（重连之后它好把按钮画对）。
	h.mu.Lock()
	profile := h.profile
	h.mu.Unlock()
	h.sendText(c, map[string]string{"type": "profile", "level": profile})

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		h.writeLoop(c)
	}()
	h.readLoop(c)
	<-writerDone
}

// readLoop 等客户端断开，顺带接收一条控制消息：{"type":"quality","level":"standard"|"hd"}。
// 画面是单向下发的，客户端除了换档位没有别的话要说。
func (h *computerViewHost) readLoop(c *computerViewConn) {
	for {
		typ, data, err := c.ws.Read(context.Background())
		if err != nil {
			c.stop()
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var in struct {
			Type  string `json:"type"`
			Level string `json:"level"`
		}
		if json.Unmarshal(data, &in) != nil || in.Type != "quality" {
			continue
		}
		if err := h.setProfile(in.Level); err != nil {
			h.sendText(c, map[string]string{"type": "error", "message": err.Error()})
		}
	}
}

func (h *computerViewHost) writeLoop(c *computerViewConn) {
	for {
		select {
		case <-c.done:
			return
		case text := <-c.texts:
			ctx, cancel := context.WithTimeout(context.Background(), computerViewWriteTimeout)
			err := c.ws.Write(ctx, websocket.MessageText, text)
			cancel()
			if err != nil {
				c.stop()
				return
			}
		case frame := <-c.frames:
			ctx, cancel := context.WithTimeout(context.Background(), computerViewWriteTimeout)
			err := c.ws.Write(ctx, websocket.MessageBinary, frame)
			cancel()
			if err != nil {
				c.stop()
				return
			}
		}
	}
}

// computerViewStreamURL 按需建围观流并返回它的 ws URL（带本次启动的随机 token）。
func (d *desktopApp) computerViewStreamURL() (string, error) {
	if !computer.VirtualDisplayAvailable() || !computer.DisplayCaptureAvailable() {
		return "", errors.New("虚拟桌面围观在这台 Mac 上不可用（需要 macOS 14 或更新，并允许屏幕录制）")
	}
	// 没给屏幕录制权限时前端就会一直连、服务端每次连接都要建拆一次虚拟屏——在这里用
	// preflight（不弹窗）先挡掉，给出明确的那句话。
	if !computer.Status().ScreenCapture {
		return "", errors.New("虚拟桌面围观需要屏幕录制权限：请到 系统设置 → 隐私与安全性 → 屏幕录制 给 Tachi 打开")
	}
	d.computerViewMu.Lock()
	defer d.computerViewMu.Unlock()
	if d.computerView == nil {
		host, err := newComputerViewHost()
		if err != nil {
			return "", err
		}
		host.onViewersChange = func() {
			if d.refreshComputerBar != nil {
				d.refreshComputerBar()
			}
		}
		d.computerView = host
	}
	return d.computerView.url, nil
}

// computerViewActive reports whether the right-side computer-view panel currently has a
// viewer connected (the panel is open and showing the virtual desktop).
func (d *desktopApp) computerViewActive() bool {
	d.computerViewMu.Lock()
	h := d.computerView
	d.computerViewMu.Unlock()
	return h != nil && h.hasViewers()
}

// closeComputerView 在应用退出时关掉围观流（停采集、收虚拟屏）。
func (d *desktopApp) closeComputerView() {
	d.computerViewMu.Lock()
	h := d.computerView
	d.computerView = nil
	d.computerViewMu.Unlock()
	h.close()
}
