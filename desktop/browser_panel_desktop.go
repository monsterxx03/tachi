//go:build !headless

package main

// browserPanelAvailable reports whether this host has the browser panel that
// the managed-browser tools draw into. Only the windowed desktop app does; the
// headless host compiles the same session runtime but has nowhere to show the
// browser, so its agents must not register the tools (see agent_driver.go).
func browserPanelAvailable() bool { return true }
