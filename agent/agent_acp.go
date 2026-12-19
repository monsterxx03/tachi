package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/monsterxx03/tachi/agent/acpclient"
	"github.com/monsterxx03/tachi/agent/hooks"
	"github.com/monsterxx03/tachi/agent/mcp"
	"github.com/monsterxx03/tachi/agent/permission"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/session"
)

// External ACP backend: a `type: "acp"` provider hands the WHOLE turn to another agent process
// (its own loop, tools, prompt and context window) instead of running runLoop.
//
// What stays Tachi's, because it lives OUTSIDE runLoop in RunConversationStream: the session
// record (user turn, title, every streamed piece below), the checkpoint around the turn (the
// external agent edits the workspace itself, and the checkpoint's two trees are how a rewind
// and the turn's change summary still work), hooks, and the permission mode — an external
// request_permission is answered by the SAME decision chain a local tool ask goes through.
//
// What does not apply, by construction: local tool schemas, periodic reminders, auto-compaction
// (the external agent owns its context), the vision fallback, and usage-ledger billing (Tachi sees
// no per-request pricing for a foreign loop). One-shot external notices (a.notices — e.g. /commit
// or a user-stopped background task) ARE forwarded as a <system-reminder> prefix on the next
// conversation turn, because they describe out-of-band actions Tachi itself performed.

// acpBackend holds the lazily started external client of one agent.
type acpBackend struct {
	mu       sync.Mutex
	client   *acpclient.Client
	spec     *llm.ACPBackendSpec
	override *acpclient.Client // test-only in-process client
}

// acpSeedMaxRunes bounds the transcript handed to a brand-new external session when the
// conversation already has history (a provider switch, a rewind, a lost remote session).
const acpSeedMaxRunes = 24000

// IsACP reports whether this agent's turns run on an external ACP agent.
func (a *AIAgent) IsACP() bool {
	return a.Config.Resolved != nil && a.Config.Resolved.IsACP()
}

// supportsAskUser reports whether the current frontend can answer interactive
// AskUserQuestion / ACP elicitation prompts.
func (a *AIAgent) supportsAskUser() bool {
	if a.Config.PermissionMode != PermissionModeSkip || a.Config.AskUserEnabled {
		return true
	}
	return a.Config.ToolRegistry != nil && a.Config.ToolRegistry.GetTool(tools.ToolNameAskUser) != nil
}

func (a *AIAgent) newACPClientConfig(spec *llm.ACPBackendSpec, cwd string, allowElicitation bool) acpclient.Config {
	return acpclient.Config{
		Command:               spec.Command,
		Args:                  spec.Args,
		Env:                   spec.Env,
		WorkDir:               cwd,
		ClientName:            "tachi",
		ClientVersion:         llm.Version,
		Logger:                a.Config.Logger,
		EnableFormElicitation: allowElicitation,
	}
}

// acpClientFor returns the live client for the current backend spec, starting it on first use
// and replacing it when it died or the spec changed.
func (a *AIAgent) acpClientFor(ctx context.Context, cwd string) (*acpclient.Client, error) {
	spec := a.Config.Resolved.ACP
	a.acp.mu.Lock()
	defer a.acp.mu.Unlock()
	if a.acp.override != nil {
		return a.acp.override, nil
	}
	if a.acp.client != nil && a.acp.client.Alive() && a.acp.spec.Equal(spec) {
		return a.acp.client, nil
	}
	a.closeACPLocked()
	c, err := acpclient.Start(ctx, a.newACPClientConfig(spec, cwd, a.supportsAskUser()))
	if err != nil {
		return nil, err
	}
	a.acp.client, a.acp.spec = c, spec
	return c, nil
}

// acpClientForSpec returns the client to run spec on. When spec matches the agent's
// resolved ACP provider (or a test override is installed), the agent's long-lived client
// is reused; otherwise an ephemeral client is started for the caller to close (e.g. a
// one-off run configured with a dedicated ACP provider).
func (a *AIAgent) acpClientForSpec(ctx context.Context, spec *llm.ACPBackendSpec, cwd string, allowElicitation bool) (client *acpclient.Client, ephemeral bool, err error) {
	a.acp.mu.Lock()
	override := a.acp.override
	a.acp.mu.Unlock()
	if override != nil {
		return override, false, nil
	}
	if a.IsACP() && a.Config.Resolved.ACP.Equal(spec) {
		c, err := a.acpClientFor(ctx, cwd)
		return c, false, err
	}
	if spec == nil {
		return nil, false, fmt.Errorf("acp backend spec is missing")
	}
	c, err := acpclient.Start(ctx, a.newACPClientConfig(spec, cwd, allowElicitation))
	if err != nil {
		return nil, false, err
	}
	return c, true, nil
}

func (a *AIAgent) closeACPLocked() {
	if a.acp.client != nil {
		_ = a.acp.client.Close()
	}
	a.acp.client, a.acp.spec = nil, nil
}

// syncACPBackend drops a client that no longer matches the resolved provider. Called when the
// provider changes; an unchanged spec keeps its process (and its warm session) alive.
func (a *AIAgent) syncACPBackend() {
	a.acp.mu.Lock()
	defer a.acp.mu.Unlock()
	if a.acp.client != nil && (!a.IsACP() || !a.acp.spec.Equal(a.Config.Resolved.ACP)) {
		a.closeACPLocked()
	}
}

func (a *AIAgent) closeACP() {
	a.acp.mu.Lock()
	defer a.acp.mu.Unlock()
	a.closeACPLocked()
}

// resetExternalSession forgets the external conversation bound to the current session. A rewind
// calls it: the remote side still holds the turns that were just cut, so the next turn must
// start a fresh remote session seeded from the truncated history.
func (a *AIAgent) resetExternalSession(ctx context.Context) {
	sm := a.Config.SessionManager
	if sm == nil {
		return
	}
	cur := sm.Current()
	if cur == nil || cur.ExternalSessionID == "" {
		return
	}
	old := cur.ExternalSessionID
	cur.ExternalSessionID = ""
	cur.ExternalSessionProvider = ""
	if err := sm.UpdateMeta(cur); err != nil {
		a.Config.Logger.Error(ctx, "Agent: failed to clear external session id", err)
	}
	a.acp.mu.Lock()
	c := a.acp.client
	if a.acp.override != nil {
		c = a.acp.override
	}
	a.acp.mu.Unlock()
	if c != nil {
		c.DropSession(ctx, old)
	}
}

// acpToolState is one external tool call as this turn has seen it so far.
type acpToolState struct {
	id       string
	name     string
	args     string
	started  time.Time
	argsSent bool
	diffSent bool
	planOnly bool
	done     bool
	result   string
	isError  bool
	recorded bool
	diffSeen bool
	diffPath string
	diffOld  *string
	diffNew  string
}

// acpTurn accumulates one external turn: streamed text/thinking, tool calls, and the llm
// messages the turn adds to the history the frontends keep.
type acpTurn struct {
	a   *AIAgent
	rs  *RunState
	ctx context.Context
	ch  chan<- AgentEvent

	mu        sync.Mutex
	closed    bool
	readOnly  bool
	permWG    sync.WaitGroup
	elicitSeq atomic.Int64
	text      strings.Builder
	thought   strings.Builder
	calls     []*acpToolState
	byID      map[string]*acpToolState
	streamed  bool
	title     string
	used      int64
	fullText  strings.Builder
}

// send delivers an event to ch while the turn is open; must be called with t.mu held.
func (t *acpTurn) send(ev AgentEvent) {
	if t.closed {
		return
	}
	select {
	case t.ch <- ev:
	case <-t.ctx.Done():
	}
}

func (t *acpTurn) markStream() {
	if t.streamed {
		return
	}
	t.streamed = true
	t.a.dispatchEvent(t.ctx, hooks.EventStreamStart, hooks.Payload{})
}

// flushThought records pending reasoning as a thinking record.
func (t *acpTurn) flushThought() {
	if t.thought.Len() == 0 {
		return
	}
	t.a.recordSession(t.rs, &session.Message{
		Type:      session.MessageTypeThinking,
		Content:   t.thought.String(),
		Iteration: t.rs.APICalls,
		Seq:       t.rs.Seq,
	})
	t.thought.Reset()
}

// closeRound ends the current assistant round: the text said so far plus the tool calls it
// issued become one assistant message and their results, in the order the wire format needs.
func (t *acpTurn) closeRound() {
	t.flushThought()
	text := t.text.String()
	if text != "" {
		t.a.recordSession(t.rs, &session.Message{
			Type:      session.MessageTypeAssistant,
			Content:   text,
			Iteration: t.rs.APICalls,
			Seq:       t.rs.Seq,
		})
	}
	msg := llm.Message{Role: "assistant", Content: text}
	var results []llm.Message
	for _, c := range t.calls {
		t.finalizeCall(c)
		msg.ToolCalls = append(msg.ToolCalls, llm.ToolCall{
			ID: c.id, Type: "function",
			Function: llm.ToolCallFunction{Name: c.name, Arguments: c.args},
		})
		results = append(results, llm.Message{
			Role: "tool", ToolCallID: c.id, Content: c.result, IsError: c.isError,
		})
	}
	t.text.Reset()
	t.calls = nil
	if !msg.IsEmptyAssistant() {
		t.rs.append(msg)
		t.rs.append(results...)
	}
}

// finalizeCall settles a call that never reported a result (the turn ended or the agent moved
// on), and records the pair once.
func (t *acpTurn) finalizeCall(c *acpToolState) {
	if !c.done {
		c.done, c.isError, c.result = true, true, "no result reported by the external agent"
	}
	if c.recorded {
		return
	}
	c.recorded = true
	t.a.recordSession(t.rs, &session.Message{
		Type: session.MessageTypeToolCall, Name: c.name, Args: c.args, ToolCallID: c.id,
		Iteration: t.rs.APICalls, Seq: t.rs.Seq,
	})
	t.a.recordSession(t.rs, &session.Message{
		Type: session.MessageTypeToolResult, Name: c.name, Result: c.result, IsError: c.isError,
		ToolCallID: c.id, DurationMs: time.Since(c.started).Milliseconds(),
		Iteration: t.rs.APICalls, Seq: t.rs.Seq,
	})
}

func (t *acpTurn) onUpdate(_ context.Context, u acp.SessionUpdate) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	switch {
	case u.AgentMessageChunk != nil:
		if s := blockText(u.AgentMessageChunk.Content); s != "" {
			t.markStream()
			t.flushThought()
			if len(t.calls) > 0 {
				t.closeRound() // text after tool calls starts the next round
			}
			t.text.WriteString(s)
			t.fullText.WriteString(s)
			t.send(AgentEvent{Type: AgentEventTextDelta, TextDelta: s})
		}
	case u.AgentThoughtChunk != nil:
		if s := blockText(u.AgentThoughtChunk.Content); s != "" {
			t.markStream()
			t.thought.WriteString(s)
			t.send(AgentEvent{Type: AgentEventThinkingDelta, ThinkingDelta: s})
		}
	case u.ToolCall != nil:
		t.markStream()
		t.onToolCall(u.ToolCall)
	case u.ToolCallUpdate != nil:
		t.onToolUpdate(u.ToolCallUpdate)
	case u.Plan != nil:
		t.onPlan(u.Plan)
	case u.SessionInfoUpdate != nil:
		if ti := u.SessionInfoUpdate.Title; ti != nil && *ti != "" {
			t.title = *ti
			if sm := t.a.Config.SessionManager; sm != nil && t.rs != nil && !t.rs.SkipSessionWrites {
				sm.SetTitle(*ti)
			}
			t.send(AgentEvent{Type: AgentEventSessionTitle, Title: *ti})
		}
	case u.UsageUpdate != nil:
		if u.UsageUpdate.Used > 0 {
			t.used = int64(u.UsageUpdate.Used)
			t.a.conv.setPromptAnchor(t.used, t.a.conv.tokens())
		}
	}
}

func (t *acpTurn) onPlan(p *acp.SessionUpdatePlan) {
	if len(p.Entries) == 0 {
		return
	}
	steps := make([]tools.SavePlanStep, 0, len(p.Entries))
	for _, e := range p.Entries {
		status := "pending"
		switch e.Status {
		case acp.PlanEntryStatusInProgress:
			status = "in_progress"
		case acp.PlanEntryStatusCompleted:
			status = "completed"
		}
		steps = append(steps, tools.SavePlanStep{Content: e.Content, Status: status})
	}
	t.savePlanSteps(steps)
}

func (t *acpTurn) savePlanSteps(steps []tools.SavePlanStep) {
	if len(steps) == 0 || t.rs == nil || t.rs.SkipSessionWrites {
		return
	}
	var md strings.Builder
	for _, s := range steps {
		md.WriteString("- [" + s.Status + "] " + s.Content + "\n")
	}
	params := tools.SavePlanParams{
		Title:   "Plan",
		Content: md.String(),
		Steps:   steps,
		PlanID:  "acp-plan",
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	if _, err := (tools.SavePlanTool{}).ExecuteContext(t.ctx, string(raw)); err == nil {
		t.send(AgentEvent{
			Type:     AgentEventPlanUpdated,
			ToolName: tools.ToolNameSavePlan,
			ToolArgs: string(raw),
		})
	}
}

// isACPPlanTool reports whether an external ACP tool call is a step-checklist
// update (e.g. "update_steps" or "Run update_steps ...") that should be synced
// into Tachi's built-in SavePlan panel and hidden from the tool-call stream.
func isACPPlanTool(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "run ")
	return n == "update_steps" || strings.HasPrefix(n, "update_steps ")
}

func (t *acpTurn) savePlanFromRawInput(raw any) {
	steps := parseACPPlanSteps(raw)
	if len(steps) > 0 {
		t.savePlanSteps(steps)
	}
}

func parseACPPlanSteps(raw any) []tools.SavePlanStep {
	if raw == nil {
		return nil
	}
	var data []byte
	switch v := raw.(type) {
	case string:
		data = []byte(v)
	default:
		var err error
		data, err = json.Marshal(v)
		if err != nil {
			return nil
		}
	}
	var payload struct {
		Steps []struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || len(payload.Steps) == 0 {
		return nil
	}
	steps := make([]tools.SavePlanStep, 0, len(payload.Steps))
	for _, s := range payload.Steps {
		text := strings.TrimSpace(s.Title)
		if text == "" {
			text = strings.TrimSpace(s.Content)
		}
		if text == "" {
			continue
		}
		status, suffix := normalizeACPPlanStepStatus(s.Status)
		steps = append(steps, tools.SavePlanStep{Content: text + suffix, Status: status})
	}
	return steps
}

func normalizeACPPlanStepStatus(raw string) (status, suffix string) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "in_progress", "in-progress", "running":
		return "in_progress", ""
	case "done", "completed":
		return "completed", ""
	case "skipped":
		return "completed", " (skipped)"
	case "failed", "error":
		return "pending", " (failed)"
	default:
		return "pending", ""
	}
}

func (t *acpTurn) onToolCall(tc *acp.SessionUpdateToolCall) {
	id := string(tc.ToolCallId)
	if _, dup := t.byID[id]; dup {
		return
	}
	name := toolDisplayName(tc.Title, string(tc.Kind))
	if isACPPlanTool(name) {
		c := &acpToolState{id: id, started: time.Now(), name: name, planOnly: true}
		if tc.Status == acp.ToolCallStatusCompleted || tc.Status == acp.ToolCallStatusFailed {
			c.done = true
		}
		t.byID[id] = c
		t.savePlanFromRawInput(tc.RawInput)
		return
	}
	t.flushThought()
	c := &acpToolState{id: id, started: time.Now(), name: name}
	t.byID[id] = c
	t.calls = append(t.calls, c)
	t.absorbContent(c, tc.Content)
	t.send(AgentEvent{Type: AgentEventToolCallStart, ToolName: c.name, ToolID: id})
	t.absorbArgs(c, tc.RawInput)
	t.a.dispatchEvent(t.ctx, hooks.EventToolCall, hooks.Payload{ToolName: c.name, ToolID: id, ToolArgs: c.args})
	// Some agents announce an already finished call (status on the start itself).
	if tc.Status == acp.ToolCallStatusCompleted || tc.Status == acp.ToolCallStatusFailed {
		t.sendArgs(c)
		c.done = true
		c.isError = tc.Status == acp.ToolCallStatusFailed
		c.result = toolResultText(tc.Content, tc.RawOutput)
		t.send(AgentEvent{
			Type: AgentEventToolResult, ToolName: c.name, ToolID: id,
			ToolResult: c.result, ToolIsError: c.isError, ToolDuration: time.Since(c.started),
		})
	}
}

func (t *acpTurn) onToolUpdate(u *acp.SessionToolCallUpdate) {
	c, ok := t.byID[string(u.ToolCallId)]
	if !ok || c.done {
		return
	}
	if c.planOnly {
		t.savePlanFromRawInput(u.RawInput)
		if u.Status != nil && (*u.Status == acp.ToolCallStatusCompleted || *u.Status == acp.ToolCallStatusFailed) {
			c.done = true
		}
		return
	}
	if u.Title != nil && !c.argsSent && !c.diffSeen {
		c.name = toolDisplayName(*u.Title, c.name)
	}
	t.absorbContent(c, u.Content)
	t.absorbArgs(c, u.RawInput)
	if u.Status == nil || (*u.Status != acp.ToolCallStatusCompleted && *u.Status != acp.ToolCallStatusFailed) {
		return
	}
	t.sendArgs(c)
	c.done = true
	c.isError = *u.Status == acp.ToolCallStatusFailed
	c.result = toolResultText(u.Content, u.RawOutput)
	t.send(AgentEvent{
		Type: AgentEventToolResult, ToolName: c.name, ToolID: c.id,
		ToolResult: c.result, ToolIsError: c.isError, ToolDuration: time.Since(c.started),
	})
}

// absorbContent notes a diff the call carries. A diff is the one structured edit the
// frontends know how to draw (the desktop's red/green card), so a call that has one is
// presented as the matching built-in edit/write call — even when the diff arrives in a
// later ToolCallUpdate after initial RawInput args were already emitted.
func (t *acpTurn) absorbContent(c *acpToolState, content []acp.ToolCallContent) {
	for _, ct := range content {
		if ct.Diff == nil || c.diffSent {
			continue
		}
		c.diffSeen, c.diffPath, c.diffOld, c.diffNew = true, ct.Diff.Path, ct.Diff.OldText, ct.Diff.NewText
		if c.diffOld == nil {
			c.name = tools.ToolNameWrite
		} else {
			c.name = tools.ToolNameEdit
		}
		c.args = diffArgsJSON(c)
		if c.argsSent {
			c.diffSent = true
			t.send(AgentEvent{Type: AgentEventToolCallArgs, ToolName: c.name, ToolID: c.id, ToolArgs: c.args})
		}
	}
}

func (t *acpTurn) absorbArgs(c *acpToolState, raw any) {
	if c.argsSent {
		return
	}
	if c.diffSeen {
		c.args = diffArgsJSON(c)
		c.diffSent = true
		t.sendArgs(c)
		return
	}
	if raw != nil {
		if b, err := json.Marshal(raw); err == nil && string(b) != "null" && string(b) != "{}" {
			c.args = string(b)
		}
	}
	if c.args != "" {
		t.sendArgs(c)
	}
}

func (t *acpTurn) sendArgs(c *acpToolState) {
	if c.argsSent {
		return
	}
	if c.args == "" {
		c.args = "{}"
	}
	c.argsSent = true
	t.send(AgentEvent{Type: AgentEventToolCallArgs, ToolName: c.name, ToolID: c.id, ToolArgs: c.args})
}

func diffArgsJSON(c *acpToolState) string {
	m := map[string]string{"path": c.diffPath}
	if c.diffOld == nil {
		m["content"] = c.diffNew
	} else {
		m["old_string"], m["new_string"] = *c.diffOld, c.diffNew
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func toolDisplayName(title, fallback string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	if fallback != "" {
		return fallback
	}
	return "tool"
}

func blockText(b acp.ContentBlock) string {
	if b.Text != nil {
		return b.Text.Text
	}
	return ""
}

func toolResultText(content []acp.ToolCallContent, rawOutput any) string {
	var sb strings.Builder
	var diffSummary string
	for _, ct := range content {
		if ct.Content != nil {
			sb.WriteString(blockText(ct.Content.Content))
		}
		if ct.Diff != nil && diffSummary == "" {
			if ct.Diff.OldText == nil {
				diffSummary = "wrote " + ct.Diff.Path
			} else {
				diffSummary = "edited " + ct.Diff.Path
			}
		}
	}
	if sb.Len() > 0 {
		return sb.String()
	}
	switch v := rawOutput.(type) {
	case nil:
		return diffSummary
	case string:
		return v
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// permissionFor answers an external request_permission with the same chain a local tool ask
// uses: deny rules first (nothing downstream can override them), then the session-wide
// approval, then the mode — unattended allows, the desktop's handler decides, the TUI asks.
func (a *AIAgent) permissionFor(ctx context.Context, turn *acpTurn, ch chan<- AgentEvent, req acp.RequestPermissionRequest) (acpclient.PermissionDecision, error) {
	if ctx.Err() != nil {
		return acpclient.PermissionDeny, ctx.Err()
	}
	name, id := "tool", string(req.ToolCall.ToolCallId)
	if req.ToolCall.Title != nil {
		name = toolDisplayName(*req.ToolCall.Title, "tool")
	}
	if turn != nil && turn.readOnly && isACPMutatingPermission(req) {
		a.Config.Logger.Info(ctx, "Agent: external mutating tool denied in read-only run", "tool", name)
		return acpclient.PermissionDeny, nil
	}
	args := "{}"
	if req.ToolCall.RawInput != nil {
		if b, err := json.Marshal(req.ToolCall.RawInput); err == nil {
			args = string(b)
		}
	}
	if cmd := externalCommand(req.ToolCall.RawInput); cmd != "" {
		if decision, rule := a.bashRuleDecision(cmd); decision == permission.DecisionDeny {
			a.Config.Logger.Info(ctx, "Agent: external command blocked by permission rule", "rule", rule, "command", cmd)
			return acpclient.PermissionDeny, nil
		}
	}
	if a.PermState.allowAllAsksEnabled() {
		return acpclient.PermissionAllowAlways, nil
	}
	preview := name
	if args != "{}" {
		preview += "\n\n" + args
	}
	tc := llm.ToolCall{ID: id, Type: "function", Function: llm.ToolCallFunction{Name: name, Arguments: args}}

	switch a.Config.PermissionMode {
	case PermissionModeSkip:
		return acpclient.PermissionAllowOnce, nil
	case PermissionModeExternal:
		if a.PermState.PermissionHandler == nil {
			return acpclient.PermissionDeny, nil
		}
		approved, err := a.PermState.PermissionHandler(ctx, name, id, preview, args)
		a.dispatchPermissionResult(ctx, tc, approved && err == nil)
		if err != nil || !approved {
			return acpclient.PermissionDeny, err
		}
		if a.PermState.allowAllAsksEnabled() {
			return acpclient.PermissionAllowAlways, nil
		}
		return acpclient.PermissionAllowOnce, nil
	default:
		turn.mu.Lock()
		if turn.closed || ctx.Err() != nil {
			turn.mu.Unlock()
			return acpclient.PermissionDeny, context.Canceled
		}
		turn.permWG.Add(1)
		turn.mu.Unlock()
		defer turn.permWG.Done()

		a.PermState.askMu.Lock()
		var resp ConfirmResponse
		var err error
		if ctx.Err() != nil {
			err = ctx.Err()
		} else {
			resp, err = a.askFrontend(ctx, tc, preview, ch)
		}
		a.PermState.askMu.Unlock()
		if err != nil {
			return acpclient.PermissionDeny, err
		}
		switch resp {
		case ConfirmAllowSession:
			a.AllowAllAsksForSession()
			a.dispatchPermissionResult(ctx, tc, true)
			return acpclient.PermissionAllowAlways, nil
		case ConfirmAllowOnce:
			a.dispatchPermissionResult(ctx, tc, true)
			return acpclient.PermissionAllowOnce, nil
		}
		a.dispatchPermissionResult(ctx, tc, false)
		return acpclient.PermissionDeny, nil
	}
}

// externalCommand pulls a shell command out of an external tool's raw input, when it has one.
// The key names are the common ones; an input without any is simply not matched by bash rules.
func externalCommand(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range []string{"command", "CommandLine", "cmd"} {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// isACPMutatingPermission reports whether a permission request from an external
// ACP agent asks to modify the workspace (denied during read-only /btw runs).
func isACPMutatingPermission(req acp.RequestPermissionRequest) bool {
	if req.ToolCall.Kind != nil {
		switch *req.ToolCall.Kind {
		case acp.ToolKindEdit, acp.ToolKindDelete, acp.ToolKindMove:
			return true
		}
	}
	if req.ToolCall.Title != nil {
		lower := strings.ToLower(strings.TrimSpace(*req.ToolCall.Title))
		for _, prefix := range []string{"write_file", "edit_file", "writefile", "editfile", "delete_file", "remove_file", "saveplan"} {
			if lower == prefix || strings.HasPrefix(lower, prefix+" ") || strings.HasPrefix(lower, prefix+":") {
				return true
			}
		}
	}
	return false
}

// acpSeedMessageText extracts the user-authored text from a history message,
// handling multi-modal turns whose text lives in ContentParts.
func acpSeedMessageText(m llm.Message) string {
	if m.Content != "" {
		return m.Content
	}
	if len(m.ContentParts) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, p := range m.ContentParts {
		if p.Type == llm.ContentPartText {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// acpSeed renders prior history as a plain transcript for a fresh external session.
func acpSeed(history []llm.Message) string {
	var sb strings.Builder
	for _, m := range history {
		switch m.Role {
		case "user":
			if s := strings.TrimSpace(stripSystemReminder(acpSeedMessageText(m))); s != "" {
				sb.WriteString("User: " + s + "\n\n")
			}
		case "assistant":
			if s := strings.TrimSpace(m.Content); s != "" {
				sb.WriteString("Assistant: " + s + "\n\n")
			}
			for _, tc := range m.ToolCalls {
				sb.WriteString("[Assistant ran tool: " + tc.Function.Name + "]\n\n")
			}
		}
	}
	r := []rune(sb.String())
	if len(r) > acpSeedMaxRunes {
		r = r[len(r)-acpSeedMaxRunes:]
	}
	return string(r)
}

// runACPLoop is runLoop's counterpart for an external ACP backend: one session/prompt, with
// the external agent's stream translated into the same AgentEvents and session records.
func (a *AIAgent) runACPLoop(ctx context.Context, rs *RunState, in *runInput, ch chan<- AgentEvent) {
	sm := a.Config.SessionManager
	var cur *session.Session
	if sm != nil && !rs.SkipSessionWrites {
		cur = sm.Current()
	}
	cwd := wdctx.Dir(ctx)
	var dirs []string
	if cur != nil {
		roots := a.checkpointRoots(cur)
		if len(roots) > 0 && roots[0] != "" {
			cwd = roots[0]
		}
		if len(roots) > 1 {
			dirs = roots[1:]
		}
		ctx = wdctx.WithDir(ctx, cwd)
		ctx = tools.WithSessionID(ctx, cur.ID)
		ctx = tools.WithLogicalConversation(ctx, cur.LogicalConversationID())
	}
	fail := func(reason string, err error, msgs []llm.Message) {
		ch <- a.terminalError(ctx, rs, reason, err, msgs)
	}

	rs.mu.Lock()
	rs.Messages = in.Messages
	rs.mu.Unlock()

	// The external agent writes files itself, so the turn's start snapshot — normally taken
	// lazily before the first write tool — is taken up front: without it the checkpoint would
	// have no "before" tree to diff or rewind against.
	if err := a.snapshotBeforeWrite(ctx, rs, tools.ToolNameWrite); err != nil {
		fail(ExitReasonError, fmt.Errorf("checkpoint failed, so the turn was refused: %w", err), nil)
		return
	}

	spec := in.ACPSpec
	if spec == nil && a.IsACP() {
		spec = a.Config.Resolved.ACP
	}
	allowElicitation := !rs.SkipSessionWrites && a.supportsAskUser()
	client, ephemeral, err := a.acpClientForSpec(ctx, spec, cwd, allowElicitation)
	if err != nil {
		reason := ExitReasonError
		if ctx.Err() != nil {
			reason = ExitReasonInterrupted
		}
		fail(reason, err, nil)
		return
	}
	if ephemeral {
		defer func() { _ = client.Close() }()
	}

	providerName := ""
	if in.Provider != nil {
		providerName = in.Provider.ProviderName()
	}
	if providerName == "" && a.Config.Resolved != nil {
		providerName = a.Config.Resolved.Name
	}

	existing := ""
	if cur != nil && cur.ExternalSessionID != "" {
		if sameACPBackendProvider(a.Config.FullConfig, cur.ExternalSessionProvider, providerName) {
			existing = cur.ExternalSessionID
		}
	}
	var mcpServers []acp.McpServer
	if in.Params == nil || !in.Params.acpNoMCP {
		mcpServers = a.acpMCPServers(ctx)
	}
	sid, resumed, err := client.EnsureSession(ctx, existing, cwd, dirs, mcpServers)
	if err != nil {
		reason := ExitReasonError
		if ctx.Err() != nil {
			reason = ExitReasonInterrupted
		}
		fail(reason, err, nil)
		return
	}
	if rs.SkipSessionWrites {
		defer client.DropSession(context.WithoutCancel(ctx), sid)
	} else if cur != nil && (sid != cur.ExternalSessionID || cur.ExternalSessionProvider != providerName) {
		cur.ExternalSessionID = sid
		cur.ExternalSessionProvider = providerName
		if uerr := sm.UpdateMeta(cur); uerr != nil {
			a.Config.Logger.Error(ctx, "Agent: failed to persist external session id", uerr)
		}
	}

	if spec != nil {
		thoughtLevel := a.Config.Resolved.ThinkingEffort
		if thoughtLevel == "" && a.Config.Resolved.Thinking != nil && !*a.Config.Resolved.Thinking {
			thoughtLevel = "none"
		}
		if err := client.SyncSessionConfig(ctx, sid, spec.Model, thoughtLevel); err != nil {
			reason := ExitReasonError
			if ctx.Err() != nil {
				reason = ExitReasonInterrupted
			}
			fail(reason, err, nil)
			return
		}
	}

	last := in.Messages[len(in.Messages)-1]
	prefix := ""
	if !resumed {
		if extra := a.extraSystemPrompt(); extra != "" {
			prefix += extra + "\n\n"
		}
		if seed := acpSeed(in.Messages[:len(in.Messages)-1]); seed != "" {
			prefix += "<conversation-history>\n" + seed + "</conversation-history>\n\n"
		}
	}
	if in.Params != nil && in.Params.acpInstruction != "" {
		prefix += strings.TrimSpace(in.Params.acpInstruction) + "\n\n"
	}
	if noticeBlock := systemreminder.NewCollector(systemreminder.NoticeReminder{Box: &a.notices}).Collect(ctx, systemreminder.Context{
		LogicalConversation: a.logicalConversation(),
		IsOneOff:            isOneOff(ctx),
	}); noticeBlock != "" {
		prefix += noticeBlock + "\n\n"
	}
	userText := last.Content
	if len(last.ContentParts) > 0 {
		userText = ""
		for _, p := range last.ContentParts {
			if p.Type == llm.ContentPartText {
				userText += p.Text
			}
		}
	}
	blocks := []acp.ContentBlock{acp.TextBlock(prefix + userText)}
	if client.SupportsImages() {
		for _, p := range last.ContentParts {
			if p.Type == llm.ContentPartImage {
				blocks = append(blocks, acp.ImageBlock(p.Data, p.MediaType))
			}
		}
	}

	rs.APICalls++
	rs.Seq++
	turn := &acpTurn{
		a:        a,
		rs:       rs,
		ctx:      ctx,
		ch:       ch,
		readOnly: in.Params != nil && in.Params.acpReadOnly,
		byID:     map[string]*acpToolState{},
	}
	permCtx, permCancel := context.WithCancel(ctx)
	defer permCancel()
	callbacks := acpclient.TurnCallbacks{
		OnUpdate: turn.onUpdate,
		OnPermission: func(_ context.Context, req acp.RequestPermissionRequest) (acpclient.PermissionDecision, error) {
			return a.permissionFor(permCtx, turn, ch, req)
		},
	}
	if allowElicitation {
		callbacks.OnElicitation = func(_ context.Context, req acp.UnstableCreateElicitationRequest) (acp.UnstableCreateElicitationResponse, error) {
			return a.elicitFor(permCtx, turn, ch, req)
		}
	}
	resp, err := client.Prompt(ctx, sid, blocks, callbacks)
	permCancel()

	turn.mu.Lock()
	turn.closed = true
	turn.closeRound()
	turn.mu.Unlock()
	turn.permWG.Wait()

	if err != nil {
		fail(ExitReasonError, err, rs.partialHistory())
		return
	}
	usage := acpUsage(resp.Usage)
	if usage != nil {
		ch <- AgentEvent{Type: AgentEventUsage, Usage: usage}
	}
	if ctx.Err() != nil || resp.StopReason == acp.StopReasonCancelled {
		cause := ctx.Err()
		if cause == nil {
			cause = context.Canceled
		}
		fail(ExitReasonInterrupted, cause, rs.Messages)
		return
	}

	result := &RunResult{
		Response: turn.fullText.String(), IterationsUsed: rs.APICalls, Duration: rs.elapsed(),
		ExitReason: ExitReasonStop, Usage: usage, TraceID: rs.trace(),
	}
	var runErr error
	switch resp.StopReason {
	case acp.StopReasonMaxTokens:
		result.ExitReason = ExitReasonLengthExhausted
		runErr = fmt.Errorf("external agent stopped at its token limit")
	case acp.StopReasonMaxTurnRequests:
		fail(ExitReasonBudgetExhausted, fmt.Errorf("external agent reached its turn request limit"), rs.partialHistory())
		return
	case acp.StopReasonRefusal:
		fail(ExitReasonError, fmt.Errorf("external agent refused the request"), rs.partialHistory())
		return
	}
	result.Error = runErr
	a.emitTurnComplete(ctx, rs, ch, AgentEvent{
		Type: AgentEventTurnComplete, Messages: rs.Messages, Usage: usage,
		CheckpointTurn: rs.CheckpointTurn(), Result: result,
	})
	a.dispatchEvent(ctx, hooks.EventTurnComplete, hooks.Payload{TurnCount: rs.APICalls})
}

func sameACPBackendProvider(cfg *config.Config, prevName, nextName string) bool {
	if prevName == "" || nextName == "" || prevName == nextName {
		return true
	}
	if cfg == nil {
		return false
	}
	prev := cfg.ProviderConfig(prevName)
	next := cfg.ProviderConfig(nextName)
	if prev == nil || next == nil || prev.Type != config.ProviderTypeACP || next.Type != config.ProviderTypeACP {
		return false
	}
	return prev.Command == next.Command && slices.Equal(prev.Args, next.Args) && slices.Equal(prev.Env, next.Env)
}

// acpMCPServers converts Tachi's currently enabled MCP server configs into ACP
// protocol entries for session/new, session/resume, and session/load.
// Env vars and HTTP headers are sorted by key so the output is deterministic across
// turns, letting acpclient detect mid-session MCP toggles or profile switches reliably.
func (a *AIAgent) acpMCPServers(ctx context.Context) []acp.McpServer {
	if a.Config.FullConfig == nil {
		return nil
	}
	return convertConfigMCPServersToACP(ctx, a.Config.FullConfig.MCPServers)
}

func convertConfigMCPServersToACP(ctx context.Context, servers []config.MCPServerConfig) []acp.McpServer {
	if len(servers) == 0 {
		return nil
	}
	out := make([]acp.McpServer, 0, len(servers))
	for i := range servers {
		srv := &servers[i]
		if !srv.IsEnabled() {
			continue
		}
		switch srv.Type {
		case "", config.MCPTransportStdio:
			if strings.TrimSpace(srv.Command) == "" {
				continue
			}
			args := slices.Clone(srv.Args)
			if args == nil {
				args = []string{}
			}
			envKeys := make([]string, 0, len(srv.Env))
			for k := range srv.Env {
				envKeys = append(envKeys, k)
			}
			sort.Strings(envKeys)
			env := make([]acp.EnvVariable, 0, len(envKeys))
			for _, k := range envKeys {
				env = append(env, acp.EnvVariable{Name: k, Value: srv.Env[k]})
			}
			out = append(out, acp.McpServer{
				Stdio: &acp.McpServerStdio{
					Name:    srv.Name,
					Command: srv.Command,
					Args:    args,
					Env:     env,
				},
			})
		case config.MCPTransportHTTP:
			if strings.TrimSpace(srv.URL) == "" {
				continue
			}
			headerMap := make(map[string]string, len(srv.Headers)+1)
			hasAuth := false
			for k, v := range srv.Headers {
				headerMap[k] = v
				if strings.EqualFold(k, "authorization") {
					hasAuth = true
				}
			}
			if !hasAuth && srv.HasOAuth() {
				if auth := mcp.ResolveAuthHeader(ctx, srv); auth != "" {
					headerMap["Authorization"] = auth
				}
			}
			headerKeys := make([]string, 0, len(headerMap))
			for k := range headerMap {
				headerKeys = append(headerKeys, k)
			}
			sort.Strings(headerKeys)
			headers := make([]acp.HttpHeader, 0, len(headerKeys))
			for _, k := range headerKeys {
				headers = append(headers, acp.HttpHeader{Name: k, Value: headerMap[k]})
			}
			out = append(out, acp.McpServer{
				Http: &acp.McpServerHttpInline{
					Type:    "http",
					Name:    srv.Name,
					Url:     srv.URL,
					Headers: headers,
				},
			})
		}
	}
	return out
}

// extraSystemPrompt is the user's configured addition to the system prompt, the one piece of
// Tachi's prompt that is about the USER rather than about Tachi's own tools.
func (a *AIAgent) extraSystemPrompt() string {
	if a.Config.FullConfig == nil {
		return ""
	}
	return strings.TrimSpace(a.Config.FullConfig.ExtraSystemPrompt)
}

func acpUsage(u *acp.Usage) *llm.Usage {
	if u == nil {
		return nil
	}
	out := &llm.Usage{InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens)}
	if u.CachedReadTokens != nil {
		out.CacheReadInputTokens = int64(*u.CachedReadTokens)
	}
	if u.CachedWriteTokens != nil {
		out.CacheCreationInputTokens = int64(*u.CachedWriteTokens)
	}
	return out
}
