package tailnet

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/config"
)

func statusConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Tailnet.Enabled = true
	cfg.Tailnet.AuthKey = "tskey-auth-secret-value"
	cfg.Tailnet.Hostname = "tachi-test"
	cfg.Node.Enabled = true
	cfg.Node.Listen = "0.0.0.0:7080"
	cfg.Mobile.Enabled = true
	cfg.Mobile.Listen = "0.0.0.0:8787"
	return cfg
}

func TestReadReportForwardsAndDisabled(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	rep := ReadReport(context.Background(), statusConfig())
	require.True(t, rep.Enabled)
	require.True(t, rep.AuthKeySet)
	require.Equal(t, "tachi-test", rep.Hostname)
	require.Equal(t, []Forward{
		{Port: 7080, Target: "127.0.0.1:7080"},
		{Port: 8787, Target: "127.0.0.1:8787", Mobile: true},
	}, rep.Forwards)

	cfg := &config.Config{}
	rep = ReadReport(context.Background(), cfg)
	require.False(t, rep.Enabled)
	var buf bytes.Buffer
	rep.WriteText(&buf)
	require.Contains(t, buf.String(), "disabled")
	require.Nil(t, ReadReport(context.Background(), nil).IPs)
}

func TestReadReportRunningAsksTheHostLocalAPI(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	var (
		mu     sync.Mutex
		pinged = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(localAPIHeader) != localAPIHeaderVal {
			t.Errorf("missing %s header", localAPIHeader)
		}
		_, pass, ok := r.BasicAuth()
		if !ok || pass != "local-api-cred" {
			t.Errorf("bad basic auth: ok=%v pass=%q", ok, pass)
		}
		switch r.URL.Path {
		case localAPIStatusPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
			"BackendState":"Running",
			"TailscaleIPs":["100.64.0.5","fd7a:115c:a1e0::5"],
			"Peer":{
				"k-b":{"HostName":"tachi-b","OS":"linux","TailscaleIPs":["100.64.0.2"],"Online":true,"CurAddr":"192.168.1.2:41641","Relay":"hkg"},
				"k-c":{"HostName":"tachi-c","OS":"linux","TailscaleIPs":["100.64.0.3"],"Online":true,"PeerRelay":"45.147.26.35:40000:vni:19","Relay":"sfo"},
				"k-d":{"HostName":"tachi-d","OS":"linux","TailscaleIPs":["100.64.0.4"],"Online":true,"Relay":"lax"},
				"k-a":{"HostName":"tachi-a","OS":"macOS","TailscaleIPs":["100.64.0.1"],"Online":false,"Relay":"tok"}
			}
		}`))
		case localAPIPingPath:
			if r.Method != http.MethodPost {
				t.Errorf("ping method = %s, want POST", r.Method)
			}
			if got := r.URL.Query().Get("type"); got != "disco" {
				t.Errorf("ping type = %q, want disco", got)
			}
			ip := r.URL.Query().Get("ip")
			mu.Lock()
			pinged[ip]++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"IP":"` + ip + `","LatencySeconds":0.005}`))
		default:
			t.Errorf("unexpected local API path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	require.NoError(t, publishLocalInfo(config.TailnetDir(), &localInfo{
		InstanceID: newRandomHex(8), APIVersion: APIVersion,
		Addr: strings.TrimPrefix(srv.URL, "http://"), ProxyUser: socksUsername, ProxyCred: "proxy-cred",
		LocalAPICred: "local-api-cred", Hostname: "tachi-published", IPs: []string{"100.64.0.5"},
		PID: os.Getpid(),
	}))

	rep := ReadReport(context.Background(), statusConfig())
	require.True(t, rep.Running)
	require.Equal(t, os.Getpid(), rep.HostPID)
	require.Equal(t, "tachi-published", rep.Hostname)
	require.Empty(t, rep.Error)
	require.Equal(t, "Running", rep.BackendState)
	require.Equal(t, []string{"100.64.0.5", "fd7a:115c:a1e0::5"}, rep.IPs)
	require.Len(t, rep.Peers, 4)
	require.Equal(t, "tachi-a", rep.Peers[0].Hostname)
	require.False(t, rep.Peers[0].Online)
	require.Empty(t, rep.Peers[0].Path, "an offline peer has no path, even though Relay is set")
	require.Zero(t, rep.Peers[0].LatencyMS, "offline peers are not measured")
	require.Equal(t, "tachi-b", rep.Peers[1].Hostname)
	require.True(t, rep.Peers[1].Online)
	require.Equal(t, "direct 192.168.1.2:41641", rep.Peers[1].Path)
	require.Equal(t, "tachi-c", rep.Peers[2].Hostname)
	require.Equal(t, "peer-relay 45.147.26.35:40000:vni:19", rep.Peers[2].Path)
	require.Equal(t, "tachi-d", rep.Peers[3].Hostname)
	require.Equal(t, "derp lax", rep.Peers[3].Path, "DERP is the path only when neither CurAddr nor PeerRelay is set")
	for _, p := range rep.Peers[1:] {
		require.InDelta(t, 5.0, p.LatencyMS, 0.01)
	}
	require.Equal(t, map[string]int{"100.64.0.2": 1, "100.64.0.3": 1, "100.64.0.4": 1}, pinged,
		"every online peer is pinged once, and only online peers")

	var buf bytes.Buffer
	rep.WriteText(&buf)
	out := buf.String()
	require.Contains(t, out, "tachi-published")
	require.Contains(t, out, "100.64.0.5")
	require.Contains(t, out, "tachi-b")
	require.Contains(t, out, "5.0ms")
	require.Contains(t, out, "direct 192.168.1.2:41641")
	require.Contains(t, out, "peer-relay 45.147.26.35:40000:vni:19")
	require.Contains(t, out, "derp lax")
	// Credentials never appear in the printed report — only "configured".
	require.NotContains(t, out, "local-api-cred")
	require.NotContains(t, out, "proxy-cred")
	require.NotContains(t, out, "tskey-auth-secret-value")
	require.Contains(t, out, "auth key:  configured")
}

func TestReadReportNotRunningAndStaleHost(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	// Nothing published: enabled, not running, and not an error.
	rep := ReadReport(context.Background(), statusConfig())
	require.True(t, rep.Enabled)
	require.False(t, rep.Running)
	require.Empty(t, rep.Error)

	// A file left behind by a dead host must not be reported as a live node.
	require.NoError(t, publishLocalInfo(config.TailnetDir(), &localInfo{
		InstanceID: newRandomHex(8), APIVersion: APIVersion,
		Addr: "127.0.0.1:1", ProxyUser: socksUsername, ProxyCred: "c",
		Hostname: "tachi-dead", IPs: []string{"100.64.9.9"}, PID: 0,
	}))
	rep = ReadReport(context.Background(), statusConfig())
	require.False(t, rep.Running)
	require.Empty(t, rep.IPs)
}

func TestReadReportReportsLocalAPIFailure(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	require.NoError(t, publishLocalInfo(config.TailnetDir(), &localInfo{
		InstanceID: newRandomHex(8), APIVersion: APIVersion,
		Addr: strings.TrimPrefix(srv.URL, "http://"), ProxyUser: socksUsername, ProxyCred: "c",
		LocalAPICred: "wrong", Hostname: "tachi-x", IPs: []string{"100.64.0.5"}, PID: os.Getpid(),
	}))
	rep := ReadReport(context.Background(), statusConfig())
	require.True(t, rep.Running)
	require.Contains(t, rep.Error, "local API")
	require.Equal(t, []string{"100.64.0.5"}, rep.IPs, "the published addresses are still shown")
}
