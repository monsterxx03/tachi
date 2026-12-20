//go:build darwin

package httpx

import "os/exec"

// detectSystemProxy reads the system proxy preferences. macOS keeps them in
// the dynamic store (what System Settings → Network → Proxies edits, and what
// Clash/Surge set when you toggle "Set as system proxy"), and `scutil --proxy`
// is the supported way to read them without cgo.
func detectSystemProxy() SystemProxy {
	out, err := exec.Command("scutil", "--proxy").Output()
	if err != nil {
		return SystemProxy{}
	}
	return ParseScutilProxy(string(out))
}
