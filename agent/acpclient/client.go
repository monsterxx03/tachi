// Package acpclient drives an external Agent Client Protocol (ACP) agent
// subprocess over stdio JSON-RPC 2.0, translating its session lifecycle,
// streamed updates, and permission requests for Tachi's agent loop.
package acpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/monsterxx03/tachi/pkg/logger"
)

const (
	defaultInitializeTimeout = 30 * time.Second
	defaultShutdownTimeout   = 5 * time.Second
	defaultCancelTimeout     = 3 * time.Second
	defaultCancelGrace       = 5 * time.Second
	maxStderrBytes           = 16 * 1024
)

// Config holds launch and identity settings for an external ACP agent process.
type Config struct {
	Command               string
	Args                  []string
	Env                   []string
	WorkDir               string
	ClientName            string
	ClientVersion         string
	Logger                *logger.Logger
	EnableFormElicitation bool
}

// PermissionDecision is Tachi's normalized answer to an external agent's
// session/request_permission callback.
type PermissionDecision int

const (
	PermissionDeny PermissionDecision = iota
	PermissionAllowOnce
	PermissionAllowAlways
)

// TurnCallbacks receives streamed notifications, permission prompts, and
// elicitation forms scoped to a single in-flight Prompt call.
type TurnCallbacks struct {
	OnUpdate      func(ctx context.Context, update acp.SessionUpdate)
	OnPermission  func(ctx context.Context, req acp.RequestPermissionRequest) (PermissionDecision, error)
	OnElicitation func(ctx context.Context, req acp.UnstableCreateElicitationRequest) (acp.UnstableCreateElicitationResponse, error)
}

type openSession struct {
	cwd            string
	additionalDirs []string
	mcpFingerprint string
	configOptions  []acp.SessionConfigOption
	appliedModel   string
	appliedThought string
}

// tailBuffer keeps the trailing maxStderrBytes written to a subprocess's stderr
// so startup or crash errors carry actionable CLI output (e.g. login hints).
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newTailBuffer(maxBytes int) *tailBuffer {
	return &tailBuffer{max: maxBytes}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(bytes.ToValidUTF8(b.buf, nil)))
}

// Client manages a single external ACP agent connection (subprocess or pipe)
// and multiplexes sessions over it.
type Client struct {
	cfg    Config
	log    *logger.Logger
	cmd    *exec.Cmd
	stdin  io.Closer
	stderr *tailBuffer
	conn   *acp.ClientSideConnection
	caps   acp.AgentCapabilities
	info   *acp.Implementation

	mu       sync.Mutex
	sessions map[string]openSession
	turns    map[string]TurnCallbacks

	closed      atomic.Bool
	desynced    atomic.Bool
	cancelGrace time.Duration
	closeOnce   sync.Once
	closeErr    error
}

// Start spawns the configured ACP subprocess and completes the Initialize
// handshake. Call Close to shut the subprocess down cleanly.
func Start(ctx context.Context, cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, errors.New("acpclient: command is empty")
	}
	cmd := exec.Command(cfg.Command, cfg.Args...)
	if len(cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), cfg.Env...)
	}
	if cfg.WorkDir != "" {
		if st, err := os.Stat(cfg.WorkDir); err == nil && st.IsDir() {
			cmd.Dir = cfg.WorkDir
		}
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acpclient: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acpclient: stdout pipe: %w", err)
	}
	stderr := newTailBuffer(maxStderrBytes)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acpclient: start %q: %w", cfg.Command, err)
	}

	c := newClient(cfg, stdin, stderr, cmd)
	c.conn = acp.NewClientSideConnection(&clientHandler{c: c}, stdin, stdout)

	initCtx, cancel := context.WithTimeout(ctx, defaultInitializeTimeout)
	defer cancel()
	if err := c.initialize(initCtx); err != nil {
		c.killProcess()
		_ = cmd.Wait()
		return nil, c.wrapError("initialize", err)
	}
	return c, nil
}

// NewWithStreams initializes an ACP Client over an existing reader/writer pair
// (used by unit tests running an in-process AgentSideConnection over io.Pipe).
func NewWithStreams(ctx context.Context, cfg Config, toAgent io.WriteCloser, fromAgent io.Reader) (*Client, error) {
	c := newClient(cfg, toAgent, nil, nil)
	c.conn = acp.NewClientSideConnection(&clientHandler{c: c}, toAgent, fromAgent)

	initCtx, cancel := context.WithTimeout(ctx, defaultInitializeTimeout)
	defer cancel()
	if err := c.initialize(initCtx); err != nil {
		_ = toAgent.Close()
		return nil, err
	}
	return c, nil
}

func newClient(cfg Config, stdin io.Closer, stderr *tailBuffer, cmd *exec.Cmd) *Client {
	lg := cfg.Logger
	if lg == nil {
		lg = logger.New("acpclient")
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "tachi"
	}
	if cfg.ClientVersion == "" {
		cfg.ClientVersion = "dev"
	}
	return &Client{
		cfg:         cfg,
		log:         lg,
		cmd:         cmd,
		stdin:       stdin,
		stderr:      stderr,
		sessions:    make(map[string]openSession),
		turns:       make(map[string]TurnCallbacks),
		cancelGrace: defaultCancelGrace,
	}
}

func (c *Client) initialize(ctx context.Context) error {
	var caps acp.ClientCapabilities
	if c.cfg.EnableFormElicitation {
		caps.Elicitation = &acp.ElicitationCapabilities{
			Form: &acp.ElicitationFormCapabilities{},
		}
	}
	resp, err := c.conn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion:    acp.ProtocolVersionNumber,
		ClientCapabilities: caps,
		ClientInfo: &acp.Implementation{
			Name:    c.cfg.ClientName,
			Version: c.cfg.ClientVersion,
		},
	})
	if err != nil {
		return err
	}
	c.caps = resp.AgentCapabilities
	c.info = resp.AgentInfo
	return nil
}

// Alive reports whether the underlying JSON-RPC connection is still open and in sync.
func (c *Client) Alive() bool {
	if c == nil || c.closed.Load() || c.desynced.Load() || c.conn == nil {
		return false
	}
	select {
	case <-c.conn.Done():
		return false
	default:
		return true
	}
}

// Capabilities returns the AgentCapabilities negotiated during Initialize.
func (c *Client) Capabilities() acp.AgentCapabilities {
	return c.caps
}

// SupportsImages reports whether the external ACP agent accepts ImageBlock
// content in Prompt requests.
func (c *Client) SupportsImages() bool {
	return c.caps.PromptCapabilities.Image
}

// SupportsFormElicitation reports whether this client advertised form-based
// elicitation during Initialize.
func (c *Client) SupportsFormElicitation() bool {
	return c != nil && c.cfg.EnableFormElicitation
}

func (c *Client) supportsResume() bool {
	return c.caps.SessionCapabilities.Resume != nil
}

func (c *Client) supportsAdditionalDirs() bool {
	return c.caps.SessionCapabilities.AdditionalDirectories != nil
}

// DropSession forgets the in-memory tracking for sessionID (used after a rewind
// invalidates the external session binding). Best-effort closes it on the
// remote side if supported.
func (c *Client) DropSession(ctx context.Context, sessionID string) {
	if c == nil || sessionID == "" {
		return
	}
	c.mu.Lock()
	_, existed := c.sessions[sessionID]
	delete(c.sessions, sessionID)
	c.mu.Unlock()

	if existed && c.caps.SessionCapabilities.Close != nil && c.Alive() {
		closeCtx, cancel := context.WithTimeout(ctx, defaultCancelTimeout)
		defer cancel()
		_, _ = c.conn.CloseSession(closeCtx, acp.CloseSessionRequest{
			SessionId: acp.SessionId(sessionID),
		})
	}
}

// EnsureSession opens or resumes an ACP session for (cwd, additionalDirs, mcpServers).
//
// When existingID is non-empty, EnsureSession reuses it in-memory (updating
// additionalDirectories or mcpServers via session/resume if they changed) or asks
// the external agent to resume/load it from disk. If the external agent no longer
// recognizes existingID (or does not support session/resume when settings changed),
// EnsureSession falls back to session/new and returns resumed=false with the newly
// assigned ID so the caller can persist the new binding and seed conversation history
// if needed.
func (c *Client) EnsureSession(
	ctx context.Context,
	existingID string,
	cwd string,
	additionalDirs []string,
	mcpServers []acp.McpServer,
) (sessionID string, resumed bool, err error) {
	var dirs []string
	if c.supportsAdditionalDirs() && len(additionalDirs) > 0 {
		dirs = append([]string(nil), additionalDirs...)
	}
	filteredMCP := c.filterMCPServers(ctx, mcpServers)
	mcpFP := mcpServersFingerprint(filteredMCP)

	if existingID != "" {
		c.mu.Lock()
		open, isOpen := c.sessions[existingID]
		c.mu.Unlock()

		if isOpen {
			if open.cwd == cwd && equalStringSlices(open.additionalDirs, dirs) && open.mcpFingerprint == mcpFP {
				return existingID, true, nil
			}
			if c.supportsResume() {
				if resumeResp, resumeErr := c.conn.ResumeSession(ctx, acp.ResumeSessionRequest{
					SessionId:             acp.SessionId(existingID),
					Cwd:                   cwd,
					AdditionalDirectories: dirs,
					McpServers:            filteredMCP,
				}); resumeErr == nil {
					c.recordSession(existingID, cwd, dirs, mcpFP, resumeResp.ConfigOptions)
					return existingID, true, nil
				}
			}
		} else {
			if opts, ok := c.tryRestoreSession(ctx, existingID, cwd, dirs, filteredMCP); ok {
				c.recordSession(existingID, cwd, dirs, mcpFP, opts)
				return existingID, true, nil
			}
		}
	}

	resp, err := c.conn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:                   cwd,
		AdditionalDirectories: dirs,
		McpServers:            filteredMCP,
	})
	if err != nil {
		return "", false, c.wrapError("session/new", err)
	}
	id := string(resp.SessionId)
	c.recordSession(id, cwd, dirs, mcpFP, resp.ConfigOptions)
	return id, false, nil
}

func (c *Client) filterMCPServers(ctx context.Context, servers []acp.McpServer) []acp.McpServer {
	out := make([]acp.McpServer, 0, len(servers))
	for _, s := range servers {
		switch {
		case s.Stdio != nil:
			out = append(out, s)
		case s.Http != nil:
			if c.caps.McpCapabilities.Http {
				out = append(out, s)
			} else {
				c.log.Warn(ctx, "acpclient: skipping HTTP MCP server (agent does not support mcp_capabilities.http)",
					"server", s.Http.Name)
			}
		case s.Sse != nil:
			if c.caps.McpCapabilities.Sse {
				out = append(out, s)
			} else {
				c.log.Warn(ctx, "acpclient: skipping SSE MCP server (agent does not support mcp_capabilities.sse)",
					"server", s.Sse.Name)
			}
		case s.Acp != nil:
			if c.caps.McpCapabilities.Acp {
				out = append(out, s)
			} else {
				c.log.Warn(ctx, "acpclient: skipping ACP MCP server (agent does not support mcp_capabilities.acp)",
					"server", s.Acp.Name)
			}
		}
	}
	return out
}

func mcpServersFingerprint(servers []acp.McpServer) string {
	if len(servers) == 0 {
		return ""
	}
	b, err := json.Marshal(servers)
	if err != nil {
		return ""
	}
	return string(b)
}

func (c *Client) tryRestoreSession(ctx context.Context, sessionID, cwd string, dirs []string, mcpServers []acp.McpServer) ([]acp.SessionConfigOption, bool) {
	if c.supportsResume() {
		resp, err := c.conn.ResumeSession(ctx, acp.ResumeSessionRequest{
			SessionId:             acp.SessionId(sessionID),
			Cwd:                   cwd,
			AdditionalDirectories: dirs,
			McpServers:            mcpServers,
		})
		if err == nil {
			return resp.ConfigOptions, true
		}
		c.log.Warn(ctx, "acpclient: session/resume failed, falling back to session/new",
			"session", sessionID, "err", err)
		return nil, false
	}
	if c.caps.LoadSession {
		resp, err := c.conn.LoadSession(ctx, acp.LoadSessionRequest{
			SessionId:             acp.SessionId(sessionID),
			Cwd:                   cwd,
			AdditionalDirectories: dirs,
			McpServers:            mcpServers,
		})
		if err == nil {
			return resp.ConfigOptions, true
		}
		c.log.Warn(ctx, "acpclient: session/load failed, falling back to session/new",
			"session", sessionID, "err", err)
	}
	return nil, false
}

func (c *Client) recordSession(id, cwd string, dirs []string, mcpFP string, opts []acp.SessionConfigOption) {
	c.mu.Lock()
	prev := c.sessions[id]
	if opts != nil {
		prev.configOptions = append([]acp.SessionConfigOption(nil), opts...)
	}
	prev.cwd = cwd
	prev.additionalDirs = append([]string(nil), dirs...)
	prev.mcpFingerprint = mcpFP
	c.sessions[id] = prev
	c.mu.Unlock()
}

// SyncSessionConfig applies explicit model and thinking effort overrides to the
// remote ACP session via session/set_config_option when supported. Values that
// already match the remote currentValue (or the last applied value) are no-ops.
//
// Model errors are returned to the caller because an explicit model choice must
// not silently run on the wrong model; unsupported thought levels are logged and
// skipped so switching between models with different effort sets stays smooth.
func (c *Client) SyncSessionConfig(ctx context.Context, sessionID, model, thoughtLevel string) error {
	if c == nil || sessionID == "" || (model == "" && thoughtLevel == "") {
		return nil
	}
	if model != "" {
		if err := c.syncSelectOption(ctx, sessionID, true, model); err != nil {
			return err
		}
	}
	if thoughtLevel != "" {
		if err := c.syncSelectOption(ctx, sessionID, false, thoughtLevel); err != nil {
			c.log.Warn(ctx, "acpclient: failed to sync thought_level, keeping remote default",
				"session", sessionID, "thought_level", thoughtLevel, "err", err)
		}
	}
	return nil
}

func (c *Client) syncSelectOption(ctx context.Context, sessionID string, isModel bool, want string) error {
	c.mu.Lock()
	open, ok := c.sessions[sessionID]
	if !ok {
		c.mu.Unlock()
		return nil
	}
	var applied string
	if isModel {
		applied = open.appliedModel
	} else {
		applied = open.appliedThought
	}
	if applied == want {
		c.mu.Unlock()
		return nil
	}
	opt := findSelectConfigOption(open.configOptions, isModel)
	c.mu.Unlock()

	if opt == nil {
		return nil
	}
	if string(opt.CurrentValue) == want {
		c.markAppliedOption(sessionID, isModel, want)
		return nil
	}
	if !isModel && !selectHasValue(opt.Options, want) {
		c.log.Warn(ctx, "acpclient: remote model does not support thought_level, keeping remote default",
			"session", sessionID, "thought_level", want)
		return nil
	}

	resp, err := c.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
		ValueId: &acp.SetSessionConfigOptionValueId{
			SessionId: acp.SessionId(sessionID),
			ConfigId:  opt.Id,
			Value:     acp.SessionConfigValueId(want),
		},
	})
	if err != nil {
		return c.wrapError("session/set_config_option", err)
	}

	c.mu.Lock()
	if cur, exists := c.sessions[sessionID]; exists {
		if len(resp.ConfigOptions) > 0 {
			cur.configOptions = append([]acp.SessionConfigOption(nil), resp.ConfigOptions...)
		}
		if isModel {
			cur.appliedModel = want
		} else {
			cur.appliedThought = want
		}
		c.sessions[sessionID] = cur
	}
	c.mu.Unlock()
	return nil
}

func (c *Client) markAppliedOption(sessionID string, isModel bool, val string) {
	c.mu.Lock()
	if cur, exists := c.sessions[sessionID]; exists {
		if isModel {
			cur.appliedModel = val
		} else {
			cur.appliedThought = val
		}
		c.sessions[sessionID] = cur
	}
	c.mu.Unlock()
}

func findSelectConfigOption(opts []acp.SessionConfigOption, isModel bool) *acp.SessionConfigOptionSelect {
	for _, opt := range opts {
		if opt.Select == nil {
			continue
		}
		cat := opt.Select.Category
		id := string(opt.Select.Id)
		if isModel {
			if (cat != nil && *cat == acp.SessionConfigOptionCategoryModel) || id == "model" {
				return opt.Select
			}
		} else {
			if (cat != nil && *cat == acp.SessionConfigOptionCategoryThoughtLevel) ||
				id == "thought_level" || id == "reasoning_effort" {
				return opt.Select
			}
		}
	}
	return nil
}

func selectHasValue(opts acp.SessionConfigSelectOptions, want string) bool {
	if opts.Ungrouped != nil {
		if len(*opts.Ungrouped) == 0 {
			return true
		}
		for _, o := range *opts.Ungrouped {
			if string(o.Value) == want {
				return true
			}
		}
		return false
	}
	if opts.Grouped != nil {
		if len(*opts.Grouped) == 0 {
			return true
		}
		for _, g := range *opts.Grouped {
			for _, o := range g.Options {
				if string(o.Value) == want {
					return true
				}
			}
		}
		return false
	}
	return true
}

// Prompt executes one user turn on sessionID, routing SessionUpdate and
// RequestPermission callbacks to cb until the external agent returns.
//
// When ctx is cancelled, Prompt immediately sends a session/cancel notification
// and grants the server a short grace window to return StopReasonCancelled
// cleanly before aborting the underlying RPC wait.
func (c *Client) Prompt(
	ctx context.Context,
	sessionID string,
	blocks []acp.ContentBlock,
	cb TurnCallbacks,
) (acp.PromptResponse, error) {
	c.mu.Lock()
	c.turns[sessionID] = cb
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.turns, sessionID)
		c.mu.Unlock()
	}()

	rpcCtx, rpcCancel := context.WithCancel(context.Background())
	defer rpcCancel()

	promptDone := make(chan struct{})
	defer close(promptDone)

	grace := c.cancelGrace
	if grace <= 0 {
		grace = defaultCancelGrace
	}
	var graceExpired atomic.Bool

	go func() {
		select {
		case <-ctx.Done():
			cancelCtx, cancel := context.WithTimeout(context.Background(), defaultCancelTimeout)
			_ = c.conn.Cancel(cancelCtx, acp.CancelNotification{
				SessionId: acp.SessionId(sessionID),
			})
			cancel()

			timer := time.NewTimer(grace)
			defer timer.Stop()
			select {
			case <-promptDone:
			case <-timer.C:
				graceExpired.Store(true)
				c.desynced.Store(true)
				rpcCancel()
			}
		case <-promptDone:
		}
	}()

	resp, err := c.conn.Prompt(rpcCtx, acp.PromptRequest{
		SessionId: acp.SessionId(sessionID),
		Prompt:    blocks,
	})
	if graceExpired.Load() {
		// The external agent ignored session/cancel past the grace window and may still
		// be streaming or executing tools; tear down the connection so the next turn
		// starts cleanly instead of multiplexing stale output into a new prompt.
		go func() { _ = c.Close() }()
	}
	if err != nil {
		if ctx.Err() != nil {
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		}
		return acp.PromptResponse{}, c.wrapError("session/prompt", err)
	}
	return resp, nil
}

// Close shuts the ACP connection and subprocess down idempotently.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.stdin != nil {
			_ = c.stdin.Close()
		}
		if c.cmd == nil {
			return
		}
		done := make(chan error, 1)
		go func() { done <- c.cmd.Wait() }()
		select {
		case err := <-done:
			c.closeErr = err
		case <-time.After(defaultShutdownTimeout):
			c.killProcess()
			// 已经 kill 过，这里只等 goroutine 退出；退出状态不影响结论。
			<-done //nolint:errcheck
			c.closeErr = errors.New("acpclient: subprocess did not exit after stdin EOF")
		}
	})
	return c.closeErr
}

func (c *Client) killProcess() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
}

func (c *Client) wrapError(op string, err error) error {
	if tail := c.stderr.String(); tail != "" {
		return fmt.Errorf("acp %s: %w (stderr: %s)", op, err, tail)
	}
	return fmt.Errorf("acp %s: %w", op, err)
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// clientHandler implements acp.Client for ClientSideConnection.
type clientHandler struct {
	c *Client
}

func (h *clientHandler) SessionUpdate(ctx context.Context, n acp.SessionNotification) error {
	h.c.mu.Lock()
	cb, ok := h.c.turns[string(n.SessionId)]
	h.c.mu.Unlock()
	if ok && cb.OnUpdate != nil {
		cb.OnUpdate(ctx, n.Update)
	}
	return nil
}

func (h *clientHandler) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	cb, ok := h.turnFor(string(req.SessionId), false)
	if !ok || cb.OnPermission == nil {
		return cancelledPermissionResponse(), nil
	}
	decision, err := cb.OnPermission(ctx, req)
	if err != nil || ctx.Err() != nil {
		return cancelledPermissionResponse(), nil
	}
	return selectPermissionOption(req.Options, decision), nil
}

func (h *clientHandler) UnstableCreateElicitation(ctx context.Context, req acp.UnstableCreateElicitationRequest) (acp.UnstableCreateElicitationResponse, error) {
	if !h.c.cfg.EnableFormElicitation {
		return acp.UnstableCreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
	}
	if req.Form == nil {
		return acp.UnstableCreateElicitationResponse{}, acp.NewInvalidParams(map[string]any{"error": "only form elicitation is supported"})
	}
	cb, ok := h.turnFor(string(req.Form.SessionId), true)
	if !ok || cb.OnElicitation == nil {
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}
	resp, err := cb.OnElicitation(ctx, req)
	if err != nil || ctx.Err() != nil {
		return acp.NewUnstableCreateElicitationResponseCancel(), nil
	}
	return resp, nil
}

func (h *clientHandler) turnFor(sessionID string, allowSingleFallback bool) (TurnCallbacks, bool) {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if sessionID != "" {
		cb, ok := h.c.turns[sessionID]
		return cb, ok
	}
	if allowSingleFallback && len(h.c.turns) == 1 {
		for _, cb := range h.c.turns {
			return cb, true
		}
	}
	return TurnCallbacks{}, false
}

func cancelledPermissionResponse() acp.RequestPermissionResponse {
	return acp.RequestPermissionResponse{
		Outcome: acp.RequestPermissionOutcome{
			Cancelled: &acp.RequestPermissionOutcomeCancelled{},
		},
	}
}

// selectPermissionOption maps Tachi's normalized PermissionDecision onto the
// external agent's advertised PermissionOption list by Kind (falling back to
// allow_once when allow_always is not offered, or Cancelled on reject without a
// reject option).
func selectPermissionOption(options []acp.PermissionOption, decision PermissionDecision) acp.RequestPermissionResponse {
	pickByKind := func(kinds ...acp.PermissionOptionKind) (acp.RequestPermissionResponse, bool) {
		for _, want := range kinds {
			for _, opt := range options {
				if opt.Kind == want {
					return acp.RequestPermissionResponse{
						Outcome: acp.RequestPermissionOutcome{
							Selected: &acp.RequestPermissionOutcomeSelected{OptionId: opt.OptionId},
						},
					}, true
				}
			}
		}
		return acp.RequestPermissionResponse{}, false
	}

	switch decision {
	case PermissionAllowAlways:
		if resp, ok := pickByKind(acp.PermissionOptionKindAllowAlways, acp.PermissionOptionKindAllowOnce); ok {
			return resp
		}
	case PermissionAllowOnce:
		if resp, ok := pickByKind(acp.PermissionOptionKindAllowOnce, acp.PermissionOptionKindAllowAlways); ok {
			return resp
		}
	case PermissionDeny:
		if resp, ok := pickByKind(acp.PermissionOptionKindRejectOnce, acp.PermissionOptionKindRejectAlways); ok {
			return resp
		}
		return cancelledPermissionResponse()
	}

	if len(options) > 0 && decision != PermissionDeny {
		return acp.RequestPermissionResponse{
			Outcome: acp.RequestPermissionOutcome{
				Selected: &acp.RequestPermissionOutcomeSelected{OptionId: options[0].OptionId},
			},
		}
	}
	return cancelledPermissionResponse()
}

func unsupportedCapability(name string) error {
	return fmt.Errorf("acpclient: %s capability not advertised", name)
}

func (h *clientHandler) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, unsupportedCapability("readTextFile")
}

func (h *clientHandler) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, unsupportedCapability("writeTextFile")
}

func (h *clientHandler) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, unsupportedCapability("terminal")
}

func (h *clientHandler) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, unsupportedCapability("terminal")
}

func (h *clientHandler) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, unsupportedCapability("terminal")
}

func (h *clientHandler) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, unsupportedCapability("terminal")
}

func (h *clientHandler) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, unsupportedCapability("terminal")
}
