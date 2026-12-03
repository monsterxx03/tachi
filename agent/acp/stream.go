package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

// nextMessageID returns a fresh ID for an ACP message chunk. ACP requires
// message IDs in UUID format; ShortUUID(32) yields the full 32-hex-digit body
// of a random UUID v4 (hyphens dropped), same collision resistance as the
// session IDs built elsewhere in the codebase.
func nextMessageID() string {
	return strutil.ShortUUID(32)
}

// agentMessageTextChunk builds an agent_message_chunk update carrying msgID.
// Chunks sharing the same ID belong to the same logical message; a changed ID
// marks a new one — this is what lets clients (Zed) group streamed chunks into
// distinct messages instead of guessing boundaries from chunk-type switches
// (which mis-merge "mid-tool preamble" with the final answer). An empty msgID
// falls back to the SDK helper (no ID), keeping existing call sites safe.
func agentMessageTextChunk(text, msgID string) acp.SessionUpdate {
	if msgID == "" {
		return acp.UpdateAgentMessageText(text)
	}
	return acp.SessionUpdate{
		AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{
			Content:   acp.TextBlock(text),
			MessageId: &msgID,
		},
	}
}

// agentThoughtTextChunk is the thought-chunk counterpart of agentMessageTextChunk.
func agentThoughtTextChunk(text, msgID string) acp.SessionUpdate {
	if msgID == "" {
		return acp.UpdateAgentThoughtText(text)
	}
	return acp.SessionUpdate{
		AgentThoughtChunk: &acp.SessionUpdateAgentThoughtChunk{
			Content:   acp.TextBlock(text),
			MessageId: &msgID,
		},
	}
}

// streamToACP consumes the AgentEvent channel and converts events into ACP
// session/update notifications. Blocks until the channel is closed or ctx is cancelled.
// Returns the final StopReason, cumulative usage from the last turn, and — when the
// run ended in a genuine failure (API error, budget exhaustion) — the underlying
// error. User-initiated cancellation is NOT a failure: it arrives either as a
// cancelled ctx or as an AgentEventError with ExitReason Interrupted/Cancelled (the
// agent loop attaches ctx.Err() to both — see agent_loop.go terminalError), and maps
// to StopReasonCancelled with a nil error. The error lets callers distinguish "the
// turn failed" from a natural stop: the adversarial review chain terminates on a
// non-nil error, while single-round handlers (which surface failures as text updates)
// may ignore it. Note the StopReason alone is NOT a reliable failure signal — it
// deliberately keeps the legacy behavior of mapping non-cancelled errors to EndTurn
// (pinned by tests).
func streamToACP(
	ctx context.Context,
	sess *ACPSession,
	conn *acp.AgentSideConnection,
	events <-chan agent.AgentEvent,
) (acp.StopReason, *llm.Usage, error) {
	sessionID := acp.SessionId(sess.ID)
	stopReason := acp.StopReasonEndTurn
	var lastUsage *llm.Usage
	var runErr error
	toolArgs := make(map[string]string)      // toolID → accumulated args JSON
	pendingStarts := make(map[string]string) // toolID → toolName (buffered start, sent when args arrive)
	// Message ID state: tracks the in-flight agent text/thought message so
	// streamed chunks share one ID per logical message. Reset when a logical
	// message ends (tool result, notification, error, turn complete) so the
	// next message — e.g. the model's response after a tool round — starts a
	// fresh ID (Zed's reliable message boundary, see nextMessageID).
	var textMsgID, thoughtMsgID string

	for {
		select {
		case event, ok := <-events:
			if !ok {
				return stopReason, lastUsage, runErr
			}

			switch event.Type {
			case agent.AgentEventTextDelta:
				if textMsgID == "" {
					textMsgID = nextMessageID()
				}
				_ = conn.SessionUpdate(ctx, acp.SessionNotification{
					SessionId: sessionID,
					Update:    agentMessageTextChunk(event.TextDelta, textMsgID),
				})

			case agent.AgentEventThinkingDelta:
				if thoughtMsgID == "" {
					thoughtMsgID = nextMessageID()
				}
				_ = conn.SessionUpdate(ctx, acp.SessionNotification{
					SessionId: sessionID,
					Update:    agentThoughtTextChunk(event.ThinkingDelta, thoughtMsgID),
				})

			case agent.AgentEventToolCallStart:
				// Buffer the start — we'll send it with rawInput when args arrive.
				pendingStarts[event.ToolID] = event.ToolName

			case agent.AgentEventToolCallArgs:
				// Accumulate tool args for extraction.
				toolArgs[event.ToolID] += event.ToolArgs

				if toolName, pending := pendingStarts[event.ToolID]; pending {
					// First args arrival: send StartToolCall with rawInput + locations included.
					delete(pendingStarts, event.ToolID)
					title := buildToolTitle(toolName, toolArgs[event.ToolID])
					opts := []acp.ToolCallStartOpt{
						acp.WithStartKind(mapToolKind(toolName)),
						acp.WithStartStatus(acp.ToolCallStatusInProgress),
					}
					if parsed := parseRawInput(toolArgs[event.ToolID]); parsed != nil {
						opts = append(opts, acp.WithStartRawInput(parsed))
					}
					if path, line := extractFileLocation(toolArgs[event.ToolID]); path != "" {
						opts = append(opts, acp.WithStartLocations([]acp.ToolCallLocation{{
							Path: path,
							Line: line,
						}}))
					}
					_ = conn.SessionUpdate(ctx, acp.SessionNotification{
						SessionId: sessionID,
						Update:    acp.StartToolCall(acp.ToolCallId(event.ToolID), title, opts...),
					})
				} else {
					// Subsequent args: update rawInput + locations.
					var updateOpts []acp.ToolCallUpdateOpt
					if parsed := parseRawInput(toolArgs[event.ToolID]); parsed != nil {
						updateOpts = append(updateOpts, acp.WithUpdateRawInput(parsed))
					}
					if path, line := extractFileLocation(toolArgs[event.ToolID]); path != "" {
						updateOpts = append(updateOpts, acp.WithUpdateLocations([]acp.ToolCallLocation{{
							Path: path,
							Line: line,
						}}))
					}
					if len(updateOpts) > 0 {
						_ = conn.SessionUpdate(ctx, acp.SessionNotification{
							SessionId: sessionID,
							Update:    acp.UpdateToolCall(acp.ToolCallId(event.ToolID), updateOpts...),
						})
					}
				}

			case agent.AgentEventToolResult:
				status := acp.ToolCallStatusCompleted
				if event.ToolIsError {
					status = acp.ToolCallStatusFailed
				}
				updateOpts := []acp.ToolCallUpdateOpt{
					acp.WithUpdateStatus(status),
				}
				// For EditFile/WriteFile, attach diff content so Zed can
				// render a proper diff view (green additions, red deletions).
				if event.ToolName == tools.ToolNameEdit || event.ToolName == tools.ToolNameWrite {
					if diffContent := buildDiffFromArgs(event.ToolName, toolArgs[event.ToolID]); diffContent != nil {
						updateOpts = append(updateOpts, acp.WithUpdateContent([]acp.ToolCallContent{*diffContent}))
					}
				}
				update := acp.UpdateToolCall(
					acp.ToolCallId(event.ToolID),
					updateOpts...,
				)
				_ = conn.SessionUpdate(ctx, acp.SessionNotification{
					SessionId: sessionID,
					Update:    update,
				})
				// For SavePlan, also emit an ACP plan session update so the
				// editor can display a structured plan panel (steps with
				// pending/in_progress/completed status).
				if event.ToolName == tools.ToolNameSavePlan && !event.ToolIsError {
					if planUpdate := buildPlanUpdateFromArgs(toolArgs[event.ToolID]); planUpdate != nil {
						_ = conn.SessionUpdate(ctx, acp.SessionNotification{
							SessionId: sessionID,
							Update:    *planUpdate,
						})
					}
				}
				// After each tool result, send a UsageUpdate so Zed can show
				// real-time context window usage in its status bar.
				sendUsageUpdate(ctx, conn, sessionID, sess)
				// The tool round ended — the in-flight LLM message (if any) is
				// complete. Any subsequent text/thought deltas belong to the
				// NEXT model response and must start a fresh message ID.
				textMsgID, thoughtMsgID = "", ""

			case agent.AgentEventPlanUpdated:
				if planUpdate := buildPlanUpdateFromArgs(event.ToolArgs); planUpdate != nil {
					_ = conn.SessionUpdate(ctx, acp.SessionNotification{
						SessionId: sessionID,
						Update:    *planUpdate,
					})
				}

			case agent.AgentEventTurnComplete:
				// Clear buffers for the next turn.
				clear(toolArgs)
				clear(pendingStarts)
				// Any in-flight message is done; the summary below (and any
				// next-turn output) starts fresh IDs.
				textMsgID, thoughtMsgID = "", ""
				if event.Result != nil {
					stopReason = mapStopReason(event.Result.ExitReason)
					lastUsage = event.Result.Usage
					// Send turn summary (iterations + duration) as a final text update.
					if event.Result.IterationsUsed > 0 {
						if summary := agent.FormatTurnSummary(event.Result); summary != "" {
							_ = conn.SessionUpdate(ctx, acp.SessionNotification{
								SessionId: sessionID,
								Update:    agentMessageTextChunk(summary, nextMessageID()),
							})
						}
					}
					// Send token usage update so Zed can show context window usage.
					sendUsageUpdate(ctx, conn, sessionID, sess)
				}
				// Cache the full message history so subsequent Prompt calls
				// can reuse it instead of re-reading messages.jsonl from disk.
				if event.Messages != nil {
					sess.history = event.Messages
				}

			case agent.AgentEventSessionTitle:
				// Send title update to the editor so it can display the session name
				title := event.Title
				if title != "" {
					_ = conn.SessionUpdate(ctx, acp.SessionNotification{
						SessionId: sessionID,
						Update: acp.SessionUpdate{
							SessionInfoUpdate: &acp.SessionSessionInfoUpdate{
								Title: new(title),
							},
						},
					})
				}

			case agent.AgentEventAutoCompactStart:
				// Compact in progress; send a brief notification as its own
				// message so it doesn't merge with surrounding agent text.
				textMsgID, thoughtMsgID = "", ""
				_ = conn.SessionUpdate(ctx, acp.SessionNotification{
					SessionId: sessionID,
					Update:    agentMessageTextChunk("🔄 正在压缩对话历史……", nextMessageID()),
				})

			case agent.AgentEventAutoCompactDone:
				textMsgID, thoughtMsgID = "", ""
				if event.Result != nil && event.Result.Error != nil {
					// Compact failed.
					_ = conn.SessionUpdate(ctx, acp.SessionNotification{
						SessionId: sessionID,
						Update:    agentMessageTextChunk(fmt.Sprintf("⚠️ 对话压缩失败: %v", event.Result.Error), nextMessageID()),
					})
				} else if event.CompactSummary != "" {
					// Compact succeeded — send the summary.
					summary := fmt.Sprintf("🔍 **对话已压缩**（旧消息数: %d 条）\n\n%s", event.OldMsgCount, event.CompactSummary)
					_ = conn.SessionUpdate(ctx, acp.SessionNotification{
						SessionId: sessionID,
						Update:    agentMessageTextChunk(summary, nextMessageID()),
					})
				}

			case agent.AgentEventError:
				// Save partial messages so the next Prompt (e.g. Zed Steer)
				// can resume from where we left off instead of starting over.
				if event.Messages != nil {
					sess.history = stripPendingToolCalls(event.Messages)
				}
				// A user-initiated cancellation also arrives as an
				// AgentEventError — the agent loop attaches ctx.Err() to
				// Interrupted/Cancelled exits (agent_loop.go terminalError).
				// That is NOT a failure: map it to StopReasonCancelled
				// (matching mapStopReason) and keep runErr nil, so the
				// adversarial chain's cancel path stays a clean stop instead
				// of a request-level error (previously the buffered-event
				// race decided between the two at random).
				if event.Result != nil &&
					(event.Result.ExitReason == agent.ExitReasonInterrupted ||
						event.Result.ExitReason == agent.ExitReasonCancelled) {
					stopReason = acp.StopReasonCancelled
				} else {
					stopReason = acp.StopReasonEndTurn
					if event.Result != nil && event.Result.Error != nil {
						// Surface the failure as a text update AND carry it back
						// as an error: single-round handlers keep their current
						// behavior (EndTurn + text), while the adversarial review
						// chain uses the error to stop before wasting the next
						// round on a broken model.
						runErr = event.Result.Error
						textMsgID, thoughtMsgID = "", ""
						_ = conn.SessionUpdate(ctx, acp.SessionNotification{
							SessionId: sessionID,
							Update:    agentMessageTextChunk("Error: "+event.Result.Error.Error(), nextMessageID()),
						})
					}
				}

			case agent.AgentEventToolConfirmation:
				// In ACP mode with PermissionModeExternal, this should not fire.
				// If it does (defensive), auto-approve via the agent's confirm channel.
				sess.agent.ConfirmTool(agent.ConfirmAllowOnce)

			case agent.AgentEventUsage:
				// After each API round, send a UsageUpdate so Zed can display
				// real-time context window consumption in its status bar.
				sendUsageUpdate(ctx, conn, sessionID, sess)

				// Events we intentionally ignore in ACP mode:
				// AgentEventSteerCheck — ACP doesn't use steer
				// AgentEventSubagentStart/Done — internal detail
				// AgentEventAskUser — handled by the tool itself via ACP elicitation
				//   (when client supports it; falls back to TUI mode otherwise)
			}

		case <-ctx.Done():
			// Mid-turn cancellation race: the agent loop is still unwinding
			// (LLM streaming or a tool call in flight) and its AgentEventError
			// — which carries rs.Messages with the partial turn — is produced
			// AFTER this branch fires. We must not wait for it (a hung tool
			// would stall the Cancel), so instead invalidate the history
			// cache: it still holds the PREVIOUS completed turn, and reusing
			// it on the next Prompt would mask every step of the interrupted
			// turn. The next Prompt reloads from disk instead — messages.jsonl
			// is written incrementally by the loop (user, assistant with tool
			// calls, each executed tool result), so the partial turn's steps
			// survive there.
			sess.history = nil
			return acp.StopReasonCancelled, lastUsage, nil
		}
	}
}

// mapToolKind maps a Tachi tool name to an ACP ToolKind.
func mapToolKind(toolName string) acp.ToolKind {
	switch toolName {
	case tools.ToolNameRead:
		return acp.ToolKindRead
	case tools.ToolNameWrite, tools.ToolNameEdit:
		return acp.ToolKindEdit
	case tools.ToolNameBash:
		return acp.ToolKindExecute
	case tools.ToolNameGlob, tools.ToolNameGrep:
		return acp.ToolKindSearch
	case tools.ToolNameWebSearch, tools.ToolNameWebFetch:
		return acp.ToolKindFetch
	default:
		return ""
	}
}

// mapStopReason maps Tachi's ExitReason to ACP StopReason.
func mapStopReason(exitReason string) acp.StopReason {
	switch exitReason {
	case agent.ExitReasonStop:
		return acp.StopReasonEndTurn
	case agent.ExitReasonCancelled, agent.ExitReasonInterrupted:
		return acp.StopReasonCancelled
	default:
		return acp.StopReasonEndTurn
	}
}

// parseRawInput attempts to parse accumulated tool args JSON into a rawInput value.
// Returns nil if the JSON is invalid (incremental args may not be complete yet).
func parseRawInput(argsJSON string) any {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return nil
	}
	if len(args) == 0 {
		return nil
	}
	return args
}

// buildToolTitle constructs a descriptive title from the tool name and args,
// using shared arg extraction from tools.ToolArgsTitle.
func buildToolTitle(toolName, argsJSON string) string {
	summary := tools.ToolArgsTitle(toolName, argsJSON)
	if summary == "" || summary == toolName {
		return toolName
	}
	switch toolName {
	case tools.ToolNameRead:
		return "Read " + summary
	case tools.ToolNameWrite:
		return "Write " + summary
	case tools.ToolNameEdit:
		return "Edit " + summary
	case tools.ToolNameBash:
		return "Run `" + summary + "`"
	case tools.ToolNameGlob:
		return "Find `" + summary + "`"
	case tools.ToolNameGrep:
		return "Search `" + summary + "`"
	case tools.ToolNameWebSearch:
		return "Search " + summary
	case tools.ToolNameWebFetch:
		return "Fetch " + summary
	case tools.ToolNameSubAgent:
		return "SubAgent: " + summary
	}
	return toolName
}

// replayToolTitle builds a title for replay, handling both string and map args.
func replayToolTitle(toolName string, args any) string {
	switch a := args.(type) {
	case string:
		return buildToolTitle(toolName, a)
	case map[string]any:
		if len(a) == 0 {
			return toolName
		}
		b, err := json.Marshal(a)
		if err != nil {
			return toolName
		}
		return buildToolTitle(toolName, string(b))
	default:
		return toolName
	}
}

// extractFileLocation attempts to extract a file path and optional line number
// from the tool call arguments. Tools that have a `line` parameter (e.g. ReadFile
// or an `offset` parameter (e.g. ReadFile, 1-indexed) will provide line numbers
// for precise navigation in the editor UI.
func extractFileLocation(argsJSON string) (path string, line *int) {
	var args struct {
		Path   string `json:"path"`
		Line   *int   `json:"line,omitempty"`
		Offset int    `json:"offset,omitempty"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", nil
	}
	if args.Line != nil {
		return args.Path, args.Line
	}
	if args.Offset > 0 {
		// ReadFile's offset is 1-indexed, same as ACP's line.
		return args.Path, &args.Offset
	}
	return args.Path, nil
}

// buildDiffFromArgs builds the structured diff block for a tool call from its raw
// arguments, or nil when the call does not change a file's text.
//
// The derivation itself lives in tools.FileChangeForTool (shared with the desktop
// frontend); this function only turns the neutral result into an ACP SDK type.
func buildDiffFromArgs(toolName string, argsJSON string) *acp.ToolCallContent {
	fc, ok := tools.FileChangeForTool(toolName, argsJSON)
	if !ok {
		return nil
	}
	return fileChangeContent(fc)
}

// fileChangeContent is the ONE place a neutral FileChange becomes an ACP SDK type.
// Both producers route through it — the tool-call stream above and the permission
// preview (permission.go) — so the two cannot render the same arguments differently.
//
// The old text is passed ONLY when there is one. ToolDiffContent takes it as a
// variadic, and the SDK's own contract says a nil OldText means "new file"
// (types_gen.go: "The original content (None for new files)"). Passing an empty
// string instead would put `"oldText": ""` on the wire, so a create would start
// reading as "the file used to be empty" — a wire-visible behavior change for Zed
// and agentic.nvim.
func fileChangeContent(fc tools.FileChange) *acp.ToolCallContent {
	var c acp.ToolCallContent
	if fc.OldText == "" {
		c = acp.ToolDiffContent(fc.Path, fc.NewText)
	} else {
		c = acp.ToolDiffContent(fc.Path, fc.NewText, fc.OldText)
	}
	return &c
}

// buildPlanUpdateFromArgs parses SavePlan tool args and builds an ACP plan
// session update with structured entries. Returns nil if args are invalid.
func buildPlanUpdateFromArgs(argsJSON string) *acp.SessionUpdate {
	plan, ok := tools.PlanFromToolArgs(argsJSON)
	if !ok {
		return nil
	}

	entries := make([]acp.PlanEntry, 0, len(plan.Steps))

	for _, s := range plan.Steps {
		var status acp.PlanEntryStatus
		switch s.Status {
		case "in_progress":
			status = acp.PlanEntryStatusInProgress
		case "completed":
			status = acp.PlanEntryStatusCompleted
		default:
			status = acp.PlanEntryStatusPending
		}
		entries = append(entries, acp.PlanEntry{
			Content:  s.Content,
			Priority: acp.PlanEntryPriorityMedium,
			Status:   status,
		})
	}

	update := acp.UpdatePlan(entries...)
	return &update
}

// sendUsageUpdate sends a UsageUpdate notification to the ACP client with the
// current context window usage estimate, matching the values shown in the TUI
// statusbar (LastInputEstimate / ContextWindow), plus the cumulative session
// cost from the usage ledger. Skips sending if either usage value is zero
// (agent not fully initialized).
//
// ctx governs the notification write. Streaming paths pass the stream ctx.
func sendUsageUpdate(ctx context.Context, conn *acp.AgentSideConnection, sessionID acp.SessionId, sess *ACPSession) {
	sendUsageUpdateMode(ctx, conn, false, sessionID, sess)
}

// sendUsageUpdateAfterResponse is like sendUsageUpdate, but registers the
// notification via SessionUpdateAfterResponse so it is only written after the
// current request's response. Must be called from inside a request handler
// with the handler's ctx (see sendConfigOptionsUpdateAfterResponse).
func sendUsageUpdateAfterResponse(ctx context.Context, conn *acp.AgentSideConnection, sessionID acp.SessionId, sess *ACPSession) {
	sendUsageUpdateMode(ctx, conn, true, sessionID, sess)
}

func sendUsageUpdateMode(ctx context.Context, conn *acp.AgentSideConnection, afterResponse bool, sessionID acp.SessionId, sess *ACPSession) {
	if conn == nil || sess == nil || sess.agent == nil {
		return
	}
	cw := sess.agent.ContextWindow()
	used := sess.agent.LastInputEstimate()
	if used <= 0 || cw <= 0 {
		return
	}
	update := &acp.SessionUsageUpdate{
		Size: int(cw),
		Used: int(used),
	}
	if cost := sessionLedgerCost(sess); cost > 0 {
		update.Cost = &acp.Cost{Amount: cost, Currency: "CNY"}
	}
	send := conn.SessionUpdate
	if afterResponse {
		send = conn.SessionUpdateAfterResponse
	}
	_ = send(ctx, acp.SessionNotification{
		SessionId: sessionID,
		Update: acp.SessionUpdate{
			UsageUpdate: update,
		},
	})
}

// sessionLedgerCost returns the cumulative CNY cost of the session from the
// usage ledger — the same single source of truth /usage uses (rows for this
// session ID, scanned from the session's creation date onward; subagent rows
// are normalized onto the parent session by the recorder). Best-effort:
// returns 0 when the ledger or session manager is unavailable, or on any read
// error — usage reporting must never break the ACP stream.
func sessionLedgerCost(sess *ACPSession) float64 {
	if sess == nil || sess.agent == nil || sess.sessMgr == nil {
		return 0
	}
	rec := sess.agent.UsageRecorder()
	if rec == nil {
		return 0
	}
	from := time.Time{}
	if curr := sess.sessMgr.Current(); curr != nil {
		from = curr.CreatedAt // skip day files older than the session
	}
	rows, err := rec.Rows(sess.ID, from)
	if err != nil {
		return 0
	}
	var cost float64
	for i := range rows {
		cost += rows[i].Cost()
	}
	return cost
}

// replaySessionHistory replays all stored messages from a loaded session as ACP
// session/update notifications. This satisfies the session/load protocol requirement
// that the agent MUST replay the entire conversation history to the client.
func replaySessionHistory(ctx context.Context, conn *acp.AgentSideConnection, sess *ACPSession) {
	if conn == nil || sess.sessMgr == nil {
		return
	}

	msgs, err := sess.sessMgr.LoadMessages()
	if err != nil || len(msgs) == 0 {
		return
	}

	sessionID := acp.SessionId(sess.ID)

	for _, msg := range msgs {
		switch msg.Type {
		case session.MessageTypeUser:
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: sessionID,
				Update:    acp.UpdateUserMessageText(msg.Content),
			})

		case session.MessageTypeAssistant:
			// Each replayed message is a complete logical message — give it a
			// fresh ID so the client renders it as its own message block.
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: sessionID,
				Update:    agentMessageTextChunk(msg.Content, nextMessageID()),
			})

		case session.MessageTypeThinking:
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: sessionID,
				Update:    agentThoughtTextChunk(msg.Content, nextMessageID()),
			})

		case session.MessageTypeToolCall:
			title := replayToolTitle(msg.Name, msg.Args)
			opts := []acp.ToolCallStartOpt{
				acp.WithStartKind(mapToolKind(msg.Name)),
				acp.WithStartStatus(acp.ToolCallStatusInProgress),
			}
			if msg.Args != nil {
				opts = append(opts, acp.WithStartRawInput(msg.Args))
			}
			update := acp.StartToolCall(
				acp.ToolCallId(msg.ToolCallID),
				title,
				opts...,
			)
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: sessionID,
				Update:    update,
			})

		case session.MessageTypeToolResult:
			status := acp.ToolCallStatusCompleted
			if msg.IsError {
				status = acp.ToolCallStatusFailed
			}
			update := acp.UpdateToolCall(
				acp.ToolCallId(msg.ToolCallID),
				acp.WithUpdateStatus(status),
			)
			_ = conn.SessionUpdate(ctx, acp.SessionNotification{
				SessionId: sessionID,
				Update:    update,
			})

			// MessageTypeConfirm is internal — skip in replay

		case session.MessageTypeReminder:
			// Reminders are not replayed via ACP
		}
	}

	// Cache the converted LLM history so the first Prompt call
	// reuses it instead of re-reading messages.jsonl from disk.
	if llmMsgs, convErr := agent.ConvertSessionToLLMMessages(msgs, sess.ProviderType(), sess.sessMgr); convErr == nil {
		sess.history = llmMsgs
	} else {
		logger.FromContext(ctx).Error(ctx, "ACP: replaySessionHistory ConvertSessionToLLMMessages failed", convErr)
	}
}

// stripPendingToolCalls removes dangling ToolCalls from the last assistant
// message when there are no corresponding tool results. This prevents API
// errors when a cancelled turn's partial message history is reused as the
// context for the next Prompt (e.g. Zed Steer).
//
// The agent loop accumulates messages incrementally:
//  1. assistantMessage (with tool_calls) is appended BEFORE tool execution
//  2. tool results are appended AFTER execution
//
// If cancellation happens during step 2, we'd have tool_calls without results
// which violates the LLM API's alternating role requirement.
//
// The all-or-nothing form ("does ANY tool result follow this message?") is correct FOR THIS INPUT
// and only for it: executeAndAppendTools appends a batch's results only once the whole batch has
// finished, so a run state either has every result of that assistant message or none. A history
// rebuilt FROM DISK is the other shape — each call and each result is recorded on its own
// (tool_executor.go), so a killed process leaves a batch answered only in part — and it is
// session_convert.go's per-ID pairing that handles that one (issue #47). Reusing this check there
// is what kept the orphan alive for the rest of the conversation; do not reach for it in a
// from-disk path.
func stripPendingToolCalls(msgs []llm.Message) []llm.Message {
	if len(msgs) == 0 {
		return msgs
	}
	cleaned := make([]llm.Message, len(msgs))
	copy(cleaned, msgs)

	// Walk backwards to find the last assistant message with tool_calls.
	for i := len(cleaned) - 1; i >= 0; i-- {
		if cleaned[i].Role != "assistant" || len(cleaned[i].ToolCalls) == 0 {
			continue
		}
		// Check if any tool result exists AFTER this message.
		hasResults := false
		for j := i + 1; j < len(cleaned); j++ {
			if cleaned[j].Role == "tool" {
				hasResults = true
				break
			}
		}
		if !hasResults {
			cleaned[i].ToolCalls = nil
		}
		break // only the last assistant message matters
	}
	return cleaned
}
