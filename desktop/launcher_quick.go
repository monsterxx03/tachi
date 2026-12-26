//go:build !headless

package main

// The launcher's quick conversation: the panel's Tab.
//
// This file owns only the LIFECYCLE of that conversation — which one Tab shows, how a new one is
// made, how the panel reads it back, and how it is handed to the main window. Sending, stopping
// and answering a card stay on AgentService, because those are the same verbs for every
// conversation; a second implementation here would be a second behaviour.
//
// Two rules make this a conversation rather than a chat toy:
//
//   - it is a REAL session (same agent, same tools, same permission rules, same memory reads),
//     merely marked Quick so the working lists can leave it out;
//   - creating one NEVER touches the session the main window is showing. The window's "current"
//     is the reader's workplace, and the launcher has no business moving it. That is also why the
//     panel reads its transcript through QuickPage instead of LoadSession — the latter activates
//     the session as a side effect.
//
// Design: docs/2026-11-12-desktop-launcher-quick-chat-design.md.

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/monsterxx03/tachi/session"
)

// QuickChatVO is what Tab asks for: the conversation to show, and why it is that one.
type QuickChatVO struct {
	// SessionID is the conversation the panel should render and send into.
	SessionID string `json:"sessionId"`
	// Resumed separates "you are back in the ask you left" from "this is a new one" — the panel
	// says which in its empty state, and only the second one is worth an animated start.
	Resumed bool `json:"resumed"`
	// Workspace is the directory the conversation runs in. Shown all the time in the panel: it is
	// also the tree whose permission rules apply, so a reader who cannot see it cannot predict
	// what will be asked of them.
	Workspace string `json:"workspace,omitempty"`
	// Error says why no conversation could be started. The panel says it where the answer would
	// have been; a launcher that silently refuses is worse than one that explains and refuses.
	Error string `json:"error,omitempty"`
	// Running says a turn of this conversation is in flight right now. The panel needs it on the
	// FIRST frame: a resumed conversation produces no new event until something changes, so
	// without this it would look idle while an answer was being written.
	Running bool `json:"running,omitempty"`
	// Pending is the card the conversation is parked on, if any. Cards arrive as EVENTS, and a
	// panel that was closed while the turn parked has missed that event — it would sit on a
	// conversation that can never continue, with nothing to click. Reading the ask table once,
	// here, is what makes closing the panel during a question safe.
	Pending *QuickPendingVO `json:"pending,omitempty"`
}

// QuickPendingVO is the parked decision as the panel's cards need it: the permission halves come
// from the same fields PermissionEvent carries, and Questions is the ask form's own payload.
type QuickPendingVO struct {
	Kind      string           `json:"kind"` // permission | ask
	ToolID    string           `json:"toolId,omitempty"`
	ToolName  string           `json:"toolName,omitempty"`
	Preview   string           `json:"preview,omitempty"`
	Questions []tools.Question `json:"questions,omitempty"`
}

// quickCandidate is the conversation Tab might resume: the one this process last used, or — after
// a restart — the newest quick session on disk.
func (l *launcher) quickCandidate() string {
	l.quickMu.Lock()
	id := l.quickID
	l.quickMu.Unlock()
	if id != "" {
		if l.desk != nil && l.desk.sessionRecord(id) != nil {
			return id
		}
		// The record is gone (deleted from another screen): forget it rather than keep answering
		// with an id that can no longer be opened.
		l.setQuickID("")
	}
	if l.desk == nil || l.desk.sm == nil {
		return ""
	}
	list, err := l.desk.sm.List()
	if err != nil {
		return ""
	}
	newestID := ""
	var newestAt time.Time
	for _, ss := range list {
		if !ss.Quick {
			continue
		}
		if newestID == "" || ss.UpdatedAt.After(newestAt) {
			newestID, newestAt = ss.ID, ss.UpdatedAt
		}
	}
	return newestID
}

func (l *launcher) setQuickID(id string) {
	l.quickMu.Lock()
	l.quickID = id
	l.quickMu.Unlock()
}

// quickChat answers Tab: the conversation to resume, or a new one.
//
// The idle window is the whole difference between "carry on" and "new question", with one
// exception that outranks the clock: a conversation that is still running, or one parked on a
// question, is always resumed. Dropping an answer the reader is waiting for — or a permission
// card — because ten minutes passed would be the worst possible way to lose work.
func (l *launcher) quickChat() QuickChatVO {
	d := l.desk
	if d == nil {
		return QuickChatVO{Error: "启动器还没有连上 Tachi"}
	}
	if id := l.quickCandidate(); id != "" {
		if rec := d.sessionRecord(id); rec != nil {
			running, _ := d.sessionRunning(id)
			if d.sessionWaiting(id) || running || time.Since(rec.UpdatedAt) < quickIdleWindow(d) {
				l.setQuickID(id)
				return QuickChatVO{
					SessionID: id,
					Resumed:   true,
					Workspace: rec.WorkingDir,
					Running:   running,
					Pending:   d.pendingQuickCard(id),
				}
			}
		}
	}
	return l.quickNew()
}

// quickNew starts a fresh quick conversation in the configured workspace.
func (l *launcher) quickNew() QuickChatVO {
	d := l.desk
	if d == nil {
		return QuickChatVO{Error: "启动器还没有连上 Tachi"}
	}
	cfg := d.config()
	if cfg == nil {
		return QuickChatVO{Error: "还没有可用的配置，先在主窗口的设置里填好模型"}
	}
	wd, err := launcherWorkspace(d, "快捷对话")
	if err != nil {
		return QuickChatVO{Error: err.Error()}
	}
	sm := d.newSessionManager()
	if sm == nil {
		return QuickChatVO{Error: "打不开会话目录"}
	}
	sess, err := sm.New(cfg.DefaultProviderName(), wd)
	if err != nil {
		return QuickChatVO{Error: fmt.Sprintf("新建对话失败：%v", err)}
	}
	// The two properties that make it a quick conversation. SkipDream rides along because an
	// aside typed into a launcher is not something the background consolidation should turn into
	// a long-term memory of the reader.
	sess.Quick = true
	sess.SkipDream = true
	if err := sm.UpdateMeta(sess); err != nil {
		// The conversation works; it would simply show up in lists that should not have it.
		log.Printf("launcher: 快捷对话的标记没写进去：%v", err)
	}
	if _, err := d.prepareSession(context.Background(), sess.ID); err != nil {
		return QuickChatVO{SessionID: sess.ID, Workspace: wd, Error: fmt.Sprintf("这个对话没能准备好：%v", err)}
	}
	d.setSessionState(sess.ID, AgentState{Status: StatusIdle, Label: "空闲", Detail: "快捷对话"})
	// A new aside is the moment to make room: the ones nobody came back for are exactly what this
	// feature would otherwise accumulate. It runs after the new session exists, so a sweep can
	// never take the conversation that just started.
	l.pruneQuick(d)
	d.emitSessionsChanged(sess.ID)
	l.setQuickID(sess.ID)
	return QuickChatVO{SessionID: sess.ID, Workspace: wd}
}

// quickPage reads the quick conversation back for the panel WITHOUT making it the window's
// current session (that is LoadSession's job, and it is exactly what this must not do).
//
// It also restores the run's LLM history, like LoadSession does: a resumed question whose earlier
// turns the model cannot see would be answered as if the conversation had just started, which is
// worse than not resuming at all.
func (l *launcher) quickPage(limit int) SessionPage {
	d := l.desk
	if d == nil {
		return SessionPage{}
	}
	id := l.quickCandidate()
	if id == "" {
		return SessionPage{}
	}
	r, err := d.prepareSession(context.Background(), id)
	if err != nil || r == nil || r.sm == nil {
		return SessionPage{}
	}
	var history []llm.Message
	if r.agent != nil {
		if h, herr := r.agent.LoadSessionHistory(); herr == nil {
			history = h
		}
	}
	raw, offset, hasMore := d.pageSessionMessages(r, id, "", limit)
	d.mu.Lock()
	r.history = history
	d.mu.Unlock()
	return SessionPage{
		Messages: buildSessionMessages(raw, offset, sessionTurnStamps(r), (&AgentService{desk: d}).sessionImagePath(id)),
		HasMore:  hasMore,
	}
}

// quickPromote hands the conversation to the main window: it stops being quick, the sidebar
// gains the row, and the window opens on it.
func (l *launcher) quickPromote() string {
	d := l.desk
	if d == nil {
		return "启动器还没有连上 Tachi"
	}
	id := l.quickCandidate()
	if id == "" {
		return "没有可以搬走的对话"
	}
	r, err := d.prepareSession(context.Background(), id)
	if err != nil {
		return err.Error()
	}
	if r == nil || r.sm == nil {
		return "这个对话打不开了"
	}
	cur := r.sm.Current()
	if cur == nil {
		return "这个对话打不开了"
	}
	if cur.Quick || cur.SkipDream {
		cur.Quick = false
		cur.SkipDream = false
		if err := r.sm.UpdateMeta(cur); err != nil {
			return fmt.Sprintf("取消快捷标记失败：%v", err)
		}
	}
	l.setQuickID("")
	d.emitSessionsChanged(id)
	// The window may not have this id in its list yet (the refresh is in flight); its handler
	// asks the backend once before refusing, and clickSession takes the fresher row.
	d.openSession(id)
	d.revealWindow()
	l.hide()
	return "ok"
}

// quickStep moves along this process's recent quick conversations. delta > 0 walks BACKWARDS in
// time (⌘[ — an older ask), delta < 0 forwards (⌘]). At either end it answers the conversation
// already on screen: pressing the key there does nothing, which is what "到头了" means — a
// disabled-control flash would be the only alternative and this surface has nowhere to put it.
func (l *launcher) quickStep(delta int) QuickChatVO {
	d := l.desk
	if d == nil {
		return QuickChatVO{Error: "启动器还没有连上 Tachi"}
	}
	if d.sm == nil {
		return QuickChatVO{Error: "打不开会话目录"}
	}
	list, err := d.sm.List()
	if err != nil {
		return QuickChatVO{Error: fmt.Sprintf("读不到快捷对话：%v", err)}
	}
	id := l.quickCandidate()
	var quick []*session.Session
	for _, ss := range list {
		if ss.Quick {
			quick = append(quick, ss)
		}
	}
	if len(quick) == 0 {
		return QuickChatVO{Error: "还没有别的快捷对话"}
	}
	// Newest first: the order the eye expects when stepping back through asks.
	sort.SliceStable(quick, func(i, j int) bool { return quick[i].UpdatedAt.After(quick[j].UpdatedAt) })
	idx := 0
	for i, ss := range quick {
		if ss.ID == id {
			idx = i
			break
		}
	}
	target := idx + delta
	if target < 0 || target >= len(quick) {
		target = idx // silent at the ends
	}
	ss := quick[target]
	if ss.ID != id {
		l.setQuickID(ss.ID)
	}
	running, _ := d.sessionRunning(ss.ID)
	return QuickChatVO{
		SessionID: ss.ID,
		Resumed:   true,
		Workspace: ss.WorkingDir,
		Running:   running,
		Pending:   d.pendingQuickCard(ss.ID),
	}
}

// quickStop stops the quick conversation's turn. It is Stop with an explicit session, because the
// panel's conversation is not necessarily what the window considers current.
func (l *launcher) quickStop() string {
	d := l.desk
	if d == nil {
		return "启动器还没有连上 Tachi"
	}
	if id := l.quickCandidate(); id != "" {
		d.stopTurnFor(id)
	}
	return "ok"
}

// quickKeep is how long a quick conversation survives without being resumed. It is shorter than a
// real conversation's life on purpose: an aside nobody came back to is exactly what a launcher
// should not keep, and 7 days is long enough to catch the one you meant to promote.
const quickKeep = 7 * 24 * time.Hour

// pruneQuick deletes the quick conversations that outlived quickKeep, through the SAME delete path
// every other screen uses (AgentService.DeleteSession): one deletion, one set of refusals —
// a turn in flight or a parked card is skipped rather than pulled out from under itself.
//
// It runs at the start of a new quick conversation, not on a timer: this feature has no
// background work, and a sweep nobody triggered is a sweep nobody can predict.
func (l *launcher) pruneQuick(d *desktopApp) {
	if d.sm == nil {
		return
	}
	list, err := d.sm.List()
	if err != nil {
		return
	}
	svc := &AgentService{desk: d}
	for _, ss := range list {
		if !ss.Quick || time.Since(ss.UpdatedAt) < quickKeep {
			continue
		}
		// The list is a snapshot; promotion clears the flag in another window. Re-read the record
		// so a conversation somebody just opened in the main window is never swept by a decision
		// made a moment earlier.
		if rec := d.sessionRecord(ss.ID); rec == nil || !rec.Quick {
			continue
		}
		if running, _ := d.sessionRunning(ss.ID); running {
			continue
		}
		if d.sessionWaiting(ss.ID) {
			continue
		}
		if res := svc.DeleteSession(ss.ID, false); res != "ok" {
			log.Printf("launcher: 清理过期的快捷对话 %s 失败：%s", ss.ID, res)
			continue
		}
		log.Printf("launcher: 清理过期的快捷对话 %s", ss.ID)
	}
}

// quickIdleWindow is the resume window from config (10 minutes when unset).
func quickIdleWindow(d *desktopApp) time.Duration {
	if cfg := d.config(); cfg != nil {
		return cfg.Quick.QuickIdle()
	}
	return 10 * time.Minute
}

// launcherWorkspace resolves the directory a launcher conversation runs in, and refuses a
// directory that is not there instead of quietly falling back to the home directory: a panel that
// says "~/workspace" while the agent runs somewhere else is the kind of lie that costs an hour.
//
// One directory for both kinds (quick.workspace): what names the caller in the error sentences
// (快捷对话 for the quick conversation, 电脑模式 for a launcher-entered Computer Mode session).
func launcherWorkspace(d *desktopApp, what string) (string, error) {
	raw := "~/workspace"
	if cfg := d.config(); cfg != nil {
		raw = cfg.Quick.QuickWorkspace()
	}
	wd := fileutil.ExpandHome(strings.TrimSpace(raw))
	if wd == "" {
		wd = fileutil.ExpandHome("~/workspace")
	}
	if !filepath.IsAbs(wd) {
		return "", fmt.Errorf("%s的工作目录必须是绝对路径（现在是 %q）", what, raw)
	}
	info, err := os.Stat(wd)
	if err != nil {
		return "", fmt.Errorf("%s的工作目录不存在：%s（在 config.yaml 的 quick.workspace 里改）", what, wd)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s的工作目录不是目录：%s", what, wd)
	}
	return wd, nil
}

// pendingQuickCard is the card this session is parked on, or nil. It reads the SAME table the
// device link and the window read, so the panel cannot disagree with them about what is waiting.
func (d *desktopApp) pendingQuickCard(id string) *QuickPendingVO {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, a := range d.asks {
		if a.sessionID != id {
			continue
		}
		vo := &QuickPendingVO{ToolID: a.toolID, ToolName: a.toolName}
		switch a.kind {
		case askKindPermission:
			vo.Kind = "permission"
			vo.Preview = a.preview
		case askKindAskUser:
			vo.Kind = "ask"
			vo.Questions = a.questions
		default:
			continue
		}
		return vo
	}
	return nil
}

// sessionWaiting reports whether a turn of this session is parked on the user (a permission card
// or a question). It is the fact that outranks the idle window.
func (d *desktopApp) sessionWaiting(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, a := range d.asks {
		if a.sessionID == id {
			return true
		}
	}
	return false
}

// ── The panel's way in ───────────────────────────────────────────────────────

// QuickChat answers Tab: resume or start.
func (s *LauncherService) QuickChat() QuickChatVO {
	return s.launcher.quickChat()
}

// QuickNew starts a fresh conversation even if the previous one is still resumable (⌘N).
func (s *LauncherService) QuickNew() QuickChatVO {
	s.launcher.setQuickID("")
	return s.launcher.quickNew()
}

// QuickPage is the conversation's transcript, read without touching the window's current session.
func (s *LauncherService) QuickPage(limit int) SessionPage {
	return s.launcher.quickPage(limit)
}

// QuickPromote hands the conversation to the main window (⌘J).
func (s *LauncherService) QuickPromote() string {
	return s.launcher.quickPromote()
}

// QuickOlder moves to the previous quick conversation (⌘[).
func (s *LauncherService) QuickOlder() QuickChatVO {
	return s.launcher.quickStep(1)
}

// QuickNewer moves to the next one (⌘]).
func (s *LauncherService) QuickNewer() QuickChatVO {
	return s.launcher.quickStep(-1)
}

// QuickStop stops the current turn without closing the panel (⌘.).
func (s *LauncherService) QuickStop() string {
	return s.launcher.quickStop()
}
