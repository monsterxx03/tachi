package tailnet

import (
	"context"
	"net"
	"strconv"
	"strings"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// StartFromConfig is the one entry point the frontends call: it turns the config block
// into explicit options and starts (or attaches to) the machine's embedded node. It is
// the only place in this package that reads process-global configuration.
//
// A disabled tailnet is nil, nil — no directory, no lock, no socket — and every caller
// treats the nil handle as "nothing to do".
func StartFromConfig(ctx context.Context, cfg *config.Config) (*Handle, error) {
	return StartOrAttach(ctx, OptionsFromConfig(cfg))
}

// OptionsFromConfig is the config-to-options mapping, exported so tests can inspect it
// without starting anything.
func OptionsFromConfig(cfg *config.Config) Options {
	if cfg == nil {
		return Options{}
	}
	t := cfg.Tailnet
	return Options{
		Enabled:    t.Enabled,
		DataDir:    config.TailnetDir(),
		AuthKey:    t.AuthKey,
		Hostname:   t.Hostname,
		ControlURL: t.ControlURL,
		Forwards:   ForwardsFromConfig(cfg),
		Logger:     logger.New("tailnet"),
	}
}

// ForwardsFromConfig lists the local ports the tailnet host should expose: the node's
// remote surface and the phone interface, each when it has a concrete port. A listener
// on port 0 gets an OS-chosen port nobody can name in advance, so it is skipped — the
// tailnet simply does not publish what cannot be named.
//
// This is derived from the shared config on purpose: the hosting process may not be
// the one serving the port (a desktop attaching to a TUI's node, or the reverse), and
// both processes read the same config. The target is the local side of that listener,
// so forwarding is a plain TCP pipe and whatever TLS/identity the service speaks stays
// intact end to end.
func ForwardsFromConfig(cfg *config.Config) []Forward {
	if cfg == nil {
		return nil
	}
	var out []Forward
	if cfg.Node.Enabled {
		if f, ok := forwardForListen(cfg.Node.Listen); ok {
			out = append(out, f)
		}
	}
	if cfg.Mobile.Enabled {
		if f, ok := forwardForListen(cfg.Mobile.MobileAddress()); ok {
			f.Mobile = true
			out = append(out, f)
		}
	}
	return out
}

// forwardForListen turns a listen address into a tailnet forward to its local side: the
// same port number on the tailnet, piped to whatever host that listener is bound to
// (a wildcard bind listens on loopback too, so it maps to 127.0.0.1).
func forwardForListen(addr string) (Forward, bool) {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return Forward{}, false
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return Forward{}, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		return Forward{}, false
	}
	targetHost := host
	switch host {
	case "", "0.0.0.0", "::":
		targetHost = "127.0.0.1"
	}
	return Forward{Port: port, Target: net.JoinHostPort(targetHost, portStr)}, true
}
