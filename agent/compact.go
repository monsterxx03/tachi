package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

const (
	// compactKeepTurnMaxRunes caps each side (user / assistant) of the preserved
	// last turn so carrying verbatim context across compaction can never bloat
	// the new session or trigger immediate re-compaction.
	compactKeepTurnMaxRunes = 4000

	// compactContinuePrompt is the fallback user message when no prior turn can
	// be preserved (e.g. compacting an empty session).
	compactContinuePrompt = "请基于以上摘要继续对话。"

	// compactContinueAfterLastTurnPrompt is appended when auto-compaction needs
	// a trailing user turn after a preserved completed user/assistant pair.
	compactContinueAfterLastTurnPrompt = "请基于以上摘要和最近一轮对话继续。"

	// compactPendingTurnNote is appended to an in-progress user prompt preserved
	// across mid-turn auto-compaction so the model knows to finish answering it.
	compactPendingTurnNote = "\n\n（对话在本轮中途触发了自动压缩，请基于以上摘要继续完成此请求。）"
)

// compactTurn holds one extracted user+assistant turn from the pre-compact
// session transcript.
type compactTurn struct {
	User        string
	UserDisplay string
	Assistant   string
}

type finalizeCompactHooks struct {
	// afterSwitch runs right after newSess is created & meta persisted (and host
	// notified), returning the fresh reminder block to prepend to the first user
	// message in the compacted session (empty = no reminder).
	afterSwitch func(oldSess, newSess *session.Session) string
	// requireTrailingUser guarantees the returned history ends with a user
	// message (required by auto-compact inside runLoop, which immediately sends
	// another LLM request).
	requireTrailingUser bool
}

// sessionSwitchNotifier is the optional half of a SessionManager: a manager that can tell its
// host the conversation moved. Only a manager that somebody installed a hook on does anything
// with it (session.Manager.NotifySessionSwitch), so the ordinary frontends are unaffected —
// but the type assertion stays here rather than on the interface so that a test double does
// not have to implement a notification it will never receive.
type sessionSwitchNotifier interface {
	NotifySessionSwitch(old, next *session.Session)
}

// CompleteCompact finalizes a compaction: creates the new compacted session,
// migrates MCP discovered tools and reminder state, preserves the most recent
// turn, and returns the new conversation history ready for RunConversationStream.
//
// sm is a parameter rather than a.sessionManager because channel mode finalizes
// through its own session.Manager built from the thread ID. When sm is nil the
// agent's own session manager is used.
//
// On failure it best-effort deletes the orphaned child session, mirroring the
// cleanup that the auto-compact path performed inline.
func (a *AIAgent) CompleteCompact(sm SessionManager, systemPrompt, summary string) ([]llm.Message, error) {
	return a.completeCompact(context.Background(), sm, systemPrompt, summary, false)
}

func (a *AIAgent) completeCompact(ctx context.Context, sm SessionManager, systemPrompt, summary string, requireTrailingUser bool) ([]llm.Message, error) {
	if sm == nil {
		sm = a.Config.SessionManager
	}
	if sm == nil {
		return nil, fmt.Errorf("no session manager available to finalize compact")
	}

	hooks := finalizeCompactHooks{
		requireTrailingUser: requireTrailingUser,
		afterSwitch: func(oldSess, newSess *session.Session) string {
			// 1. Migrate discovered MCP tools to the new child session BEFORE
			// collecting DeferredToolReminder so the reminder knows which tools
			// are already loaded and which remain undiscovered.
			if a.Config.MCPManager != nil && oldSess != nil && newSess != nil {
				a.Config.MCPManager.MigrateDiscovered(oldSess.ID, newSess.ID)
			}

			// 2. Reset one-shot reminder state (skills catalog, deferred MCP
			// reminder, active skill cache) so the compacted session re-injects
			// fresh environment/catalog reminders on its very first message.
			a.resetRemindersForNewSession()

			// 3. Collect fresh first-message reminders for the new session
			// (.tachi.md, git status, skills, deferred MCP, active plan).
			// SkipRecall avoids firing synchronous LLM memory recall on the
			// compact continuation turn.
			remCtx := ctx
			if remCtx == nil {
				remCtx = context.Background()
			}
			if _, hasDir := wdctx.MaybeDir(remCtx); !hasDir && newSess != nil && newSess.WorkingDir != "" {
				remCtx = wdctx.WithDir(remCtx, newSess.WorkingDir)
			}
			rctx := a.buildReminderContext(true, false)
			rctx.SkipRecall = true
			if newSess != nil {
				rctx.SessionID = newSess.ID
				rctx.LogicalConversation = newSess.LogicalConversationID()
			}
			pieces := a.collectReminderPieces(remCtx, rctx)
			block := systemreminder.RenderPieces(pieces)
			a.conv.setMessageDate(rctx.Now.Format(strutil.TimeFormatDate))
			return block
		},
	}

	newHistory, err := finalizeCompact(sm, systemPrompt, summary, hooks)
	if err != nil {
		// finalizeCompact may have created a new session (sm.New succeeded)
		// before failing. Try to clean up the orphan.
		if cur := sm.Current(); cur != nil && cur.CompactedParentID != "" {
			_ = sm.Delete(cur.ID) // best-effort
		}
		return nil, err
	}

	// Recompute the token estimate (and its breakdown) for the history the
	// conversation now has. Without this the estimate still describes the history
	// that was just summarised, and nothing would correct it until the next API
	// call — which a MANUAL /compact never makes, so every frontend (context
	// ring, context popover, token warnings) would keep showing the pre-compaction
	// numbers. Passing nil for the run state is the documented way to prime the
	// estimate outside a turn.
	a.EstimateAndUpdateTokens(nil, newHistory)
	// Previous ReadFile outputs were summarised away — clear the cache so a
	// follow-up ReadFile returns the file rather than pointing at vanished output.
	a.clearReadToolCache()

	return newHistory, nil
}

// FinalizeCompact creates a new session containing the compacted summary (plus
// the most recent turn from the old session when available), links it
// bidirectionally to the old session, and returns the new conversation history
// (with system prompt prepended) ready for RunConversationStream.
//
// Prefer AIAgent.CompleteCompact, which additionally migrates MCP discovered
// tools, resets/re-injects reminders, and cleans up orphaned sessions on
// failure; call this directly only when there is no agent.
func FinalizeCompact(sm SessionManager, systemPrompt string, summary string) ([]llm.Message, error) {
	return finalizeCompact(sm, systemPrompt, summary, finalizeCompactHooks{})
}

func finalizeCompact(sm SessionManager, systemPrompt string, summary string, hooks finalizeCompactHooks) ([]llm.Message, error) {
	oldSess := sm.Current()
	if oldSess == nil {
		return nil, fmt.Errorf("no active session to compact")
	}

	// Read the old session's transcript BEFORE switching current session so we
	// can preserve the most recent turn verbatim in the compacted child.
	oldMsgs, _ := sm.LoadMessages()
	completedTurn, pendingTurn := extractLastTurn(oldMsgs)

	// 1. Create new session (becomes current)
	newSess, err := sm.New(oldSess.ProviderName, oldSess.WorkingDir)
	if err != nil {
		return nil, fmt.Errorf("create compact session: %w", err)
	}

	// 2. Update new session meta
	newSess.Title = oldSess.Title
	newSess.CompactedParentID = oldSess.ID
	newSess.CompactedParentTitle = oldSess.Title
	newSess.ThreadID = oldSess.ThreadID // migrate the thread binding, if any
	newSess.ThinkingLevel = oldSess.ThinkingLevel
	// The workspace travels with the conversation. sm.New carries only the provider
	// and the PRIMARY directory, so every other workspace field has to be copied here
	// by hand: a field that is not listed in this block is silently zeroed, not
	// reported. Dropping AdditionalDirs shrinks the compacted session to one tree
	// while the tools keep writing into the others — a root set the session no longer
	// records (and a checkpoint manager that no longer covers them).
	newSess.AdditionalDirs = append([]string(nil), oldSess.AdditionalDirs...)
	// ProjectID is the same trap with a wider blast radius: it is what puts the child in the same
	// sidebar group and keeps the "started from project X" provenance the panel shows.
	newSess.ProjectID = oldSess.ProjectID
	// The worktree binding travels with the directory it describes: same working tree, same branch,
	// and the same answer to "may deleting this session remove that directory?".
	newSess.WorktreeOf = oldSess.WorktreeOf
	newSess.WorktreeBranch = oldSess.WorktreeBranch
	// The pin travels with the conversation, and it MOVES rather than being copied.
	newSess.Pinned = oldSess.Pinned
	// The cron-protection flag moves to the child row too.
	newSess.CronBound = oldSess.CronBound
	// Remote execution classification travels to the child.
	newSess.Kind = oldSess.Kind
	newSess.SkipDream = oldSess.SkipDream
	// NotifyOff travels with the conversation.
	newSess.NotifyOff = oldSess.NotifyOff
	// SkipApproval is deliberately NOT copied (see docs/agents/compact.md).
	newSess.SourceNodeID = oldSess.SourceNodeID
	// Logical conversation identity survives compaction.
	newSess.LogicalID = oldSess.LogicalConversationID()
	if err := sm.UpdateMeta(newSess); err != nil {
		return nil, fmt.Errorf("update new session meta: %w", err)
	}

	// Notify host BEFORE releasing old session's bindings (design §9.4).
	if notifier, ok := sm.(sessionSwitchNotifier); ok {
		notifier.NotifySessionSwitch(oldSess, newSess)
	}

	// 3. Update old session meta
	oldSess.CompactedChildID = newSess.ID
	oldSess.ThreadID = ""
	oldSess.Pinned = false
	oldSess.CronBound = false
	if err := sm.UpdateMeta(oldSess); err != nil {
		_ = err // best-effort
	}

	// 4. Run post-switch state migration (MCP discovered tools + reminder reset)
	// and collect the fresh first-message reminder block for the new session.
	var reminderBlock string
	if hooks.afterSwitch != nil {
		reminderBlock = hooks.afterSwitch(oldSess, newSess)
	}

	// 5. Write initial messages to the new session and build the exact matching
	// llm.Message history so ConvertSessionToLLMMessages reproduces it byte-for-byte.
	return writeAndBuildCompactHistory(sm, systemPrompt, summary, reminderBlock, completedTurn, pendingTurn, hooks.requireTrailingUser)
}

func formatCompactSummary(summary string) string {
	return fmt.Sprintf("历史摘要：\n\n%s\n\n---\n以上是之前对话的压缩摘要。", summary)
}

// writeAndBuildCompactHistory writes the compacted session's initial records to
// sm and returns the exact matching []llm.Message slice (with systemPrompt
// prepended). Recording reminderBlock as MessageTypeReminder right before the
// first MessageTypeUser guarantees ConvertSessionToLLMMessages rebuilds the
// identical prefix after a reload.
func writeAndBuildCompactHistory(
	sm SessionManager,
	systemPrompt, summary, reminderBlock string,
	completed, pending *compactTurn,
	requireTrailingUser bool,
) ([]llm.Message, error) {
	now := time.Now()
	summaryMsg := formatCompactSummary(summary)

	if err := sm.AppendMessage(&session.Message{
		Type:      session.MessageTypeAssistant,
		Timestamp: now,
		Content:   summaryMsg,
	}); err != nil {
		return nil, fmt.Errorf("append summary message: %w", err)
	}

	history := []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "assistant", Content: summaryMsg},
	}

	firstUserWritten := false
	appendUser := func(content, display string) error {
		if !firstUserWritten && reminderBlock != "" {
			if err := sm.AppendMessage(&session.Message{
				Type:      session.MessageTypeReminder,
				Timestamp: now,
				Content:   reminderBlock,
			}); err != nil {
				return fmt.Errorf("append compact reminder: %w", err)
			}
		}
		rec := &session.Message{
			Type:      session.MessageTypeUser,
			Timestamp: now,
			Content:   content,
		}
		if display != "" && display != content {
			rec.DisplayContent = display
		}
		if err := sm.AppendMessage(rec); err != nil {
			return fmt.Errorf("append compact user message: %w", err)
		}
		wireContent := content
		if !firstUserWritten && reminderBlock != "" {
			wireContent = reminderBlock + content
		}
		firstUserWritten = true
		history = append(history, llm.Message{Role: "user", Content: wireContent})
		return nil
	}

	appendAssistant := func(content string) error {
		if err := sm.AppendMessage(&session.Message{
			Type:      session.MessageTypeAssistant,
			Timestamp: now,
			Content:   content,
		}); err != nil {
			return fmt.Errorf("append compact assistant message: %w", err)
		}
		history = append(history, llm.Message{Role: "assistant", Content: content})
		return nil
	}

	switch {
	case completed != nil && pending != nil:
		if err := appendUser(completed.User, completed.UserDisplay); err != nil {
			return nil, err
		}
		if err := appendAssistant(completed.Assistant); err != nil {
			return nil, err
		}
		if err := appendUser(pending.User+compactPendingTurnNote, pending.UserDisplay); err != nil {
			return nil, err
		}
	case completed != nil:
		if err := appendUser(completed.User, completed.UserDisplay); err != nil {
			return nil, err
		}
		if err := appendAssistant(completed.Assistant); err != nil {
			return nil, err
		}
		if requireTrailingUser {
			if err := appendUser(compactContinueAfterLastTurnPrompt, ""); err != nil {
				return nil, err
			}
		}
	case pending != nil:
		if err := appendUser(pending.User+compactPendingTurnNote, pending.UserDisplay); err != nil {
			return nil, err
		}
	default:
		if err := appendUser(compactContinuePrompt, ""); err != nil {
			return nil, err
		}
	}

	return history, nil
}

// extractLastTurn scans the pre-compact session's messages and returns:
//   - completed: the most recent real user+assistant turn with non-empty text
//     (skipping manual /compact instruction turns and display-only /sh records)
//   - pending:   the trailing user turn if it has not yet received a final
//     assistant text reply (e.g. mid-turn auto-compact).
func extractLastTurn(msgs []session.Message) (completed *compactTurn, pending *compactTurn) {
	if len(msgs) == 0 {
		return nil, nil
	}
	compactInstr := strings.TrimSpace(commands.BuildCompactInstruction())

	var cur *compactTurn
	flush := func() {
		if cur == nil {
			return
		}
		if strings.TrimSpace(cur.User) != "" && strings.TrimSpace(cur.User) != compactInstr && cur.User != compactContinuePrompt && cur.User != compactContinueAfterLastTurnPrompt {
			if strings.TrimSpace(cur.Assistant) != "" {
				c := *cur
				completed = &c
			}
		}
		cur = nil
	}

	for _, m := range msgs {
		if m.AutoExpand {
			continue
		}
		switch m.Type {
		case session.MessageTypeUser:
			flush()
			cur = &compactTurn{
				User:        m.Content,
				UserDisplay: m.DisplayContent,
			}
		case session.MessageTypeAssistant:
			if cur != nil && strings.TrimSpace(m.Content) != "" {
				cur.Assistant = m.Content
			}
		}
	}

	if cur != nil {
		trimmedUser := strings.TrimSpace(cur.User)
		isSynthetic := trimmedUser == "" || trimmedUser == compactInstr ||
			cur.User == compactContinuePrompt || cur.User == compactContinueAfterLastTurnPrompt
		if !isSynthetic {
			if strings.TrimSpace(cur.Assistant) != "" {
				c := *cur
				completed = &c
			} else {
				p := *cur
				pending = &p
			}
		}
	}

	if completed != nil {
		completed.User = strutil.Truncate(completed.User, compactKeepTurnMaxRunes)
		completed.Assistant = strutil.Truncate(completed.Assistant, compactKeepTurnMaxRunes)
	}
	if pending != nil {
		pending.User = strutil.Truncate(pending.User, compactKeepTurnMaxRunes)
	}
	return completed, pending
}

// buildCompactHistory constructs the minimal fallback llm.Message history for a
// compacted session with no preserved turn.
func buildCompactHistory(systemPrompt, summary string) []llm.Message {
	return []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "assistant", Content: formatCompactSummary(summary)},
		{Role: "user", Content: compactContinuePrompt},
	}
}

// DrainCompactEvents collects the final assistant response from a RunOneOffStream
// event channel and returns the full response text. Non-text events (tool calls,
// thinking, etc.) are consumed but ignored. Returns an error if the channel
// ends without a complete turn or with an error.
func DrainCompactEvents(ch <-chan AgentEvent) (string, error) {
	var text strings.Builder
	var lastErr error

	for event := range ch {
		switch event.Type {
		case AgentEventTextDelta:
			text.WriteString(event.TextDelta)
		case AgentEventThinkingDelta:
			// Consume but ignore
		case AgentEventToolConfirmation:
			// Should not happen (compact agent doesn't have EditFile),
			// but consume gracefully — just ignore (relevant channel handle)
		case AgentEventAskUser:
			// Should not happen (AskUser unregistered), but consume gracefully
		case AgentEventToolCallStart, AgentEventToolCallArgs, AgentEventToolResult:
			// Consume tool events silently
		case AgentEventTurnComplete:
			if event.Result != nil {
				if event.Result.Response != "" {
					text.Reset()
					text.WriteString(event.Result.Response)
				}
				if event.Result.Error != nil {
					lastErr = event.Result.Error
				}
			}
		case AgentEventError:
			if event.Result != nil {
				if event.Result.Response != "" {
					text.Reset()
					text.WriteString(event.Result.Response)
				}
				if event.Result.Error != nil {
					lastErr = event.Result.Error
				}
			}
		}
	}

	result := strings.TrimSpace(text.String())
	if result == "" && lastErr != nil {
		return "", lastErr
	}
	return result, nil
}
