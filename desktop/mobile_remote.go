package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/session"
)

// 手机写的那一半：按会话寻址的加载、发送、停止、回答，以及附件下载。
//
// 这一层最容易做错的地方不是权限，而是**地址**：桌面那几个「当前会话」的方法
// （LoadSession / SwitchProvider / GetSkipApproval / SetSkipApproval）认的是 d.activeID，
// 手机一调就会改到桌面上正看着的那一段 —— 所以这里每一条都只认调用方点名的 id。

// loadSessionForRemote is LoadSession's first two steps WITHOUT the third.
//
//  1. prepareSession — build this session's own agent and manager;
//  2. restore its LLM history into r.history;
//  3. (nothing: no activeID, no state event)
//
// The missing third step is the point: the phone opening a conversation must not move the
// window. The history restore is not optional either — startTurn ALWAYS reads r.history
// (runHistory), and prepareSession does not fill it, so a first message sent from the phone to
// a session the desktop never opened would silently drop everything the model had been told
// before. It fails in the worst way: the screen looks fine.
func (d *desktopApp) loadSessionForRemote(id string) (*sessionRun, error) {
	if d.sm == nil {
		return nil, fmt.Errorf("no session manager")
	}
	if d.sessionRecord(id) == nil {
		return nil, errMobileNoSession
	}
	r, err := d.prepareSession(context.Background(), id)
	if err != nil {
		return nil, err
	}
	if r.agent == nil {
		return nil, fmt.Errorf("agent not ready")
	}
	var history []llm.Message
	if h, herr := r.agent.LoadSessionHistory(); herr == nil {
		history = h
	}
	d.mu.Lock()
	// A turn in flight owns the history: it is writing the next request out of it, and
	// replacing it under the turn would make that request skip work already done.
	if !r.running {
		r.history = history
	}
	d.mu.Unlock()
	return r, nil
}

// mobileSend handles one of the three send modes and answers the protocol's (status, code).
// The refusal reason is passed through verbatim where it is specific enough to act on: the
// phone screen is small, and the reason IS the only thing the reader can act on.
//
// attachments are the names uploads answered with (POST /v1/sessions/{id}/files) — NOT paths. They
// become @-references here, resolved inside this session's own uploads directory, and then travel
// the existing route: @-expansion at turn start turns a text file into content, an image into a
// multi-modal part, anything else into "read it with your tools". There is no second way for a file
// to reach the model, which is why this layer only has to name one.
func (d *desktopApp) mobileSend(id, text, mode string, attachments []string) (int, string) {
	_, status, code := d.mobileSendWithReply(id, text, mode, attachments)
	return status, code
}

func (d *desktopApp) mobileSendWithReply(id, text, mode string, attachments []string) (string, int, string) {
	if text == "" && len(attachments) == 0 {
		return "", http.StatusBadRequest, "bad_request"
	}
	ss := d.sessionRecord(id)
	if ss == nil {
		return "", http.StatusNotFound, "no_session"
	}
	if ss.Kind != "" {
		return "", http.StatusConflict, "read_only"
	}
	if d.busySessions()[id] {
		return "", http.StatusConflict, "held_by_task"
	}
	// A conversation a channel owns is driven by THAT runtime, not by this one: the two keep
	// separate in-memory histories over the same session, so this side may speak but must not write.
	// See channel_mirror.go.
	if ss.ThreadID != "" {
		status, code := d.mobileSendToChannel(ss, id, text, mode, attachments)
		return "", status, code
	}
	// A leading "/" is a SLASH COMMAND, not something to say to the model — the same rule the
	// desktop composer applies when a message is committed (composer.tsx's route). Without this the
	// phone's "/sh ls" went to the model as prose, which is the half of issue #87 that made /sh
	// unreachable from this screen at all.
	//
	// send only: a command has no turn to steer, and treating it as steer text would inject it into
	// whatever the model is doing.
	if mode == "send" && strings.HasPrefix(strings.TrimSpace(text), "/") {
		if len(attachments) > 0 {
			// The attachments would vanish silently: a command takes no @-references.
			return "", http.StatusBadRequest, "bad_request"
		}
		return d.mobileRunCommandWithReply(id, text)
	}
	refs, status, code := d.mobileUploadRefs(id, attachments)
	if code != "" {
		return "", status, code
	}
	// full goes to the model, shown to the transcript (see mobileMessageWithFiles).
	full, shown := mobileMessageWithFiles(text, refs, attachments)
	text = full
	switch mode {
	case "send":
		if running, _ := d.mobileRunState(id); running {
			return "", http.StatusConflict, "turn_running"
		}
		// Restore the context BEFORE the turn starts: see loadSessionForRemote.
		if _, err := d.loadSessionForRemote(id); err != nil {
			if errors.Is(err, errMobileNoSession) {
				return "", http.StatusNotFound, "no_session"
			}
			return "", http.StatusConflict, "agent_unavailable"
		}
		switch d.startTurnFrom(id, text, shown, originMobile) {
		case "ok":
			return "", 0, ""
		case refuseTurnRunning:
			return "", http.StatusConflict, "turn_running"
		case refuseNoSession:
			return "", http.StatusNotFound, "no_session"
		default:
			return "", http.StatusConflict, "send_refused"
		}
	case "steer":
		running, hasSteer := d.mobileRunState(id)
		if !running {
			return "", http.StatusConflict, "not_running"
		}
		// A scheduled turn deliberately has no steer channel: its message queue waits for the
		// job to finish (see the cron section of desktop.md). Saying "not running" here would
		// send the reader looking for a turn that is very much running.
		if !hasSteer {
			return "", http.StatusConflict, "steer_unsupported"
		}
		switch d.steerFrom(id, text, shown, originMobile) {
		case steerOK:
			return "", 0, ""
		case steerNotRunning:
			return "", http.StatusConflict, "not_running"
		case steerMissed:
			// The loop is past that steer point (the answer raced the tool boundary). Not a
			// failure: the phone puts the text back in its queue and sends it as the next
			// message when the turn ends — see docs/agents/mobile-protocol.md.
			return "", http.StatusConflict, "steer_missed"
		default:
			return "", http.StatusConflict, "steer_failed"
		}
	case "interrupt":
		// Nothing is running, so this is really a plain send: the context still has to be
		// restored before the turn starts (same reason as the "send" case).
		if running, _ := d.mobileRunState(id); !running {
			if _, err := d.loadSessionForRemote(id); err != nil {
				if errors.Is(err, errMobileNoSession) {
					return "", http.StatusNotFound, "no_session"
				}
				return "", http.StatusConflict, "agent_unavailable"
			}
		}
		switch d.stopAndSendFrom(id, text, shown, originMobile) {
		case "ok":
			return "", 0, ""
		case "empty":
			return "", http.StatusBadRequest, "bad_request"
		case refuseTurnRunning:
			return "", http.StatusConflict, "turn_running"
		default:
			return "", http.StatusConflict, "send_refused"
		}
	}
	return "", http.StatusBadRequest, "bad_request"
}

// mobileStop cancels the named session's turn. It is addressed by id, not by "whatever the
// window is showing" (Stop is the window's version of this). When this session owns Computer
// Mode (or a computer action is active/paused), stop the computer operation immediately too.
func (d *desktopApp) mobileStop(id string) (int, string) {
	if d.sessionRecord(id) == nil {
		return http.StatusNotFound, "no_session"
	}
	if d.isComputerModeSession(id) {
		computer.Stop()
	}
	d.stopTurnFor(id)
	return 0, ""
}

func (d *desktopApp) mobileComputerStateFor(st computer.State) mobileComputerState {
	d.mu.Lock()
	sid := d.computerModeSession
	d.mu.Unlock()
	return mobileComputerState{
		Available: computer.Available(),
		Mode:      st.Mode,
		SessionID: sid,
		Active:    st.Active,
		Lingering: st.Lingering,
		App:       st.App,
		Action:    st.Action,
		Paused:    st.Paused,
		Handoff:   st.Handoff,
		Reason:    st.PauseReason,
	}
}

func (d *desktopApp) mobileComputerState() mobileComputerState {
	return d.mobileComputerStateFor(computer.CurrentState())
}

func (d *desktopApp) notifyMobileComputerStateFor(st computer.State) {
	d.mobileBroadcast(map[string]any{
		"type":     mobileEvComputerState,
		"computer": d.mobileComputerStateFor(st),
	})
}

func (d *desktopApp) notifyMobileComputerState() {
	d.notifyMobileComputerStateFor(computer.CurrentState())
}

// mobileSetComputerMode turns Computer Mode on or off for a session from the phone.
func (d *desktopApp) mobileSetComputerMode(id string, enabled bool) (mobileComputerState, int, string) {
	ss := d.sessionRecord(id)
	if ss == nil {
		return d.mobileComputerState(), http.StatusNotFound, "no_session"
	}
	if ss.Kind != "" || ss.ThreadID != "" {
		return d.mobileComputerState(), http.StatusConflict, "read_only"
	}
	if !enabled {
		if d.isComputerModeSession(id) {
			d.exitComputerMode()
		}
		return d.mobileComputerState(), 0, ""
	}
	if !computer.Available() {
		return d.mobileComputerState(), http.StatusConflict, "当前电脑不支持电脑模式（仅 macOS 桌面端可用）"
	}
	st := computer.Status()
	if !st.Accessibility || !st.ScreenCapture {
		var msg string
		switch {
		case !st.Accessibility && !st.ScreenCapture:
			msg = "请先在电脑上授权「辅助功能」和「屏幕录制」"
		case !st.Accessibility:
			msg = "请先在电脑上授权「辅助功能」"
		default:
			msg = "请先在电脑上授权「屏幕录制」"
		}
		return d.mobileComputerState(), http.StatusConflict, msg
	}
	d.enterComputerMode(id)
	return d.mobileComputerState(), 0, ""
}

// mobileComputerControl routes pause / resume / stop / correct actions from the phone's
// computer-mode control bar straight to the desktop computer controller.
func (d *desktopApp) mobileComputerControl(action, text string) (mobileComputerState, int, string) {
	switch strings.TrimSpace(action) {
	case "pause":
		d.blurComputerBar()
		computer.Pause("你在手机上点了暂停")
	case "resume":
		d.blurComputerBar()
		computer.Resume()
	case "stop":
		d.blurComputerBar()
		computer.Stop()
	case "correct":
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			return d.mobileComputerState(), http.StatusBadRequest, "bad_request"
		}
		d.blurComputerBar()
		computer.Correct(trimmed)
	default:
		return d.mobileComputerState(), http.StatusBadRequest, "bad_request"
	}
	st := d.mobileComputerState()
	d.notifyMobileComputerState()
	return st, 0, ""
}

// mobileDeleteSession deletes a conversation from the phone. It goes through DeleteSession, so
// the same rule holds here: a session with a turn in flight is refused, not stopped underneath.
func (d *desktopApp) mobileDeleteSession(id string) (int, string) {
	if d.sessionRecord(id) == nil {
		return http.StatusNotFound, "no_session"
	}
	switch res := (&AgentService{desk: d}).DeleteSession(id, false); res {
	case "ok":
		return 0, ""
	case refuseDeleteRunning:
		return http.StatusConflict, "turn_running"
	default:
		return http.StatusInternalServerError, "delete_failed"
	}
}

// mobileRunCommand runs a slash command for the conversation the PHONE is reading.
//
// The parse is the desktop composer's own (parseCommand), so what counts as a command cannot drift
// between the two screens. What differs is only WHICH commands may run here: the ones whose output
// IS the conversation, plus /commit (whose outcome travels via mobileEvOneOff as a single line).
// Other one-off runs (/review, /dream) belong to the desktop's side panel, so they stay refused.
// mobileSessionCommands returns the built-in slash commands that mobile can run plus this
// session's enabled skills — the phone's equivalent of desktop's ListCommands + ListSkillCommands.
func (d *desktopApp) mobileSessionCommands(sessionID string) ([]CommandVO, []CommandVO, int, string) {
	if _, status, code := d.mobileSessionByID(sessionID); code != "" {
		return nil, nil, status, code
	}
	defs := cmds.MatchPrefixForMode("", cmds.ModeDesktop)
	builtins := make([]CommandVO, 0, len(defs))
	for _, def := range defs {
		if _, ok := desktopCommandHandlers[def.Name]; !ok {
			continue
		}
		// Only advertise commands mobile actually handles (other one-off side-panel commands stay desktop-only).
		if def.Name != commandModel && def.Name != commandBtw && def.Name != commandStopAll && def.Name != commandCommit && laneFor(def.Name) != laneTranscript {
			continue
		}
		builtins = append(builtins, CommandVO{
			Name:        def.Name,
			Description: def.Description,
			InputHint:   def.InputHint,
		})
	}
	skills := (&AgentService{desk: d}).ListSkillCommands(sessionID)
	if skills == nil {
		skills = []CommandVO{}
	}
	return builtins, skills, 0, ""
}

func (d *desktopApp) mobileRunCommandWithReply(id, text string) (string, int, string) {
	name, args, refusal := parseCommand(text)
	if refusal != "" {
		if skillName, extraArgs, ok := d.matchSkillCommand(id, text); ok {
			if running, _ := d.mobileRunState(id); running {
				return "", http.StatusConflict, "turn_running"
			}
			if r := d.startSkillTurn(id, skillName, extraArgs, strings.TrimSpace(text), originMobile); r != "" {
				return "", http.StatusConflict, "command_refused"
			}
			return "", 0, ""
		}
		return "", http.StatusBadRequest, "unknown_command"
	}
	// /stopall works while a turn is running — identical to desktop's RunCommand.
	if name == commandStopAll {
		return d.stopAllTasks(id), 0, ""
	}
	// A side question is the one command whose output is NOT the transcript of a turn: it has
	// its own event stream (see mobileEvBtw) and writes nothing, so it skips both the lane rule
	// and the turn machinery below.
	if name == commandBtw {
		if running, _ := d.mobileRunState(id); running {
			return "", http.StatusConflict, "turn_running"
		}
		if refusal := d.startBtw(id, args); refusal != "" {
			return "", http.StatusConflict, "command_refused"
		}
		return "", 0, ""
	}
	if name == commandModel {
		return "", http.StatusConflict, "command_desktop_only"
	}
	if name == commandSkill {
		if sub, extraArgs, isActivate := parseSkillSubcommand(args); isActivate {
			if running, _ := d.mobileRunState(id); running {
				return "", http.StatusConflict, "turn_running"
			}
			if r := d.startSkillTurn(id, sub, extraArgs, strings.TrimSpace(text), originMobile); r != "" {
				return "", http.StatusConflict, "command_refused"
			}
			return "", 0, ""
		}
	}
	if name == commandCommit {
		if running, _ := d.mobileRunState(id); running {
			return "", http.StatusConflict, "turn_running"
		}
		if _, refusal := d.resolveCommitRoots(id, args); refusal != "" {
			return refusal, 0, ""
		}
		if refusal := d.startCommand(id, name, args, reviewScope{}, "", laneFor(name), desktopCommandHandlers[name]); refusal != "" {
			return "", http.StatusConflict, "command_refused"
		}
		return "", 0, ""
	}
	if laneFor(name) != laneTranscript {
		return "", http.StatusConflict, "command_desktop_only"
	}
	// Checked before startCommand so the phone gets the code that tells it what to do (send later or
	// interrupt), rather than a generic refusal.
	if running, _ := d.mobileRunState(id); running {
		return "", http.StatusConflict, "turn_running"
	}
	if refusal := d.startCommand(id, name, args, reviewScope{}, "", laneFor(name), desktopCommandHandlers[name]); refusal != "" {
		return "", http.StatusConflict, "command_refused"
	}
	return "", 0, ""
}

// mobileRunState reads a session's turn state WITHOUT creating a run entry: a lookup that
// only asks "is something running here?" must not leave an empty sessionRun behind.
func (d *desktopApp) mobileRunState(id string) (running, hasSteer bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// A turn the phone asked a CHANNEL to run is in flight too, and its conversation steers (that is
	// what the channel does with a message that lands mid-turn).
	if _, ok := d.mirrors[id]; ok {
		return true, true
	}
	r := d.ownerOfLocked(id)
	if r == nil {
		return false, false
	}
	return r.running, r.steerCh != nil
}

func (d *desktopApp) stopTurnFor(id string) {
	d.mu.Lock()
	var cancel context.CancelFunc
	if turn, ok := d.mirrors[id]; ok {
		// A channel-owned conversation: Stop reaches the turn through the channel runtime, which
		// owns it (see channel_mirror.go).
		cancel = turn.cancel
	} else if r := d.ownerOfLocked(id); r != nil {
		cancel = r.turnCancel
	}
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// mobileAnswerPermission goes through the SAME function the window and the device use: one
// decision has one implementation, so a click on the phone and a click on the card cannot
// behave differently (design 不变量 2).
func (d *desktopApp) mobileAnswerPermission(id, toolID, decision string) (int, string) {
	if decision != permAllowOnce && decision != permDeny {
		// V1 deliberately has no 「本会话全部允许」: it is a one-shot batch grant, and a
		// mis-tap on a phone costs too much. The desktop card keeps it.
		return http.StatusBadRequest, "bad_request"
	}
	err := d.answerPermission(id, toolID, decision)
	if err == nil {
		return 0, ""
	}
	switch err.Error() {
	case "no such pending request", "already answered":
		return http.StatusConflict, "no_such_pending_request"
	}
	return http.StatusConflict, "answer_failed"
}

// mobileAnswerQuestions answers the session's pending AskUserQuestion.
//
// The answers' shape is the desktop's own convention (key = the question's full text,
// values joined with ", "), because the model must read the same words whichever screen asked.
// `decline` is an EMPTY answer set: the model is told the question went unanswered, rather
// than being handed a choice nobody made.
func (d *desktopApp) mobileAnswerQuestions(id string, answers map[string]string, decline bool) (int, string) {
	if d.sessionRecord(id) == nil {
		return http.StatusNotFound, "no_session"
	}
	if !d.hasPendingAsk(id, askKindAskUser) {
		return http.StatusConflict, "no_such_pending_request"
	}
	if decline {
		answers = map[string]string{}
	}
	if err := d.answerAskUser(id, answers, nil); err != nil {
		return http.StatusConflict, "no_such_pending_request"
	}
	return 0, ""
}

func (d *desktopApp) hasPendingAsk(sessionID string, kind pendingAskKind) bool {
	for _, a := range d.snapshotAsks() {
		if a.sessionID == sessionID && a.kind == kind {
			return true
		}
	}
	return false
}

// switchProviderFor is SwitchProvider addressed by session: the model list's choice lands on
// the conversation it was made in, never on whatever the window happens to display.
func (d *desktopApp) switchProviderFor(id, name string) error {
	if id == "" {
		return errors.New(refuseNoSession)
	}
	if d.config() == nil {
		return errors.New("agent not ready")
	}
	r, err := d.prepareSession(context.Background(), id)
	if err != nil {
		return err
	}
	if r.agent == nil {
		return errors.New(refuseNoSession)
	}
	if _, err := r.agent.SetResolvedProvider(name); err != nil {
		return err
	}
	if r.sm != nil {
		if cur := r.sm.Current(); cur != nil {
			applyThinking(r.agent, cur.ThinkingLevel)
			if cur.ProviderName != name {
				cur.ProviderName = name
				_ = r.sm.UpdateMeta(cur) // best-effort, same as the window's switch
			}
		}
	}
	d.mu.Lock()
	r.agentProvider = name
	d.mu.Unlock()
	d.notifySessionPrefs(id, name, d.skipApprovalFor(id), d.sessionNotifyOff(id))
	return nil
}

// skipApprovalFor reads the session RECORD's mode (the durable half; the live half is the
// agent's session-wide approval, derived from this record whenever an agent is built).
func (d *desktopApp) skipApprovalFor(id string) bool {
	if id == "" {
		return false
	}
	r := d.runOf(id)
	if r == nil || r.sm == nil {
		if ss := d.sessionRecord(id); ss != nil {
			return ss.SkipApproval
		}
		return false
	}
	if cur := r.sm.Current(); cur != nil {
		return cur.SkipApproval
	}
	return false
}

// setSkipApprovalFor is SetSkipApproval addressed by session. The record is written FIRST and
// the live agent second: a failed write puts the record back and touches no agent, so the two
// halves cannot end up describing different modes.
//
// It deliberately does NOT prepareSession first. This is a preference on the RECORD, and
// building an agent (tools, provider, MCP roots) just to flip one bool would fail on a machine
// mid-reconfiguration — the very machine whose phone should still be able to turn cards off.
func (d *desktopApp) setSkipApprovalFor(id string, skip bool) error {
	if d.config() == nil {
		return errors.New("agent not ready")
	}
	if id == "" {
		return errors.New(refuseNoSession)
	}
	// A live run owns its own copy of the record (a turn writes meta from it), so when there is
	// one, write through THAT: writing through the global store would be overwritten by the
	// turn's next save.
	if r := d.runOf(id); r != nil && r.sm != nil {
		if cur := r.sm.Current(); cur != nil {
			if cur.SkipApproval == skip {
				return nil
			}
			prev := cur.SkipApproval
			cur.SkipApproval = skip
			if err := r.sm.UpdateMeta(cur); err != nil {
				cur.SkipApproval = prev
				return fmt.Errorf("保存会话失败：%v", err)
			}
			if r.agent != nil {
				r.agent.SetAllowAllAsksForSession(skip)
			}
			provider, _ := d.sessionPrefs(id)
			d.notifySessionPrefs(id, provider, skip, d.sessionNotifyOff(id))
			return nil
		}
	}
	if d.sm == nil {
		return errors.New(refuseNoSession)
	}
	ss := d.sessionRecord(id)
	if ss == nil {
		return errors.New(refuseNoSession)
	}
	if ss.SkipApproval == skip {
		return nil
	}
	prev := ss.SkipApproval
	ss.SkipApproval = skip
	if err := d.sm.UpdateMeta(ss); err != nil {
		ss.SkipApproval = prev
		return fmt.Errorf("保存会话失败：%v", err)
	}
	d.notifySessionPrefs(id, ss.ProviderName, skip, ss.NotifyOff)
	return nil
}

// setNotifyOffFor is the per-session push switch, addressed by session.
//
// It is the same shape as setSkipApprovalFor — record first, live object second, and no
// prepareSession (a preference on the record must be writable on a machine between providers,
// which is exactly when a phone should still be able to silence a conversation). It differs in
// one way: there is no agent half to update, because the switch is read by the pusher at the
// moment it sends, off the record it already has.
func (d *desktopApp) setNotifyOffFor(id string, off bool) error {
	if d.config() == nil {
		return errors.New("agent not ready")
	}
	if id == "" {
		return errors.New(refuseNoSession)
	}
	if r := d.runOf(id); r != nil && r.sm != nil {
		if cur := r.sm.Current(); cur != nil {
			if cur.NotifyOff == off {
				return nil
			}
			prev := cur.NotifyOff
			cur.NotifyOff = off
			if err := r.sm.UpdateMeta(cur); err != nil {
				cur.NotifyOff = prev
				return fmt.Errorf("保存会话失败：%v", err)
			}
			provider, skip := d.sessionPrefs(id)
			d.notifySessionPrefs(id, provider, skip, off)
			return nil
		}
	}
	if d.sm == nil {
		return errors.New(refuseNoSession)
	}
	ss := d.sessionRecord(id)
	if ss == nil {
		return errors.New(refuseNoSession)
	}
	if ss.NotifyOff == off {
		return nil
	}
	prev := ss.NotifyOff
	ss.NotifyOff = off
	if err := d.sm.UpdateMeta(ss); err != nil {
		ss.NotifyOff = prev
		return fmt.Errorf("保存会话失败：%v", err)
	}
	d.notifySessionPrefs(id, ss.ProviderName, ss.SkipApproval, off)
	return nil
}

// mobileAttachment resolves a downloadable attachment: the id must name a SendFile call IN THIS
// session's records. It never takes a path — that is what keeps "the token can read any file"
// from being a capability of this interface (design 不变量 9).
func (d *desktopApp) mobileAttachment(sessionID, attachmentID string) (path, mimeType string, size int64, status int, code string) {
	ss := d.sessionRecord(sessionID)
	if ss == nil {
		return "", "", 0, http.StatusNotFound, "no_session"
	}
	if d.sm == nil {
		return "", "", 0, http.StatusInternalServerError, "no_session"
	}
	raw, err := d.sm.LoadSessionMessages(sessionID)
	if err != nil {
		return "", "", 0, http.StatusNotFound, "no_session"
	}
	for _, rm := range raw {
		if rm.Type != session.MessageTypeToolCall || rm.Name != tools.ToolNameSendFile || rm.ToolCallID != attachmentID {
			continue
		}
		p := sendFilePath(rm.Args)
		if p == "" {
			break
		}
		abs := d.resolveAttachmentPath(ss, p)
		if abs == "" {
			break
		}
		st, statErr := os.Stat(abs)
		if statErr != nil || !st.Mode().IsRegular() {
			break
		}
		if st.Size() > d.mobileAttachmentLimit() {
			return "", "", 0, http.StatusRequestEntityTooLarge, "too_large"
		}
		return abs, mobileMimeType(p), st.Size(), 0, ""
	}
	return "", "", 0, http.StatusNotFound, "no_such_file"
}

// serveMobileAttachment streams one delivered file. The path is never taken from the request:
// it came out of the session's own record a moment ago.
func (d *desktopApp) serveMobileAttachment(w http.ResponseWriter, r *http.Request, sessionID, attachmentID string) {
	path, mimeType, size, status, code := d.mobileAttachment(sessionID, attachmentID)
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		mobileFail(w, http.StatusNotFound, "no_such_file")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", fmt.Sprint(size))
	w.Header().Set("Content-Disposition", "inline; filename="+filepath.Base(path))
	_, _ = io.Copy(w, f)
}
