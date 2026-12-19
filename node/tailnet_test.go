package node

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/pkg/logger"
)

// fakeTailnet is an embedded tailnet with no network behind it: it records dials and
// reports whatever addresses a test gives it, which is all the node's rules look at.
type fakeTailnet struct {
	mu      sync.Mutex
	ips     []string
	dialed  []string
	dialErr error
}

func (f *fakeTailnet) DialContext(_ context.Context, _ string, addr string) (net.Conn, error) {
	f.mu.Lock()
	f.dialed = append(f.dialed, addr)
	err := f.dialErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	a, b := net.Pipe()
	_ = b.Close()
	return a, nil
}

func (f *fakeTailnet) IPs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ips...)
}

func (f *fakeTailnet) setIPs(ips []string) {
	f.mu.Lock()
	f.ips = append([]string(nil), ips...)
	f.mu.Unlock()
}

func TestIsTailnetHost(t *testing.T) {
	yes := []string{"100.64.0.1", "100.98.239.75", "100.127.255.254", "fd7a:115c:a1e0::1", "nas.taild07514.ts.net", "NAS.TAILD07514.TS.NET."}
	no := []string{"192.168.1.2", "10.0.0.1", "100.63.0.1", "100.128.0.1", "nas", "nas.local", "tailnet.example.com"}
	for _, h := range yes {
		require.True(t, isTailnetHost(h), "%s is a tailnet host", h)
	}
	for _, h := range no {
		require.False(t, isTailnetHost(h), "%s is not a tailnet host", h)
	}
}

func TestCardPublishesTailnetAddressOnceUp(t *testing.T) {
	dir := t.TempDir()
	port := freeWildcardPort(t)
	tn := &fakeTailnet{}
	h, err := StartOrAttach(context.Background(), Options{
		DataDir:       dir,
		LocalListen:   "127.0.0.1:0",
		RemoteListen:  "127.0.0.1:" + strconv.Itoa(port),
		AttachTimeout: 3 * time.Second,
		Logger:        logger.New("node-test"),
		Tailnet:       tn,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = h.Close() })

	// The tailnet is on, so the surface serves mTLS even on a loopback listener, and the
	// Card says so. The loopback address is NOT published: it is unreachable from another
	// machine, and a peer would try 127.0.0.1 on itself before the tailnet address.
	card := h.Card()
	require.NotNil(t, card.SecuritySchemes, "a node reachable from the tailnet encrypts and identifies callers")
	require.Empty(t, card.SupportedInterfaces, "nothing is published until the embedded node reports an address")

	// The tailnet address appears as soon as the embedded node reports one, without a restart.
	tn.setIPs([]string{"100.64.1.2"})
	card = h.Card()
	require.Len(t, card.SupportedInterfaces, 1)
	require.Equal(t, "https://100.64.1.2:"+strconv.Itoa(port), card.SupportedInterfaces[0].URL)

	// And the address the Card names is dialled through the tailnet, not the host network.
	c := &remoteClient{tailnet: tn}
	conn, err := c.dialContext(context.Background(), "tcp", "100.64.1.2:"+strconv.Itoa(port))
	require.NoError(t, err)
	_ = conn.Close()
	require.Equal(t, []string{"100.64.1.2:" + strconv.Itoa(port)}, tn.dialed)
}

func TestTailnetNeedsAFixedPortToBePublished(t *testing.T) {
	dir := t.TempDir()
	tn := &fakeTailnet{ips: []string{"100.64.1.2"}}
	h, err := StartOrAttach(context.Background(), Options{
		DataDir:      dir,
		LocalListen:  "127.0.0.1:0",
		RemoteListen: "127.0.0.1:0",
		Logger:       logger.New("node-test"),
		Tailnet:      tn,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = h.Close() })

	// Port 0 gave the kernel a port nobody can name on the tailnet, and the loopback address
	// is not published while the tailnet is on, so the Card names no interface at all. The
	// surface is still mTLS because the tailnet is on.
	card := h.Card()
	require.NotNil(t, card.SecuritySchemes)
	require.Empty(t, card.SupportedInterfaces)
}

func TestDialContextFallsBackToTailnetOnNameResolutionFailure(t *testing.T) {
	tn := &fakeTailnet{}
	c := &remoteClient{tailnet: tn}
	// ".invalid" is reserved and never resolves: the host resolver fails, and the tailnet
	// gets the attempt as the fallback road.
	conn, err := c.dialContext(context.Background(), "tcp", "tachi-peer.invalid:443")
	require.NoError(t, err)
	_ = conn.Close()
	require.Equal(t, []string{"tachi-peer.invalid:443"}, tn.dialed)
}

func TestDialContextDoesNotSendEveryFailureToTailnet(t *testing.T) {
	tn := &fakeTailnet{}
	c := &remoteClient{tailnet: tn}
	// A connection refused on loopback resolved fine on the host network; the tailnet is
	// not a second guess for it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = c.dialContext(ctx, "tcp", addr)
	require.Error(t, err)
	require.Empty(t, tn.dialed)
}
