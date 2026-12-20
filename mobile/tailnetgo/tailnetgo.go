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
// only carries strings, JSON and errors across the boundary, so the whole API is three
// functions: Start, Stop, Status.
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
	mu     sync.Mutex
	cur    *node
	lastEr string
)

// Start brings up the embedded node (or a fresh identity in stateDir if none is joined
// yet), opens the loopback gateway and returns the status as JSON. A non-nil error is
// also carried in the returned JSON's Error field so a caller that only reads the
// string still sees why.
func Start(stateDir, authKey, hostname, controlURL string) (string, error) {
	mu.Lock()
	defer mu.Unlock()

	stopLocked()
	lastEr = ""

	if strings.TrimSpace(stateDir) == "" {
		return failLocked(errors.New("tailnet: state directory is required"))
	}
	if err := os.MkdirAll(stateDir, stateDirPerm); err != nil {
		return failLocked(fmt.Errorf("tailnet: create state dir: %w", err))
	}
	// logpolicy.LogsDir only falls back to os.UserCacheDir / os.TempDir, neither of
	// which exists in the gomobile process on Android, and panics without TS_LOGS_DIR.
	logsDir := filepath.Join(stateDir, "logs")
	if err := os.MkdirAll(logsDir, stateDirPerm); err != nil {
		return failLocked(fmt.Errorf("tailnet: create logs dir: %w", err))
	}
	if err := os.Setenv("TS_LOGS_DIR", logsDir); err != nil {
		return failLocked(fmt.Errorf("tailnet: set logs dir: %w", err))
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
		return failLocked(fmt.Errorf("tailnet: start node: %w", err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), upTimeout)
	defer cancel()
	st, err := s.Up(ctx)
	if err != nil {
		_ = s.Close()
		return failLocked(fmt.Errorf("tailnet: join the tailnet: %w", err))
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
		return failLocked(fmt.Errorf("tailnet: open loopback gateway: %w", err))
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
	cur = n
	return marshalStatus(n.status), nil
}

// Stop closes the gateway and the node. Safe to call when nothing is running.
func Stop() {
	mu.Lock()
	defer mu.Unlock()
	stopLocked()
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

func stopLocked() {
	if cur == nil {
		return
	}
	if cur.gw != nil {
		_ = cur.gw.close()
	}
	if cur.server != nil {
		_ = cur.server.Close()
	}
	cur = nil
}

func failLocked(err error) (string, error) {
	lastEr = err.Error()
	return marshalStatus(State{Error: lastEr}), err
}

func marshalStatus(s State) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `{"error":"tailnet: could not encode status"}`
	}
	return string(b)
}
