package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/tailnet"
)

// rawMobileRequest sends one HTTP request over a raw connection, optionally prefixed
// with the tailnet forwarder's identity line (the way the embedded node forwards it).
func rawMobileRequest(t *testing.T, addr, prefix, method, path string) (int, map[string]any) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	raw := fmt.Sprintf("%s%s %s HTTP/1.1\r\nHost: tachi\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", prefix, method, path)
	if _, err := c.Write([]byte(raw)); err != nil {
		t.Fatalf("write: %v", err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// TestMobilePairOnlyOverTailnet pins the trust rule of the tailnet auto-pairing endpoint:
// POST /v1/pair needs no bearer token, but only a connection that carries the tailnet
// forwarder's signed TAILNET-PEER line may use it. A plain HTTP request (the LAN path)
// or a forged line with the wrong proof is refused.
func TestMobilePairOnlyOverTailnet(t *testing.T) {
	d, _ := newMobileApp(t)
	m := newMobileServer(d, "secret-token")
	const proof = "proof-xyz"
	m.peerProof = func() string { return proof }

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	wrapped := &tailnetPrefixListener{Listener: ln, proof: func() string { return proof }}
	srv := &http.Server{Handler: m.handler(), ConnContext: mobileConnContext}
	go func() { _ = srv.Serve(wrapped) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := ln.Addr().String()

	// LAN / loopback: no identity line -> refused.
	res, err := http.Post("http://"+addr+"/v1/pair", "", nil)
	if err != nil {
		t.Fatalf("plain POST: %v", err)
	}
	var refused map[string]any
	_ = json.NewDecoder(res.Body).Decode(&refused)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden || refused["error"] != "tailnet_only" {
		t.Fatalf("plain /v1/pair = %d %v, want 403 tailnet_only", res.StatusCode, refused)
	}

	// Through the tailnet forwarder, with the right proof: the token comes back.
	code, out := rawMobileRequest(t, addr, tailnet.PeerPrefixLine(proof, "tachi-phone"), "POST", "/v1/pair")
	if code != http.StatusOK || out["token"] != "secret-token" {
		t.Fatalf("tailnet /v1/pair = %d %v, want 200 with token", code, out)
	}
	if out["ok"] != true || out["deviceId"] == "" {
		t.Fatalf("tailnet /v1/pair answer = %v, want ok and deviceId", out)
	}

	// A forged line (wrong proof) is just a plain connection: refused.
	code, out = rawMobileRequest(t, addr, tailnet.PeerPrefixLine("wrong-proof", "tachi-phone"), "POST", "/v1/pair")
	if code != http.StatusForbidden || out["error"] != "tailnet_only" {
		t.Fatalf("forged /v1/pair = %d %v, want 403 tailnet_only", code, out)
	}

	// Ordinary endpoints keep working over a prefixed connection (the line is consumed,
	// the HTTP request underneath is intact).
	code, out = rawMobileRequest(t, addr, tailnet.PeerPrefixLine(proof, "tachi-phone"), "GET", "/v1/ping")
	if code != http.StatusOK || out["ok"] != true || out["name"] != "tachi-desktop" {
		t.Fatalf("prefixed /v1/ping = %d %v, want 200", code, out)
	}
	if strings.Contains(fmt.Sprint(out), "token") {
		t.Fatalf("ping leaked the token: %v", out)
	}
}
