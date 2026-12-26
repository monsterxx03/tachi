package tailnetgo

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testGateway(t *testing.T) *gateway {
	t.Helper()
	g, err := startGateway(func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = g.close() })
	return g
}

func TestGatewayForwardsToTarget(t *testing.T) {
	var gotPath, gotHost, gotQuery string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotHost, gotQuery = r.URL.Path, r.Host, r.URL.RawQuery
		_, _ = w.Write([]byte("hello from the target"))
	}))
	t.Cleanup(backend.Close)
	target := strings.TrimPrefix(backend.URL, "http://")

	g := testGateway(t)
	url := fmt.Sprintf("http://%s/%s/t/%s/hello/world?q=1", g.addr, g.secret, target)
	res, err := http.Get(url)
	require.NoError(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, "hello from the target", string(body))
	require.Equal(t, "/hello/world", gotPath)
	require.Equal(t, "q=1", gotQuery)
	require.Equal(t, target, gotHost)
}

func TestGatewayRejectsWrongSecretAndBadTarget(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("reachable"))
	}))
	t.Cleanup(backend.Close)
	target := strings.TrimPrefix(backend.URL, "http://")

	g := testGateway(t)

	res, err := http.Get(fmt.Sprintf("http://%s/wrong-secret/t/%s/", g.addr, target))
	require.NoError(t, err)
	_ = res.Body.Close()
	require.Equal(t, http.StatusNotFound, res.StatusCode, "the secret path token is the gate")

	for _, bad := range []string{"nohostport", "host:notaport", "host:0", "host:99999", "/onlyslash"} {
		res, err := http.Get(fmt.Sprintf("http://%s/%s/t/%s/", g.addr, g.secret, bad))
		require.NoError(t, err)
		_ = res.Body.Close()
		require.Equal(t, http.StatusBadRequest, res.StatusCode, "target %q must be rejected", bad)
	}
}

func TestGatewayBareTargetGoesToRoot(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(backend.Close)
	target := strings.TrimPrefix(backend.URL, "http://")

	g := testGateway(t)
	res, err := http.Get(fmt.Sprintf("http://%s/%s/t/%s", g.addr, g.secret, target))
	require.NoError(t, err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, "/", string(body))
}

// The mobile app's live stream is a WebSocket: the gateway must carry the Upgrade
// handshake and tunnel bytes both ways, not just plain JSON requests.
func TestGatewayTunnelsWebSocketUpgrade(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "not an upgrade", http.StatusBadRequest)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = buf.Flush()
		_, _ = io.Copy(conn, buf)
	}))
	t.Cleanup(backend.Close)
	target := strings.TrimPrefix(backend.URL, "http://")

	g := testGateway(t)
	conn, err := net.DialTimeout("tcp", g.addr, 5*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	req := fmt.Sprintf("GET /%s/t/%s/v1/ws?token=t HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n",
		g.secret, target, g.addr)
	_, err = conn.Write([]byte(req))
	require.NoError(t, err)

	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, status, "101")
	for {
		line, err := br.ReadString('\n')
		require.NoError(t, err)
		if line == "\r\n" {
			break
		}
	}

	_, err = conn.Write([]byte("ping-through-tunnel"))
	require.NoError(t, err)
	got := make([]byte, len("ping-through-tunnel"))
	_, err = io.ReadFull(br, got)
	require.NoError(t, err)
	require.Equal(t, "ping-through-tunnel", string(got))
}

func TestStartWithoutStateDirFailsReadably(t *testing.T) {
	out, err := Start("", "tskey-auth-x", "tachi-phone", "")
	require.Error(t, err)
	var st State
	require.NoError(t, json.Unmarshal([]byte(out), &st))
	require.False(t, st.Running)
	require.Contains(t, st.Error, "state directory")
	require.True(t, json.Valid([]byte(Status())), "Status always returns valid JSON")
}

func TestWakeWhenStoppedReturnsValidJSON(t *testing.T) {
	Stop()
	out := Wake()
	var st State
	require.NoError(t, json.Unmarshal([]byte(out), &st))
	require.False(t, st.Running)
}

func TestGatewayCloseIsImmediateWithHangingRequest(t *testing.T) {
	unblock := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(unblock)
		backend.Close()
	})
	target := strings.TrimPrefix(backend.URL, "http://")

	g := testGateway(t)
	started := make(chan struct{})
	go func() {
		close(started)
		_, _ = http.Get(fmt.Sprintf("http://%s/%s/t/%s/hang", g.addr, g.secret, target))
	}()
	<-started
	time.Sleep(30 * time.Millisecond)

	t0 := time.Now()
	require.NoError(t, g.close())
	require.Less(t, time.Since(t0), 500*time.Millisecond, "gateway close must not wait for hung requests")
}
