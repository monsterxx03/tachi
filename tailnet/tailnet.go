package tailnet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/net/proxy"
	"tailscale.com/tsnet"

	"github.com/monsterxx03/tachi/pkg/flock"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// Handle is this process's view of the embedded tailnet node: either the process that
// hosts it (Hosting reports true, Close stops it) or one attached to another Tachi
// process's (Hosting false, Close is a no-op). Either way DialContext goes through the
// same tailnet — the host dials directly, an attached process dials through the host's
// loopback proxy.
//
// A nil *Handle is a valid "no tailnet": every method tolerates it, so callers can
// carry the handle around without checking whether the feature is on.
type Handle struct {
	dataDir  string
	logger   *logger.Logger
	hosting  bool
	hostname string
	// proof is only set on the hosting process: the secret written into the mobile
	// forward's TAILNET-PEER line (peer.go). Attached processes read it from the
	// published local info instead.
	proof string
	// host: the info this process published (updated as the node comes up);
	// attach: the snapshot read from the host's file.
	info *localInfo

	lock   *flock.Lock
	server *tsnet.Server
	// forwards are the tailnet listeners this HOST opened. Closed on Close.
	forwards []net.Listener
	// cancel ends the background wait-for-up and the forward loops.
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	ips []string
}

// StartOrAttach makes this process the tailnet host, or attaches to the one already
// running for this data dir. Disabled means nil, nil — nothing created, nothing bound.
func StartOrAttach(ctx context.Context, opts Options) (*Handle, error) {
	o, err := opts.normalized()
	if err != nil {
		return nil, err
	}
	if !o.Enabled {
		return nil, nil
	}
	if err := os.MkdirAll(o.DataDir, dataDirPerm); err != nil {
		return nil, fmt.Errorf("tailnet: create data dir %s: %w", o.DataDir, err)
	}

	lock, err := flock.TryAcquire(filepath.Join(o.DataDir, lockFileName))
	switch {
	case err == nil:
		return host(ctx, o, lock)
	case errors.Is(err, flock.ErrHeld):
		return attach(ctx, o)
	default:
		return nil, fmt.Errorf("tailnet: acquire %s: %w", o.DataDir, err)
	}
}

// host starts the embedded node. The lock is already held; every failure path releases
// it, so a failed start never leaves this process believing it hosts a node it did not.
func host(ctx context.Context, o Options, lock *flock.Lock) (*Handle, error) {
	stateDir := filepath.Join(o.DataDir, stateDirName)
	if err := os.MkdirAll(stateDir, dataDirPerm); err != nil {
		_ = lock.Release()
		return nil, fmt.Errorf("tailnet: create state dir %s: %w", stateDir, err)
	}

	// A stale file left by the previous host describes a proxy that is gone, and an
	// attaching process cannot tell that from a live one (there is no handshake on a
	// SOCKS proxy). Dropping it while we hold the lock makes the attach path WAIT for
	// the fresh one instead of borrowing the dead one. Safe because nobody else can
	// publish while the lock is held.
	_ = os.Remove(filepath.Join(o.DataDir, localFileName))

	hostname := defaultHostname(o.Hostname)

	s := &tsnet.Server{
		Dir:        stateDir,
		Hostname:   hostname,
		AuthKey:    o.AuthKey,
		ControlURL: o.ControlURL,
		UserLogf: func(format string, args ...any) {
			o.Logger.Info(context.Background(), "tailnet: "+fmt.Sprintf(format, args...))
		},
		Logf: func(format string, args ...any) {
			o.Logger.Debug(context.Background(), "tailnet: "+fmt.Sprintf(format, args...))
		},
	}
	if err := s.Start(); err != nil {
		_ = lock.Release()
		return nil, fmt.Errorf("tailnet: start embedded node: %w", err)
	}
	// The loopback proxy is created by Loopback and served immediately (it does not
	// need the node to be up yet): attaching processes can dial through it as soon as
	// the node is running, and a dial before that simply waits for the tailnet.
	addr, proxyCred, localAPICred, err := s.Loopback()
	if err != nil {
		_ = s.Close()
		_ = lock.Release()
		return nil, fmt.Errorf("tailnet: loopback proxy: %w", err)
	}

	info := &localInfo{
		InstanceID:   newRandomHex(16),
		APIVersion:   APIVersion,
		Addr:         addr,
		ProxyUser:    socksUsername,
		ProxyCred:    proxyCred,
		LocalAPICred: localAPICred,
		Proof:        newRandomHex(16),
		Hostname:     hostname,
		PID:          os.Getpid(),
		StartedAt:    time.Now().UTC(),
	}
	if err := publishLocalInfo(o.DataDir, info); err != nil {
		_ = s.Close()
		_ = lock.Release()
		return nil, err
	}

	lifeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	h := &Handle{
		dataDir:  o.DataDir,
		logger:   o.Logger,
		hosting:  true,
		hostname: hostname,
		info:     info,
		proof:    info.Proof,
		lock:     lock,
		server:   s,
		cancel:   cancel,
		done:     make(chan struct{}),
	}

	for _, f := range o.Forwards {
		if f.Port <= 0 || f.Target == "" {
			continue
		}
		ln, err := s.Listen("tcp", fmt.Sprintf(":%d", f.Port))
		if err != nil {
			// One port that cannot be exposed must not stop the rest of the tailnet
			// from working: the node and every other forward still come up.
			o.Logger.Warn(context.Background(), "tailnet: cannot expose port on the tailnet",
				"port", f.Port, "err", err.Error())
			continue
		}
		h.forwards = append(h.forwards, ln)
		if f.Mobile {
			o.Logger.Info(context.Background(), "tailnet: exposing the phone interface on the tailnet",
				"port", f.Port, "target", f.Target)
		} else {
			o.Logger.Info(context.Background(), "tailnet: exposing a local port on the tailnet",
				"port", f.Port, "target", f.Target)
		}
		go forwardLoop(lifeCtx, ln, f, s, info.Proof, o.Logger)
	}

	go func() {
		defer close(h.done)
		h.awaitUp(lifeCtx)
	}()

	o.Logger.Info(ctx, "tailnet: hosting embedded node",
		"hostname", hostname, "data_dir", o.DataDir, "forwards", len(h.forwards))
	return h, nil
}

// awaitUp waits for the node to reach the tailnet and records the addresses it got.
// The wait is in the background on purpose: a laptop without network at startup must
// still start, and the node joins as soon as the network appears.
func (h *Handle) awaitUp(ctx context.Context) {
	st, err := h.server.Up(ctx)
	if err != nil {
		if ctx.Err() == nil {
			h.logger.Warn(context.Background(), "tailnet: node is not up yet; it keeps trying",
				"hostname", h.hostname, "err", err.Error())
		}
		return
	}
	ips := make([]string, 0, len(st.TailscaleIPs))
	for _, ip := range st.TailscaleIPs {
		ips = append(ips, ip.String())
	}
	h.setIPs(ips)

	// Republish with the addresses so attaching processes (and the phone pairing card)
	// see them without waiting for the next restart.
	h.mu.Lock()
	updated := *h.info
	updated.IPs = append([]string(nil), ips...)
	h.info = &updated
	h.mu.Unlock()
	if err := publishLocalInfo(h.dataDir, &updated); err != nil {
		h.logger.Warn(context.Background(), "tailnet: could not republish local info with addresses", "err", err.Error())
	}
	h.logger.Info(context.Background(), "tailnet: node is up", "hostname", h.hostname, "ips", ips)
}

// attach borrows a host's proxy. A file that exists but fails to parse (or is an older
// shape) fails fast instead of waiting out the budget: a broken file is the problem,
// not a slow start.
func attach(ctx context.Context, o Options) (*Handle, error) {
	deadline := time.Now().Add(o.AttachTimeout)
	for {
		info, err := readLocalInfo(o.DataDir)
		switch {
		case err == nil:
			return &Handle{
				dataDir:  o.DataDir,
				logger:   o.Logger,
				hostname: info.Hostname,
				info:     info,
				ips:      append([]string(nil), info.IPs...),
			}, nil
		case errors.Is(err, os.ErrNotExist):
			if !time.Now().Before(deadline) {
				return nil, fmt.Errorf("%w: nothing published in %s yet", ErrUnavailable, o.DataDir)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(attachRetryInterval):
			}
		default:
			return nil, fmt.Errorf("tailnet: local info in %s is unusable: %w", o.DataDir, err)
		}
	}
}

// Enabled reports whether there is a tailnet at all. Nil-safe.
func (h *Handle) Enabled() bool { return h != nil }

// Hosting reports whether THIS process runs the embedded node.
func (h *Handle) Hosting() bool { return h != nil && h.hosting }

// PeerProof is the secret the tailnet forwarder writes into the mobile forward's
// TAILNET-PEER line. The phone interface on this machine verifies it to tell a
// tailnet-forwarded connection from a LAN or loopback one. Nil-safe; "" when there is no
// host or the published file predates the proof.
func (h *Handle) PeerProof() string {
	if h == nil {
		return ""
	}
	if h.hosting {
		return h.proof
	}
	if info, err := readLocalInfo(h.dataDir); err == nil {
		return info.Proof
	}
	return h.info.Proof
}

// Hostname is the device name this machine has on the tailnet ("" while unknown).
func (h *Handle) Hostname() string {
	if h == nil {
		return ""
	}
	return h.hostname
}

// IPs are this machine's tailnet addresses, IPv4 first. Empty while the node has not
// joined yet (or while it cannot reach the tailnet).
func (h *Handle) IPs() []string {
	if h == nil {
		return nil
	}
	if !h.hosting {
		// The host rewrites tailnet.json once the node is up, so re-read instead of
		// trusting the snapshot taken at attach time.
		if info, err := readLocalInfo(h.dataDir); err == nil {
			return append([]string(nil), info.IPs...)
		}
		return append([]string(nil), h.ips...)
	}
	return append([]string(nil), h.getIPs()...)
}

// DialContext dials an address on the tailnet.
func (h *Handle) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if h == nil {
		return nil, ErrUnavailable
	}
	if h.hosting {
		return h.server.Dial(ctx, network, addr)
	}
	return socksDialContext(ctx, h.info.Addr, h.info.ProxyUser, h.info.ProxyCred, network, addr)
}

// Close stops hosting. An attached handle owns nothing and does nothing.
func (h *Handle) Close() error {
	if h == nil || !h.hosting {
		return nil
	}
	h.hosting = false
	h.cancel()
	for _, ln := range h.forwards {
		_ = ln.Close()
	}
	select {
	case <-h.done:
	case <-time.After(3 * time.Second):
	}
	_ = h.server.Close()
	return h.lock.Release()
}

func (h *Handle) getIPs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.ips...)
}

func (h *Handle) setIPs(ips []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ips = append([]string(nil), ips...)
}

// forwardLoop accepts tailnet connections on one listener and pipes each to target.
// On the phone interface's forward (f.Mobile) the pipe starts with a TAILNET-PEER line
// naming the tailnet peer that opened the connection, so the phone interface can pair
// without a token (peer.go).
func forwardLoop(ctx context.Context, ln net.Listener, f Forward, s *tsnet.Server, proof string, log *logger.Logger) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			log.Debug(context.Background(), "tailnet: forward accept failed",
				"target", f.Target, "err", err.Error())
			continue
		}
		prefix := ""
		if f.Mobile {
			prefix = PeerPrefixLine(proof, tailnetPeerLabel(s, conn))
		}
		go pipeToTarget(conn, f.Target, prefix, log)
	}
}

// tailnetPeerLabel names the device on the other end of a connection accepted from the
// tailnet listener. WhoIs is the authoritative answer; the remote address (which on
// that listener is the peer's tailnet IP) is the fallback so the line always has a
// token.
func tailnetPeerLabel(s *tsnet.Server, conn net.Conn) string {
	if lc, err := s.LocalClient(); err == nil {
		wctx, cancel := context.WithTimeout(context.Background(), whoIsTimeout)
		defer cancel()
		if who, err := lc.WhoIs(wctx, conn.RemoteAddr().String()); err == nil && who != nil && who.Node != nil {
			if name := who.Node.ComputedName; name != "" {
				return name
			}
			if name := who.Node.Name; name != "" {
				return name
			}
		}
	}
	if host, _, err := net.SplitHostPort(conn.RemoteAddr().String()); err == nil && host != "" {
		return host
	}
	return fallbackPeer
}

// pipeToTarget joins one tailnet connection to the local service, writing prefix first
// when it is non-empty. When either side ends, both are closed so the other copy
// unblocks.
func pipeToTarget(from net.Conn, target, prefix string, log *logger.Logger) {
	to, err := net.DialTimeout("tcp", target, forwardDialTimeout)
	if err != nil {
		log.Debug(context.Background(), "tailnet: forward target unreachable",
			"target", target, "err", err.Error())
		_ = from.Close()
		return
	}
	defer from.Close()
	defer to.Close()
	if prefix != "" {
		if _, err := io.WriteString(to, prefix); err != nil {
			return
		}
	}

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(to, from)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(from, to)
		done <- struct{}{}
	}()
	<-done
}

// socksDialContext dials through a SOCKS5 proxy with a context. proxy.Dialer has no
// context, so the dial runs in a goroutine and a cancelled ctx closes the connection
// if it arrives late.
func socksDialContext(ctx context.Context, proxyAddr, user, pass, network, addr string) (net.Conn, error) {
	d, err := proxy.SOCKS5("tcp", proxyAddr, &proxy.Auth{User: user, Password: pass}, &net.Dialer{})
	if err != nil {
		return nil, err
	}
	type result struct {
		conn net.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, err := d.Dial(network, addr)
		ch <- result{conn, err}
	}()
	select {
	case r := <-ch:
		return r.conn, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.conn != nil {
				_ = r.conn.Close()
			}
		}()
		return nil, ctx.Err()
	}
}
