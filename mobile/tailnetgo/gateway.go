package tailnetgo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"
)

const (
	// targetPathPrefix is the path under the secret token that names the tailnet
	// destination: /<secret>/t/<host>:<port>/<rest>.
	targetPathPrefix = "/t/"
	// gatewayDialTimeout bounds one dial from the gateway into the tailnet.
	gatewayDialTimeout = 15 * time.Second
)

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type targetKey struct{}

// gateway is a loopback HTTP reverse proxy into the tailnet node.
//
// Why a proxy at all: React Native's fetch/WebSocket/upload stack talks plain TCP to a
// URL and has no per-request dialer. A local HTTP server on 127.0.0.1 whose outgoing
// connections go through tsnet lets every existing mobile request keep its shape; the
// only change on the JS side is the base URL of tailnet addresses. The path carries an
// unguessable secret token so another app on the same phone cannot use the proxy.
type gateway struct {
	secret string
	addr   string
	ln     net.Listener
	tr     *http.Transport
	srv    *http.Server
}

func startGateway(dial dialFunc) (*gateway, error) {
	secret, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, gatewayDialTimeout)
			defer cancel()
			return dial(dctx, network, addr)
		},
		// The mobile API is plain HTTP; a tailnet peer is never expected to speak h2c.
		ForceAttemptHTTP2: false,
	}
	proxy := &httputil.ReverseProxy{
		// Rewrite (not the deprecated Director): the handler has already rewritten
		// URL.Path to the target's path and stashed the destination in the context;
		// all that is left is to point the outgoing request at the tailnet host.
		Rewrite: func(pr *httputil.ProxyRequest) {
			target, _ := pr.In.Context().Value(targetKey{}).(string)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = target
			pr.Out.Host = target
		},
		Transport: tr,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "tailnet: "+err.Error(), http.StatusBadGateway)
		},
	}
	g := &gateway{
		secret: secret,
		addr:   ln.Addr().String(),
		ln:     ln,
		tr:     tr,
		srv: &http.Server{
			Handler:           http.HandlerFunc(gatewayHandler(secret, proxy)),
			ReadHeaderTimeout: 10 * time.Second,
		},
	}
	go func() { _ = g.srv.Serve(ln) }()
	return g, nil
}

// resetIdle drops any pooled keep-alive connections so the next request dials fresh.
func (g *gateway) resetIdle() {
	if g == nil || g.tr == nil {
		return
	}
	g.tr.CloseIdleConnections()
}

// close tears down the loopback proxy immediately. Waiting for graceful Shutdown here
// stalls mobile resume/restart for seconds whenever a pre-sleep WebSocket or request
// is stuck half-open after iOS suspends the process.
func (g *gateway) close() error {
	if g == nil {
		return nil
	}
	if g.tr != nil {
		g.tr.CloseIdleConnections()
	}
	if g.srv == nil {
		return nil
	}
	return g.srv.Close()
}

func gatewayHandler(secret string, proxy *httputil.ReverseProxy) http.HandlerFunc {
	prefix := "/" + secret + targetPathPrefix
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		target, tail, ok := splitTarget(strings.TrimPrefix(r.URL.Path, prefix))
		if !ok {
			http.Error(w, "tailnet: bad target", http.StatusBadRequest)
			return
		}
		r2 := r.Clone(context.WithValue(r.Context(), targetKey{}, target))
		r2.URL.Path = tail
		r2.URL.RawPath = ""
		proxy.ServeHTTP(w, r2)
	}
}

// splitTarget splits "<host>:<port>/<rest>" into the destination and the path to ask it
// for. A request to the bare target ("<host>:<port>") becomes "/".
func splitTarget(rest string) (target, tail string, ok bool) {
	target = rest
	tail = "/"
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		target, tail = rest[:i], rest[i:]
	}
	if !validTarget(target) {
		return "", "", false
	}
	return target, tail, true
}

// validTarget accepts "host:port" where the port is a real TCP port. It rejects
// anything that could turn the proxy into a path-rewriting trick against the target.
func validTarget(target string) bool {
	if target == "" || strings.ContainsAny(target, " \t\r\n") {
		return false
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" {
		return false
	}
	p, err := strconv.Atoi(port)
	if err != nil || p <= 0 || p > 65535 {
		return false
	}
	return true
}

func randomHex(nbytes int) (string, error) {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("tailnet: random: %w", err)
	}
	return hex.EncodeToString(b), nil
}
