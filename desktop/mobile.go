package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// 移动接口：手机是同一批会话的第三块屏，不是第二个 agent 宿主。
//
// 它住在桌面进程里（package main）而不是一个公共包里，只因为它的工作就是够到 desktopApp 的
// 内部（d.asks、d.runs、事件出口）—— 那些不该被导出成一套新的公共 API。它不是一个新的入口
// 模式：不碰 main.go 的 command，也不进 channel manager；随桌面进程启动，随它退出。
//
// 设计：docs/2026-10-18-mobile-client-design.md §4；线上协议：docs/agents/mobile-protocol.md。

const (
	// mobileMaxConns bounds how many phones one desktop serves. The seventeenth is refused at
	// handshake: the point of the bound is that no phone can cost the desktop anything, and a
	// connection table with no ceiling is exactly that cost.
	mobileMaxConns = 16
	// mobileQueue bounds one connection's outbound queue. Full means the phone cannot keep up,
	// and the answer is "drop it and let it reread" — never block the goroutine that emits
	// events (a tool result, a state change) behind a phone's socket.
	mobileQueue = 256
	// mobileWriteTimeout bounds a single write, so a stalled socket dies instead of wedging its
	// writer goroutine forever.
	mobileWriteTimeout = 10 * time.Second
	// mobileIdleTimeout is the heartbeat rule from the protocol: no ping for two minutes closes
	// the connection (the phone reconnects when it comes back to the foreground).
	mobileIdleTimeout = 2 * time.Minute
)

// mobileServer is the HTTP + WebSocket listener. One per process, present only while the
// config says it is enabled.
type mobileServer struct {
	desk *desktopApp
	srv  *http.Server
	ln   net.Listener
	// hostname is this machine's name, reported by /v1/ping so a phone that remembers several
	// computers can tell them apart in its own list. Read ONCE at construction: renaming the
	// machine while Tachi runs is not a thing, and the pairing screen must not depend on a syscall
	// per request. Empty when the OS cannot say — the phone falls back to the address.
	hostname string

	mu    sync.Mutex
	token string
	conns map[*mobileConn]struct{}
	// peerProof returns the secret the tailnet forwarder signs its TAILNET-PEER line with
	// (see mobile_tailnet.go). Set by newMobileServer to ask the tailnet handle; tests
	// may set it directly. Reading it per connection lets a process attached to a host
	// that restarted pick up the host's new proof.
	peerProof func() string
	// listenErr is why the listener is not up (port taken, bad address). It is NOT fatal: the
	// settings page reports it, and the desktop keeps running.
	listenErr string
}

// mobileServer returns the live server, or nil when the interface is off. The pointer is read
// under the app lock because start/stop replace it.
func (d *desktopApp) mobileServer() *mobileServer {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.mobile
}

func (d *desktopApp) setMobileServer(m *mobileServer) {
	d.mu.Lock()
	d.mobile = m
	d.mu.Unlock()
}

// mobileWatching reports whether some phone is connected AND subscribed to this conversation
// right now — the phone half of "somebody is already looking at it".
//
// The subscription is the right test rather than "the app is open": a phone on the session
// list is not reading this conversation, and a phone that never opened it would otherwise
// suppress its notifications. The app unsubscribes when it goes to the background (the way it
// already does on leaving a conversation), so a pocketed phone stops counting.
func (d *desktopApp) mobileWatching(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	m := d.mobileServer()
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for c := range m.conns {
		if !c.isClosed() && c.wants(sessionID) {
			return true
		}
	}
	return false
}

// startMobile brings the interface up when the config asks for it. A failure to listen is
// reported and swallowed — an interface that cannot bind must not cost the user their desktop
// (same posture as the node service).
func (d *desktopApp) startMobile(cfg *config.Config) {
	d.stopMobile()
	if cfg == nil || !cfg.Mobile.Enabled {
		return
	}
	token, err := loadOrCreateMobileToken()
	if err != nil {
		logger.New("desktop").Error(context.Background(), "mobile: no token file", err)
		return
	}
	m := newMobileServer(d, token)
	addr := cfg.Mobile.MobileAddress()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		m.listenErr = err.Error()
		d.setMobileServer(m)
		logger.New("desktop").Error(context.Background(), "mobile: listener unavailable at "+addr, err)
		return
	}
	// Wrapped so a connection forwarded by the embedded tailnet node is recognised: see
	// mobile_tailnet.go.
	m.ln = &tailnetPrefixListener{Listener: ln, proof: func() string {
		if m.peerProof != nil {
			return m.peerProof()
		}
		return ""
	}}
	d.setMobileServer(m)
	go m.serve()
}

// stopMobile closes the listener and every live connection. Idempotent.
func (d *desktopApp) stopMobile() {
	m := d.mobileServer()
	d.setMobileServer(nil)
	if m != nil {
		m.close()
	}
}

func newMobileServer(d *desktopApp, token string) *mobileServer {
	hostname, _ := os.Hostname()
	return &mobileServer{
		desk:     d,
		token:    token,
		hostname: hostname,
		conns:    make(map[*mobileConn]struct{}),
		peerProof: func() string {
			if d == nil {
				return ""
			}
			return d.tailnetHandle().PeerProof()
		},
	}
}

// setToken replaces the credential and drops every live connection: a regenerated token that
// left old sockets working would not have invalidated anything (see RegenerateMobileToken).
func (m *mobileServer) setToken(token string) {
	m.mu.Lock()
	m.token = token
	conns := make([]*mobileConn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
}

// listenAddr is the address the listener actually bound. It differs from the configured string when
// the port is 0 (the OS picks one), which is what a test or a container wants to ask for.
func (m *mobileServer) listenAddr() string {
	if m == nil || m.ln == nil {
		return ""
	}
	return m.ln.Addr().String()
}

func (m *mobileServer) listenError() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listenErr
}

// pairingPort is the port a phone has to dial: the one the listener actually bound, so a configured
// port of 0 (the OS picks one) still produces a URL that works. The configured address is the
// fallback for a server that is not listening at all — the pairing card still has to show something.
func (m *mobileServer) pairingPort() string {
	if _, port, err := net.SplitHostPort(m.listenAddr()); err == nil && port != "" {
		return port
	}
	if cfg := m.desk.config(); cfg != nil {
		if _, port, err := net.SplitHostPort(cfg.Mobile.MobileAddress()); err == nil && port != "" {
			return port
		}
	}
	return "8787"
}

func (m *mobileServer) serve() {
	server := &http.Server{Handler: m.handler(), ReadHeaderTimeout: 10 * time.Second, ConnContext: mobileConnContext}
	m.srv = server
	err := server.Serve(m.ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.New("desktop").Error(context.Background(), "mobile: server stopped", err)
	}
}

func (m *mobileServer) close() {
	m.mu.Lock()
	conns := make([]*mobileConn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
	if m.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = m.srv.Shutdown(ctx)
		cancel()
	} else if m.ln != nil {
		_ = m.ln.Close()
	}
}

// handler wires the protocol's routes. Every route except ping and the WebSocket needs the
// bearer token; the WebSocket takes it in the query string because React Native cannot set
// handshake headers (protocol).
func (m *mobileServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ping", m.handlePing)
	// Pairing over the embedded tailnet (protocol): not behind the bearer guard — the
	// caller has no token yet; the tailnet prefix line is the credential instead.
	mux.HandleFunc("POST /v1/pair", m.handlePair)
	mux.HandleFunc("GET /v1/ws", m.handleWS)
	mux.HandleFunc("GET /v1/sessions", m.guard(m.handleSessions))
	mux.HandleFunc("POST /v1/sessions", m.guard(m.handleCreateSession))
	mux.HandleFunc("GET /v1/projects", m.guard(m.handleProjects))
	mux.HandleFunc("POST /v1/projects", m.guard(m.handleCreateProject))
	mux.HandleFunc("POST /v1/projects/{id}", m.guard(m.handleUpdateProject))
	mux.HandleFunc("DELETE /v1/projects/{id}", m.guard(m.handleDeleteProject))
	mux.HandleFunc("GET /v1/fs/dirs", m.guard(m.handleBrowseDirs))
	mux.HandleFunc("GET /v1/providers", m.guard(m.handleProviders))
	mux.HandleFunc("GET /v1/awake", m.guard(m.handleAwake))
	mux.HandleFunc("POST /v1/awake", m.guard(m.handleSetAwake))
	mux.HandleFunc("GET /v1/computer", m.guard(m.handleComputerState))
	mux.HandleFunc("POST /v1/computer/control", m.guard(m.handleComputerControl))
	mux.HandleFunc("POST /v1/sessions/{id}/computer/mode", m.guard(m.handleComputerMode))
	mux.HandleFunc("GET /v1/sessions/{id}/page", m.guard(m.handlePage))
	mux.HandleFunc("GET /v1/sessions/{id}/files/{attachmentId}", m.guard(m.handleFile))
	mux.HandleFunc("GET /v1/sessions/{id}/preview", m.guard(m.handlePreviewFile))
	mux.HandleFunc("GET /v1/sessions/{id}/roots", m.guard(m.handleRoots))
	mux.HandleFunc("GET /v1/sessions/{id}/tree", m.guard(m.handleTree))
	mux.HandleFunc("GET /v1/sessions/{id}/changes", m.guard(m.handleChanges))
	mux.HandleFunc("POST /v1/sessions/{id}/files", m.guard(m.handleUpload))
	mux.HandleFunc("GET /v1/sessions/{id}/uploads/{name}", m.guard(m.handleUploadFile))
	mux.HandleFunc("GET /v1/sessions/{id}/panels", m.guard(m.handlePanels))
	mux.HandleFunc("GET /v1/sessions/{id}/commands", m.guard(m.handleCommands))
	mux.HandleFunc("GET /v1/sessions/{id}/plan", m.guard(m.handlePlan))
	mux.HandleFunc("GET /v1/sessions/{id}/terminals", m.guard(m.handleTerminals))
	mux.HandleFunc("POST /v1/sessions/{id}/terminals/shell", m.guard(m.handleStartShell))
	mux.HandleFunc("GET /v1/sessions/{id}/terminals/{name}/plain", m.guard(m.handleTerminalPlain))
	mux.HandleFunc("GET /v1/sessions/{id}/terminals/{name}", m.guard(m.handleTerminalSnapshot))
	mux.HandleFunc("POST /v1/sessions/{id}/terminals/{name}/input", m.guard(m.handleTerminalInput))
	mux.HandleFunc("POST /v1/sessions/{id}/terminals/{name}/resize", m.guard(m.handleTerminalResize))
	mux.HandleFunc("POST /v1/sessions/{id}/terminals/{name}/stop", m.guard(m.handleTerminalStop))
	mux.HandleFunc("DELETE /v1/sessions/{id}/terminals/{name}", m.guard(m.handleTerminalDismiss))
	mux.HandleFunc("POST /v1/sessions/{id}/terminals/{name}/privacy", m.guard(m.handleTerminalPrivacy))
	mux.HandleFunc("POST /v1/sessions/{id}/terminals/{name}/mouse", m.guard(m.handleTerminalMouse))
	mux.HandleFunc("POST /v1/sessions/{id}/messages", m.guard(m.handleMessage))
	mux.HandleFunc("POST /v1/sessions/{id}/stop", m.guard(m.handleStop))
	mux.HandleFunc("DELETE /v1/sessions/{id}", m.guard(m.handleDeleteSession))
	mux.HandleFunc("POST /v1/sessions/{id}/pin", m.guard(m.handlePin))
	mux.HandleFunc("POST /v1/sessions/{id}/title", m.guard(m.handleRename))
	mux.HandleFunc("POST /v1/sessions/{id}/provider", m.guard(m.handleProvider))
	mux.HandleFunc("POST /v1/sessions/{id}/skip-approval", m.guard(m.handleSkipApproval))
	mux.HandleFunc("POST /v1/sessions/{id}/notify", m.guard(m.handleNotify))
	mux.HandleFunc("POST /v1/sessions/{id}/permissions/{toolId}", m.guard(m.handlePermission))
	mux.HandleFunc("POST /v1/cron/{id}/run", m.guard(m.handleCronRun))
	mux.HandleFunc("POST /v1/cron/{id}/pause", m.guard(m.handleCronPause))
	mux.HandleFunc("DELETE /v1/cron/{id}", m.guard(m.handleCronDelete))
	mux.HandleFunc("POST /v1/sessions/{id}/questions", m.guard(m.handleQuestions))
	return mobileAccessLog(mobileGzip(mux))
}

// mobileAccessLog writes one line per request: whether it arrived, what we answered, how much we
// wrote, and how long the client was kept waiting.
//
// It exists because a phone can say "connected" while nothing loads, and from the desktop there is
// no way to tell three cases apart: the request never arrived (the app or the network), it arrived
// and we answered something the phone did not like (a status), or we answered and the bytes never
// finished crossing (a slow or broken path). One line per request answers all three.
func mobileAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &mobileRecorder{ResponseWriter: w, status: http.StatusOK}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		// A request forwarded by the embedded tailnet node arrives over loopback;
		// log the tailnet peer instead so the phone is not "127.0.0.1".
		if p := tailnetPeerOf(r); p != "" {
			host = p
		}
		// deferred, and with a panic caught: a handler that dies mid-response would otherwise leave
		// NO line here, which reads exactly like "the request never arrived" — the opposite conclusion.
		panicked := ""
		defer func() {
			if p := recover(); p != nil {
				panicked = fmt.Sprint(p)
				if rec.bytes == 0 {
					mobileFail(rec, http.StatusInternalServerError, "panic")
				}
			}
			logger.New("mobile").Info(context.Background(), "request",
				"method", r.Method,
				"path", r.URL.Path,
				"from", host,
				"status", rec.status,
				"bytes", rec.bytes,
				"ms", time.Since(start).Milliseconds(),
				"panic", panicked,
			)
		}()
		next.ServeHTTP(rec, r)
	})
}

// mobileRecorder remembers the status and the body size — and forwards Hijack, because the
// WebSocket upgrade needs the raw connection and would fail against a bare wrapper.
type mobileRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *mobileRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *mobileRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

func (r *mobileRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := r.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (r *mobileRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// mobileGzip compresses JSON responses when the phone asks for it.
//
// Why it is worth the trouble: the session list is ~22 KB of highly repetitive JSON, and the phone's
// link is not always a good one (cellular, a tailnet tunnel, a laptop's wireless). On a lossy path a
// response that size turns into many seconds of retransmits — the WebSocket handshake lands, the list
// never arrives, and the screen says "connected" with nothing in it. The same payload is ~3 KB
// compressed, which is a different problem to transport.
//
// Two paths are left alone: the WebSocket upgrade (it needs the raw connection) and file downloads
// (already compressed media, and they may be range requests).
func mobileGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") ||
			r.URL.Path == "/v1/ws" || strings.Contains(r.URL.Path, "/files/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		gz := gzip.NewWriter(w)
		defer func() {
			_ = gz.Close()
		}()
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, out: gz}, r)
	})
}

// gzipResponseWriter keeps the status line and headers going to the real writer while the body goes
// through the compressor.
type gzipResponseWriter struct {
	http.ResponseWriter
	out         io.Writer
	wroteHeader bool
}

// headerCommit drops a Content-Length a handler may have declared for the UNCOMPRESSED body (the
// preview route does) right before the headers are committed: gzip makes the body a different
// length, and a client reading the declared byte count would stop early or see the connection cut
// off. Letting Go compute/chunk the compressed length is the only correct answer here.
func (g *gzipResponseWriter) headerCommit() {
	if g.wroteHeader {
		return
	}
	g.Header().Del("Content-Length")
	g.wroteHeader = true
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	g.headerCommit()
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	g.headerCommit()
	return g.out.Write(b)
}

// guard is the bearer check for HTTP. The comparison is constant time: the token IS the
// credential, and a byte-by-byte early exit would leak it one request at a time.
func (m *mobileServer) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		m.mu.Lock()
		want := m.token
		m.mu.Unlock()
		if want == "" || !mobileTokenEqual(got, want) {
			mobileFail(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func mobileFail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func mobileFailMessage(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	payload := map[string]string{"error": code}
	if message != "" {
		payload["message"] = message
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func mobileWriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ── connections ──

// mobileConn is one phone. The event queue is the backpressure boundary: a full queue closes
// the connection instead of slowing the emitter down.
type mobileConn struct {
	srv *mobileServer
	ws  *websocket.Conn

	out    chan []byte
	lagged chan struct{}
	gone   chan struct{}

	// Isolated per-connection terminal frame slot: high-frequency terminal
	// pushes overwrite pending state here instead of entering `out`, so a noisy
	// terminal on a weak network can never fill the chat queue or trigger lagged.
	termMu            sync.Mutex
	termWatchSess     string
	termWatchName     string
	termLastSentVer   uint64
	termPendingFull   *TerminalFrameVO
	termPendingDiff   *TerminalFrameVO
	termPendingClosed *termKey
	termReady         chan struct{}

	mu        sync.Mutex
	sessionID string
	closed    bool
	once      sync.Once
}

func newMobileConn(srv *mobileServer, ws *websocket.Conn) *mobileConn {
	return &mobileConn{
		srv:       srv,
		ws:        ws,
		out:       make(chan []byte, mobileQueue),
		lagged:    make(chan struct{}, 1),
		gone:      make(chan struct{}),
		termReady: make(chan struct{}, 1),
	}
}

// subscribe replaces this connection's subscription. One session at a time (protocol): the
// second `open` replaces the first.
func (c *mobileConn) subscribe(sessionID string) {
	c.mu.Lock()
	c.sessionID = sessionID
	c.mu.Unlock()
}

// wants reports whether this connection should receive an event about sessionID. An empty
// sessionID is a broadcast (ask_answered is the protocol's one exception: it is small and may
// belong to any conversation).
func (c *mobileConn) wants(sessionID string) bool {
	if sessionID == "" {
		return true // broadcast: ask_answered may belong to any conversation
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID == sessionID
}

// send queues one already-marshalled event. NEVER blocks: a phone that cannot keep up gets a
// `lagged` and a closed socket, and rereads a snapshot on reconnect.
func (c *mobileConn) send(b []byte) {
	if c.isClosed() {
		return
	}
	select {
	case c.out <- b:
	default:
		select {
		case c.lagged <- struct{}{}:
		default:
		}
	}
}

func (c *mobileConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *mobileConn) close() {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.gone)
		// A connection that never finished its handshake has no socket yet (tests build one
		// to exercise the queue); there is nothing to close then.
		if c.ws != nil {
			_ = c.ws.CloseNow()
		}
	})
}

// writeLoop is the connection's ONLY writer, so two half-written frames can never interleave.
func (c *mobileConn) writeLoop() {
	for {
		select {
		case <-c.gone:
			return
		case <-c.lagged:
			// The phone fell behind: say so, then drop it. It reconnects and rereads a
			// snapshot — the record is authoritative, the stream only extends the tail.
			c.write(mobileMarshal(map[string]any{"type": mobileEvLagged}))
			c.close()
			return
		case b := <-c.out:
			if !c.write(b) {
				c.close()
				return
			}
		case <-c.termReady:
			b := c.popTermWrite()
			if b == nil {
				continue
			}
			if !c.write(b) {
				c.close()
				return
			}
		}
	}
}

func (c *mobileConn) watchTerminal(sessionID, name string) {
	c.termMu.Lock()
	c.termWatchSess = sessionID
	c.termWatchName = name
	c.termLastSentVer = 0
	c.termPendingFull = nil
	c.termPendingDiff = nil
	c.termPendingClosed = nil
	c.termMu.Unlock()

	if sessionID == "" || name == "" || c.srv == nil || c.srv.desk == nil {
		return
	}
	full, _, ok := c.srv.desk.buildTerminalFramePair(sessionID, name, true)
	if !ok || full == nil {
		c.enqueueTermClosed(sessionID, name)
		return
	}
	c.enqueueTermFrame(full, full)
}

func (c *mobileConn) unwatchTerminal() {
	c.watchTerminal("", "")
}

func (c *mobileConn) isWatchingTerminal(sessionID, name string) bool {
	if sessionID == "" || name == "" || c.isClosed() {
		return false
	}
	c.termMu.Lock()
	defer c.termMu.Unlock()
	return c.termWatchSess == sessionID && c.termWatchName == name
}

func (c *mobileConn) enqueueTermFrame(full, diff *TerminalFrameVO) {
	if c.isClosed() || full == nil {
		return
	}
	c.termMu.Lock()
	if c.termWatchSess != full.SessionID || c.termWatchName != full.Name {
		c.termMu.Unlock()
		return
	}
	c.termPendingFull = full
	c.termPendingDiff = diff
	c.termPendingClosed = nil
	c.termMu.Unlock()
	select {
	case c.termReady <- struct{}{}:
	default:
	}
}

func (c *mobileConn) enqueueTermClosed(sessionID, name string) {
	if c.isClosed() {
		return
	}
	c.termMu.Lock()
	if c.termWatchSess != sessionID || c.termWatchName != name {
		c.termMu.Unlock()
		return
	}
	c.termWatchSess = ""
	c.termWatchName = ""
	c.termLastSentVer = 0
	c.termPendingFull = nil
	c.termPendingDiff = nil
	c.termPendingClosed = &termKey{sessionID: sessionID, name: name}
	c.termMu.Unlock()
	select {
	case c.termReady <- struct{}{}:
	default:
	}
}

func (c *mobileConn) popTermWrite() []byte {
	c.termMu.Lock()
	if c.termPendingClosed != nil {
		k := *c.termPendingClosed
		c.termPendingClosed = nil
		c.termMu.Unlock()
		return mobileMarshal(map[string]any{
			"type":      mobileEvTermClosed,
			"sessionId": k.sessionID,
			"name":      k.name,
		})
	}
	full := c.termPendingFull
	diff := c.termPendingDiff
	c.termPendingFull = nil
	c.termPendingDiff = nil
	if full == nil {
		c.termMu.Unlock()
		return nil
	}
	chosen := full
	if diff != nil && !diff.Full && c.termLastSentVer > 0 && diff.BaseVersion == c.termLastSentVer {
		chosen = diff
	}
	c.termLastSentVer = chosen.Version
	c.termMu.Unlock()
	return mobileMarshal(map[string]any{
		"type":  mobileEvTermFrame,
		"frame": chosen,
	})
}

func (m *mobileServer) hasTermWatcher(sessionID, name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for c := range m.conns {
		if c.isWatchingTerminal(sessionID, name) {
			return true
		}
	}
	return false
}

func (m *mobileServer) pushTermFrame(full, diff *TerminalFrameVO) {
	if full == nil {
		return
	}
	m.mu.Lock()
	conns := make([]*mobileConn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	for _, c := range conns {
		if c.isWatchingTerminal(full.SessionID, full.Name) {
			c.enqueueTermFrame(full, diff)
		}
	}
}

func (m *mobileServer) notifyTermClosed(sessionID, name string) {
	m.mu.Lock()
	conns := make([]*mobileConn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	for _, c := range conns {
		if c.isWatchingTerminal(sessionID, name) {
			c.enqueueTermClosed(sessionID, name)
		}
	}
}

func (c *mobileConn) write(b []byte) bool {
	ctx, cancel := context.WithTimeout(context.Background(), mobileWriteTimeout)
	defer cancel()
	return c.ws.Write(ctx, websocket.MessageText, b) == nil
}

// notify sends one event to the phones that should see it. Called from the app's event paths;
// it takes the server pointer under the app lock only long enough to read it.
func (d *desktopApp) mobileNotify(sessionID string, ev map[string]any) {
	m := d.mobileServer()
	if m == nil {
		return
	}
	m.broadcast(sessionID, ev)
}

// mobileBroadcast sends one event to EVERY phone, subscribed or not. It exists for ask_answered
// (see the protocol's exception) and nothing else: a session's stream must not be sprayed at
// connections looking at another conversation.
func (d *desktopApp) mobileBroadcast(ev map[string]any) {
	m := d.mobileServer()
	if m == nil {
		return
	}
	m.broadcast("", ev)
}

func (m *mobileServer) broadcast(sessionID string, ev map[string]any) {
	b := mobileMarshal(ev)
	m.mu.Lock()
	conns := make([]*mobileConn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	for _, c := range conns {
		if c.wants(sessionID) {
			c.send(b)
		}
	}
}

func mobileMarshal(ev map[string]any) []byte {
	b, err := json.Marshal(ev)
	if err != nil {
		// A payload that cannot marshal is a programming error, not a runtime condition: log
		// it and send nothing rather than a half-shaped event the phone would misread.
		logger.New("desktop").Error(context.Background(), "mobile: event marshal failed", err)
		return []byte(`{"type":"lagged"}`)
	}
	return b
}

// ── WebSocket endpoint ──

func (m *mobileServer) handleWS(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	token := m.token
	n := len(m.conns)
	m.mu.Unlock()
	if token == "" || !mobileTokenEqual(r.URL.Query().Get("token"), token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if n >= mobileMaxConns {
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The origin check exists to stop a browser page on another site from opening this
		// socket. There is no browser here: the client is a phone that presents a bearer
		// token in the query string, and the traffic is LAN plaintext by design (protocol).
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	ws.SetReadLimit(1 << 20)
	c := newMobileConn(m, ws)
	m.mu.Lock()
	if len(m.conns) >= mobileMaxConns { // re-check: two handshakes can race the first count
		m.mu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "too many connections")
		return
	}
	m.conns[c] = struct{}{}
	m.mu.Unlock()

	go c.writeLoop()
	defer func() {
		m.mu.Lock()
		delete(m.conns, c)
		m.mu.Unlock()
		c.close()
	}()
	c.readLoop(r.Context())
}

// readLoop serves the client's commands until it goes away or stops sending heartbeats.
func (c *mobileConn) readLoop(parent context.Context) {
	for {
		ctx, cancel := context.WithTimeout(parent, mobileIdleTimeout)
		_, data, err := c.ws.Read(ctx)
		cancel()
		if err != nil {
			return
		}
		var msg struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
			Name      string `json:"name"`
			Data      string `json:"data"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			continue // one unparseable frame is not a broken connection
		}
		switch msg.Type {
		case mobileCmdPing:
			c.send(mobileMarshal(map[string]any{"type": "pong"}))
		case mobileCmdOpen:
			c.open(msg.SessionID)
		case mobileCmdTermInput:
			if msg.SessionID != "" && msg.Name != "" && msg.Data != "" && len(msg.Data) <= 64*1024 {
				svc := &AgentService{desk: c.srv.desk}
				_ = svc.WriteSessionTerminal(msg.SessionID, msg.Name, msg.Data)
			}
		case mobileCmdTermWatch:
			c.watchTerminal(msg.SessionID, msg.Name)
		case mobileCmdTermUnwatch:
			c.unwatchTerminal()
		}
	}
}

// open subscribes and answers with a snapshot. It is a READ: the phone looking at a
// conversation must not build an agent, must not touch the desktop's displayed session, and
// must not emit a state event (see loadSessionForRemote for the write path, which does restore
// the history before a message).
//
// An EMPTY id is the phone saying "I am back on the list": drop the subscription and send
// nothing. Without it the socket keeps streaming the conversation the reader just left — a
// running turn is a few dozen small events a second, all of them re-rendering a screen nobody
// is looking at, which is exactly what makes a swipe in the list stutter.
func (c *mobileConn) open(sessionID string) {
	c.mu.Lock()
	prev := c.sessionID
	c.mu.Unlock()
	if prev != sessionID {
		c.unwatchTerminal()
	}
	c.subscribe(sessionID)
	if sessionID == "" {
		return
	}
	snap, err := c.srv.desk.mobileSnapshot(sessionID)
	if err != nil {
		c.send(mobileMarshal(map[string]any{
			"type": mobileEvError, "message": err.Error(), "interrupted": false,
		}))
		return
	}
	c.send(mobileMarshal(map[string]any{"type": mobileEvSnapshot, "snapshot": snap}))
}
