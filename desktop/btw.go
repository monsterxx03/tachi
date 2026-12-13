package main

// /btw — a side question about the conversation.
//
// It is not a turn, and the whole file exists to keep it that way: no beginTurn, no session
// writes, no state label, no completion notification, no checkpoint. A note runs on a fork
// (see agent.RunBtwStream) with the conversation as its prefix, streams back on its OWN event
// channel (`agent:btw` for the desktop, `btw` for the phone), and disappears when the session
// is reloaded because nothing ever wrote it down.
//
// The one thing it shares with a turn is the conversation's history: a side question has to
// understand "why does THIS fail", and that is exactly what the next turn's prefix contains —
// which also makes the answer cheap, since the request is a cache hit.

import (
	"context"
	"strings"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/agent/wdctx"
)

const (
	commandBtw = "btw"
	// btwEventName is the desktop window's channel for notes. Registered in main.go for the same
	// reason the other events are: an unregistered emit is silently dropped, which would look
	// exactly like "the note never started".
	btwEventName = "agent:btw"

	refuseBtwEmpty   = "旁注是空的：用法 /btw <问题>"
	refuseBtwBusy    = "会话正在运行，等这一轮结束再问"
	refuseBtwRunning = "上一个旁注还在回答，等它说完再问"
	refuseBtwNoModel = "模型还没准备好，稍后再试"
)

// btwRun is one side question in flight: its number (what the two screens address it by) and
// the cancel that abandons it.
type btwRun struct {
	id     int
	cancel context.CancelFunc
}

// startBtw answers a side question for one session. It returns "" when the note started, or a
// human-readable reason when it did not (the frontend shows that as a notice).
func (d *desktopApp) startBtw(id, question string) string {
	question = strings.TrimSpace(question)
	if id == "" {
		return refuseNoSession
	}
	if question == "" {
		return refuseBtwEmpty
	}

	d.mu.Lock()
	r := d.getRun(id)
	busy := r.running
	already := d.btwRuns[id] != nil
	d.mu.Unlock()
	if busy {
		return refuseBtwBusy
	}
	if already {
		return refuseBtwRunning
	}

	// A session that has never run a turn has no agent yet; a note reads the same conversation,
	// so it needs the same one built. Building is what a refused note must not do — which is why
	// both checks above come first.
	if r.agent == nil {
		pr, err := d.prepareSession(context.Background(), id)
		if err != nil || pr == nil || pr.agent == nil {
			return refuseBtwNoModel
		}
		r = pr
	}

	history := d.runHistory(id)
	if len(history) == 0 && r.agent != nil {
		if loaded, err := r.agent.LoadSessionHistory(); err == nil && len(loaded) > 0 {
			history = loaded
		}
	}
	systemPrompt := d.systemPromptFor(id)
	workDir := d.sessionWorkDir(id)

	ctx, cancel := context.WithCancel(context.Background())
	if workDir != "" {
		ctx = wdctx.WithDir(ctx, workDir)
	}
	d.mu.Lock()
	if d.btwRuns == nil {
		d.btwRuns = map[string]*btwRun{}
	}
	d.btwSeq++
	btwID := d.btwSeq
	run := &btwRun{id: btwID, cancel: cancel}
	d.btwRuns[id] = run
	ag := r.agent
	d.mu.Unlock()

	d.emitBtw(id, btwID, map[string]any{"kind": "start", "question": question})

	go func() {
		defer cancel()
		failMsg := ""
		for ev := range ag.RunBtwStream(ctx, question, history, systemPrompt) {
			switch ev.Type {
			case agent.AgentEventTextDelta:
				if ev.TextDelta != "" {
					d.emitBtw(id, btwID, map[string]any{"kind": "text", "text": ev.TextDelta})
				}
			case agent.AgentEventToolCallArgs:
				d.emitBtw(id, btwID, map[string]any{
					"kind": "tool", "line": tools.ToolArgsSummary(ev.ToolName, ev.ToolArgs),
				})
			case agent.AgentEventToolResult:
				if ev.ToolIsError {
					d.emitBtw(id, btwID, map[string]any{"kind": "tool", "line": "✗ " + ev.ToolName + " 失败"})
				}
			case agent.AgentEventError:
				failMsg = "旁注回答失败"
				if ev.Result != nil && ev.Result.Error != nil {
					failMsg = ev.Result.Error.Error()
				}
			}
		}
		d.mu.Lock()
		// Only OUR entry: an abandoned note's goroutine can land here after a newer one has
		// taken the slot, and deleting by session id alone would unseat the new note.
		if cur := d.btwRuns[id]; cur == run {
			delete(d.btwRuns, id)
		}
		d.mu.Unlock()
		if failMsg != "" {
			d.emitBtw(id, btwID, map[string]any{"kind": "error", "error": failMsg})
			return
		}
		d.emitBtw(id, btwID, map[string]any{"kind": "done"})
	}()
	return ""
}

// cancelBtw abandons a session's in-flight note (the session is being deleted, or the window
// closed it). Nothing is written, so there is nothing to clean up but the goroutine.
func (d *desktopApp) cancelBtw(id string) {
	d.mu.Lock()
	run := d.btwRuns[id]
	delete(d.btwRuns, id)
	d.mu.Unlock()
	if run != nil {
		run.cancel()
	}
}

// emitBtw sends one note event to both screens. The two payloads differ only in shape: the
// desktop listens to one named event and reads the session off the payload, while the phone's
// stream is keyed by session and switches on `type`.
func (d *desktopApp) emitBtw(sessionID string, btwID int, payload map[string]any) {
	desk := map[string]any{"sessionId": sessionID, "btwId": btwID}
	for k, v := range payload {
		desk[k] = v
	}
	d.emit(btwEventName, desk)

	phone := map[string]any{"type": mobileEvBtw, "btwId": btwID}
	for k, v := range payload {
		phone[k] = v
	}
	d.mobileNotify(sessionID, phone)
}
