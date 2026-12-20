// Package tailnet embeds a Tailscale node inside this process, so a machine can join a
// tailnet without the system Tailscale client installed, running, or even present.
//
// It is an EXTRA road, never the only one: the zero value is off and changes nothing,
// and everything already reachable another way (LAN discovery, configured peers, a
// phone on the same Wi-Fi) keeps working exactly as before. What an enabled node adds
// is one address this machine can be reached at on the tailnet, and one dialer that
// can reach tailnet peers.
//
// One node per machine, chosen by a lock file, like the node service: the first Tachi
// process to take tailnet.lock hosts the embedded node; the others attach to it and
// borrow its dialer through the loopback proxy it publishes. The node's device state
// (the key that IS the device's identity) lives in the same private directory.
//
// What lives here is the machine-level connection only. Which ports are exposed on the
// tailnet and which outgoing calls use it is decided by the callers (node, desktop),
// because only they know what they serve.
package tailnet

import (
	"errors"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/pkg/logger"
)

const (
	// APIVersion is the published local-info version. A process that attached to an
	// earlier shape must not read the address and credential out of it.
	APIVersion = 1

	// DefaultAttachTimeout bounds how long an attaching process waits for the host to
	// publish where its proxy is. Same budget as the node service: a host that started
	// a moment before its sibling is normal, a wedged one is not worth waiting on.
	DefaultAttachTimeout = 5 * time.Second

	attachRetryInterval = 25 * time.Millisecond

	lockFileName  = "tailnet.lock"
	localFileName = "tailnet.json"
	stateDirName  = "tsnet"

	dataDirPerm = 0o700

	// socksUsername is the SOCKS5 username tsnet's own loopback proxy accepts; the
	// password is the per-instance credential published in tailnet.json.
	socksUsername = "tsnet"

	// forwardDialTimeout bounds one dial from a tailnet connection to the local target.
	forwardDialTimeout = 10 * time.Second
	// whoIsTimeout bounds the peer lookup the mobile forward does for its TAILNET-PEER line.
	whoIsTimeout = 2 * time.Second
)

var (
	// ErrUnavailable means another process holds the tailnet lock but has not published
	// a usable proxy yet (it is still starting, or it published a stale file).
	ErrUnavailable = errors.New("tailnet: no local tailnet node is available")
)

// Forward exposes one local port on the tailnet: connections accepted on the tailnet
// at Port are piped to Target (a local address like 127.0.0.1:8787).
//
// It lives in this package because only the HOSTING process can create tailnet
// listeners, and the process that serves the port may be a different one on the same
// machine (a desktop attaching to a TUI's node, or the other way round). The host
// takes the list from the shared config, so it does not matter which process owns
// the local side.
type Forward struct {
	Port   int    `json:"port"`
	Target string `json:"target"`
	// Mobile marks the phone interface's forward: the forwarder prefixes every accepted
	// connection with a signed TAILNET-PEER line naming the tailnet peer that opened it
	// (see peer.go). Other forwards stay plain TCP pipes.
	Mobile bool `json:"mobile,omitempty"`
}

// Options is the whole input of StartOrAttach — nothing read from process globals.
type Options struct {
	// Enabled is the switch. False means StartOrAttach does nothing and returns a nil
	// handle, which every caller treats as "behave exactly as before".
	Enabled bool

	// DataDir holds the lock, the published proxy info and the device state. Required
	// when enabled.
	DataDir string

	// AuthKey is used only while the device has no identity yet. After the first join
	// the identity lives in the state directory and this can be empty.
	AuthKey string

	// Hostname is the device name on the tailnet. Empty derives one from the OS hostname.
	Hostname string

	// ControlURL overrides the coordination server. Empty uses Tailscale's default.
	ControlURL string

	// Forwards are the local ports the HOSTING process exposes on the tailnet. Ignored
	// when this process attaches.
	Forwards []Forward

	// AttachTimeout bounds the wait for a host that is starting. Zero means
	// DefaultAttachTimeout.
	AttachTimeout time.Duration

	Logger *logger.Logger
}

func (o Options) normalized() (Options, error) {
	o.DataDir = strings.TrimSpace(o.DataDir)
	o.AuthKey = strings.TrimSpace(o.AuthKey)
	o.Hostname = strings.TrimSpace(o.Hostname)
	o.ControlURL = strings.TrimSpace(o.ControlURL)
	if o.AttachTimeout <= 0 {
		o.AttachTimeout = DefaultAttachTimeout
	}
	if o.Logger == nil {
		o.Logger = logger.New("tailnet")
	}
	if !o.Enabled {
		return o, nil
	}
	if o.DataDir == "" {
		return o, errors.New("tailnet: data dir is required when enabled")
	}
	return o, nil
}
