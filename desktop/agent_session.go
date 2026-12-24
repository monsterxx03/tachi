package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/browser"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/node"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/session"
)

// nodeEndTaskTimeout bounds the local round trip that ends a session's work. Loopback plus one
// small answer, so anything slower is a wedged host rather than a busy one.
const nodeEndTaskTimeout = 10 * time.Second

// SessionInfo is a lightweight session summary for the sidebar list.
type SessionInfo struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Provider  string    `json:"provider"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// CompactedParentID names the session this one was compacted FROM ("" when it was not). It is
	// the one piece of the compaction chain the sidebar needs: a chain is ONE conversation, and the
	// frontend folds a parent under the child it became. The child is the newest link, so a fresh
	// launch can rebuild the same shape from meta.json — which the frontend's own memory of the
	// live switch (agent:session_switched) could not do.
	CompactedParentID string `json:"compactedParentId,omitempty"`
	// CompactedParentTitle is that parent's title, recorded on the child when the chain was made.
	// It travels because the FOLD cannot always happen: a parent can be deleted, or swept by
	// session cleanup (max_keep) between one launch and the next, and the row then had nothing left
	// to say the conversation had ever been compacted — `compactedParentId` names a session that
	// is no longer in the list, so the sidebar dropped it in silence. With the title the row can
	// still say what became of the other half.
	CompactedParentTitle string `json:"compactedParentTitle,omitempty"`
	// ProjectID is the desktop project this session belongs to ("" = project-less). Only the ID
	// travels: the sidebar joins it against ListProjects() for the group's name, so renaming a
	// project relabels every row without touching a single session (design §3.3).
	ProjectID string `json:"projectId,omitempty"`
	// WorktreeBranch is set when this session works in a git worktree TACHI created: the branch
	// checked out there. The sidebar shows it beside the row (「这个会话的改动不在主目录里」) and
	// does so from the record — probing git per row would be one subprocess per conversation in
	// the list.
	WorktreeBranch string `json:"worktreeBranch,omitempty"`
	// WorktreePath is that checkout's directory — the session's primary, carried separately so the
	// delete dialog can name the directory it is offering to remove.
	WorktreePath string `json:"worktreePath,omitempty"`
	// WorkspaceChanged says this session's directory no longer matches what its project would hand
	// a NEW session. It is computed at list time (it has to move the moment either side moves) and
	// is what the row's small dot reads.
	WorkspaceChanged bool `json:"workspaceChanged,omitempty"`
	// Pinned keeps this session at the top of ITS OWN group in the sidebar — a project's members,
	// or the project-less bucket. It never crosses a group boundary, and it is the session
	// record's own field (session.Session.Pinned), so the order survives a restart and every
	// reader of the list agrees on it.
	Pinned bool `json:"pinned,omitempty"`
	// CronCount is how many desktop scheduled tasks write into this
	// conversation. It is derived (from crons.json + the session's logical id),
	// never stored on the session: deleting the task or re-binding it must make
	// the badge disappear with no migration. The sidebar row and the composer's
	// clock badge both read it.
	CronCount int `json:"cronCount,omitempty"`
	// CronNextRun is when this conversation next wakes up on its own: the EARLIEST fire among its
	// active tasks, zero when none is scheduled (no tasks, or every one paused). Derived in the
	// same scan as CronCount, and omitted when zero so a row with nothing scheduled is drawn
	// exactly as before.
	//
	// It is the time, not a rendered string: each frontend says it in its own voice (the sidebar's
	// ladder starts at the clock, the phone's differs), and the same rule the composer follows —
	// the frontend formats, the backend reports facts.
	CronNextRun time.Time `json:"cronNextRun,omitzero"`
	// SkipDream says background memory consolidation leaves this conversation alone
	// (session.Session.SkipDream). The sidebar needs it to label the action correctly
	// (跳过 / 恢复), so it travels with the row.
	SkipDream bool `json:"skipDream,omitempty"`
	// Quick says the launcher started this conversation (session.Session.Quick): a one-off
	// question that was never meant to join the working list. The sidebar and the phone hide
	// these rows unless the reader asks for them; the launcher uses it to tell its own sessions
	// apart from the conversation the window is working in.
	Quick bool `json:"quick,omitempty"`
	// Kind marks a session a SUBSYSTEM owns rather than the person at the keyboard — today a
	// receiving node's A2A execution (session.KindA2AExecution). It travels so the sidebar can
	// LABEL such a row instead of presenting it as a conversation the reader had; the label is
	// not the rule, which is enforced at the agent's entry (agent/Managed) and refuses a local
	// turn whatever the frontend does. A read-only banner is a courtesy; the refusal is the
	// boundary.
	Kind string `json:"kind,omitempty"`
	// HeldByTask says a running EXECUTION is holding this session (session.Retention's task hold).
	//
	// It is here for two decisions the reader makes in this window: whether a delete will be
	// refused, and whether to offer to STOP that execution (EndSessionTask). Both are about
	// work that is happening on this machine but NOT in this process — a node's turn — so the
	// fact has to travel; the desktop's own run map says nothing about it.
	HeldByTask bool `json:"heldByTask,omitempty"`
	// SourceNodeID is the identity that OPENED this conversation, when a subsystem owns it: the
	// caller's node id out of its certificate (session.Session.SourceNodeID) — the one thing a peer
	// cannot choose.
	SourceNodeID string `json:"sourceNodeId,omitempty"`
	// SourceNode is what THIS machine calls that identity: the alias of the peer whose pinned key
	// matches it (node.PeerAliases). EMPTY means "no pinned record" — the machine has never reached
	// that peer outbound, which is the normal state for a receive-only node and a correct answer
	// rather than a missing one. The frontend says so in its own words; what it must never do is
	// show a name the CALLER reported about itself, since any key can claim any name.
	SourceNode string `json:"sourceNode,omitempty"`
}

// SessionMessage mirrors a raw session message (with iteration/seq/timestamp)
// so the frontend can reconstruct the true in-turn ordering and show timestamps.
type SessionMessage struct {
	// Index is the message's position in the session's own record list
	// (messages.jsonl), NOT in the page it arrived with. A checkpoint boundary is
	// expressed the same way (checkpoint.Record.Records is the record index where
	// a turn's records begin), so this is what lets the transcript say "rewind to
	// the turn that started here" without duplicating any bookkeeping.
	Index   int    `json:"index"`
	Role    string `json:"role"` // user/assistant/tool_call/tool_result/reminder
	Content string `json:"content"`
	// DisplayContent is the user's own text when it differs from Content — only @-file
	// expansion does that today (Content is the file inlined for the model). The transcript
	// shows it for a user record; nothing else reads it.
	DisplayContent string `json:"displayContent,omitempty"`
	// Images are the images a USER record was sent with, as absolute paths to the session's own
	// blobs (session.FileStore.ImagePath). The transcript draws them in the bubble: the parts they
	// come from are the multi-modal pieces of what went out, and — unlike the pasted file next to
	// them — a blob is copied along when a conversation is forked or rewound, so it is the one
	// place a reloaded history can still find the picture.
	Images    []string `json:"images,omitempty"`
	Timestamp string   `json:"timestamp,omitempty"` // RFC3339
	Iteration int      `json:"iteration,omitempty"` // 1-based LLM call within the turn
	Seq       int      `json:"seq,omitempty"`       // session-wide request # (0 = not request-bound)
	// Turn and Changes are the footer's data, stamped on the record that BEGINS a checkpointed
	// turn: a transcript reloaded from disk then shows the same numbers a live one did, from
	// the same source, without the frontend mapping record indexes to turns itself.
	Turn       int            `json:"turn,omitempty"`
	Changes    *TurnChangesVO `json:"changes,omitempty"`
	Thinking   string         `json:"thinking,omitempty"`
	ToolCalls  []ToolCallVo   `json:"toolCalls,omitempty"`
	ToolName   string         `json:"toolName,omitempty"`
	ToolResult string         `json:"toolResult,omitempty"`
	ToolCallID string         `json:"toolCallId,omitempty"`
	Title      string         `json:"title,omitempty"` // human-readable args summary
	Args       string         `json:"args,omitempty"`  // raw JSON args
	IsError    bool           `json:"isError,omitempty"`
	// AutoExpand marks a call the USER typed (the desktop's /sh): the transcript shows its output
	// unfolded, and it is deliberately absent from the model's history (see session.Message).
	AutoExpand bool `json:"autoExpand,omitempty"`
	// Change is the file change this tool call set out to make (nil for tools that
	// change no text). It is DERIVED from Args, never persisted, so reloading any old
	// session shows the same diffs with no migration.
	Change *FileChangeVO `json:"change,omitempty"`
}

// SessionPage is a page of a session's raw messages plus whether older
// messages remain to be loaded.
type SessionPage struct {
	Messages []SessionMessage `json:"messages"`
	HasMore  bool             `json:"hasMore"`
}

// sessionPageSize is the default number of raw messages loaded per page.
const sessionPageSize = 100

// ToolCallVo is a minimal tool-call descriptor for rendering a tool card.
type ToolCallVo struct {
	Name      string `json:"name"`
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`     // human-readable args summary (reuses tools.ToolArgsSummary)
	Arguments string `json:"arguments,omitempty"` // raw JSON args for full view
}

// ListSessions returns the WORKING list: every session except the launcher's quick conversations,
// most recently updated first.
func (s *AgentService) ListSessions() []SessionInfo {
	return s.listSessions(false)
}

// ListQuickSessions answers the sidebar's 「显示快捷对话」 switch: the quick conversations the
// working list leaves out, newest first. Same rows, same fields — a quick conversation is a normal
// conversation with a `quick` flag, so every row control (rename, pin, delete) works unchanged.
func (s *AgentService) ListQuickSessions() []SessionInfo {
	return s.listSessions(true)
}

func (s *AgentService) listSessions(quickOnly bool) []SessionInfo {
	if s.desk.sm == nil {
		return nil
	}
	list, err := s.desk.sm.List()
	if err != nil {
		return nil
	}
	// Which sessions an execution is holding comes from the retention record, in ONE scan for the
	// whole list (session.Retention.BusySessions): the sidebar asks this about every row it draws,
	// and the answer is "no" for almost all of them. A read that cannot be made leaves the flags
	// false rather than failing the list — a sidebar that does not draw is worse than one that
	// does not offer to stop something, and the delete path decides for itself either way.
	busy := s.desk.busySessions()
	// Which machine opened a subsystem's conversation comes from the peer directory, in ONE read
	// for the whole list (node.PeerAliases): it is a small file, and asking it per row would be one
	// read per row. An id with no pinned record stays unresolved, and the frontend says "unknown"
	// rather than inventing a name.
	peers := node.PeerAliases()
	cron := s.desk.cronFactsByLogical()
	infos := make([]SessionInfo, 0, len(list))
	for _, ss := range list {
		// Quick conversations (the launcher's Tab) are asides: a glance at the launcher must not
		// add a row among real work. They are not deleted or hidden from every surface — this one
		// list simply leaves them out, and ListQuickSessions is the way to see them. The panel
		// reads its own through LauncherService.QuickPage, and promotion clears the flag.
		if ss.Quick != quickOnly {
			continue
		}
		info := toSessionInfo(ss)
		info.WorkspaceChanged = s.desk.workspaceChanged(ss)
		info.HeldByTask = busy[ss.ID]
		info.SourceNode = peers[ss.SourceNodeID]
		if f, ok := cron[ss.LogicalConversationID()]; ok {
			info.CronCount = f.Count
			info.CronNextRun = f.Next
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].UpdatedAt.After(infos[j].UpdatedAt) })
	return infos
}

// DeleteSession deletes a session and its per-session run state. If the
// deleted session is the currently displayed one, activeID is cleared so the
// UI falls back to choosing/creating a session.
//
// alsoWorktree removes the git worktree THIS session created, when it has one. It is refused —
// before anything is deleted — while that checkout still has uncommitted or untracked files: the
// directory is a whole working copy, and losing an agent's uncommitted hour of work must be a
// decision the user makes after committing, not a checkbox they left ticked. The branch itself is
// never deleted, so committed work stays reachable from the main repository.
//
// A session with a turn in flight is REFUSED, not stopped: the turn owns a
// goroutine that keeps calling the model and running tools, and its writes to
// the session directory (AppendMessage) and to the run map (setSessionState via
// getRun) are keyed by nothing but this id — deleting underneath it loses the
// transcript silently and can leave a rebuilt directory (a meta.json with no
// messages.jsonl) behind. The stop is the user's call, made explicit.
func (s *AgentService) DeleteSession(id string, alsoWorktree bool) string {
	d := s.desk
	if d.sm == nil {
		return "no session manager"
	}
	// Read what the worktree half needs BEFORE the record goes away, and decide everything that
	// can refuse up front: a half-done delete (record gone, directory kept by accident) is the
	// shape of bug this ordering prevents.
	sess := d.sessionRecord(id)
	if alsoWorktree {
		if reason := d.worktreeDeleteRefusal(sess); reason != "" {
			return reason
		}
	}
	// Read the flag and remove the run in ONE critical section: a turn starting
	// between the two would otherwise be cancelled out of the map mid-flight.
	// ownerOfLocked, not d.runs[id]: the child of a compaction that is still in flight IS the
	// conversation the running turn is writing to, and deleting it under that turn is exactly
	// the loss this guard exists to prevent.
	d.mu.Lock()
	if r := d.ownerOfLocked(id); r != nil && r.running {
		d.mu.Unlock()
		return refuseDeleteRunning
	}
	// A note is not a turn, so it does not refuse the delete the way a running turn does — it
	// is simply abandoned with the conversation it was about.
	note := d.btwRuns[id]
	delete(d.btwRuns, id)
	if err := d.sm.Delete(id); err != nil {
		d.mu.Unlock()
		return err.Error()
	}
	delete(d.runs, id)
	if d.activeID == id {
		d.activeID = ""
	}
	d.mu.Unlock()
	d.exitComputerModeOnSwitch(d.currentID())
	// Outside the lock: the cancel must not run while d.mu is held (cancelBtw takes it).
	if note != nil {
		note.cancel()
	}
	// The conversation is gone, so a scheduled task bound to it has no destination left. This
	// runs BEFORE the list event: a reader that reloads the sidebar on agent:sessions_changed
	// also re-reads the per-row cron counts, and those must already exclude the retired jobs.
	d.purgeOrphanCronJobs()
	// Close any managed-browser tabs owned by this conversation once no other
	// session in its compaction chain remains.
	if sess != nil {
		if logicalID := sess.LogicalConversationID(); logicalID != "" {
			if _, stillExists := d.leafSessionsByLogical()[logicalID]; !stillExists {
				browser.Default().CloseScope(context.Background(), logicalID)
			}
		}
	}
	// The record is gone; the checkout it described is not, unless the user asked for that and the
	// removal passes its own checks (which were run above, so this cannot refuse).
	if alsoWorktree {
		if reason := d.removeSessionWorktree(sess); reason != "" {
			// Refusals that matter (dirty checkout, repo gone) were already answered by
			// worktreeDeleteRefusal before anything was deleted, so reaching here means the
			// removal failed after the fact. The session IS gone; leaving the directory and
			// saying so in the log is the safe direction — a half-deleted delete that reports
			// failure would keep a row the user can no longer act on.
			logger.New("desktop").Warn(context.Background(),
				"删除会话：worktree 没能删除，目录留了下来", "session", id, "err", reason)
		}
	}
	// Outside the lock: mobileBroadcast reads the server pointer under d.mu.
	d.emitSessionsChanged(id)
	return "ok"
}

// busySessions reports which sessions a running execution is holding, keyed by session id.
//
// Read from the retention record rather than from this process's run map: the executions this
// answers about are a NODE's, and a node's turn does not live here (it lives in whichever process
// hosts the node service). A read that fails yields nothing rather than an error — see
// ListSessions, which is the caller that has to keep drawing either way.
func (d *desktopApp) busySessions() map[string]bool {
	dir, err := config.SessionDir()
	if err != nil {
		return nil
	}
	retention, err := session.NewRetention(dir, nil)
	if err != nil {
		return nil
	}
	busy, err := retention.BusySessions()
	if err != nil {
		return nil
	}
	return busy
}

// EndSessionTask stops whatever is executing in one session, on this window's owner's orders, and
// says what it did.
//
// The execution is NOT this process's: a node's turn runs in whichever process hosts the node
// service (this one, or another Tachi on this machine), so the request goes through the local
// control interface — the door that exists for exactly this (node.OpenLocalClient). Nothing here
// invents a second path: the host answers the same call however it is reached.
//
// Deleting the session afterwards is then allowed: with no execution running, what remains is the
// conversation's own hold, and that does not refuse the owner (session/retention.go).
func (s *AgentService) EndSessionTask(id string) string {
	if strings.TrimSpace(id) == "" {
		return "缺少会话 id"
	}
	ctx, cancel := context.WithTimeout(context.Background(), nodeEndTaskTimeout)
	defer cancel()

	client, err := node.OpenLocalClient(ctx, config.A2ADir(), nil)
	if err != nil {
		// No node on this machine, or one that cannot be reached. The unavailable case gets a
		// sentence of its own rather than the wrapped error: the node's own text ("nothing is
		// published in …") already says where it looked, and repeating the reason in two languages
		// reads like two failures.
		if errors.Is(err, node.ErrUnavailable) {
			return "这台机器上没有正在运行的节点服务，无法结束远端任务"
		}
		return err.Error()
	}
	ended, err := client.EndSessionWork(ctx, id)
	if err != nil {
		return err.Error()
	}
	if ended == 0 {
		// Not an error: the state this window saw may simply be gone (the task finished, or the
		// question deadline fired) between the read and the click.
		return "该会话当前没有正在执行的任务"
	}
	return "ok"
}

// RenameSession sets a session's title (used by the sidebar rename action).
func (s *AgentService) RenameSession(id, title string) string {
	d := s.desk
	if d.sm == nil {
		return "no session manager"
	}
	if strings.TrimSpace(title) == "" {
		return "empty title"
	}
	// updateSessionMeta, not d.sm directly: a session bound to a run has an in-memory copy (the
	// one a running turn is mutating) and THAT copy is what the phone's snapshot reads back
	// (sessionRecord). Writing only the stable manager left the message page showing the old
	// title while the list — which reads the store — showed the new one (issue #153).
	if err := d.updateSessionMeta(id, func(sess *session.Session) { sess.Title = title }); err != nil {
		return err.Error()
	}
	// The title is the row's whole identity, and the phone has no other way to learn it: a
	// conversation renamed on the machine kept its old name there until it was reopened
	// (issue #57).
	d.emitSessionsChanged(id)
	return "ok"
}

// SetSessionPinned pins or unpins a session (the sidebar's 置顶 / 取消置顶 action).
//
// The flag is written through updateSessionMeta, so it lands on the SAME snapshot a running
// turn is mutating — a read-modify-write of the whole meta.json from anywhere else would
// clobber a title or a workspace the turn just set. It is deliberately NOT guarded by
// projectGuard: pinning says where a row sits in the list, which is true of a project's
// member exactly as much as of a loose session (the group it sorts within differs; the pin
// does not). A running turn is no reason to refuse either — nothing about a pin is read by a
// turn in flight, and the sidebar's row may be pinned while the conversation works.
func (s *AgentService) SetSessionPinned(id string, pinned bool) string {
	if s.desk.sm == nil {
		return errNoSessionManager.Error()
	}
	if err := s.desk.updateSessionMeta(id, func(sess *session.Session) {
		sess.Pinned = pinned
	}); err != nil {
		return err.Error()
	}
	// A pin moves the ROW (the list is pinned-first), so every screen has to re-read it.
	s.desk.emitSessionsChanged(id)
	return "ok"
}

// SetSessionSkipDream turns memory consolidation on or off for ONE session (the
// sidebar's 跳过记忆整理 / 恢复记忆整理 action).
//
// The flag is read by the dream pipeline, which filters such sessions out
// before grouping — so it holds for every entry point (channel, desktop, TUI),
// not just this process. It is written through updateSessionMeta for the same
// reason as the pin: a running turn's own snapshot is the copy that will be
// written next, and a plain read-modify-write of the file would be clobbered by
// it.
//
// A session a subsystem owns (a remote execution) is fixed at skipped: its
// conversation is not the reader's, and letting local memory digest it is not a
// choice to offer. The refusal is a sentence the frontend shows verbatim.
func (s *AgentService) SetSessionSkipDream(id string, skip bool) string {
	if s.desk.sm == nil {
		return errNoSessionManager.Error()
	}
	if !skip {
		if sess, err := s.desk.sm.Load(id); err == nil && sess.Kind == session.KindA2AExecution {
			return "远端执行的会话固定不参与记忆整理"
		}
	}
	if err := s.desk.updateSessionMeta(id, func(sess *session.Session) {
		sess.SkipDream = skip
	}); err != nil {
		return err.Error()
	}
	return "ok"
}

// CurrentSession returns the active (displayed) session (nil if none).
func (s *AgentService) CurrentSession() *SessionInfo {
	r := s.desk.activeRun()
	if r == nil || r.sm == nil {
		return nil
	}
	cur := r.sm.Current()
	if cur == nil {
		return nil
	}
	info := toSessionInfo(cur)
	return &info
}

// NewSession creates a fresh session and its own per-session agent, making it
// active. The in-memory history starts empty.
//
// projectID is "" for an ordinary session. Otherwise the session is created INSIDE that project
// and takes its roots as they are right now — a copy, not a link: the project can be edited,
// renamed or deleted afterwards and this session keeps the directory it started in. This is the
// ONE place a project's roots are copied into a session (the upgrade migration is the other, and
// runs once). A project that cannot hand out its roots at this moment (deleted, or its primary
// directory gone) yields an ordinary session instead of one bound to nothing.
func (s *AgentService) NewSession(projectID string) SessionInfo {
	d := s.desk
	pname := "default"
	if cfg := d.config(); cfg != nil {
		if p := cfg.DefaultProviderName(); p != "" {
			pname = p
		}
	}
	// Where the new session starts. A project session takes the project's roots (that is what
	// the binding means); an ordinary one starts in the workspace the user last used, not at
	// $HOME: the home directory (or the filesystem root) is too wide to be an agent workspace —
	// the @-file index would cover everything, and relative paths would resolve against a
	// directory that is not a project. With nothing to inherit the session starts WITHOUT a
	// workspace and the composer asks for one (see defaultWorkspaceFor / wideRootReason).
	var proj project
	boundID := ""
	wd := ""
	if p, primary, ok := d.projects.drives(projectID); ok {
		// The primary comes back cleaned/expanded, since projects.json is hand-editable.
		wd = primary
		proj = p
		boundID = p.ID
	} else {
		wd = d.defaultWorkspaceFor()
	}
	sm := d.newSessionManager()
	if sm == nil {
		return SessionInfo{}
	}
	sess, err := sm.New(pname, wd)
	if err != nil {
		return SessionInfo{}
	}
	if boundID != "" {
		// sm.New carries only the provider and the primary directory, so the rest of the copied
		// root set — and the binding — are written by hand, in one update.
		copyProjectRoots(sess, proj, wd)
		if err := sm.UpdateMeta(sess); err != nil {
			// The session itself exists, and this API has no error channel to report into
			// (it answers with SessionInfo like every other creation path). Returning a zero
			// value would leave a session on disk that the UI never hears about, so log the
			// half-written binding and hand the session back: the panel shows it as
			// project-less, which is what it is until someone looks.
			logger.New("desktop").Warn(context.Background(),
				"NewSession: 绑定项目的 meta 写入失败，会话已创建但未绑定项目",
				"session", sess.ID, "project", boundID, "err", err)
		}
	}

	// Build this session's own agent. No config (bootstrap failed) → leave the
	// run agent-less so turns fall back to simulation.
	var a *agent.AIAgent
	if d.config() != nil {
		a, err = d.buildAgentForSession(context.Background(), sm)
		if err != nil {
			a = nil
		} else {
			if _, perr := a.SetResolvedProvider(sess.ProviderName); perr != nil {
				// ignore: fall back to the default provider
				_ = perr
			}
			applyThinking(a, sess.ThinkingLevel)
		}
	}

	d.mu.Lock()
	r := d.getRun(sess.ID)
	r.agent = a
	r.sm = sm
	r.agentProvider = sess.ProviderName
	r.history = nil
	r.running = false
	d.activeID = sess.ID
	d.mu.Unlock()
	d.exitComputerModeOnSwitch(sess.ID)
	d.bindTaskChange(a, sm, sess.ID)
	d.setSessionState(sess.ID, AgentState{Status: StatusIdle, Label: "空闲", Detail: "新会话"})
	d.emitSessionsChanged(sess.ID)
	return toSessionInfo(sess)
}

// LoadSession loads the most recent `limit` raw messages of a session, makes it
// current (repointing the desktop's active session at its per-session
// agent/manager), restores its LLM history, and reports whether older messages
// remain. limit <= 0 falls back to the default page size.
func (s *AgentService) LoadSession(id string, limit int) SessionPage {
	d := s.desk
	if d.sm == nil {
		return SessionPage{}
	}
	// Switching sessions does NOT cancel in-flight turns (sessions run in
	// parallel); each session keeps its own run state keyed by session ID.
	// prepareSession builds/returns the session's own agent + manager, applying
	// its provider/thinking overrides.
	r, err := d.prepareSession(context.Background(), id)
	if err != nil {
		return SessionPage{}
	}
	d.mu.Lock()
	d.activeID = id
	d.mu.Unlock()
	d.exitComputerModeOnSwitch(id)

	// Restore the session's LLM history from its own manager (per-session).
	var msgs []llm.Message
	if r.agent != nil {
		if h, herr := r.agent.LoadSessionHistory(); herr == nil {
			msgs = h
		}
	}
	raw, offset, hasMore := d.pageSessionMessages(r, id, "", limit)

	d.mu.Lock()
	r.history = msgs
	running := r.running
	d.mu.Unlock()
	st := AgentState{Status: StatusIdle, Label: "空闲", Detail: "已加载会话"}
	if running {
		st = r.state
	}
	d.setSessionState(id, st)

	return SessionPage{Messages: buildSessionMessages(raw, offset, sessionTurnStamps(r), s.sessionImagePath(id)), HasMore: hasMore}
}

// LoadSessionMore loads up to `limit` raw messages strictly older than `before`
// (RFC3339, the oldest already-loaded message), for the given session. It does
// NOT change the active session — it is the "scroll up" counterpart to
// LoadSession used after the initial page.
func (s *AgentService) LoadSessionMore(id, before string, limit int) SessionPage {
	d := s.desk
	r := d.getRun(id)
	if r == nil || r.sm == nil {
		return SessionPage{}
	}
	raw, offset, hasMore := d.pageSessionMessages(r, id, before, limit)
	return SessionPage{Messages: buildSessionMessages(raw, offset, sessionTurnStamps(r), s.sessionImagePath(id)), HasMore: hasMore}
}

// ActivateSession makes id the displayed session and ensures its per-session
// agent/manager is ready, WITHOUT reloading message history. Lightweight
// counterpart to LoadSession for switching to a session already in the cache.
func (s *AgentService) ActivateSession(id string) string {
	d := s.desk
	if d.sm == nil {
		return "no session manager"
	}
	r, err := d.prepareSession(context.Background(), id)
	if err != nil {
		return err.Error()
	}
	// Opening a launcher aside in the WINDOW makes it a conversation, not an aside: the quick
	// flag comes off here. Two things depend on it — the seven-day cleanup (which would otherwise
	// delete a conversation somebody has been working in), and the sidebar (a row that stays in
	// the quick list while being the current conversation reads as a bug). Activating from the
	// launcher's own ⌘J is unaffected: that path cleared the flag first.
	if r != nil && r.sm != nil {
		if cur := r.sm.Current(); cur != nil && cur.Quick {
			cur.Quick = false
			if err := r.sm.UpdateMeta(cur); err == nil {
				d.emitSessionsChanged(id)
			}
		}
	}
	d.mu.Lock()
	d.activeID = id
	d.mu.Unlock()
	d.exitComputerModeOnSwitch(id)
	// The switch repaints the menu bar and re-reports the session on screen, so a state
	// the frontend never heard about (this session has not changed since the window
	// loaded) is not left as "whatever was on screen before".
	d.reflectActive(id)
	return "ok"
}

// sessionImagePath is buildSessionMessages' resolver for one session: a blob reference becomes the
// absolute path the webview can load (the /local route), and "" when the blob is not there — a
// reference whose file was deleted, or a record copied from another machine. The desktop's
// managers all share one FileStore (see TestEveryDesktopManagerSharesTheSessionStore), so this is
// the same store that wrote the record.
func (s *AgentService) sessionImagePath(id string) func(ref string) string {
	store := s.desk.sessionStore()
	if store == nil {
		return nil
	}
	return func(ref string) string {
		path, err := store.ImagePath(id, ref)
		if err != nil {
			return ""
		}
		if _, err := os.Stat(path); err != nil {
			return ""
		}
		return path
	}
}

// userRecordImages resolves a user record's image parts to the paths the transcript draws them
// from. Only image parts count: the text part of the same record repeats Content, which the bubble
// already shows.
func userRecordImages(m session.Message, imagePath func(ref string) string) []string {
	if imagePath == nil {
		return nil
	}
	var out []string
	for _, p := range m.Parts {
		if p.Type != session.PartTypeImage || p.Ref == "" {
			continue
		}
		if path := imagePath(p.Ref); path != "" {
			out = append(out, path)
		}
	}
	return out
}

// buildSessionMessages converts raw session messages into the frontend payload,
// preserving the true in-turn ordering (assistant text / tool calls / tool
// results interleaved) and carrying each message's timestamp/iteration/seq.
//
// imagePath resolves an image part's blob reference to an absolute path (see SessionMessage.Images);
// nil means "this payload has no pictures" — the one-off transcripts, whose records cannot carry
// image parts at all (see session.Part.Data), and the tests that do not care about them.
func buildSessionMessages(raw []session.Message, offset int, stamps map[int]turnStamp, imagePath func(ref string) string) []SessionMessage {
	out := make([]SessionMessage, 0, len(raw))
	var pendingThinking []string
	// The turn each record belongs to, carried across the loop and SEEDED from the boundary in
	// force where the page starts — a page can open in the middle of a turn (see stampBefore).
	stamp := stampBefore(stamps, offset)
	// Every record of a turn carries the turn, not only the one that opens it: the transcript
	// builds its card from whichever record starts it, and a page that begins inside a turn has
	// no opening record of its own. The switch below stays about roles; the stamp rides along.
	emit := func(m SessionMessage, at turnStamp) SessionMessage {
		m.Turn, m.Changes = at.Turn, at.Changes
		return m
	}
	for i, rm := range raw {
		index := offset + i
		if at, ok := stamps[index]; ok {
			stamp = at
		}
		switch rm.Type {
		case session.MessageTypeUser:
			// Iteration is carried for the user role too: a steer message (typed
			// while the agent was working) is recorded as a user message, and this
			// is what tells the two apart — a turn's own prompt has no request
			// attached (Iteration 0), an interjection belongs to the call it was
			// injected before.
			out = append(out, emit(SessionMessage{
				Index: index, Role: "user", Content: rm.Content, DisplayContent: rm.DisplayContent,
				Images:    userRecordImages(rm, imagePath),
				Iteration: rm.Iteration, Seq: rm.Seq, Timestamp: rm.Timestamp.Format(time.RFC3339),
			}, stamp))
		case session.MessageTypeReminder:
			out = append(out, emit(SessionMessage{
				Index: index, Role: "reminder", Content: rm.Content, Timestamp: rm.Timestamp.Format(time.RFC3339),
			}, stamp))
		case session.MessageTypeThinking:
			pendingThinking = append(pendingThinking, rm.Content)
		case session.MessageTypeAssistant:
			sm := SessionMessage{Index: index, Role: "assistant", Content: rm.Content, Timestamp: rm.Timestamp.Format(time.RFC3339), Iteration: rm.Iteration, Seq: rm.Seq}
			if len(pendingThinking) > 0 {
				sm.Thinking = strings.Join(pendingThinking, "\n")
				pendingThinking = nil
			}
			out = append(out, emit(sm, stamp))
		case session.MessageTypeToolCall:
			argsJSON := marshalArgs(rm.Args)
			out = append(out, emit(SessionMessage{
				Index: index, Role: "tool_call", ToolName: rm.Name, ToolCallID: rm.ToolCallID,
				Args: argsJSON, Title: tools.ToolArgsSummary(rm.Name, argsJSON), AutoExpand: rm.AutoExpand,
				Change:    changeVO(rm.Name, argsJSON),
				Iteration: rm.Iteration, Seq: rm.Seq, Timestamp: rm.Timestamp.Format(time.RFC3339),
			}, stamp))
		case session.MessageTypeToolResult:
			out = append(out, emit(SessionMessage{
				Index: index, Role: "tool_result", ToolName: rm.Name, ToolCallID: rm.ToolCallID,
				ToolResult: rm.Result, IsError: rm.IsError,
				Iteration: rm.Iteration, Seq: rm.Seq, Timestamp: rm.Timestamp.Format(time.RFC3339),
			}, stamp))
		}
	}
	return out
}

// pageSessionMessages returns up to limit raw messages for a session, ordered
// oldest→newest. When before (RFC3339) is non-empty, only messages strictly
// older than it are considered (the "load earlier" page). Returns the page plus
// whether more older messages exist.
func (d *desktopApp) pageSessionMessages(r *sessionRun, id, before string, limit int) ([]session.Message, int, bool) {
	if r == nil || r.sm == nil {
		return nil, 0, false
	}
	if limit <= 0 {
		limit = sessionPageSize
	}
	raw, err := r.sm.LoadSessionMessages(id)
	if err != nil {
		return nil, 0, false
	}
	// Track WHERE each kept message sits in the session's full record list: a
	// checkpoint boundary is a record index, so the page has to carry the absolute
	// position rather than a position within itself (see SessionMessage.Index).
	kept := make([]int, 0, len(raw))
	for i, m := range raw {
		if before != "" {
			t, perr := time.Parse(time.RFC3339, before)
			if perr != nil || !m.Timestamp.Before(t) {
				continue
			}
		}
		kept = append(kept, i)
	}
	hasMore := len(kept) > limit
	if hasMore {
		kept = kept[len(kept)-limit:]
	}
	pool := make([]session.Message, 0, len(kept))
	for _, i := range kept {
		pool = append(pool, raw[i])
	}
	offset := 0
	if len(kept) > 0 {
		offset = kept[0]
	}
	return pool, offset, hasMore
}

// worktreePath is the recorded checkout's directory, or "" when this session is not in one.
func worktreePath(ss *session.Session) string {
	if ss.WorktreeOf == "" {
		return ""
	}
	return ss.WorkingDir
}

func toSessionInfo(ss *session.Session) SessionInfo {
	return SessionInfo{
		ID:                   ss.ID,
		Title:                ss.Title,
		Provider:             ss.ProviderName,
		CreatedAt:            ss.CreatedAt,
		UpdatedAt:            ss.UpdatedAt,
		CompactedParentID:    ss.CompactedParentID,
		CompactedParentTitle: ss.CompactedParentTitle,
		ProjectID:            ss.ProjectID,
		WorktreeBranch:       ss.WorktreeBranch,
		WorktreePath:         worktreePath(ss),
		Pinned:               ss.Pinned,
		SkipDream:            ss.SkipDream,
		Quick:                ss.Quick,
		Kind:                 ss.Kind,
		SourceNodeID:         ss.SourceNodeID,
	}
}

// marshalArgs renders a tool call's args into a stable JSON string.
func marshalArgs(v any) string {
	if v == nil {
		return ""
	}
	switch s := v.(type) {
	case string:
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// GetSessionWorkingDir returns the session's working directory ("" if unset).
func (s *AgentService) GetSessionWorkingDir(id string) string {
	return s.desk.sessionWorkDir(id)
}

// SetSessionWorkingDir changes the session's working directory and persists it
// to session meta. The NEXT turn runs tools under this directory (per-turn
// wdctx injection, like channel agent_turn.go). Returns "ok" on success.
func (s *AgentService) SetSessionWorkingDir(id, dir string) string {
	d := s.desk
	if d.sm == nil {
		return errNoSessionManager.Error()
	}
	if strings.TrimSpace(dir) == "" {
		return "empty dir"
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err.Error()
	}
	// The primary is guarded too, not just the additional roots: $HOME used to be
	// every new session's default, and a session pointed at it indexes the whole home
	// directory for @-completion.
	if reason := wideRootReason(abs); reason != "" {
		return reason
	}
	if err := d.updateSessionMeta(id, func(sess *session.Session) {
		// Pointing the session at another directory ends the worktree binding: the recorded
		// checkout is no longer where this conversation works, so deleting the session must not
		// offer to remove it.
		if sess.WorkingDir != abs {
			sess.WorktreeOf = ""
			sess.WorktreeBranch = ""
		}
		sess.WorkingDir = abs
		// A directory that just BECAME the primary is no longer an additional root:
		// re-normalizing drops it (and any duplicate), so the root set stays
		// truthful no matter whether the change came from the folder picker or from
		// the root list.
		if roots, nerr := agent.NormalizeAdditionalRoots(abs, sess.AdditionalDirs); nerr == nil {
			sess.AdditionalDirs = roots
		}
	}); err != nil {
		return err.Error()
	}
	// Skills move with the session: a store's scan roots are fixed when it is built
	// (sessionSkillStore), so without this a session that changes folder would keep
	// offering the OLD tree's project skills — and send Skill create's "project"
	// target there — until it was reloaded. Marked, not reloaded: beginTurn is the only
	// place that can prove no turn of this session is in flight, and a reload racing a
	// running turn would rewrite the store and the tool registry under it (the same
	// reason SetProjectRoots marks its members). A session with no agent yet is fine: its
	// agent will be built with the new directory, which is persisted above.
	d.markTreeStale(id)
	// Remember the explicit choice: the next new session starts here.
	rememberWorkspace(abs)
	// The session's tree moved: a roots-aware MCP server has to be told, or it keeps confining
	// file access to the directory the user just left.
	d.notifyMCPRootsChanged()
	return "ok"
}
