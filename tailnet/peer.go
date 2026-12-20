package tailnet

import (
	"strings"
)

// PeerPrefixMagic begins the single line the tailnet forwarder writes into a connection
// accepted on the phone interface's forward (Forward.Mobile) before piping it to the
// local listener.
//
// Why a line in the byte stream instead of an HTTP header: that forward is a plain TCP
// pipe — WebSocket upgrades, multipart uploads and range requests all have to pass
// through untouched — so there is no HTTP layer here to add a header to. The phone
// interface's listener peeks for this magic word and consumes the line; anything else
// (every ordinary HTTP request starts with GET/POST/…) is left alone.
//
// The line is `TAILNET-PEER <proof> <peer>\n`: proof is the per-host random secret
// published in tailnet.json (0600) and known to the phone interface on this machine, so a
// LAN or loopback connection cannot forge it; peer is the tailnet device name from
// WhoIs (best effort, for logs).
const PeerPrefixMagic = "TAILNET-PEER "

const (
	maxPeerLabelLen = 128
	fallbackPeer    = "tailnet-peer"
)

// PeerPrefixLine builds the line the forwarder writes in front of a forwarded connection.
func PeerPrefixLine(proof, peer string) string {
	return PeerPrefixMagic + proof + " " + sanitizePeerLabel(peer) + "\n"
}

// ParsePeerPrefix verifies a prefix line (its trailing newline already trimmed) against
// the expected proof and returns the peer name. An empty proof never matches: a host
// that did not publish one simply cannot pair over the tailnet.
func ParsePeerPrefix(line, proof string) (string, bool) {
	if proof == "" || !strings.HasPrefix(line, PeerPrefixMagic) {
		return "", false
	}
	gotProof, peer, ok := strings.Cut(strings.TrimPrefix(line, PeerPrefixMagic), " ")
	if !ok || gotProof != proof {
		return "", false
	}
	peer = strings.TrimSpace(peer)
	if peer == "" {
		return "", false
	}
	return peer, true
}

// sanitizePeerLabel keeps the line one printable, whitespace-free token.
func sanitizePeerLabel(peer string) string {
	peer = strings.TrimSpace(peer)
	var b strings.Builder
	for _, r := range peer {
		if r > ' ' && r < 0x7f {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return fallbackPeer
	}
	if len(out) > maxPeerLabelLen {
		out = out[:maxPeerLabelLen]
	}
	return out
}
