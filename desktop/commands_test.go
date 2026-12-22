package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent"
	cmds "github.com/monsterxx03/tachi/agent/commands"
	"github.com/monsterxx03/tachi/agent/skill"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/llm"
	"github.com/monsterxx03/tachi/session"
)

// The dispatch contract: the frontend sends whatever the user typed after "/",
// and gets either "" (started) or a human-readable refusal it shows as a notice.
// These are the refusals that must not turn into a pretend turn.
func TestRunCommandRefusals(t *testing.T) {
	svc := &AgentService{desk: newDesktopApp()}

	tests := []struct {
		name string
		in   string
		want string // substring
	}{
		{"empty", "/", "空命令"},
		{"whitespace only", "   ", "空命令"},
		{"unknown name", "/nope", "未知命令：/nope"},
		{"unknown keeps first field", "/nope with args", "未知命令：/nope"},
		{"known but not implemented here", "/usage", "desktop 暂不支持 /usage"},
		{"no active session", "/compact", "没有活跃会话"},
		{"bare model prompts modal usage", "/model", "弹窗"},
		{"model with arg without agent", "/model foo", "agent not ready"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := svc.RunCommand(tt.in)
			if !strings.Contains(got, tt.want) {
				t.Errorf("RunCommand(%q) = %q, want it to contain %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestListCommandsOffersOnlyImplementedCommands(t *testing.T) {
	svc := &AgentService{desk: newDesktopApp()}
	list := svc.ListCommands()
	if len(list) == 0 {
		t.Fatal("ListCommands() is empty — the composer's palette would have nothing to show")
	}
	seen := map[string]bool{}
	for _, c := range list {
		if _, ok := desktopCommandHandlers[c.Name]; !ok {
			t.Errorf("command %q is advertised without a desktop handler", c.Name)
		}
		if c.Description == "" {
			t.Errorf("command %q has no description (the palette shows it)", c.Name)
		}
		seen[c.Name] = true
	}
	for _, want := range []string{"model", "skill", "compact", "review", "commit", "sh"} {
		if !seen[want] {
			t.Errorf("/%s is missing from ListCommands()", want)
		}
	}
}

func TestShellEcho(t *testing.T) {
	tests := []struct {
		name string
		out  string
		note string
		want string
	}{
		{"plain output", "total 12\ndrwxr-xr-x  3 will", "", "total 12\ndrwxr-xr-x  3 will"},
		{"failure keeps the output and the code", "error: pathspec", "(exit 1)", "error: pathspec\n(exit 1)"},
		{"note without output", "", "(exit 127)", "(exit 127)"},
		{"silent success says so", "", "", "(no output)"},
		{"whitespace-only output counts as silent", "  \n ", "", "(no output)"},
		{"timeout note", "", "⏱️ 超时，进程已终止", "⏱️ 超时，进程已终止"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shellEcho(tt.out, tt.note); got != tt.want {
				t.Errorf("shellEcho(%q, %q) = %q, want %q", tt.out, tt.note, got, tt.want)
			}
		})
	}
}

// An empty /sh is a usage hint, not a failure: the command still has to close its
// turn normally, otherwise the transcript keeps a running placeholder forever.
func TestRunShellCommandEmptyIsUsageNotError(t *testing.T) {
	events := make(chan agent.AgentEvent, 1)
	if err := runShellCommand(&commandRun{args: "   ", ech: events}); err != nil {
		t.Fatalf("runShellCommand(empty) = %v, want nil", err)
	}
	ev := <-events
	if ev.Type != agent.AgentEventTextDelta || !strings.Contains(ev.TextDelta, "用法") {
		t.Errorf("empty /sh emitted %+v, want a usage text delta", ev)
	}
}

// A side-channel run (/review, /commit) must never become the conversation. Its turn's messages
// are the review's own prompt and answer, and adopting them replaces the history the NEXT turn
// sends: the model wakes up having forgotten everything the reader did, and the context ring
// collapses to the side-channel's size (the estimate is rebuilt from that history).
//
// The failure branch is covered too, and for the same reason: a review that dies half way has
// partial messages of its own, not the conversation's.
func TestASideChannelRunDoesNotBecomeTheConversation(t *testing.T) {
	d := newTestApp()
	d.mu.Lock()
	r := d.getRun("s1")
	r.history = []llm.Message{{Role: "user", Content: "主对话"}, {Role: "assistant", Content: "回答"}}
	d.mu.Unlock()

	side := []llm.Message{{Role: "user", Content: "评审提示词"}, {Role: "assistant", Content: "评审意见"}}
	d.handleEventIn("s1", agent.AgentEvent{
		Type: agent.AgentEventTurnComplete, Messages: side, Result: &agent.RunResult{ExitReason: agent.ExitReasonStop},
	}, laneOneOff)
	if got := d.runHistory("s1"); len(got) != 2 || got[0].Content != "主对话" {
		t.Fatalf("the review's own messages replaced the conversation: %+v", got)
	}

	d.handleEventIn("s1", agent.AgentEvent{
		Type: agent.AgentEventError, Messages: side,
		Result: &agent.RunResult{ExitReason: agent.ExitReasonError, Error: errors.New("boom")},
	}, laneOneOff)
	if got := d.runHistory("s1"); len(got) != 2 || got[0].Content != "主对话" {
		t.Fatalf("a failed review replaced the conversation: %+v", got)
	}

	// The conversation's own turn still adopts what the loop hands over — that is the
	// partial-history rule (issue #38), and it must keep working for both endings.
	own := []llm.Message{{Role: "user", Content: "主对话"}, {Role: "assistant", Content: "回答"}, {Role: "user", Content: "再问"}}
	d.handleEventIn("s1", agent.AgentEvent{
		Type: agent.AgentEventTurnComplete, Messages: own, Result: &agent.RunResult{ExitReason: agent.ExitReasonStop},
	}, laneTranscript)
	if got := d.runHistory("s1"); len(got) != len(own) {
		t.Fatalf("a conversation turn did not take its own history: %+v", got)
	}
	d.handleEventIn("s1", agent.AgentEvent{
		Type: agent.AgentEventError, Messages: own,
		Result: &agent.RunResult{ExitReason: agent.ExitReasonInterrupted},
	}, laneTranscript)
	if got := d.runHistory("s1"); len(got) != len(own) {
		t.Fatalf("an interrupted turn dropped its partial history: %+v", got)
	}
}
func TestRunShellCommandMarksCardForExpansion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	events := make(chan agent.AgentEvent, 4)
	desk := newDesktopApp()

	go func() {
		defer close(events)
		if err := runShellCommand(&commandRun{desk: desk, ctx: ctx, args: "echo tachi-sh", ech: events}); err != nil {
			t.Errorf("runShellCommand() = %v", err)
		}
	}()

	var start, result *agent.AgentEvent
	for ev := range events {
		switch ev.Type {
		case agent.AgentEventToolCallStart:
			e := ev
			start = &e
		case agent.AgentEventToolResult:
			e := ev
			result = &e
		}
	}
	if start == nil || !start.ToolAutoExpand {
		t.Fatalf("tool call start = %+v, want ToolAutoExpand", start)
	}
	if start.ToolName != tools.ToolNameBash {
		t.Errorf("tool name = %q, want the Bash card shape", start.ToolName)
	}
	if result == nil || !strings.Contains(result.ToolResult, "tachi-sh") {
		t.Fatalf("tool result = %+v, want the command's output", result)
	}
	if result.ToolIsError {
		t.Errorf("a successful command was reported as an error: %+v", result)
	}
}

func TestListSkillCommandsAndMatchSkillCommand(t *testing.T) {
	tree := t.TempDir()
	// Mark as a git root so FindProjectRootFrom stops here.
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	writeProjectSkillFixture(t, tree, "alpha-skill", "Alpha helper")
	// Built-in collision should be skipped from top-level ListSkillCommands.
	writeProjectSkillFixture(t, tree, "commit", "Should not shadow built-in /commit")
	// Disabled skill should not be listed or resolved.
	disabledDir := filepath.Join(tree, ".tachi", "skills", "off-skill")
	if err := os.MkdirAll(disabledDir, 0o755); err != nil {
		t.Fatalf("mkdir disabled skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(disabledDir, "SKILL.md"),
		[]byte("---\nname: off-skill\ndescription: Off\nenabled: false\n---\nbody\n"), 0o644); err != nil {
		t.Fatalf("write disabled skill: %v", err)
	}

	sm := newSessionManagerForTest(t, tree)
	sid := sm.Current().ID
	d := newTestApp()
	d.sm = sm
	r := d.getRun(sid)
	r.sm = sm
	svc := &AgentService{desk: d}

	got := svc.ListSkillCommands(sid)
	foundAlpha := false
	for _, c := range got {
		if c.Name == "alpha-skill" {
			foundAlpha = true
			if c.Kind != "skill" || c.Description != "Alpha helper" {
				t.Errorf("alpha-skill VO = %+v, want kind=skill desc=Alpha helper", c)
			}
		}
		if c.Name == "commit" {
			t.Errorf("ListSkillCommands should not shadow built-in /commit")
		}
		if c.Name == "off-skill" {
			t.Errorf("ListSkillCommands should not include disabled skill")
		}
	}
	if !foundAlpha {
		t.Fatalf("alpha-skill missing from ListSkillCommands: %+v", got)
	}

	// Case-insensitive skill command matching with args.
	name, extra, ok := d.matchSkillCommand(sid, "/ALPHA-SKILL check main.go")
	if !ok || name != "alpha-skill" || extra != "check main.go" {
		t.Errorf("matchSkillCommand = (%q, %q, %v), want (alpha-skill, check main.go, true)", name, extra, ok)
	}
	// Empty session ID must never match.
	if _, _, ok := d.matchSkillCommand("", "/alpha-skill"); ok {
		t.Errorf("matchSkillCommand with empty sessionID should return false")
	}
}

func TestParseSkillSubcommand(t *testing.T) {
	tests := []struct {
		in           string
		wantSub      string
		wantExtra    string
		wantActivate bool
	}{
		{"", "list", "", false},
		{"  list  ", "list", "", false},
		{"reload", "reload", "", false},
		{"RELOAD", "reload", "", false},
		{"my-skill", "my-skill", "", true},
		{"my-skill arg1 arg2", "my-skill", "arg1 arg2", true},
	}
	for _, tt := range tests {
		sub, extra, act := parseSkillSubcommand(tt.in)
		if sub != tt.wantSub || extra != tt.wantExtra || act != tt.wantActivate {
			t.Errorf("parseSkillSubcommand(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tt.in, sub, extra, act, tt.wantSub, tt.wantExtra, tt.wantActivate)
		}
	}
}

func TestRunSkillCommandListAndReload(t *testing.T) {
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	writeProjectSkillFixture(t, tree, "beta-skill", "Beta description")

	ag, _, err := agent.NewAIAgentWithConfig(context.Background(), agent.AgentConfig{
		SkipConfigure: true,
		SkillStore:    skill.NewStoreWithDirs([]string{filepath.Join(tree, ".tachi", "skills")}, []string{skill.SourceProject}),
	})
	if err != nil {
		t.Fatalf("NewAIAgentWithConfig: %v", err)
	}

	events := make(chan agent.AgentEvent, 2)
	if err := runSkillCommand(&commandRun{
		desk: newTestApp(),
		run:  &sessionRun{agent: ag},
		args: "list",
		ech:  events,
	}); err != nil {
		t.Fatalf("runSkillCommand(list) = %v", err)
	}
	ev := <-events
	if ev.Type != agent.AgentEventTextDelta || !strings.Contains(ev.TextDelta, "beta-skill") {
		t.Errorf("runSkillCommand(list) emitted %+v, want text containing beta-skill", ev)
	}
}

// A finished desktop /review leaves the report path in the conversation, the way the TUI, ACP
// and channel frontends do: the reminder is persisted in the session store (so it survives a
// restart) and appended to the live history (so the very next turn sees it). Without it, asking
// the model "look at the review report" has no path to follow.
func TestRegisterReviewArtifactLeavesReminderInHistoryAndStore(t *testing.T) {
	dir := t.TempDir()
	sm := newSessionManagerForTest(t, dir)
	id := sm.Current().ID

	reportPath := filepath.Join(dir, "report.md")
	if err := os.WriteFile(reportPath, []byte("# report"), 0o644); err != nil {
		t.Fatalf("write report: %v", err)
	}

	d := newTestApp()
	d.mu.Lock()
	r := d.getRun(id)
	r.sm = sm
	r.history = []llm.Message{{Role: "user", Content: "看看改动"}, {Role: "assistant", Content: "好"}}
	d.mu.Unlock()

	d.registerReviewArtifact(id, 2, cmds.RoundReport{Round: 2, Path: reportPath, Saved: true})

	history := d.runHistory(id)
	if len(history) != 3 {
		t.Fatalf("history = %+v, want the reminder appended as a third message", history)
	}
	last := history[len(history)-1]
	if last.Role != "user" || !strings.Contains(last.Content, reportPath) || !strings.Contains(last.Content, "代码审查（2 轮）") {
		t.Errorf("appended reminder = %+v, want a user message naming the review report", last)
	}

	msgs, err := sm.LoadMessages()
	if err != nil {
		t.Fatalf("load messages: %v", err)
	}
	found := false
	for _, m := range msgs {
		if m.Type == session.MessageTypeReminder && strings.Contains(m.Content, reportPath) {
			found = true
		}
	}
	if !found {
		t.Errorf("persisted messages = %+v, want an artifact reminder carrying the report path", msgs)
	}
}

// A review whose report never landed on disk must not leave a reminder pointing at nothing.
func TestRegisterReviewArtifactSkipsMissingReport(t *testing.T) {
	d := newTestApp()
	d.mu.Lock()
	r := d.getRun("s1")
	r.history = []llm.Message{{Role: "user", Content: "看看改动"}}
	d.mu.Unlock()

	d.registerReviewArtifact("s1", 1, cmds.RoundReport{Round: 1, Path: "/nonexistent/report.md", Saved: false})
	if got := d.runHistory("s1"); len(got) != 1 {
		t.Errorf("history = %+v, want untouched when the report was not saved", got)
	}
}
