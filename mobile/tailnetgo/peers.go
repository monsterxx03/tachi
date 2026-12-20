package tailnetgo

import (
	"context"
	"encoding/json"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

const (
	// peersTimeout bounds reading the node's status (the peer map).
	peersTimeout = 3 * time.Second
	// peerPingTimeout bounds one disco ping: a peer that does not answer is listed
	// without a latency rather than holding the whole list.
	peerPingTimeout = 2 * time.Second
)

// Peer is one device in the tailnet as the embedded node sees it. The phone reads it
// twice: the tailnet card shows the same table `tachi tailnet` prints (name, state,
// latency, path, addresses), and auto-pairing probes the online ones to find the Tachi
// instances in the same tailnet.
type Peer struct {
	Name    string   `json:"name"`
	DNSName string   `json:"dnsName,omitempty"`
	OS      string   `json:"os,omitempty"`
	IPs     []string `json:"ips,omitempty"`
	Online  bool     `json:"online"`
	// Path is how traffic reaches this peer: "direct <addr>", "peer-relay <addr>" or
	// "derp <region>". Empty while offline.
	Path string `json:"path,omitempty"`
	// LatencyMS is a disco ping round trip to the peer; 0 = offline or no answer.
	LatencyMS float64 `json:"latencyMs,omitempty"`
}

// Peers returns every peer the embedded node knows about as JSON (an empty array while
// the node is not running). Same information as the host-side status command:
// HostName / OS / TailscaleIPs / Online / path from the node's status, plus one disco
// ping per online peer for the latency.
func Peers() string {
	mu.Lock()
	n := cur
	mu.Unlock()
	if n == nil || n.server == nil {
		return "[]"
	}
	lc, err := n.server.LocalClient()
	if err != nil {
		return "[]"
	}
	ctx, cancel := context.WithTimeout(context.Background(), peersTimeout)
	defer cancel()
	st, err := lc.Status(ctx)
	if err != nil {
		return "[]"
	}
	out := make([]Peer, 0, len(st.Peer))
	for _, p := range st.Peer {
		ips := make([]string, 0, len(p.TailscaleIPs))
		for _, ip := range p.TailscaleIPs {
			ips = append(ips, ip.String())
		}
		name := p.HostName
		if name == "" {
			name = strings.TrimSuffix(p.DNSName, ".")
		}
		out = append(out, Peer{
			Name:    name,
			DNSName: strings.TrimSuffix(p.DNSName, "."),
			OS:      p.OS,
			IPs:     ips,
			Online:  p.Online,
			Path:    peerPath(p),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	var wg sync.WaitGroup
	for i := range out {
		if !out[i].Online {
			continue
		}
		ip, ok := firstPingIP(out[i].IPs)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(p *Peer, ip netip.Addr) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(context.Background(), peerPingTimeout)
			defer cancel()
			res, err := lc.Ping(pctx, ip, tailcfg.PingDisco)
			if err != nil || res == nil || res.Err != "" || res.LatencySeconds <= 0 {
				return
			}
			p.LatencyMS = res.LatencySeconds * 1000
		}(&out[i], ip)
	}
	wg.Wait()

	b, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// peerPath mirrors the host-side status command's path column: Relay is always set, so
// only an empty CurAddr and PeerRelay means the traffic actually falls back to DERP.
func peerPath(p *ipnstate.PeerStatus) string {
	if !p.Online {
		return ""
	}
	switch {
	case p.CurAddr != "":
		return "direct " + p.CurAddr
	case p.PeerRelay != "":
		return "peer-relay " + p.PeerRelay
	case p.Relay != "":
		return "derp " + p.Relay
	}
	return ""
}

// firstPingIP prefers the IPv4 tailnet address (the one every peer has); falls back to
// the first IPv6 one.
func firstPingIP(ips []string) (netip.Addr, bool) {
	var v6 netip.Addr
	hasV6 := false
	for _, s := range ips {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.IsValid() {
			continue
		}
		if a.Is4() {
			return a, true
		}
		if !hasV6 {
			v6, hasV6 = a, true
		}
	}
	return v6, hasV6
}
