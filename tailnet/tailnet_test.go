package tailnet

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/flock"
	"github.com/monsterxx03/tachi/pkg/logger"
)

func TestDisabledReturnsNil(t *testing.T) {
	h, err := StartOrAttach(context.Background(), Options{DataDir: t.TempDir()})
	require.NoError(t, err)
	require.Nil(t, h)
	// A nil handle must be safe to use everywhere.
	require.False(t, h.Enabled())
	require.False(t, h.Hosting())
	require.Empty(t, h.Hostname())
	require.Empty(t, h.IPs())
	require.NoError(t, h.Close())
	_, err = h.DialContext(context.Background(), "tcp", "100.64.0.1:1")
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestOptionsFromConfigCarriesTheBlockAndForwards(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tailnet.Enabled = true
	cfg.Tailnet.AuthKey = "tskey-auth-abc"
	cfg.Tailnet.Hostname = "tachi-nas"
	cfg.Tailnet.ControlURL = "https://control.example"
	cfg.Node.Enabled = true
	cfg.Node.Listen = "0.0.0.0:7080"
	cfg.Mobile.Enabled = true
	cfg.Mobile.Listen = "0.0.0.0:8787"

	o := OptionsFromConfig(cfg)
	require.True(t, o.Enabled)
	require.Equal(t, "tskey-auth-abc", o.AuthKey)
	require.Equal(t, "tachi-nas", o.Hostname)
	require.Equal(t, "https://control.example", o.ControlURL)
	require.Equal(t, config.TailnetDir(), o.DataDir)
	require.Equal(t, []Forward{
		{Port: 7080, Target: "127.0.0.1:7080"},
		{Port: 8787, Target: "127.0.0.1:8787", Mobile: true},
	}, o.Forwards)
}

func TestForwardsSkipPortsThatCannotBeNamed(t *testing.T) {
	cfg := &config.Config{}
	cfg.Node.Enabled = true
	cfg.Node.Listen = "127.0.0.1:0" // a kernel-chosen port has no name to expose
	cfg.Mobile.Enabled = true
	cfg.Mobile.Listen = "192.168.5.40:8787" // a concrete address keeps its own host as target
	require.Equal(t, []Forward{{Port: 8787, Target: "192.168.5.40:8787", Mobile: true}}, ForwardsFromConfig(cfg))

	cfg.Node.Enabled = false
	cfg.Mobile.Enabled = false
	require.Empty(t, ForwardsFromConfig(cfg))
	require.Empty(t, ForwardsFromConfig(nil))
}

func TestSanitizeHostname(t *testing.T) {
	require.Equal(t, "yejias-macbook-pro", sanitizeHostname("Yejia's MacBook Pro", "x"))
	require.Equal(t, "tachi-node", sanitizeHostname("---", "tachi-node"))
	require.Equal(t, "a-b", sanitizeHostname(" a _ b ", "x"))
	long := sanitizeHostname("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "x")
	require.Len(t, long, 63)
}

func TestLocalInfoRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	info := &localInfo{
		InstanceID: newRandomHex(8), APIVersion: APIVersion,
		Addr: "127.0.0.1:12345", ProxyUser: socksUsername, ProxyCred: "cred", Hostname: "tachi-x",
		IPs: []string{"100.64.1.2"},
	}
	require.NoError(t, publishLocalInfo(dir, info))
	got, err := readLocalInfo(dir)
	require.NoError(t, err)
	require.Equal(t, info, got)

	// Missing credential or address fails validation instead of producing a half-usable proxy.
	require.Error(t, (&localInfo{InstanceID: "x", APIVersion: 1, Addr: "127.0.0.1:1", ProxyUser: "tsnet"}).validate())
	require.Error(t, (&localInfo{InstanceID: "x", APIVersion: 1, Addr: "not-an-addr", ProxyUser: "tsnet", ProxyCred: "c"}).validate())
	require.Error(t, (&localInfo{APIVersion: 1, Addr: "127.0.0.1:1", ProxyUser: "tsnet", ProxyCred: "c"}).validate())
}

// holdTailnetLock makes this test process behave like "another host is running" without
// starting a real tsnet node: the lock is held, and whatever file is written is what the
// host is believed to have published.
func holdTailnetLock(t *testing.T, dir string) {
	t.Helper()
	lock, err := flock.TryAcquire(filepath.Join(dir, lockFileName))
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Release() })
}

func TestAttachBorrowsThePublishedProxy(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir, dataDirPerm))
	holdTailnetLock(t, dir)
	require.NoError(t, publishLocalInfo(dir, &localInfo{
		InstanceID: newRandomHex(8), APIVersion: APIVersion,
		Addr: "127.0.0.1:1", ProxyUser: socksUsername, ProxyCred: "cred",
		Hostname: "tachi-host", IPs: []string{"100.64.1.2"},
	}))

	h, err := StartOrAttach(context.Background(), Options{Enabled: true, DataDir: dir, Logger: logger.New("tailnet-test")})
	require.NoError(t, err)
	require.True(t, h.Enabled())
	require.False(t, h.Hosting(), "a held lock means another process hosts")
	require.Equal(t, "tachi-host", h.Hostname())
	require.Equal(t, []string{"100.64.1.2"}, h.IPs())
	require.NoError(t, h.Close(), "an attached handle owns nothing")

	// The proxy address points at nothing: the dial fails, and it does not hang forever.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = h.DialContext(ctx, "tcp", "100.64.1.2:80")
	require.Error(t, err)
}

// TestForwardPipesToLocalTarget: a tailnet connection accepted on a forward listener is
// piped byte-for-byte to the local target, and both sides are closed when the exchange
// ends. The listener here is a plain loopback one — the pipe logic does not depend on
// tsnet, only on the net.Conn it hands over.
func TestForwardPipesToLocalTarget(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = target.Close() })
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 5)
				if _, err := io.ReadFull(c, buf); err != nil {
					return
				}
				_, _ = c.Write([]byte("echo:" + string(buf)))
			}(c)
		}
	}()

	front, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go forwardLoop(ctx, front, Forward{Target: target.Addr().String()}, nil, "", logger.New("tailnet-test"))
	t.Cleanup(func() { _ = front.Close() })

	conn, err := net.Dial("tcp", front.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(2*time.Second)))
	_, err = conn.Write([]byte("hello"))
	require.NoError(t, err)
	got, err := io.ReadAll(conn)
	require.NoError(t, err)
	require.Equal(t, "echo:hello", string(got), "the answer comes back and the connection ends with the target")
}

func TestAttachWaitsThenReportsUnavailable(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir, dataDirPerm))
	holdTailnetLock(t, dir)

	_, err := StartOrAttach(context.Background(), Options{
		Enabled: true, DataDir: dir, AttachTimeout: 40 * time.Millisecond, Logger: logger.New("tailnet-test"),
	})
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestAttachRejectsBrokenFileFast(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir, dataDirPerm))
	holdTailnetLock(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, localFileName), []byte("{not json"), 0o600))

	start := time.Now()
	_, err := StartOrAttach(context.Background(), Options{
		Enabled: true, DataDir: dir, AttachTimeout: 5 * time.Second, Logger: logger.New("tailnet-test"),
	})
	require.Error(t, err)
	require.False(t, errors.Is(err, ErrUnavailable), "a broken file is not a starting host")
	require.Less(t, time.Since(start), time.Second, "fails fast instead of waiting out the budget")
}
