package main

import (
	"github.com/monsterxx03/tachi/node"
	"github.com/monsterxx03/tachi/tailnet"
)

// tailnetHandle is the embedded Tailscale node this process joined, or nil when the
// feature is off (or its start failed — the failure is logged and the app carries on).
// Guarded by tailnetMu, not mu: it is read by pairing/UI readers and must not wait
// behind the app-wide lock.
func (d *desktopApp) tailnetHandle() *tailnet.Handle {
	d.tailnetMu.Lock()
	defer d.tailnetMu.Unlock()
	return d.tailnet
}

func (d *desktopApp) setTailnet(h *tailnet.Handle) {
	d.tailnetMu.Lock()
	d.tailnet = h
	d.tailnetMu.Unlock()
}

// tailnetNode is the handle as the node package's interface, with a nil handle turned
// into a true nil interface (a typed nil inside an interface would read as "tailnet on").
func (d *desktopApp) tailnetNode() node.Tailnet {
	h := d.tailnetHandle()
	if h == nil {
		return nil
	}
	return h
}
