package browser

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Mode selects how Manager connects to Chrome.
type Mode string

const (
	// ModeManaged launches and owns an isolated headless Chrome with its own
	// profile under ~/.tachi/browser/profile.
	ModeManaged Mode = "managed"
	// ModeAttach connects to the user's already-running daily Chrome over its
	// native remote-debugging endpoint (chrome://inspect/#remote-debugging).
	ModeAttach Mode = "attach"
)

// ParseMode normalizes a config/UI mode string, defaulting to ModeManaged.
func ParseMode(s string) Mode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(ModeAttach):
		return ModeAttach
	default:
		return ModeManaged
	}
}

// ErrAttachNotReady indicates no running Chrome with remote debugging enabled
// could be reached (the user needs to enable chrome://inspect/#remote-debugging
// or click Allow in Chrome).
var ErrAttachNotReady = errors.New("未检测到已开启远程调试的本机 Chrome")

const (
	attachTCPProbeTimeout   = 500 * time.Millisecond
	attachHandshakeTimeout  = 90 * time.Second
)

type attachCandidate struct {
	name     string
	portFile string
}

// attachCandidates returns the standard DevToolsActivePort locations for the
// user's daily Chromium-based browsers on this OS.
func attachCandidates() []attachCandidate {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	switch runtime.GOOS {
	case "darwin":
		base := filepath.Join(home, "Library", "Application Support")
		return []attachCandidate{
			{"Google Chrome", filepath.Join(base, "Google", "Chrome", "DevToolsActivePort")},
			{"Google Chrome Beta", filepath.Join(base, "Google", "Chrome Beta", "DevToolsActivePort")},
			{"Google Chrome Canary", filepath.Join(base, "Google", "Chrome Canary", "DevToolsActivePort")},
			{"Chromium", filepath.Join(base, "Chromium", "DevToolsActivePort")},
			{"Microsoft Edge", filepath.Join(base, "Microsoft Edge", "DevToolsActivePort")},
			{"Brave Browser", filepath.Join(base, "BraveSoftware", "Brave-Browser", "DevToolsActivePort")},
		}
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(home, "AppData", "Local")
		}
		return []attachCandidate{
			{"Google Chrome", filepath.Join(base, "Google", "Chrome", "User Data", "DevToolsActivePort")},
			{"Microsoft Edge", filepath.Join(base, "Microsoft", "Edge", "User Data", "DevToolsActivePort")},
			{"Brave Browser", filepath.Join(base, "BraveSoftware", "Brave-Browser", "User Data", "DevToolsActivePort")},
		}
	default:
		cfg := os.Getenv("XDG_CONFIG_HOME")
		if cfg == "" {
			cfg = filepath.Join(home, ".config")
		}
		return []attachCandidate{
			{"Google Chrome", filepath.Join(cfg, "google-chrome", "DevToolsActivePort")},
			{"Chromium", filepath.Join(cfg, "chromium", "DevToolsActivePort")},
			{"Microsoft Edge", filepath.Join(cfg, "microsoft-edge", "DevToolsActivePort")},
			{"Brave Browser", filepath.Join(cfg, "BraveSoftware", "Brave-Browser", "DevToolsActivePort")},
		}
	}
}

// discoverAttachWSURL locates a live local Chrome debugging WebSocket URL.
// An explicit override (TACHI_BROWSER_CDP_URL or SetAttachURL) wins; otherwise
// it scans the standard browser profile directories for a DevToolsActivePort
// file whose loopback port is actively accepting connections (stale files left
// behind by exited browsers are skipped immediately via a short TCP probe).
func discoverAttachWSURL(override string) (string, error) {
	if u := strings.TrimSpace(override); u != "" {
		return u, nil
	}
	if u := strings.TrimSpace(os.Getenv("TACHI_BROWSER_CDP_URL")); u != "" {
		return u, nil
	}
	var staleFound bool
	for _, cand := range attachCandidates() {
		port, wsPath, err := readDevToolsActivePort(cand.portFile)
		if err != nil {
			continue
		}
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), attachTCPProbeTimeout)
		if err != nil {
			staleFound = true
			continue
		}
		_ = conn.Close()
		return fmt.Sprintf("ws://127.0.0.1:%s%s", port, wsPath), nil
	}
	if staleFound {
		return "", fmt.Errorf("%w：请确认日常 Chrome 已打开，并在 chrome://inspect/#remote-debugging 中勾选允许远程调试", ErrAttachNotReady)
	}
	return "", fmt.Errorf("%w：请先在日常 Chrome 地址栏打开 chrome://inspect/#remote-debugging 并勾选允许远程调试", ErrAttachNotReady)
}
