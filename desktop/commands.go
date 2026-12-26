package main

// Slash commands for the desktop.
//
// The command SET is the shared registry (agent/commands), so the desktop can
// never drift from the TUI/ACP/channel: what differs per frontend is only how a
// command is executed and where its output goes. Here a command runs as a TURN —
// the session goes busy, Stop cancels it, tool calls and text stream into the
// transcript through the same event path as a normal reply — which is why the
// three handlers below are thin: each one reuses the agent's own runner for the
// job (/commit → RunCommitOneOff, /review → the shared orchestrator + forks,
// /compact → a tool-less conversation turn + CompleteCompact).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"encoding/json"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/atfile"
	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/skill"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/pkg/logger"
	"github.com/monsterxx03/tachi/pkg/shutil"
	"github.com/monsterxx03/tachi/session"
)

// CommandVO describes a slash command for the composer's "/" palette.
type CommandVO struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputHint   string `json:"inputHint,omitempty"`
	Kind        string `json:"kind,omitempty"` // "" for built-in, "skill" for dynamic skill
}

// reviewScope is what a scoped review looks at.
//
// Turn is the checkpointed turn the review is scoped to (0 when there is none). It is what the
// RUN RECORD keeps, so the panel showing this review's findings can read the same diff the
// reviewer did — the turn's own two trees — instead of the working tree, which no longer holds
// those changes once they are committed or edited again.
//
// Paths are the file list the prompt names (and the reviewer's last-resort filter).
// DiffCommand is how those files' changes are READ when the turn's checkpoints have a pair
// of trees: `git diff <start> <end>` in the session's shadow store, which is exact (a shell
// command's writes are in it) and frozen (a commit since then does not erase it). Empty
// means the reviewer falls back to `git diff HEAD -- <paths>` — what every review did before
// the checkpoints existed, and all a session without them has.
type reviewScope struct {
	Turn        int
	Paths       []string
	DiffCommand string
	// Roots groups Paths by workspace root, and is set only when the session has more than
	// one: the paths under each root are relative to it, and two roots can hold the same
	// relative path (see commands.ScopeRoot). What is under review has to be tellable apart
	// in the prompt for the same reason the panel needs FileDiffVO.RootLabel to open the
	// right file.
	Roots []cmds.ScopeRoot
	// WholeTree says Paths is every uncommitted change in the working tree rather than the
	// files one turn touched (see ReviewAllChanges). It reaches two places: the reviewer's
	// prompt, which must not claim the changes came from one turn, and the run's RECORD,
	// which is what tells the findings pane to read the working tree instead of a checkpoint
	// pair.
	WholeTree bool
}

// commandRun is one command's execution context: everything a handler needs — the session's
// run, the turn's context, the raw arguments, the channel its events are pumped into — plus
// the desktop's review context, scope and reviewedMsg: which files the review covers, and
// which turn asked for it (see agent.ReviewOrigin).
type commandRun struct {
	desk *desktopApp
	run  *sessionRun
	id   string
	ctx  context.Context
	args string
	// scope is the review's subject (currently only /review uses it): the files the turn
	// changed, and — when its checkpoints have a pair of trees — the exact command that
	// prints what it changed (see reviewScope).
	scope reviewScope
	// reviewedMsg is the conversation message the run was started for ("" for a typed
	// command). It is recorded with the run so a restart can still pair the two.
	reviewedMsg string
	ech         chan<- agent.AgentEvent
	// commit is what a /commit run did to git, read by the handler after the run and carried
	// into the one-off end payload: the commit IS that run's result, and the transcript's line
	// names it (the panel holds only the process). nil for every other command, and outside a
	// repository.
	commit *agent.CommitOutcome
}

// desktopCommandHandlers maps a command name to its desktop implementation.
// Only names in this map are offered to the frontend (see ListCommands), so a
// registry entry without an implementation is simply not advertised.
var desktopCommandHandlers = map[string]func(*commandRun) error{
	"compact":      runCompactCommand,
	"trim":         runTrimCommand,
	"dream":        runDreamCommand,
	commandReview:  runReviewCommand,
	commandCommit:  runCommitCommand,
	"sh":           runShellCommand,
	commandSkill:   runSkillCommand,
	commandStopAll: runStopAllCommand,
	// /btw is LISTED so the palette offers it, but it never runs through this table: RunCommand
	// starts it directly (see startBtw). The handler is the path nobody should take — a note has
	// no turn to take, no busy state to hold and nothing to record.
	commandBtw: func(*commandRun) error {
		return errors.New("/btw 不走命令回合")
	},
	// /model is LISTED so the "/" palette offers it, while the desktop composer opens the model
	// search modal directly instead of running a turn (see composer.tsx).
	commandModel: func(*commandRun) error {
		return errors.New("/model 不走命令回合")
	},
}

// The commands that run as one-off forks. Named because more than the tables below needs them:
// a finished run is announced by WHAT it was (see oneOffDoneBody in notify.go).
const (
	commandReview = "review"
	commandCommit = "commit"
	// commandStopAll terminates this session's background tasks. It is NOT a
	// turn: the composer runs it directly (see RunCommand) so it works while a
	// turn is in flight — which is exactly when "stop everything" is wanted. The
	// handler below exists for the paths that do go through a command turn (the
	// phone), where it behaves the same when the session is idle.
	commandStopAll = "stopall"
	// commandModel opens the searchable model-picker modal in the desktop UI (and never runs a
	// conversation turn).
	commandModel = "model"
	// commandSkill lists, reloads, or activates skills in the active session's workspace.
	commandSkill = "skill"
)

// commandLane says where a command's UI events go, and it is a property of the COMMAND
// rather than of "being a command": /review and /commit run one-off forks, whose process
// belongs in the side-channel panel, while /compact rewrites this very conversation (its
// summary IS its output) and /sh echoes a command the user wanted to see here. Declared in
// one place so the split cannot drift per call site.
var commandLane = map[string]runLane{
	"compact":     laneTranscript,
	"trim":        laneTranscript,
	"sh":          laneTranscript,
	commandSkill:  laneTranscript,
	commandReview: laneOneOff,
	commandCommit: laneOneOff,
	"dream":       laneOneOff,
}

// laneFor answers the table above, defaulting to the transcript: a command whose lane
// nobody declared keeps the behaviour it had.
func laneFor(name string) runLane {
	if lane, ok := commandLane[name]; ok {
		return lane
	}
	return laneTranscript
}

// ListCommands returns the slash commands the desktop supports, in registry
// order (which is what the palette shows).
func (s *AgentService) ListCommands() []CommandVO {
	defs := cmds.MatchPrefixForMode("", cmds.ModeDesktop)
	out := make([]CommandVO, 0, len(defs))
	for _, def := range defs {
		if _, ok := desktopCommandHandlers[def.Name]; !ok {
			continue
		}
		out = append(out, CommandVO{Name: def.Name, Description: def.Description, InputHint: def.InputHint})
	}
	return out
}

// ListSkillCommands returns the enabled skills of the named session as slash-command entries for
// the composer's "/" palette. Skills whose name collides with a built-in desktop command are
// skipped here (they remain reachable via `/skill <name>`).
func (s *AgentService) ListSkillCommands(sessionID string) []CommandVO {
	store := s.desk.skillStoreForSession(sessionID)
	if store == nil {
		return nil
	}
	metas := store.List()
	out := make([]CommandVO, 0, len(metas))
	for _, m := range metas {
		if !m.Enabled {
			continue
		}
		if _, builtin := desktopCommandHandlers[strings.ToLower(m.Name)]; builtin {
			continue
		}
		desc := strings.TrimSpace(m.Description)
		if desc == "" {
			desc = "skill"
		}
		out = append(out, CommandVO{
			Name:        m.Name,
			Description: desc,
			Kind:        "skill",
		})
	}
	return out
}

// RunCommand runs a slash command for the displayed session. It returns "" when
// the command started, or a human-readable reason when it did not — the
// frontend shows that as a notice in the transcript instead of pretending a
// turn happened.
func (s *AgentService) RunCommand(text string) string {
	id := s.desk.currentID()
	name, args, refusal := parseCommand(text)
	if refusal != "" {
		// Not a built-in desktop command: try resolving as a direct /<skill-name> [args] command.
		if skillName, extraArgs, ok := s.desk.matchSkillCommand(id, text); ok {
			return s.desk.startSkillTurn(id, skillName, extraArgs, strings.TrimSpace(text), originDesktop)
		}
		return refusal
	}
	// 「全停」 must work while a turn is running, and startCommand refuses a busy
	// session by design — so it runs directly instead of taking the turn machinery.
	if name == commandStopAll {
		return s.desk.stopAllTasks(id)
	}
	// A side question has no turn in it either: it starts on its own stream and its events go
	// out on their own lane (see startBtw), so it deliberately skips startCommand.
	if name == commandBtw {
		return s.desk.startBtw(id, args)
	}
	// /model is handled by the desktop composer (opens the model search modal). If reached here
	// directly with a provider name, switch via SwitchProvider; bare /model has no turn to run.
	if name == commandModel {
		if args == "" {
			return "请使用 /model 在弹窗中搜索并切换模型"
		}
		if res := s.SwitchProvider(args); res != "ok" {
			return res
		}
		return ""
	}
	// /skill <name> [args] activates a skill as a full conversation turn; bare /skill, /skill list
	// and /skill reload run as fast transcript commands without an LLM call.
	if name == commandSkill {
		if sub, extraArgs, isActivate := parseSkillSubcommand(args); isActivate {
			return s.desk.startSkillTurn(id, sub, extraArgs, strings.TrimSpace(text), originDesktop)
		}
	}
	// A typed command has no turn behind it: the review it starts covers the whole tree.
	// A desktop-typed /review is recorded as a whole-tree run (the reviewer runs `git diff HEAD`),
	// which is what lets its findings pane read the same working-tree diff instead of showing an
	// empty column — the same subject 评审所有改动 records.
	scope := reviewScope{}
	if name == commandReview {
		scope.WholeTree = true
	}
	if name == commandCommit {
		// A multi-root session must say which roots to commit — refuse here so the
		// reason shows as a notice instead of starting a run that does nothing.
		if _, refusal := s.desk.resolveCommitRoots(id, args); refusal != "" {
			return refusal
		}
	}
	return s.desk.startCommand(id, name, args, scope, "", laneFor(name), desktopCommandHandlers[name])
}

// parseCommand splits "/sh ls -l" into the registry's command name and its args, or answers why it
// cannot: empty, unknown, or a registry entry this frontend never implemented. Shared with the
// phone's message path, so "what counts as a command" is decided in exactly one place.
func parseCommand(text string) (name, args, refusal string) {
	body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/"))
	if body == "" {
		return "", "", "空命令"
	}
	def := cmds.FindByPrefix(body)
	if def == nil {
		return "", "", fmt.Sprintf("未知命令：/%s", strings.Fields(body)[0])
	}
	if _, ok := desktopCommandHandlers[def.Name]; !ok {
		return "", "", fmt.Sprintf("desktop 暂不支持 /%s", def.Name)
	}
	return def.Name, strings.TrimSpace(strings.TrimPrefix(body, def.Name)), ""
}

// ReviewChanges runs a review SCOPED to the files a turn changed: the desktop's
// turn-level entry, one click next to the diff chip. It runs as a turn — the session
// goes busy, Stop cancels it, and the reviewer's ReportFinding calls are counted for the
// frontend's one-line anchor — but its process goes to the side-channel lane: the
// conversation keeps one line about the review, and the panel shows the rest.
//
// reviewedMsg is the id of the turn whose footer was clicked. It is recorded WITH the run
// (agent.ReviewOrigin) because that pairing is otherwise only in the frontend's memory: a
// restart would lose it, and the turn could no longer say 已评审 N 条.
//
// Returns "" when the run started, or a reason the UI shows instead.
func (s *AgentService) ReviewChanges(sessionID string, turn int, paths []string, reviewedMsg string) string {
	// The subject is resolved first: "there is nothing here to review" is the answer to give
	// when there is nothing, whatever state the session is in.
	scope := s.reviewScopeFor(sessionID, turn, paths)
	if len(scope.Paths) == 0 {
		return "这一轮没有可评审的改动"
	}
	return s.startReview(sessionID, scope, reviewedMsg)
}

// ReviewAllChanges starts a review of everything UNCOMMITTED in the session's working tree
// against HEAD — the 评审所有改动 entry, which answers "I have been working for a while, look at
// all of it" rather than "look at what this one turn did".
//
// The subject is the same diff the footer's 完整 diff shows and the findings pane will show,
// read ONCE, with no path filter (GetTurnDiff's empty list is the whole tree). So the file list
// the reviewer is handed cannot disagree with what is under review, and the run records it, which
// is what lets the pane render the same set after a restart.
//
// There is no checkpoint pair here, and that is not an omission: those two trees belong to a TURN,
// while "everything uncommitted" spans turns. This scope reads the working tree's own diff, so
// committing mid-conversation empties it — the same trade the 完整 diff pane makes, and the reason
// both are named for the working tree rather than for a turn.
func (s *AgentService) ReviewAllChanges(sessionID, reviewedMsg string) string {
	scope, notice := s.wholeTreeScope(sessionID)
	if notice != "" {
		return notice
	}
	return s.startReview(sessionID, scope, reviewedMsg)
}

// startReview is the tail both review entries share: who may start one, whether the reviewer
// would have anything to read, and the run itself.
func (s *AgentService) startReview(sessionID string, scope reviewScope, reviewedMsg string) string {
	d := s.desk
	d.mu.Lock()
	active := d.activeID
	d.mu.Unlock()
	if active == "" {
		return "没有活跃会话"
	}
	if sessionID != "" && sessionID != active {
		return "只能评审当前会话的改动"
	}
	if !scope.WholeTree {
		// A turn-scoped scope can name files with no diff left to read (they were committed
		// since): re-reading the working tree is how that is found out, and refusing early is
		// the difference between a refusal and a reviewer that reports "nothing changed".
		//
		// A whole-tree scope must NOT be asked again: it was built from that very diff a moment
		// ago, so this would walk every root twice for an answer already in hand.
		if notice := s.nothingToReview(sessionID, scope); notice != "" {
			return notice
		}
	}
	return d.startCommand(active, commandReview, "", scope, reviewedMsg, laneFor(commandReview), desktopCommandHandlers[commandReview])
}

// wholeTreeScope is ReviewAllChanges' subject: every uncommitted file in the session's roots, or
// the reason there is none to review.
func (s *AgentService) wholeTreeScope(sessionID string) (reviewScope, string) {
	diff := s.GetTurnDiff(sessionID, nil)
	if len(diff.Files) == 0 {
		// GetTurnDiff already explains the unreadable cases in the user's own words (no workspace
		// chosen, not a git repository, every path ignored) — each of those means no baseline to
		// diff against, so the reviewer would be blind for the same reason. A repository whose
		// tree is simply CLEAN is the quiet one, and needs the sentence written here.
		if diff.Note != "" {
			return reviewScope{}, diff.Note + "；没有可对照的基线，评审看不到改动，因此没有开始评审"
		}
		return reviewScope{}, "工作树里没有未提交的改动——评审只看得见未提交的差异，所以没有开始评审"
	}
	scope := reviewScope{WholeTree: true}
	// Grouped by root, in the order GetTurnDiff emits the roots (primary first), each carrying
	// the label the panel already shows (FileDiffVO.RootLabel — the same strings AtMatch.root
	// uses, so two roots with the same relative path are told apart the same way everywhere).
	// The diff names every root that HAS changes, which is why the session's configured roots
	// are not consulted here: one with a clean tree contributes nothing to the prompt anyway.
	// The grouping is only KEPT when there is more than one root: a single root's flat list is
	// already unambiguous, and the prompt is one paragraph shorter for it (the same rule
	// reviewScopeFor follows).
	type rootGroup struct {
		label string
		root  string
		paths []string
	}
	var groups []rootGroup
	at := map[string]int{}
	for _, f := range diff.Files {
		scope.Paths = append(scope.Paths, f.Path)
		i, ok := at[f.Root]
		if !ok {
			i = len(groups)
			at[f.Root] = i
			groups = append(groups, rootGroup{label: f.RootLabel, root: f.Root})
		}
		groups[i].paths = append(groups[i].paths, f.Path)
	}
	if len(groups) > 1 {
		for _, g := range groups {
			scope.Roots = append(scope.Roots, cmds.ScopeRoot{Label: g.label, Root: g.root, Paths: g.paths})
		}
	}
	return scope, ""
}

// reviewScopeFor is the review's subject, taken from the turn's checkpoints when they have a
// pair of trees for it and from the tool-declared paths when they do not.
//
// The file list comes FROM THE SAME DIFF the reviewer will read, so the two can never
// disagree about what is under review — and a file a shell command wrote is in it, which the
// tool-declared list could never contain.
//
// The turn is carried even when there is no pair: it is what a re-run and the findings panel
// use to ask the same question again, and a later commit may well have given the checkpoints
// a pair they did not have when the review first ran.
func (s *AgentService) reviewScopeFor(sessionID string, turn int, paths []string) reviewScope {
	out := reviewScope{Turn: turn, Paths: paths}
	ag, refuse := s.desk.agentOf(sessionID)
	if refuse != "" || ag == nil || turn == 0 {
		return out
	}
	diffs, ok, err := ag.TurnDiff(context.Background(), turn)
	if err != nil || !ok {
		return out
	}
	primary, additional := s.desk.sessionRoots(sessionID)
	labels := rootLabels(primary, additional)
	out.Paths = nil
	for _, rd := range diffs {
		ps := pathsFromUnified(rd.Text)
		out.Roots = append(out.Roots, cmds.ScopeRoot{
			Label: rootLabelFor(labels, rd.Root), Root: rd.Root, Paths: ps,
		})
		out.Paths = append(out.Paths, ps...)
	}
	if len(out.Roots) < 2 {
		// A single root needs no grouping: the flat list is already unambiguous, and the
		// prompt is one paragraph shorter for it.
		out.Roots = nil
	}
	out.DiffCommand = ag.TurnDiffCommand(context.Background(), turn)
	return out
}

// nothingToReview explains why a review would have nothing to look at ("" when it would).
//
// With a turn's checkpoint pair the question mostly disappears: the reviewer reads the two
// recorded trees, so a file that exists only as a shell command's output is visible, and a
// COMMIT since then does not erase it — the case this function was written for. Only the
// working-tree fallback can still come up empty, and there the judgement is the same call
// the diff panel makes (GetTurnChanges), so the button and the panel cannot disagree about
// whether there is anything to read.
func (s *AgentService) nothingToReview(sessionID string, scope reviewScope) string {
	if len(scope.Paths) == 0 {
		return "这一轮没有可评审的改动"
	}
	if scope.DiffCommand != "" {
		return "" // the pair of trees is there: whatever it shows is what the review reads
	}
	// The fallback path: the working tree against HEAD, exactly what the reviewer will run.
	diff := s.GetTurnDiff(sessionID, scope.Paths)
	if len(diff.Files) > 0 {
		return ""
	}
	if diff.Note != "" {
		// GetTurnDiff already explained it in the user's words (no workspace, not a git
		// repository, paths outside it) — every one of those means no baseline to diff
		// against, so the review would be blind for the same reason.
		//
		// The ignored case is the one where "no baseline" is the wrong half of the story: the
		// file exists and is new, git simply hides it, and a reviewer reading the tree would
		// see it. Saying so is the difference between "nothing to review" and "I cannot see it".
		if diff.Ignored > 0 {
			return diff.Note + "；评审同样看不到被忽略的文件，因此没有开始评审"
		}
		return diff.Note + "；没有可对照的基线，评审看不到改动，因此没有开始评审"
	}
	return "这些文件在工作树里已经没有未提交的差异了（可能已经提交）——评审只能看未提交的改动，所以没有开始评审"
}

// startCommand runs a command with a turn's lifecycle. The event source is the
// handler's own run rather than a conversation call, but everything around it is
// shared with startTurn: the busy flag, the cancellable context (Stop works),
// the steer channel, the transcript stream, and the post-turn session hand-off.
//
// Sub-run boundaries are hidden: a handler may run several LLM calls (a
// multi-round /review), and each one ends with its own turn_complete. Only the
// LAST one is forwarded, so the transcript's "running" state and the turn footer
// describe the command as a whole instead of finish-and-restart per round.
//
// Returns "" when the command started, or the reason it did not — the frontend
// shows that instead of a turn that never happened.
// emitOneOff reports a side-channel run's lifecycle on the one-off lane.
//
// It carries FACTS ONLY — that a run of this kind started, and how it ended (findings
// counted, duration, iterations, why it failed). The content is not sent: the run writes
// its own record file as it goes, and the panel reads that. One source of truth, and no
// second streaming implementation to keep in step with the transcript's.
func (d *desktopApp) emitOneOff(id string, payload map[string]any) {
	if d.hasUI() {
		payload["sessionId"] = id
		d.emit("agent:oneoff", payload)
	}
	mobilePayload := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		if k == "sessionId" {
			continue
		}
		mobilePayload[k] = v
	}
	mobilePayload["type"] = mobileEvOneOff
	d.mobileNotify(id, mobilePayload)
}

// startCommand starts a command run for ONE session. The id is explicit rather than read from
// activeID: the phone drives conversations it is not displaying, and a review's own entries pass
// the displayed one only after checking the two match (see startReview).
func (d *desktopApp) startCommand(id, name, args string, scope reviewScope, reviewedMsg string, lane runLane, handler func(*commandRun) error) string {
	if id == "" {
		return refuseNoSession
	}
	d.mu.Lock()
	// getRun resolves the child of a compaction that is still in flight to the run producing
	// into it, so a command typed while that child is on screen meets the same busy check below
	// rather than starting a second run over one conversation (see ownerOfLocked).
	r := d.getRun(id)
	d.mu.Unlock()
	if r.agent == nil {
		if d.config() == nil {
			return "agent 不可用（未配置，模拟模式）"
		}
		pr, err := d.prepareSession(context.Background(), id)
		if err != nil || pr.agent == nil {
			return "agent 尚未就绪，稍后重试"
		}
		r = pr
	}

	// Commands take the turn scaffolding but not the steer channel: each command
	// run is a self-contained prompt (a summary request, a review round), and
	// injecting a queued chat message into one would only confuse it. The run
	// still owns one, so nothing else changes.
	ctx, cancel, _, turnDone, ok := d.beginTurn(id, r)
	if !ok {
		return "当前会话有回合在运行，命令未执行"
	}
	_ = cancel // held by the run (r.turnCancel); Stop is the user-facing path

	if lane == laneOneOff {
		d.emitOneOff(id, map[string]any{"kind": name, "phase": "start"})
		// A side-channel run reports into the panel's lane, so the transcript has no turn to
		// render a bash permission card in — mark the run so the handler refuses instead of
		// parking it on a decision nobody can make (see permission.go).
		ctx = withoutAsk(ctx)
	}

	go func() {
		endReason := "error"
		defer func() {
			d.endTurn(id, endReason)
			close(turnDone)
		}()
		d.setSessionState(id, AgentState{Status: StatusBusy, Label: "执行", Detail: "/" + name})

		events := make(chan agent.AgentEvent, 64)
		startedAt := time.Now()
		// The run's own context: the handler fills in what it learned (today only /commit's
		// git outcome) and the end payload below reports it. Declared out here because that
		// payload reads it; the handler goroutine is the only writer, and the channel close
		// below happens after it returns.
		cr := &commandRun{
			desk: d, run: r, id: id, ctx: ctx, args: args, scope: scope,
			reviewedMsg: reviewedMsg, ech: events,
		}
		go func() {
			defer close(events)
			if err := handler(cr); err != nil {
				events <- agent.AgentEvent{Type: agent.AgentEventError, Result: &agent.RunResult{Error: err}}
			}
		}()

		// Sub-runs report their own completion; the command as a whole completes
		// once, at the end (see the doc comment). A failure anywhere keeps the
		// turn in the error state the handler/loop already reported.
		var lastComplete *agent.AgentEvent
		failed := false
		findings := 0
		for ev := range events {
			switch ev.Type {
			case agent.AgentEventTurnComplete:
				lastComplete = &ev // forwarded once the whole command is done
				continue
			case agent.AgentEventError:
				failed = true
				if ev.Result != nil && (ev.Result.ExitReason == agent.ExitReasonInterrupted || ev.Result.ExitReason == agent.ExitReasonCancelled) {
					endReason = "interrupted"
				}
			case agent.AgentEventToolCallStart:
				// The one number the conversation's anchor shows about a review. Counted
				// here rather than read back from the record: this is the live signal, and
				// the file would have to be parsed while it is still being written.
				if ev.ToolName == tools.ToolNameReportFinding {
					findings++
				}
			}
			d.handleEventIn(id, ev, lane)
		}
		if !failed {
			endReason = "complete"
			if lastComplete != nil {
				d.handleEventIn(id, *lastComplete, lane)
			} else {
				// A command that calls no LLM (/sh) has no run to report, but the
				// transcript still has to stop showing "running" and the footer
				// still wants the wall-clock time.
				d.handleEventIn(id, agent.AgentEvent{
					Type:   agent.AgentEventTurnComplete,
					Result: &agent.RunResult{Duration: time.Since(startedAt)},
				}, lane)
			}
		}
		if lane == laneOneOff {
			// The run's outcome, for the anchor and the panel. `interrupted` is not an
			// error: a stop the user asked for ends the run the same way it ends a turn.
			payload := map[string]any{"kind": name, "phase": "end", "findings": findings}
			if lastComplete != nil && lastComplete.Result != nil {
				payload["durationMs"] = lastComplete.Result.Duration.Milliseconds()
				payload["iterations"] = lastComplete.Result.IterationsUsed
			}
			// What a /commit run did to git: the line this conversation keeps names the commit
			// instead of pointing at a panel that holds only the process (see runCommitCommand).
			if cr.commit != nil {
				payload["commit"] = cr.commit
			}
			if endReason != "complete" {
				payload["phase"] = "error"
				switch {
				case endReason == "interrupted":
					payload["interrupted"] = true
					payload["error"] = "已停止"
				case lastComplete != nil && lastComplete.Result != nil && lastComplete.Result.Error != nil:
					payload["error"] = lastComplete.Result.Error.Error()
				default:
					payload["error"] = "运行失败，见日志"
				}
			}
			d.emitOneOff(id, payload)
			// …and the same fact as a notification. A side-channel run has nothing on screen to
			// watch, so while the reader is looking elsewhere (another app, or another
			// conversation) this is the ONLY signal that it is over — and it names the run and
			// its outcome, which is why it is not notifyTurnDone.
			d.notifyHost().notifyOneOffDone(id, name, findings, endReason)
		}
	}()
	return ""
}

// ---------------------------------------------------------------------------
// /compact
// ---------------------------------------------------------------------------

// runCompactCommand compacts the conversation on demand: the same shape as the
// TUI's /compact — a normal conversation turn (the model has to see the whole
// history) with every tool hidden and the loop's own auto-compaction switched
// off (agent.CompactRunOptions), then the shared CompleteCompact hand-off that
// the auto-compaction path also uses.
func runCompactCommand(c *commandRun) error {
	r := c.run
	history := c.desk.runHistory(c.id)
	if len(history) == 0 {
		return errors.New("对话历史为空，无需压缩")
	}
	// One prompt for both the summarising turn and the hand-off: the session
	// cannot move under way, and CompleteCompact must record what was sent.
	systemPrompt := c.desk.systemPromptFor(c.id)

	stream := r.agent.RunConversationStream(c.ctx, history, cmds.BuildCompactInstruction(),
		systemPrompt, llm.ChatOptions{MaxTokens: c.desk.config().MaxTokens}, agent.CompactRunOptions()...)

	var summary strings.Builder
	// compactedInRun is the floor under CompactRunOptions: if the loop DID compact inside this run
	// anyway, the conversation has already moved into a child carrying a real summary — the text
	// collected above is whatever the model said NEXT, and compressing that would hand the reader a
	// second child whose "summary" is a fragment of conversation. Handle it by doing nothing: the
	// event's own handler already recorded the move (handleEventIn), and endTurn's followCompaction
	// re-homes the run onto that child.
	compactedInRun := false
	for ev := range stream {
		switch {
		case ev.Type == agent.AgentEventAutoCompactDone && (ev.Result == nil || ev.Result.Error == nil):
			compactedInRun = true
		case ev.Type == agent.AgentEventTextDelta:
			summary.WriteString(ev.TextDelta)
		case ev.Type == agent.AgentEventError:
			c.ech <- ev
			return nil // the loop already reported why
		}
		c.ech <- ev
	}
	if compactedInRun {
		return nil
	}
	if strings.TrimSpace(summary.String()) == "" {
		return errors.New("压缩未产生摘要")
	}

	newHistory, err := r.agent.CompleteCompact(r.sm, systemPrompt, summary.String())
	if err != nil {
		return err
	}
	c.desk.setRunHistory(c.id, newHistory)
	// Hand the move to the post-turn machinery: the compacted child session is
	// the conversation from here on, and followCompaction re-homes the run (and
	// the frontend) once the command's turn ends. Until then the record is also what owns the
	// child (ownerOfLocked), so a message sent in it meets 「会话正在运行」 instead of starting a
	// second turn on a conversation this one is still writing.
	if cur := r.sm.Current(); cur != nil {
		d := c.desk
		d.mu.Lock()
		r.compaction = &compactionRecord{SessionID: cur.ID, OldMsgCount: len(history)}
		d.mu.Unlock()
	}

	// The notice deliberately carries no summary: the summary IS this command's
	// streamed output, already in the transcript above it.
	c.desk.emit("agent:compact_done", map[string]any{"sessionId": c.id, "oldCount": len(history)})
	return nil
}

// ---------------------------------------------------------------------------
// /trim
// ---------------------------------------------------------------------------

// runTrimCommand frees context in THIS session by replacing old tool outputs with a
// one-line note — no model call, no new session (agent.TrimToolResults).
//
// It is the counterpart of /compact for the case the reader is in most: the window
// is filling up, but what is filling it is not the conversation. Nothing about the
// session's identity, files or checkpoints moves, so the only thing to hand back is
// the rebuilt history (what a reload would produce) and the numbers for the notice.
func runTrimCommand(c *commandRun) error {
	res, err := c.run.agent.TrimToolResults(c.ctx)
	if err != nil {
		return err
	}
	if res.Blocked != "" {
		return errors.New(res.Blocked)
	}
	if res.Trimmed == 0 {
		// A usage answer, not an error: the turn ends normally with what the rule is,
		// exactly like /sh with no arguments.
		c.ech <- agent.AgentEvent{
			Type: agent.AgentEventTextDelta,
			TextDelta: "没有可裁剪的东西：只有较早、且较大的结果才会被裁掉；" +
				"图片另有按体积的预算，只保留较新的几张" +
				"（AskUserQuestion 的选择和子任务结论始终保留）。",
		}
		return nil
	}
	if res.History != nil {
		// The next turn must send the shorter history, not the one this command just
		// rewrote: the run holds its own copy, and only the session records changed.
		c.desk.setRunHistory(c.id, res.History)
	}
	// The ring and the cost row are pushed for the same reason a rewind pushes them:
	// the estimate was recomputed for the history that REMAINS, and the frontend only
	// ever learns these numbers from this event.
	c.desk.emitUsage(c.id, c.desk.currentID() == c.id, nil)
	if c.desk.hasUI() {
		// The transcript is reloaded from disk on this event rather than patched: the
		// cards on screen still show the output the records no longer hold, and only the
		// session's own records know what the conversation looks like now.
		c.desk.emit("agent:trimmed", map[string]any{
			"sessionId":  c.id,
			"trimmed":    res.Trimmed,
			"charsSaved": res.CharsSaved,
			"bytesSaved": res.BytesSaved,
		})
	}
	return nil
}

// ---------------------------------------------------------------------------
// /review [rounds]
// ---------------------------------------------------------------------------

// runReviewCommand runs the adversarial review the other frontends run: the
// shared orchestrator resolves rounds and per-round providers, and each round
// gets a fresh fork (so a round cannot see or pollute the previous one) whose
// one-off stream is forwarded into the transcript.
func runReviewCommand(c *commandRun) error {
	a := c.run.agent
	cfg := c.desk.config()

	reviewProvider := a.Provider()
	if rp := a.ReviewProvider(); rp != nil {
		reviewProvider = rp
	}
	ropts := cmds.ResolveReviewOptions(cfg)
	// Three kinds of subject reach this handler, and the scope's own fields say which: a
	// turn-scoped run (ReviewChanges) names the files the turn touched and how to read what it
	// changed; a working-tree run (ReviewAllChanges) names every uncommitted file and is marked
	// WholeTree; and the plain /review command leaves everything empty, which is the reviewer's
	// own repo-wide context gathering.
	ropts.Scope = c.scope.Paths
	ropts.DiffCommand = c.scope.DiffCommand
	ropts.ScopeRoots = c.scope.Roots
	ropts.WholeTree = c.scope.WholeTree
	thinking, effort := cmds.ResolveReviewThinking(ropts, a.Config.Resolved.Thinking, a.Config.Resolved.ThinkingEffort)
	opts := llm.ChatOptions{MaxTokens: config.DefaultMaxTokens, Thinking: thinking, ThinkingEffort: effort}

	// The report directory is anchored at the session's working directory — the
	// root the round's Bash/WriteFile tools resolve against.
	orch, err := cmds.NewReviewOrchestratorFromCommand("/review "+c.args, ropts,
		func(rounds int) ([]llm.Provider, error) {
			if rounds == 1 {
				return []llm.Provider{reviewProvider}, nil
			}
			return a.ResolveAdversarialRoundModels(cfg, reviewProvider, rounds)
		}, c.desk.sessionWorkDir(c.id))
	if err != nil {
		return err
	}

	err = orch.Run(func(spec cmds.RoundSpec) error {
		forked := a.Fork(agent.ForkConfig{
			Provider:      spec.Provider,
			MaxIterations: ropts.MaxIterations,
			AllowedTools:  ropts.AllowedTools,
			ForReview:     true,
			Logger:        a.Logger(),
		})
		defer forked.Close()

		stream := forked.Agent().RunOneOffStream(c.ctx, spec.Provider, c.desk.systemPromptFor(c.id), spec.Prompt, opts,
			agent.WithOneOffMeta(agent.OneOffMetaForReview(spec.Kind, c.id, spec.OutPath,
				agent.ReviewOrigin{ReviewedMsg: c.reviewedMsg, Paths: c.scope.Paths, Turn: c.scope.Turn,
					WholeTree: c.scope.WholeTree})))
		// A failed (or stopped) round must END the chain, the way it does in the TUI, ACP
		// and channel frontends: returning nil here let the orchestrator start the next
		// round against a dead run (or a cancelled context), leaving empty records behind.
		var roundErr error
		for ev := range stream {
			if ev.Type == agent.AgentEventError {
				if ev.Result != nil && (ev.Result.ExitReason == agent.ExitReasonInterrupted || ev.Result.ExitReason == agent.ExitReasonCancelled) {
					roundErr = cmds.ErrStopReview
				} else if ev.Result != nil && ev.Result.Error != nil {
					roundErr = ev.Result.Error
				} else if roundErr == nil {
					roundErr = errors.New("评审运行失败")
				}
			}
			c.ech <- ev
		}
		if c.ctx.Err() != nil {
			return cmds.ErrStopReview
		}
		return roundErr
	})
	if err != nil {
		return err
	}
	// Register the final round's report as a session artifact and leave the reminder in the
	// conversation, so the next turn's model knows where the report is when asked about it —
	// the same mechanism the TUI, ACP and channel frontends use.
	if reports := orch.Reports(); len(reports) > 0 {
		c.desk.registerReviewArtifact(c.id, orch.TotalRounds(), reports[len(reports)-1])
	}
	return nil
}

// registerReviewArtifact records a finished review's final report as a session artifact (so it
// survives a restart) and appends the artifact reminder to the live conversation history (so the
// very next turn sees it without a reload). Best-effort: a missing report is skipped and a write
// failure is logged, never surfaced as a review error.
func (d *desktopApp) registerReviewArtifact(id string, rounds int, report cmds.RoundReport) {
	if !report.Saved || report.Path == "" {
		return
	}
	ref := session.ArtifactRef{
		Kind:  session.ArtifactKindReview,
		Title: fmt.Sprintf("代码审查（%d 轮）", rounds),
		Path:  report.Path,
	}
	if r := d.runOf(id); r != nil && r.sm != nil {
		if err := r.sm.AppendArtifactTo(id, ref); err != nil {
			logger.New("desktop").Warn(context.Background(), "review artifact: append failed", "session", id, "err", err)
		}
	} else {
		logger.New("desktop").Warn(context.Background(), "review artifact: no session manager, not persisted", "session", id)
	}
	reminder := session.FormatArtifactReminder([]session.ArtifactRef{ref})
	d.mu.Lock()
	defer d.mu.Unlock()
	if r := d.ownerOfLocked(id); r != nil {
		r.history = append(r.history, llm.Message{Role: "user", Content: reminder})
	}
}

// ---------------------------------------------------------------------------
// /commit
// ---------------------------------------------------------------------------

// runCommitCommand reuses the agent's one-off commit runner: it prompts the
// model to inspect the diff and commit it, hiding every tool except Bash. The
// run is one-off — it never appends to the session — so the conversation is left
// exactly as it was, with only the transcript showing what happened.
//
// "What happened" is read from git, not from the run's last words: HEAD before the
// run against HEAD after it is the same rule the note the next turn reads uses (see
// agent.ReadCommitBaseline). The facts travel with the end payload so the anchor line
// can name the commit — for /commit the panel holds the PROCESS only, and the panel
// is not even opened for it (see the frontend's auto-open rule).
//
// In a multi-root session the arguments name which roots to commit (resolved by
// resolveCommitRoots; RunCommand already refused a bare /commit there); a single-root
// session keeps the old path — no argument, the primary root only.
func runCommitCommand(c *commandRun) error {
	roots, refusal := c.desk.resolveCommitRoots(c.id, c.args)
	if refusal != "" {
		return errors.New(refusal)
	}
	// The baseline covers what the run will cover; the single-root default is the
	// session's primary directory, the same one wdctx gives the tools.
	baselineRoots := roots
	if len(baselineRoots) == 0 {
		baselineRoots = []cmds.CommitRoot{{Dir: c.desk.sessionWorkDir(c.id)}}
	}
	baseline := agent.ReadCommitBaseline(c.ctx, baselineRoots)
	stream := c.run.agent.RunCommitOneOffRoots(c.ctx, c.desk.systemPromptFor(c.id), c.id, c.desk.config().MaxTokens, "", roots)
	for ev := range stream {
		c.ech <- ev
	}
	if out, ok := baseline.Outcome(c.ctx); ok {
		c.commit = out
	}
	return nil
}

// ---------------------------------------------------------------------------
// /dream
// ---------------------------------------------------------------------------

// runDreamCommand consolidates memory NOW: the same pass the timer runs (see
// dream.go), forced past dream.min_interval. With "status" it only reports.
//
// It reports into the side-channel lane because its subject is the whole memory
// store rather than this conversation — and because it can take minutes, which
// a transcript turn would show as one long "thinking".
// runStopAllCommand is /stopall's command-turn half (the phone's path; the
// desktop composer takes the direct route in RunCommand so it can run mid-turn).
func runStopAllCommand(c *commandRun) error {
	c.ech <- agent.AgentEvent{
		Type:      agent.AgentEventTextDelta,
		TextDelta: c.desk.stopAllTasks(c.id),
	}
	return nil
}

func runDreamCommand(c *commandRun) error {
	args := strings.Fields(strings.TrimSpace(c.args))
	if len(args) > 0 && strings.EqualFold(args[0], "status") {
		c.ech <- agent.AgentEvent{
			Type:      agent.AgentEventTextDelta,
			TextDelta: c.desk.dreamStatusText(),
		}
		return nil
	}
	if len(args) > 0 && strings.EqualFold(args[0], "migrate") {
		force := len(args) > 1 && (strings.EqualFold(args[1], "--force") || strings.EqualFold(args[1], "force"))
		c.ech <- agent.AgentEvent{
			Type:      agent.AgentEventTextDelta,
			TextDelta: "开始清洗并迁移旧记忆（旧文件会整包备份至 legacy/）...\n",
		}
		results, err := c.desk.runDreamMigrate(c.ctx, force)
		var b strings.Builder
		if len(results) == 0 && err == nil {
			b.WriteString("没有发现需要迁移的旧记忆。")
		} else {
			for _, r := range results {
				b.WriteString("- " + r.Summary() + "\n")
			}
		}
		if b.Len() > 0 {
			c.ech <- agent.AgentEvent{Type: agent.AgentEventTextDelta, TextDelta: b.String()}
		}
		return err
	}
	if cfg := c.desk.config(); cfg == nil || !cfg.Dream.Enabled {
		c.ech <- agent.AgentEvent{
			Type: agent.AgentEventTextDelta,
			TextDelta: "记忆整理未开启（dream.enabled）。桌面只在开关打开时整理，" +
				"包括这个手动命令；设置里打开后重启应用再试。",
		}
		return nil
	}
	if c.desk.dreamPassRunning() {
		c.ech <- agent.AgentEvent{
			Type:      agent.AgentEventTextDelta,
			TextDelta: "记忆整理正在进行中，等这一轮结束再试。",
		}
		return nil
	}

	c.ech <- agent.AgentEvent{
		Type:      agent.AgentEventTextDelta,
		TextDelta: "开始整理记忆：提炼新会话干货并精简名片与档案。完成后会通知你。",
	}

	started := time.Now()
	domains, err := c.desk.runDreamPass(c.ctx, true)
	if err != nil {
		return err
	}

	msg := fmt.Sprintf("记忆整理完成：处理了 %d 个记忆域（用时 %s）。",
		domains, time.Since(started).Round(time.Second))
	if domains == 0 {
		msg = "没有需要整理的新内容：上次整理之后没有新会话。"
	}
	c.ech <- agent.AgentEvent{Type: agent.AgentEventTextDelta, TextDelta: msg}
	return nil
}

// ---------------------------------------------------------------------------
// /sh
// ---------------------------------------------------------------------------

// runShellCommand runs a shell command in the session's working directory and
// echoes the result — no LLM involved.
//
// The output is rendered as a TOOL CARD, the same shape the agent's own Bash
// calls take: a local command is then visually distinct from something the model
// said, and it inherits the card's affordances (exit status, duration,
// collapsible full output). That is also why the card body does not repeat the
// command (unlike shutil.FormatShellResult, which the chat frontends use where
// the reply has to be self-contained) — it is already the card's title.
//
// The result is deliberately NOT appended to the conversation: /sh is a local
// escape hatch, and the model should not start reasoning about a command it
// never ran.
func runShellCommand(c *commandRun) error {
	command := strings.TrimSpace(c.args)
	if command == "" {
		// A usage line, not an error: the turn ends normally with the hint in
		// the transcript, exactly like the TUI's /sh does.
		c.ech <- agent.AgentEvent{
			Type:      agent.AgentEventTextDelta,
			TextDelta: "用法：/sh <command> — 在会话工作目录执行 shell 命令并回显输出（不经过模型，目录切换不持久）",
		}
		return nil
	}

	// The Bash arg shape, so tools.ToolArgsSummary renders the same title the
	// agent's own Bash calls get.
	//
	// The id matters beyond the transcript: this call is RECORDED (below) so the output survives a
	// reload and reaches the phone, and a record's call and result are paired by this id.
	callID := "sh_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	args, _ := json.Marshal(map[string]string{"command": command})
	c.ech <- agent.AgentEvent{
		Type:           agent.AgentEventToolCallStart,
		ToolID:         callID,
		ToolName:       tools.ToolNameBash,
		ToolArgs:       string(args),
		ToolAutoExpand: true, // the user asked for this output: show it, don't fold it
	}

	// Bounded by the shared timeout AND by the turn's context, so the stop button
	// kills a runaway command just like it stops a turn.
	ctx, cancel := context.WithTimeout(c.ctx, shutil.DefaultShellTimeout)
	defer cancel()
	start := time.Now()
	out, code, _ := shutil.Shell(ctx, c.desk.sessionWorkDir(c.id), command)

	note := ""
	switch {
	case errors.Is(c.ctx.Err(), context.Canceled):
		note = "⏹ 已终止"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		note = "⏱️ 超时，进程已终止"
	case code != 0:
		note = fmt.Sprintf("(exit %d)", code)
	}
	result := shellEcho(out, note)
	c.ech <- agent.AgentEvent{
		Type:         agent.AgentEventToolResult,
		ToolID:       callID,
		ToolName:     tools.ToolNameBash,
		ToolResult:   result,
		ToolIsError:  note != "",
		ToolDuration: time.Since(start),
	}
	// Record the pair, marked display-only: a reloaded conversation (and the phone) must still show
	// what the user asked for, while the model's history skips it — it never made this call
	// (session.Message.AutoExpand, agent/session_convert.go). A write failure is reported in the
	// transcript rather than swallowed: the output is on screen either way, but the record is what
	// makes it survive leaving this window.
	c.desk.recordShellEcho(c.id, callID, string(args), result, note != "", time.Since(start))
	return nil
}

// recordShellEcho appends a /sh run's tool call and result to the session record. Both halves carry
// AutoExpand, which is what keeps the card unfolded on reload while keeping the pair out of the
// model's history.
func (d *desktopApp) recordShellEcho(id, callID, args, result string, isError bool, took time.Duration) {
	if d.store == nil {
		return
	}
	now := time.Now()
	call := &session.Message{
		Type:       session.MessageTypeToolCall,
		Name:       tools.ToolNameBash,
		Args:       args,
		ToolCallID: callID,
		AutoExpand: true,
		Timestamp:  now,
	}
	if err := d.store.AppendMessage(id, call); err != nil {
		logger.New("desktop").Error(context.Background(), "shell echo: record call", err, "session", id)
		return
	}
	res := &session.Message{
		Type:       session.MessageTypeToolResult,
		Name:       tools.ToolNameBash,
		Result:     result,
		ToolCallID: callID,
		AutoExpand: true,
		IsError:    isError,
		DurationMs: took.Milliseconds(),
		Timestamp:  time.Now(),
	}
	if err := d.store.AppendMessage(id, res); err != nil {
		logger.New("desktop").Error(context.Background(), "shell echo: record result", err, "session", id)
	}
}

// shellEcho is the tool card body for /sh: the command's combined output plus the
// same trailers the chat frontends print (exit code, timeout, cancellation), or
// an explicit "no output" so the card never looks empty for a silent command.
func shellEcho(out, note string) string {
	switch {
	case note != "":
		if strings.TrimSpace(out) == "" {
			return note
		}
		return out + "\n" + note
	case strings.TrimSpace(out) == "":
		return "(no output)"
	}
	return out
}

// skillStoreForSession returns the skill store bound to session id (the live agent's store when
// built, otherwise a store pointed at the session's primary workspace root).
func (d *desktopApp) skillStoreForSession(id string) *skill.Store {
	if id != "" {
		if r := d.runOf(id); r != nil && r.agent != nil {
			if store := r.agent.SkillStore(); store != nil {
				return store
			}
		}
	}
	primary, _ := d.sessionRoots(id)
	return skill.NewStore(config.FindProjectRootFrom(primary))
}

// matchSkillCommand checks whether a "/<name> [args]" input names an enabled skill for session id.
func (d *desktopApp) matchSkillCommand(id, text string) (canonical, extraArgs string, ok bool) {
	if id == "" {
		return "", "", false
	}
	body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "/"))
	if body == "" {
		return "", "", false
	}
	parts := strings.SplitN(body, " ", 2)
	store := d.skillStoreForSession(id)
	if store == nil {
		return "", "", false
	}
	name, found := store.ResolveCommand(parts[0])
	if !found {
		return "", "", false
	}
	if len(parts) > 1 {
		extraArgs = strings.TrimSpace(parts[1])
	}
	return name, extraArgs, true
}

// parseSkillSubcommand splits `/skill ...` arguments into subcommand + extra args.
// Empty or "list"/"reload" are metadata commands; anything else is a skill name to activate.
func parseSkillSubcommand(args string) (sub, extraArgs string, isActivate bool) {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return "list", "", false
	}
	switch strings.ToLower(fields[0]) {
	case "list", "reload":
		return strings.ToLower(fields[0]), "", false
	default:
		extra := ""
		if len(fields) > 1 {
			extra = strings.Join(fields[1:], " ")
		}
		return fields[0], extra, true
	}
}

// runSkillCommand handles `/skill`, `/skill list`, and `/skill reload` (no LLM call).
func runSkillCommand(cr *commandRun) error {
	store := cr.run.agent.SkillStore()
	if store == nil {
		cr.ech <- agent.AgentEvent{Type: agent.AgentEventTextDelta, TextDelta: "技能系统不可用"}
		return nil
	}
	sub, _, _ := parseSkillSubcommand(cr.args)
	switch sub {
	case "reload":
		// Re-point at THIS session's workspace tree (never process cwd "/").
		cr.run.agent.ReloadSkillsIn(cr.desk.sessionPrimaryDir(cr.run.sm))
		metas := cr.run.agent.SkillStore().List()
		cr.ech <- agent.AgentEvent{
			Type:      agent.AgentEventTextDelta,
			TextDelta: fmt.Sprintf("已重新加载技能 — 共找到 %d 个技能", len(metas)),
		}
	default:
		metas := store.List()
		cr.ech <- agent.AgentEvent{
			Type:      agent.AgentEventTextDelta,
			TextDelta: cmds.FormatSkillList(metas),
		}
	}
	return nil
}

// startSkillTurn activates a skill (or sends a short directive if already active) and runs it as
// a normal conversation turn so it inherits steer, permissions, @-reference expansion on extraArgs,
// and user-facing displayContent. Returns "" when started, or a human-readable refusal.
func (d *desktopApp) startSkillTurn(id, skillName, extraArgs, display string, origin messageOrigin) string {
	if id == "" {
		return refuseNoSession
	}
	d.mu.Lock()
	r := d.getRun(id)
	busy := r.running
	d.mu.Unlock()
	if busy {
		return "当前会话有回合在运行，命令未执行"
	}

	if r.agent == nil {
		if d.config() == nil {
			return "agent 不可用（未配置，模拟模式）"
		}
		pr, err := d.prepareSession(context.Background(), id)
		if err != nil || pr.agent == nil {
			return "agent 尚未就绪，稍后重试"
		}
		r = pr
	}

	store := r.agent.SkillStore()
	if store == nil {
		return "技能系统不可用"
	}
	canonical, ok := store.ResolveCommand(skillName)
	if !ok {
		return fmt.Sprintf("未找到技能：%s（可用 /skill 查看可用技能）", skillName)
	}

	d.resumeWake(d.wakeForSession(id))
	ctx, cancel, steerCh, turnDone, ok := d.beginTurn(id, r)
	if !ok {
		return "当前会话有回合在运行，命令未执行"
	}
	_ = cancel

	extraArgs = strings.TrimSpace(extraArgs)
	expandedArgs := extraArgs
	var pendingImages []llm.ContentPart
	if extraArgs != "" {
		exp := atfile.Expand(d.expansionRoot(r), extraArgs, atfile.Options{Sessions: d.sessionSource(), Agents: d.agentSource(), Tabs: d.tabSource(id)})
		expandedArgs = exp.Text
		pendingImages = exp.Images
	}

	var msg string
	if r.agent.IsSkillActive(canonical) {
		msg = skill.BuildDirectiveMessage(canonical, expandedArgs)
	} else {
		var err error
		msg, err = r.agent.ActivateSkill(canonical, expandedArgs)
		if err != nil {
			d.endTurn(id, "error")
			close(turnDone)
			return fmt.Sprintf("加载技能 %s 失败：%v", canonical, err)
		}
	}

	if display == "" {
		display = "/" + canonical
		if extraArgs != "" {
			display += " " + extraArgs
		}
	}
	res := d.launchTurn(id, r, ctx, steerCh, turnDone, msg, display, pendingImages, origin)
	if res != "ok" {
		return res
	}
	return ""
}
