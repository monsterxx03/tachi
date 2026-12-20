package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/monsterxx03/tachi/tailnet"
)

// The phone interface's listener has to tell two kinds of connections apart:
//
//   - a LAN / loopback client (the ordinary QR-code pairing, curl, tests) — has a token;
//   - a connection that arrived through the embedded tailnet node's forward (the phone
//     pairing itself without a QR code, POST /v1/pair) — has no token yet, but carries
//     the forwarder's TAILNET-PEER line (tailnet.PeerPrefixLine): a per-host secret
//     published in tailnet.json plus the peer's tailnet name.
//
// The forward is a plain TCP pipe (WebSocket, uploads, range requests all pass through),
// so the identity rides in the byte stream as one line before the HTTP request. The
// listener below peeks for the magic word without consuming anything when it is absent:
// ordinary HTTP requests start with GET/POST/… and pass untouched.

// tailnetConnCtxKey carries the accepted net.Conn into the request context so a handler
// can ask which tailnet peer opened it (the prefix is only parsed once the first Read
// has happened, which is before the handler runs).
type tailnetConnCtxKey struct{}

// mobileConnContext is the http.Server ConnContext for the phone interface.
func mobileConnContext(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, tailnetConnCtxKey{}, c)
}

// tailnetPrefixListener wraps the phone interface's TCP listener with prefix parsing.
type tailnetPrefixListener struct {
	net.Listener
	// proof is read per accepted connection: a process attached to a host that restarts
	// sees the new host's proof in tailnet.json without restarting itself.
	proof func() string
}

func (l *tailnetPrefixListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &tailnetPeerConn{Conn: c, r: bufio.NewReader(c), proof: l.proof}, nil
}

// tailnetPeerConn is one accepted connection; its first Read looks for the forwarder's
// identity line and consumes it when the proof matches.
type tailnetPeerConn struct {
	net.Conn
	r      *bufio.Reader
	proof  func() string
	parsed bool
	peer   string
}

func (c *tailnetPeerConn) Read(p []byte) (int, error) {
	if !c.parsed {
		c.parsed = true
		c.parsePrefix()
	}
	return c.r.Read(p)
}

// TailnetPeer is the verified tailnet peer behind this connection, or "" for a LAN or
// loopback connection. Valid once the first Read has happened (the HTTP server has read
// the request line by the time any handler runs).
func (c *tailnetPeerConn) TailnetPeer() string {
	if !c.parsed {
		c.parsed = true
		c.parsePrefix()
	}
	return c.peer
}

func (c *tailnetPeerConn) parsePrefix() {
	magic := tailnet.PeerPrefixMagic
	// Peek only the magic word: nothing is consumed when it is absent, so every ordinary
	// HTTP request (GET, POST, …) is passed through untouched. The first line of a normal
	// request is always longer than the magic word.
	head, err := c.r.Peek(len(magic))
	if err != nil || string(head) != magic {
		return
	}
	line, err := c.r.ReadString('\n')
	if err != nil {
		return
	}
	proof := ""
	if c.proof != nil {
		proof = c.proof()
	}
	raw := strings.TrimRight(line, "\r\n")
	if peer, ok := tailnet.ParsePeerPrefix(raw, proof); ok {
		c.peer = peer
	}
}

// tailnetPeerOf returns the verified tailnet peer behind this request, or "".
func tailnetPeerOf(r *http.Request) string {
	c, _ := r.Context().Value(tailnetConnCtxKey{}).(net.Conn)
	if pc, ok := c.(*tailnetPeerConn); ok {
		return pc.TailnetPeer()
	}
	return ""
}
