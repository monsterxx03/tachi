// Package tailnetgo is the mobile apps' door into the embedded tailnet node.
//
// The phone runs the same tsnet node the desktop and headless hosts do, but in its own
// process and in user space: there is no system VPN slot, no VPN permission dialog and
// nothing to conflict with another VPN. Only the Tachi app's own traffic goes through
// it, because the JS side reaches the node through a loopback HTTP gateway this package
// opens (gateway.go) and nothing else on the device is pointed at it.
//
// It is compiled into the app with gomobile (native libraries for Android and an
// .xcframework for iOS) and driven from the Expo native module in
// mobile/modules/tachi-tailnet. gomobile
// only carries strings, JSON and errors across the boundary, so the API is a small set
// of functions: Start, Stop, Status, Wake, Peers.
package tailnetgo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tailscale.com/tsnet"
)

const (
	// upTimeout bounds how long Start waits for the node to reach the control server.
	// A phone that is offline at that moment fails the start with a readable error and
	// the UI can retry; the desktop's background wait is not useful to a mobile caller
	// that has to paint an answer.
	upTimeout = 45 * time.Second

	stateDirPerm = 0o700
	defaultName  = "tachi-phone"
)

// State is what Start returns (as JSON) and Status reports. Gateway and Secret are the
// loopback HTTP gateway's address and its unguessable path token; the JS side turns
// "http://<tailnet address>:port" into
// "http://<Gateway>/<Secret>/t/<tailnet address>:port" before handing it to fetch or
// WebSocket, which is the only way RN requests reach the node.
type State struct {
	Running   bool     `json:"running"`
	Hostname  string   `json:"hostname,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
	Gateway   string   `json:"gateway,omitempty"`
	Secret    string   `json:"secret,omitempty"`
	Error     string   `json:"error,omitempty"`
}

type node struct {
	server *tsnet.Server
	gw     *gateway
	status State
}

var (
	// opMu serializes lifecycle transitions (Start / Stop) without blocking fast reads
	// like Status or Peers while s.Up waits on the control plane.
	opMu   sync.Mutex
	mu     sync.Mutex
	cur    *node
	lastEr string
)

// Start brings up the embedded node (or a fresh identity in stateDir if none is joined
// yet), opens the loopback gateway and returns the status as JSON. A non-nil error is
// also carried in the returned JSON's Error field so a caller that only reads the
// string still sees why.
func Start(stateDir, authKey, hostname, controlURL string) (string, error) {
	opMu.Lock()
	defer opMu.Unlock()

	mu.Lock()
	old := detachLocked()
	lastEr = ""
	mu.Unlock()
	closeNode(old)

	if strings.TrimSpace(stateDir) == "" {
		return recordFail(errors.New("tailnet: state directory is required"))
	}
	if err := os.MkdirAll(stateDir, stateDirPerm); err != nil {
		return recordFail(fmt.Errorf("tailnet: create state dir: %w", err))
	}
	// logpolicy.LogsDir only falls back to os.UserCacheDir / os.TempDir, neither of
	// which exists in the gomobile process on Android, and panics without TS_LOGS_DIR.
	logsDir := filepath.Join(stateDir, "logs")
	if err := os.MkdirAll(logsDir, stateDirPerm); err != nil {
		return recordFail(fmt.Errorf("tailnet: create logs dir: %w", err))
	}
	if err := os.Setenv("TS_LOGS_DIR", logsDir); err != nil {
		return recordFail(fmt.Errorf("tailnet: set logs dir: %w", err))
	}
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		hostname = defaultName
	}

	s := &tsnet.Server{
		Dir:        stateDir,
		Hostname:   hostname,
		AuthKey:    strings.TrimSpace(authKey),
		ControlURL: strings.TrimSpace(controlURL),
	}
	// Start only starts the machinery; Up waits for the control plane.
	if err := s.Start(); err != nil {
		return recordFail(fmt.Errorf("tailnet: start node: %w", err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), upTimeout)
	defer cancel()
	st, err := s.Up(ctx)
	if err != nil {
		_ = s.Close()
		return recordFail(fmt.Errorf("tailnet: join the tailnet: %w", err))
	}

	ips := make([]string, 0, len(st.TailscaleIPs))
	for _, ip := range st.TailscaleIPs {
		ips = append(ips, ip.String())
	}
	gw, err := startGateway(func(dctx context.Context, network, addr string) (net.Conn, error) {
		return s.Dial(dctx, network, addr)
	})
	if err != nil {
		_ = s.Close()
		return recordFail(fmt.Errorf("tailnet: open loopback gateway: %w", err))
	}

	n := &node{
		server: s,
		gw:     gw,
		status: State{
			Running:   true,
			Hostname:  hostname,
			Addresses: ips,
			Gateway:   gw.addr,
			Secret:    gw.secret,
		},
	}
	mu.Lock()
	cur = n
	out := marshalStatus(n.status)
	mu.Unlock()
	return out, nil
}

// Wake refreshes the embedded node and its loopback gateway after the OS resumes the
// app from sleep/suspension (especially iOS lock screen).
//
// While an iOS app is suspended, the kernel can reclaim both the UDP/TCP sockets tsnet
// uses and the local 127.0.0.1 gateway listener while tsnet still reports Running=true.
// Wake swaps in a fresh loopback gateway (guaranteed live listener, zero stale pooled
// connections) and kicks tsnet's netmon + magicsock (rebind UDP, drop half-dead DERP
// TCP sockets, re-STUN) so traffic recovers in place without a full control-plane cold
// boot. Returns the updated State JSON. Safe to call when no node is running.
func Wake() string {
	mu.Lock()
	n := cur
	if n == nil || n.server == nil {
		out := marshalStatus(State{Error: lastEr})
		mu.Unlock()
		return out
	}
	s := n.server
	oldGw := n.gw
	newGw, err := startGateway(func(dctx context.Context, network, addr string) (net.Conn, error) {
		return s.Dial(dctx, network, addr)
	})
	if err == nil {
		n.gw = newGw
		n.status.Gateway = newGw.addr
		n.status.Secret = newGw.secret
	} else {
		if oldGw != nil {
			oldGw.resetIdle()
		}
		oldGw = nil
	}
	out := marshalStatus(n.status)
	mu.Unlock()

	if oldGw != nil {
		_ = oldGw.close()
	}

	if sys := s.Sys(); sys != nil {
		if nm, ok := sys.NetMon.GetOK(); ok && nm != nil {
			nm.InjectEvent()
		}
		if mc, ok := sys.MagicSock.GetOK(); ok && mc != nil {
			mc.Rebind()
			_ = mc.DebugBreakDERPConns()
			mc.ReSTUN("resume")
		}
	}
	return out
}

// Stop closes the gateway and the node. Safe to call when nothing is running.
func Stop() {
	opMu.Lock()
	defer opMu.Unlock()

	mu.Lock()
	old := detachLocked()
	mu.Unlock()
	closeNode(old)
}

// Status returns the current state as JSON. It never fails.
func Status() string {
	mu.Lock()
	defer mu.Unlock()
	if cur != nil {
		return marshalStatus(cur.status)
	}
	return marshalStatus(State{Error: lastEr})
}

func detachLocked() *node {
	old := cur
	cur = nil
	return old
}

func closeNode(n *node) {
	if n == nil {
		return
	}
	if n.gw != nil {
		_ = n.gw.close()
	}
	if n.server != nil {
		_ = n.server.Close()
	}
}

func recordFail(err error) (string, error) {
	mu.Lock()
	lastEr = err.Error()
	out := marshalStatus(State{Error: lastEr})
	mu.Unlock()
	return out, err
}

func marshalStatus(s State) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `{"error":"tailnet: could not encode status"}`
	}
	return string(b)
}
