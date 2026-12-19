package node

import (
	"context"
	"net"
	"strings"

	"github.com/monsterxx03/tachi/pkg/netutil"
)

// Tailnet is the extra network a node may use: an embedded Tailscale node's dialer
// and its addresses (a *tailnet.Handle satisfies it). Nil means there is no tailnet —
// every behaviour below then falls back to exactly what it was before the feature.
//
// It is an EXTRA road, never the only one: the node keeps serving on its configured
// listener and keeps dialling peers through the host network first; the tailnet adds
// its own addresses to the Card and a second way to reach a peer the host network
// cannot route.
type Tailnet interface {
	// DialContext opens a connection on the tailnet.
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	// IPs are this machine's tailnet addresses (empty while the node is not up yet).
	IPs() []string
}

// isTailnetHost reports whether a dial target names a tailnet address: an IP in
// Tailscale's ranges, or a MagicDNS name (*.ts.net). Short MagicDNS names cannot be
// told apart from LAN names statically — those go through the fallback instead
// (dial the host network first, try the tailnet when that fails).
func isTailnetHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		return netutil.IsTailscaleIP(ip)
	}
	return strings.HasSuffix(strings.ToLower(host), ".ts.net")
}
