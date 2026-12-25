package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/monsterxx03/tachi/agent"
	tachimcp "github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/itest/mcpauth"
	"github.com/monsterxx03/tachi/pkg/logger"
)

// TestMain doubles as the stub MCP server's entry point. A stdio MCP server is a
// subprocess, and the cheapest honest one is this very test binary re-executed:
// the env var makes the child serve MCP over stdin/stdout instead of running
// tests (the same trick the standard library uses for helper processes).
func TestMain(m *testing.M) {
	if os.Getenv(stubServerEnv) == "1" {
		serveStubMCP()
		return
	}
	os.Exit(m.Run())
}

// stubServerEnv marks a re-executed test binary as the stub MCP server.
const stubServerEnv = "TACHI_TEST_MCP_SERVER"

const (
	// stubServer is the stub server's name in the test config.
	stubServer = "stub"
	// stubServerTool is the tool the stub server exposes.
	stubServerTool = "ping"
	// stubRootsTool asks the client for its roots (see serveStubMCP).
	stubRootsTool = "roots"
)

// serveStubMCP runs a minimal MCP server over stdio and exits.
func serveStubMCP() {
	s := server.NewMCPServer("stub", "1.0.0")
	s.AddTool(
		mcp.NewTool(stubServerTool, mcp.WithDescription("ping the stub server")),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("pong"), nil
		},
	)
	// A second tool that ASKS THE CLIENT for its roots: the only way to see, from the server's
	// side, whether the client declared the capability and what it answered. That is exactly
	// what a roots-aware server does before it confines a file operation to a workspace.
	s.AddTool(
		mcp.NewTool(stubRootsTool, mcp.WithDescription("report the roots the client declared")),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := s.RequestRoots(ctx, mcp.ListRootsRequest{})
			if err != nil {
				return mcp.NewToolResultText("error: " + err.Error()), nil
			}
			uris := make([]string, 0, len(res.Roots))
			for _, r := range res.Roots {
				uris = append(uris, r.URI)
			}
			return mcp.NewToolResultText(strings.Join(uris, "\n")), nil
		},
	)
	if err := server.ServeStdio(s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// TestSetMCPServerEnabledNotifiesLiveAgents pins the desktop's mid-session MCP
// toggle: connecting a server must tell the live agents to announce the tools
// they just gained.
//
// The bug this covers: the binding wrote the tools into the shared deferred pool
// and stopped there. The pool is a fact, but the reminder that makes the model
// AWARE of the pool fires at most once per session — so once a conversation was
// past its first turn, enabling a server was invisible and its tools unreachable
// unless the model happened to search for them blind. A real session's debug log
// showed exactly this: a server enabled mid-session produced zero
// "DeferredToolReminder fired" for the rest of the process's life.
func TestSetMCPServerEnabledNotifiesLiveAgents(t *testing.T) {
	d, svc, sid := newMCPToggleApp(t)

	// A live agent bound to the shared manager, with a collector this test can
	// inspect. Its deferred-tools reminder is registered lazily — exactly as in
	// production, where it is attached at agent-build time.
	a := &agent.AIAgent{Config: agent.AgentConfig{
		ToolRegistry: tools.NewRegistry(),
		Logger:       logger.Default(),
		MCPManager:   d.mcp,
	}}
	collector := systemreminder.NewCollector()
	a.SetReminderCollector(collector)

	d.mu.Lock()
	d.runs[sid].agent = a
	d.mu.Unlock()

	// Quiet to begin with: nothing has been loaded, so there is nothing to hint.
	if block := collector.Collect(t.Context(), systemreminder.Context{}); block != "" {
		t.Fatalf("fixture: expected no hint before the toggle, got %q", block)
	}

	if res := svc.SetMCPServerEnabled(stubServer, true); res != "ok" {
		t.Fatalf("SetMCPServerEnabled: %s", res)
	}

	// The tool really did connect...
	if d.mcp.Pool().Get("mcp__"+stubServer+"__"+stubServerTool) == nil {
		t.Fatal("the enabled server's tool should be in the shared pool")
	}

	// ...and the model must be told about it. This is the assertion that fails
	// when the binding only writes the pool.
	block := collector.Collect(t.Context(), systemreminder.Context{})
	if block == "" {
		t.Fatal("enabling a server must notify live agents, or the new tools are never announced")
	}
	if want := "mcp__" + stubServer + "__" + stubServerTool; !strings.Contains(block, want) {
		t.Errorf("expected the new tool %q in the hint, got %q", want, block)
	}
}

// TestSetMCPServerEnabledDisableUnregistersTools pins the cleanup half: turning a
// server off must also drop its tools from the agent's registry and every
// session's discovered set. Leaving them behind lets the model keep calling a
// tool whose server is gone — the same cleanup the TUI's /mcp toggle performs.
func TestSetMCPServerEnabledDisableUnregistersTools(t *testing.T) {
	d, svc, sid := newMCPToggleApp(t)

	a := &agent.AIAgent{Config: agent.AgentConfig{
		ToolRegistry: tools.NewRegistry(),
		Logger:       logger.Default(),
		MCPManager:   d.mcp,
	}}
	// A tool the user had explicitly loaded from this server — the state after a
	// successful MCPSearchTools opt-in.
	fullName := "mcp__" + stubServer + "__" + stubServerTool
	a.RegisterTool(stubNamedTool{name: fullName})

	d.mu.Lock()
	d.runs[sid].agent = a
	d.mu.Unlock()

	if res := svc.SetMCPServerEnabled(stubServer, false); res != "ok" {
		t.Fatalf("SetMCPServerEnabled: %s", res)
	}

	for _, name := range a.ToolNames() {
		if name == fullName {
			t.Error("disabling a server must unregister its tools, or the model keeps calling a dead server")
		}
	}
}

// --- fixtures ---

// newMCPToggleApp builds a desktop app + service whose shared MCP manager has one
// server: a stub served by this test binary over stdio.
func newMCPToggleApp(t *testing.T) (*desktopApp, *AgentService, string) {
	t.Helper()
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	d := newTestApp()
	d.cfg = &config.Config{Language: "en", MCPServers: []config.MCPServerConfig{stubServerConfig(t)}}
	d.mcp = tachimcp.NewManager(t.Context(), d.cfg, logger.Default())
	d.mcp.MarkInitDone()

	const sid = "s1"
	d.runs[sid] = &sessionRun{}
	return d, &AgentService{desk: d}, sid
}

// stubServerConfig configures the stub stdio server: this very test binary re-executed as an
// MCP server (see TestMain).
func stubServerConfig(t *testing.T) config.MCPServerConfig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test binary: %v", err)
	}
	return config.MCPServerConfig{
		Name:    stubServer,
		Type:    config.MCPTransportStdio,
		Command: self,
		Env:     map[string]string{stubServerEnv: "1"},
		// A connect timeout of 0 would expire the context immediately.
		Timeout: config.Duration(30 * time.Second),
	}
}

// stubNamedTool is a minimal tools.Tool for registry fixtures.
type stubNamedTool struct{ name string }

func (s stubNamedTool) Name() string        { return s.name }
func (s stubNamedTool) Description() string { return "stub" }
func (s stubNamedTool) Properties() map[string]tools.PropertySchema {
	return nil
}
func (s stubNamedTool) Required() []string { return nil }
func (s stubNamedTool) Parallel() bool     { return false }
func (s stubNamedTool) ExecuteContext(context.Context, string) (string, error) {
	return "", nil
}

// --- OAuth authorization ---

// newMCPOAuthApp builds a desktop app + service whose shared MCP manager has one HTTP
// server: the mcpauth fixture, which is an authorization server and an OAuth-protected
// MCP endpoint on one loopback origin.
func newMCPOAuthApp(t *testing.T) (*desktopApp, *AgentService, string, *mcpauth.Server) {
	t.Helper()
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	srv, err := mcpauth.New()
	if err != nil {
		t.Fatalf("mcpauth: %v", err)
	}
	t.Cleanup(srv.Close)

	d := newTestApp()
	d.cfg = &config.Config{
		Language: "en",
		MCPServers: []config.MCPServerConfig{{
			Name: oauthServer,
			Type: config.MCPTransportHTTP,
			URL:  srv.MCPURL,
			// A zero timeout expires the connect context immediately.
			Timeout: config.Duration(30 * time.Second),
		}},
	}
	d.mcp = tachimcp.NewManager(t.Context(), d.cfg, logger.Default())
	d.mcp.MarkInitDone()

	const sid = "s1"
	d.runs[sid] = &sessionRun{}
	return d, &AgentService{desk: d}, sid, srv
}

// oauthServer is the fixture's name in the test config.
const oauthServer = "oauth"

// TestAuthorizeMCPServerConnectsAndAnnouncesTheTools is the whole feature in one test:
// the flow runs, the token is used, the tools land in the shared pool and the model is
// told about them.
//
// The browser is the only thing stubbed (a real one would open a window on the machine
// running the tests); everything else — discovery, DCR, PKCE, the loopback callback, the
// token exchange, the authenticated connect — is the real stack against the real fixture.
func TestAuthorizeMCPServerConnectsAndAnnouncesTheTools(t *testing.T) {
	d, svc, sid, srv := newMCPOAuthApp(t)

	orig := tachimcp.BrowserOpener
	tachimcp.BrowserOpener = headlessBrowser()
	t.Cleanup(func() { tachimcp.BrowserOpener = orig })

	// A live agent, so the "these tools exist now" reminder can be observed — the same
	// half of the enable path a manual toggle has to get right.
	a := &agent.AIAgent{Config: agent.AgentConfig{
		ToolRegistry: tools.NewRegistry(),
		Logger:       logger.Default(),
		MCPManager:   d.mcp,
	}}
	collector := systemreminder.NewCollector()
	a.SetReminderCollector(collector)
	d.mu.Lock()
	d.runs[sid].agent = a
	d.mu.Unlock()

	if res := svc.AuthorizeMCPServer(oauthServer); res != "ok" {
		t.Fatalf("AuthorizeMCPServer: %s", res)
	}

	fullName := "mcp__" + oauthServer + "__" + mcpauth.ToolName
	waitForMCP(t, d, oauthServer, fullName)

	if block := collector.Collect(t.Context(), systemreminder.Context{}); !strings.Contains(block, fullName) {
		t.Errorf("authorizing a server must announce its tools, got %q", block)
	}
	// The badge is what the panel draws the button from: after a successful
	// authorization it has to be gone, or the panel keeps asking for something already
	// granted.
	if d.mcpNeedsAuthSnapshot()[oauthServer] {
		t.Error("a connected server must not still be marked as needing authorization")
	}
	// And the token really was exchanged, not merely "no error".
	if len(srv.TokenRequestsDone()) != 1 {
		t.Errorf("expected one token exchange, got %d", len(srv.TokenRequestsDone()))
	}
}

// TestAuthorizeMCPServerRefusesWhatItCannotDo pins the three refusals: they are the
// difference between a button that explains itself and one that appears to do nothing.
func TestAuthorizeMCPServerRefusesWhatItCannotDo(t *testing.T) {
	d, svc, _, _ := newMCPOAuthApp(t)

	if res := svc.AuthorizeMCPServer("nope"); res != "server not found" {
		t.Errorf("unknown server = %q", res)
	}

	// stdio servers have no OAuth flow at all.
	d.cfg.MCPServers = append(d.cfg.MCPServers, config.MCPServerConfig{
		Name: "stub", Type: config.MCPTransportStdio, Command: "/bin/true",
	})
	if res := svc.AuthorizeMCPServer("stub"); !strings.Contains(res, "stdio") {
		t.Errorf("stdio server = %q, want a refusal naming the transport", res)
	}

	// One flow per server: two would race the same callback port and token file.
	if !d.beginMCPAuth(oauthServer) {
		t.Fatal("fixture: the slot should be free")
	}
	defer d.endMCPAuth(oauthServer)
	if res := svc.AuthorizeMCPServer(oauthServer); !strings.Contains(res, "已经") {
		t.Errorf("a second flow = %q, want a refusal", res)
	}
}

// TestListMCPServersOrdersLoadedToolsFirst pins the panel's tool ordering. The pool lists a
// server's tools alphabetically and, under tool search, auto-loads NONE of them — so the row a
// reader opens the panel for is a loaded one, and it belongs at the top instead of somewhere in
// a list of everything the server offers. Stable otherwise, which is what keeps a toggle from
// reshuffling the rows around someone's eyes.
func TestListMCPServersOrdersLoadedToolsFirst(t *testing.T) {
	d, svc, sid := newMCPToggleApp(t)
	d.mu.Lock()
	d.activeID = sid
	d.mu.Unlock()

	if res := svc.SetMCPServerEnabled(stubServer, true); res != "ok" {
		t.Fatalf("SetMCPServerEnabled: %s", res)
	}
	// The stub offers two tools and the pool sorts them ping < roots, so loading the one that
	// sorts LAST is what tells "loaded first" apart from "already in that order".
	loaded := "mcp__" + stubServer + "__" + stubRootsTool
	if res := svc.SetMCPToolEnabled(loaded, true); res != "ok" {
		t.Fatalf("SetMCPToolEnabled: %s", res)
	}

	servers := svc.ListMCPServers()
	if len(servers) != 1 {
		t.Fatalf("expected one server, got %d", len(servers))
	}
	got := make([]string, 0, len(servers[0].Tools))
	for _, tool := range servers[0].Tools {
		got = append(got, tool.ToolName)
	}
	if strings.Join(got, ",") != stubRootsTool+","+stubServerTool {
		t.Errorf("tool order = %v, want [%s %s] (loaded first, the rest in the pool's order)",
			got, stubRootsTool, stubServerTool)
	}
	for _, tool := range servers[0].Tools {
		wantLoaded := tool.ToolName == stubRootsTool
		if tool.Loaded != wantLoaded {
			t.Errorf("%s: loaded = %v, want %v", tool.ToolName, tool.Loaded, wantLoaded)
		}
	}
}

// TestMCPServerNeedingAuthIsVisibleAndSaysSo covers the state this feature exists for:
// a server that answers "authorize me first" MUST be distinguishable from one that is
// simply down, and the enable that discovers it must say what to do about it.
func TestMCPServerNeedingAuthIsVisibleAndSaysSo(t *testing.T) {
	_, svc, _, _ := newMCPOAuthApp(t)

	// No token, so the connect comes back OAuthRequiredError.
	res := svc.SetMCPServerEnabled(oauthServer, true)
	if !strings.Contains(res, "授权") {
		t.Errorf("enabling a server that needs authorization = %q, want the panel's own wording", res)
	}

	servers := svc.ListMCPServers()
	if len(servers) != 1 {
		t.Fatalf("expected one server, got %d", len(servers))
	}
	if !servers[0].NeedsAuth {
		t.Error("the panel has nothing to act on unless the server is marked as needing authorization")
	}
	if servers[0].Connected {
		t.Error("a server that refused the connection is not connected")
	}
}

// TestCompleteMCPServerAuthFromAPastedRedirectURL covers the way through when the
// callback never reaches the app: the browser is open but the redirect cannot be
// delivered, so the user pastes the URL out of the address bar.
//
// It also pins the ordering that makes it work: the running flow is cancelled before the
// exchange, because both ways out spend the same single-use authorization code.
func TestCompleteMCPServerAuthFromAPastedRedirectURL(t *testing.T) {
	d, svc, _, _ := newMCPOAuthApp(t)

	// The "browser" opens the URL but never follows the redirect: it hands the URL to
	// the test instead, which is exactly what a user copying the address bar has.
	authURLs := make(chan string, 1)
	orig := tachimcp.BrowserOpener
	tachimcp.BrowserOpener = func(u string) error {
		select {
		case authURLs <- u:
		default:
		}
		return nil
	}
	t.Cleanup(func() { tachimcp.BrowserOpener = orig })

	if res := svc.AuthorizeMCPServer(oauthServer); res != "ok" {
		t.Fatalf("AuthorizeMCPServer: %s", res)
	}

	var raw string
	select {
	case raw = <-authURLs:
	case <-time.After(15 * time.Second):
		t.Fatal("the flow never reported an authorization URL to the browser")
	}

	if res := svc.CompleteMCPServerAuth(oauthServer, ""); !strings.Contains(res, "粘贴") {
		t.Errorf("an empty paste = %q, want a refusal", res)
	}

	redirect := redirectOf(t, raw)
	if res := svc.CompleteMCPServerAuth(oauthServer, redirect); res != "ok" {
		t.Fatalf("CompleteMCPServerAuth: %s", res)
	}

	fullName := "mcp__" + oauthServer + "__" + mcpauth.ToolName
	waitForMCP(t, d, oauthServer, fullName)
	if d.mcpNeedsAuthSnapshot()[oauthServer] {
		t.Error("the badge must be cleared once the pasted URL produced a token")
	}
}

// waitForMCP waits until the server is connected and its tool is in the shared pool.
//
// The authorization runs in a background goroutine (it waits on a browser and a human),
// so there is no return value to await — the connection IS the completion signal, and it
// is the same fact the panel renders.
func waitForMCP(t *testing.T, d *desktopApp, server, tool string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if d.mcp.IsConnected(server) && d.mcp.Pool().Get(tool) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never connected with %s in the pool", server, tool)
}

// headlessBrowser is the one HTTP GET a browser would make first, with no window.
func headlessBrowser() func(string) error {
	return func(rawURL string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
}

// redirectOf fetches an authorization URL WITHOUT following the redirect and returns the
// Location it points at: what the browser's address bar would show.
func redirectOf(t *testing.T, rawURL string) string {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(rawURL)
	if err != nil {
		t.Fatalf("fetch authorization URL: %v", err)
	}
	defer resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" {
		t.Fatal("the authorization server did not redirect with a code")
	}
	return loc
}

// TestGetMCPToolSchemaFlattensTheContract pins what the panel's tool detail renders: a tool's
// description and one entry per parameter, with the type resolved, the required marks placed,
// and the order stable — the pool's schema is a map, so "the same tool twice" would otherwise
// reshuffle between two opens.
func TestGetMCPToolSchemaFlattensTheContract(t *testing.T) {
	d, svc, _, _ := newMCPOAuthApp(t)

	orig := tachimcp.BrowserOpener
	tachimcp.BrowserOpener = headlessBrowser()
	t.Cleanup(func() { tachimcp.BrowserOpener = orig })

	if res := svc.AuthorizeMCPServer(oauthServer); res != "ok" {
		t.Fatalf("AuthorizeMCPServer: %s", res)
	}
	fullName := "mcp__" + oauthServer + "__" + mcpauth.ToolName
	waitForMCP(t, d, oauthServer, fullName)

	vo := svc.GetMCPToolSchema(fullName)
	if vo.Name != fullName || vo.ToolName != mcpauth.ToolName || vo.Server != oauthServer {
		t.Fatalf("identity: %+v", vo)
	}
	if !strings.Contains(vo.Description, "echo from the mcpauth fixture") {
		t.Errorf("description = %q", vo.Description)
	}
	if len(vo.Parameters) != 1 {
		t.Fatalf("parameters = %+v, want the fixture's one", vo.Parameters)
	}
	p := vo.Parameters[0]
	if p.Name != "text" || p.Type != "string" || !p.Required {
		t.Errorf("parameter = %+v, want a required string named text", p)
	}
	if p.Description != "what to echo back" {
		t.Errorf("parameter description = %q", p.Description)
	}

	// An unknown name is not an error — the panel may be showing a list fetched before a
	// server went away — and it must not come back as a half-filled VO.
	if empty := svc.GetMCPToolSchema("mcp__gone__nope"); empty.Name != "" || len(empty.Parameters) != 0 {
		t.Errorf("unknown tool = %+v, want the zero value", empty)
	}
}

// TestMCPRootsReachTheServer pins the whole capability: Tachi declares `roots`, the server asks
// for it, and the answer is the workspace the process is working in.
//
// It matters because a roots-aware server CONFINES file access to that answer — the official
// chrome-devtools server refuses any path outside it, and, with no roots declared at all,
// allows only the OS temp dir (which is the "not within any of the configured workspace roots"
// failure that sent us here). Nothing about it is visible from Tachi's side, so the assertion
// has to come from the server: the stub's `roots` tool asks the client and reports what it got.
func TestMCPRootsReachTheServer(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	// One per-session manager per session, the way the desktop holds them (sessionRecord reads
	// the RUN's own manager, whose Current() is that session — a single shared manager would
	// report whichever session is current for every run).
	smA := newSessionManagerForTest(t, first)
	smB := newSessionManagerForTest(t, second)
	sidA, sidB := smA.Current().ID, smB.Current().ID

	d := newTestApp()
	d.cfg = &config.Config{MCPServers: []config.MCPServerConfig{stubServerConfig(t)}}
	d.mcp = tachimcp.NewManager(t.Context(), d.cfg, logger.Default())
	// Production wiring (initAgent does exactly this), so the test fails if that line goes.
	d.mcp.SetRootsFunc(d.mcpRoots)
	d.mcp.MarkInitDone()
	d.sm = smA
	d.getRun(sidA).sm = smA
	d.getRun(sidB).sm = smB
	svc := &AgentService{desk: d}

	if res := svc.SetMCPServerEnabled(stubServer, true); res != "ok" {
		t.Fatalf("SetMCPServerEnabled: %s", res)
	}

	dt := d.mcp.Pool().Get("mcp__" + stubServer + "__" + stubRootsTool)
	if dt == nil || dt.Tool == nil {
		t.Fatal("the stub's roots tool is not in the pool")
	}
	out, err := dt.Tool.ExecuteContext(t.Context(), "{}")
	if err != nil {
		t.Fatalf("roots tool: %v", err)
	}

	// Every session's workspace, because ONE connection serves them all: answering with only
	// the displayed session's tree would break a background session the moment the user
	// switched away.
	for _, want := range []string{"file://" + first, "file://" + second} {
		if !strings.Contains(out, want) {
			t.Errorf("server was told %q, want it to include %s", out, want)
		}
	}
}

func TestComputerModeMCPDefaultsOffAndSupportsManualOptIn(t *testing.T) {
	d, svc, sid := newMCPToggleApp(t)
	d.activeID = sid
	t.Cleanup(func() { d.exitComputerMode() })

	// Connect stub globally in normal mode first.
	if res := svc.SetMCPServerEnabled(stubServer, true); res != "ok" {
		t.Fatalf("initial SetMCPServerEnabled: %s", res)
	}
	before := svc.ListMCPServers()
	if len(before) != 1 || !before[0].Connected || len(before[0].Tools) == 0 {
		t.Fatalf("normal mode ListMCPServers = %+v, want connected with tools", before)
	}

	// Entering Computer Mode turns all MCP off by default for this session without
	// disconnecting the shared global connection.
	d.enterComputerMode(sid)
	inCM := svc.ListMCPServers()
	if len(inCM) != 1 || inCM[0].Connected || len(inCM[0].Tools) != 0 {
		t.Fatalf("computer mode default ListMCPServers = %+v, want disconnected/empty tools", inCM)
	}
	if !d.mcp.IsConnected(stubServer) {
		t.Fatal("entering computer mode must not disconnect the global MCP server")
	}
	if got := d.computerModeMCPServers(); len(got) != 0 {
		t.Fatalf("computerModeMCPServers = %v, want empty", got)
	}

	// Manually enabling the server in Computer Mode opts it in for this session only.
	if res := svc.SetMCPServerEnabled(stubServer, true); res != "ok" {
		t.Fatalf("computer mode enable SetMCPServerEnabled: %s", res)
	}
	optedIn := svc.ListMCPServers()
	if len(optedIn) != 1 || !optedIn[0].Connected || len(optedIn[0].Tools) == 0 {
		t.Fatalf("computer mode opted-in ListMCPServers = %+v, want connected with tools", optedIn)
	}
	if got := d.computerModeMCPServers(); len(got) != 1 || got[0] != stubServer {
		t.Fatalf("computerModeMCPServers = %v, want [%s]", got, stubServer)
	}

	// Manually disabling in Computer Mode turns it off for Computer Mode without dropping
	// the global connection used by other sessions.
	if res := svc.SetMCPServerEnabled(stubServer, false); res != "ok" {
		t.Fatalf("computer mode disable SetMCPServerEnabled: %s", res)
	}
	optedOut := svc.ListMCPServers()
	if len(optedOut) != 1 || optedOut[0].Connected || len(optedOut[0].Tools) != 0 {
		t.Fatalf("computer mode opted-out ListMCPServers = %+v, want disconnected/empty tools", optedOut)
	}
	if !d.mcp.IsConnected(stubServer) {
		t.Fatal("disabling MCP inside computer mode must not disconnect the global MCP server")
	}

	// Exiting Computer Mode restores normal-mode visibility immediately.
	d.exitComputerMode()
	after := svc.ListMCPServers()
	if len(after) != 1 || !after[0].Connected || len(after[0].Tools) == 0 {
		t.Fatalf("after exitComputerMode ListMCPServers = %+v, want restored connected with tools", after)
	}
}
