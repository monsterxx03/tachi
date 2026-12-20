//go:build headless

package main

// browserPanelAvailable reports whether this host has the browser panel that
// the managed-browser tools draw into. The headless host has no window, so it
// never registers the tools even when config.browser.enabled is set.
func browserPanelAvailable() bool { return false }
