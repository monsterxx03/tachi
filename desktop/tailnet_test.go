package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/flock"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/tailnet"
)

// embeddedTailnetForTest builds an attached tailnet handle whose published info names
// one tailnet address, without starting a real embedded node: the lock is held by this
// test (so StartOrAttach attaches instead of hosting) and the file is what the host
// would have published.
func embeddedTailnetForTest(t *testing.T, ips ...string) *tailnet.Handle {
	t.Helper()
	dir := t.TempDir()
	lock, err := flock.TryAcquire(filepath.Join(dir, "tailnet.lock"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Release() })

	info := map[string]any{
		"instance_id": "test", "api_version": 1,
		"addr": "127.0.0.1:1", "proxy_user": "tsnet", "proxy_cred": "cred",
		"hostname": "tachi-test", "ips": ips,
	}
	b, err := json.Marshal(info)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tailnet.json"), b, 0o600))

	h, err := tailnet.StartOrAttach(context.Background(), tailnet.Options{
		Enabled: true, DataDir: dir, Logger: logger.New("desktop-test"),
	})
	require.NoError(t, err)
	require.NotNil(t, h)
	return h
}

// TestPairingAddsEmbeddedTailnetCandidate: the embedded tailnet node is userspace, so
// its address appears on no OS interface — the pairing list has to add it explicitly.
// It joins the list as one MORE candidate of the tailscale kind, after the LAN ones,
// and can be chosen as the address the QR uses.
func TestPairingAddsEmbeddedTailnetCandidate(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	d := newTestApp()
	d.setTailnet(embeddedTailnetForTest(t, "100.64.9.9"))

	vo := (&AgentService{desk: d}).GetMobilePairing()
	idx := -1
	for i, c := range vo.Candidates {
		if c.Interface == tailnetCandidateInterface {
			idx = i
			require.Equal(t, "100.64.9.9", c.Address)
			require.Equal(t, pairingKindTailscale, c.Kind)
			require.Equal(t, "Tailscale", c.Label)
			require.Equal(t, "http://100.64.9.9:"+defaultMobilePairingPort, c.URL)
		}
	}
	require.NotEqual(t, -1, idx, "the embedded tailnet address must be a candidate")
	require.Contains(t, vo.URLs, "http://100.64.9.9:"+defaultMobilePairingPort)

	// Everything before it that is not the system's own Tailscale interface is a LAN
	// candidate: the embedded tailnet is an addition after the LAN, never a replacement.
	for i := 0; i < idx; i++ {
		require.True(t, physicalName(vo.Candidates[i].Interface) || vo.Candidates[i].Kind == pairingKindTailscale,
			"candidate %d (%s) is neither LAN nor tailnet", i, vo.Candidates[i].Interface)
	}

	// The reader can pick it as the QR's primary address.
	require.Equal(t, "ok", (&AgentService{desk: d}).SetMobilePairingHost(tailnetCandidateInterface))
	vo = (&AgentService{desk: d}).GetMobilePairing()
	require.Equal(t, tailnetCandidateInterface, vo.Interface)
	require.Equal(t, "http://100.64.9.9:"+defaultMobilePairingPort, vo.URL)
	require.Equal(t, "http://100.64.9.9:"+defaultMobilePairingPort, vo.URLs[0])
}

// TestPairingWithoutTailnetIsUnchanged: with no embedded node the candidates are the
// OS interfaces alone — the feature being off adds nothing.
func TestPairingWithoutTailnetIsUnchanged(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	d := newTestApp()
	for _, c := range d.mobileCandidates(defaultMobilePairingPort) {
		require.NotEqual(t, tailnetCandidateInterface, c.Interface)
	}
}
