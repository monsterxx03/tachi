package tailnet

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/pkg/fileutil"
)

// localInfo is what the hosting process publishes for the other Tachi processes on this
// machine: where its loopback SOCKS5 proxy listens, the credential that proxy wants, and
// the tailnet addresses once the node is up. It is private (0600) because it carries
// that credential.
//
// Like the node's local.json it is never removed on shutdown: the next host overwrites
// it, and the instance id is what tells a reader whether the file still describes the
// process that is answering.
type localInfo struct {
	InstanceID string `json:"instance_id"`
	APIVersion int    `json:"api_version"`
	Addr       string `json:"addr"`
	ProxyUser  string `json:"proxy_user"`
	ProxyCred  string `json:"proxy_cred"`
	// LocalAPICred is what the host's loopback LocalAPI wants as the Basic-auth
	// password (with the Sec-Tailscale: localapi header). It sits in the same 0600
	// file as the proxy credential because both are this machine's own business and
	// the status command — another Tachi process — has to be able to ask the host
	// what its tailnet looks like. Optional on read: a file written by a host that
	// did not publish it simply has no LocalAPI status.
	LocalAPICred string `json:"local_api_cred,omitempty"`
	// Proof is the random secret the tailnet forwarder writes into the mobile
	// forward's TAILNET-PEER line (peer.go). The phone interface on this machine reads
	// it to tell a tailnet-forwarded connection from a LAN or local one. Optional on
	// read so a file written by an older host still parses.
	Proof     string    `json:"proof,omitempty"`
	Hostname  string    `json:"hostname,omitempty"`
	IPs       []string  `json:"ips,omitempty"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
}

func (info *localInfo) validate() error {
	switch {
	case info.InstanceID == "":
		return fmt.Errorf("tailnet: local info has no instance_id")
	case info.APIVersion == 0:
		return fmt.Errorf("tailnet: local info has no api_version")
	case info.ProxyUser == "":
		return fmt.Errorf("tailnet: local info has no proxy_user")
	case info.ProxyCred == "":
		return fmt.Errorf("tailnet: local info has no proxy_cred")
	}
	if _, _, err := net.SplitHostPort(info.Addr); err != nil {
		return fmt.Errorf("tailnet: local info addr %q: %w", info.Addr, err)
	}
	return nil
}

func readLocalInfo(dir string) (*localInfo, error) {
	var info localInfo
	if err := fileutil.ReadJSON(filepath.Join(dir, localFileName), &info); err != nil {
		return nil, err
	}
	if err := info.validate(); err != nil {
		return nil, err
	}
	return &info, nil
}

// publishLocalInfo is the ONE write path for tailnet.json: atomic, private, and the
// only place that knows the file's name.
func publishLocalInfo(dir string, info *localInfo) error {
	if err := info.validate(); err != nil {
		return err
	}
	if err := fileutil.AtomicWriteJSONPrivate(filepath.Join(dir, localFileName), info); err != nil {
		return fmt.Errorf("tailnet: publish local info: %w", err)
	}
	return nil
}

func newRandomHex(nbytes int) string {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand never fails in practice; a zero value would still be a
		// credential, so make the failure loud rather than silently weak.
		panic(fmt.Sprintf("tailnet: random: %v", err))
	}
	return hex.EncodeToString(b)
}

// defaultHostname is the device name a machine takes on the tailnet: the configured
// one (sanitized to a DNS label), or one derived from the OS hostname.
func defaultHostname(configured string) string {
	if s := strings.TrimSpace(configured); s != "" {
		return sanitizeHostname(s, "tachi")
	}
	osName, _ := os.Hostname()
	return "tachi-" + sanitizeHostname(osName, "node")
}

// sanitizeHostname turns an OS hostname into a DNS label a tailnet device can take:
// lowercase letters, digits and hyphens, no leading or trailing hyphen, at most 63
// characters. Empty input yields the fallback.
func sanitizeHostname(name, fallback string) string {
	var b strings.Builder
	lastHyphen := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastHyphen = false
		case r == '-' || r == '_' || r == '.' || r == ' ':
			if b.Len() > 0 && !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 63 {
		out = strings.Trim(out[:63], "-")
	}
	if out == "" {
		return fallback
	}
	return out
}
