package tailnet

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPeerPrefixRoundTrip(t *testing.T) {
	line := PeerPrefixLine("proof123", "tachi-phone")
	require.True(t, strings.HasPrefix(line, PeerPrefixMagic))
	require.True(t, strings.HasSuffix(line, "\n"))

	peer, ok := ParsePeerPrefix(strings.TrimSuffix(line, "\n"), "proof123")
	require.True(t, ok)
	require.Equal(t, "tachi-phone", peer)
}

func TestPeerPrefixRejectsWrongOrMissingProof(t *testing.T) {
	line := strings.TrimSuffix(PeerPrefixLine("proof123", "tachi-phone"), "\n")

	_, ok := ParsePeerPrefix(line, "other")
	require.False(t, ok, "a wrong proof must not be accepted")
	_, ok = ParsePeerPrefix(line, "")
	require.False(t, ok, "no proof configured means nothing matches")
	_, ok = ParsePeerPrefix("GET /v1/ping HTTP/1.1", "proof123")
	require.False(t, ok)
}

func TestPeerPrefixSanitizesThePeerName(t *testing.T) {
	line := strings.TrimSuffix(PeerPrefixLine("proof", "phone\nwith space\tand-unicode-叶子"), "\n")
	peer, ok := ParsePeerPrefix(line, "proof")
	require.True(t, ok)
	require.NotContains(t, peer, " ")
	require.NotContains(t, peer, "\t")
	require.NotContains(t, peer, "叶")

	// An empty peer name still yields a usable token.
	_, ok = ParsePeerPrefix(strings.TrimSuffix(PeerPrefixLine("proof", "  "), "\n"), "proof")
	require.True(t, ok)
}
