package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent/memory"
	"github.com/monsterxx03/tachi/agent/skill"
	"github.com/monsterxx03/tachi/agent/systemreminder"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/agent/wdctx"
	"github.com/monsterxx03/tachi/computer"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/llm"
)

var computerTestWindow = computer.Window{
	ID: 215267, PID: 21871, App: "Notes", Bundle: "com.apple.Notes", Title: "My Note",
	OnScreen: true, Width: 1200, Height: 800,
}

func computerGateAgent(t *testing.T) *AIAgent {
	t.Helper()
	a := newTestAgent(t, &mockStreamProvider{name: "mock"})
	a.Config.FullConfig = config.DefaultConfig()
	a.SetPermissionMode(PermissionModeExternal)
	return a
}

func computerSnapshotCall(args string) llm.ToolCall {
	return llm.ToolCall{ID: "c1", Function: llm.ToolCallFunction{
		Name: tools.ToolNameComputerSnapshot, Arguments: args}}
}

func TestComputerGateRedLineBlocks(t *testing.T) {
	a := computerGateAgent(t)
	win := computer.Window{ID: 5, PID: 9, App: "1Password", Bundle: "com.1password.1password", Title: "Vault"}
	tr, handled, err := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":5}`), win)
	if err != nil {
		t.Fatalf("gate error: %v", err)
	}
	if !handled || tr.Status != tools.ToolResultError {
		t.Fatalf("red-line app must be refused: handled=%v status=%v", handled, tr.Status)
	}
	if !strings.Contains(tr.Err.Error(), "red-line") {
		t.Errorf("refusal should name the red line: %v", tr.Err)
	}
}

func TestComputerGateRedLineFollowsConfigList(t *testing.T) {
	a := computerGateAgent(t)
	a.SetAllowAllAsksForSession(true) // 「无需审批」不能放行红线
	a.Config.FullConfig.Computer.DenyApps = []string{"com.apple.Notes"}
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); !handled {
		t.Error("a user-written deny list must block Notes")
	}
	a.Config.FullConfig.Computer.DenyApps = []string{"com.example.other"}
	a.AllowComputerAppForSession("com.apple.Notes") // 红线之外走按软件批准
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); handled {
		t.Error("Notes is not on the configured list any more")
	}
}

func TestComputerGateAllowAllDoesNotBypass(t *testing.T) {
	a := computerGateAgent(t)
	// 「无需审批」也走不到放行：那个开关连 SkipApproval=true 的定时任务会话也会打开，
	// 电脑操作只认「本会话允许过这个软件」和问人。
	a.SetAllowAllAsksForSession(true)
	calls := 0
	a.SetComputerApprover(func(context.Context, string, string, string, string) (ComputerApproval, error) {
		calls++
		return ComputerDeny, nil
	})
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); !handled {
		t.Error("无需审批 must not let an app through without per-app approval")
	}
	if calls != 1 {
		t.Errorf("approver called %d times, want 1", calls)
	}
}

func TestComputerGateAsksOncePerApp(t *testing.T) {
	a := computerGateAgent(t)
	calls := 0
	a.SetComputerApprover(func(_ context.Context, _, _, app, preview string) (ComputerApproval, error) {
		calls++
		if app != "com.apple.Notes" {
			t.Errorf("approver got app %q, want the bundle id", app)
		}
		if !strings.Contains(preview, "Notes") {
			t.Errorf("preview should name the app: %q", preview)
		}
		if calls == 1 {
			return ComputerAllowOnce, nil
		}
		return ComputerAllowSession, nil
	})
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); handled {
		t.Fatal("AllowOnce must let this call through")
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	// 「允许一次」只放这一次：下一次仍然要问。
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); handled {
		t.Fatal("second call (AllowSession) must pass")
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	// 「本会话都允许这个软件」之后不再问。
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); handled {
		t.Fatal("remembered app must pass")
	}
	if calls != 2 {
		t.Errorf("approver called again after AllowSession: calls=%d", calls)
	}
}

func TestComputerGateDenyRefuses(t *testing.T) {
	a := computerGateAgent(t)
	a.SetComputerApprover(func(context.Context, string, string, string, string) (ComputerApproval, error) {
		return ComputerDeny, nil
	})
	tr, handled, err := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow)
	if err != nil {
		t.Fatalf("gate error: %v", err)
	}
	if !handled || tr.Status != tools.ToolResultError {
		t.Fatal("a denied call must be refused")
	}
	if !strings.Contains(tr.Err.Error(), "denied") {
		t.Errorf("refusal should say the user denied it: %v", tr.Err)
	}
}

func TestComputerGateNoApproverRefuses(t *testing.T) {
	a := computerGateAgent(t)
	tr, handled, err := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow)
	if err != nil {
		t.Fatalf("gate error: %v", err)
	}
	if !handled || tr.Status != tools.ToolResultError {
		t.Fatal("nobody to ask must refuse, not run")
	}
}

func TestComputerGateSkipModeRefuses(t *testing.T) {
	a := computerGateAgent(t)
	a.SetPermissionMode(PermissionModeSkip)
	a.SetComputerApprover(func(context.Context, string, string, string, string) (ComputerApproval, error) {
		t.Error("the approver must not be reached outside PermissionModeExternal")
		return ComputerAllowOnce, nil
	})
	if _, handled, _ := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":1}`), computerTestWindow); !handled {
		t.Error("an unattended mode must refuse rather than allow")
	}
}

func TestComputerGateIgnoresListWindows(t *testing.T) {
	a := computerGateAgent(t)
	a.SetComputerApprover(func(context.Context, string, string, string, string) (ComputerApproval, error) {
		t.Error("listing windows must not ask")
		return ComputerDeny, nil
	})
	tc := llm.ToolCall{ID: "c1", Function: llm.ToolCallFunction{
		Name: tools.ToolNameComputerListWindows, Arguments: `{}`}}
	if _, handled, err := a.checkComputerPermission(t.Context(), tc, make(chan AgentEvent, 4)); err != nil || handled {
		t.Errorf("list windows must pass ungated: handled=%v err=%v", handled, err)
	}
}

func TestComputerGateSkipsUnregisteredTool(t *testing.T) {
	a := computerGateAgent(t)
	a.SetComputerApprover(func(context.Context, string, string, string, string) (ComputerApproval, error) {
		t.Error("a call to an unregistered tool must not ask")
		return ComputerDeny, nil
	})
	if _, handled, err := a.checkComputerPermission(t.Context(), computerSnapshotCall(`{"window_id":1}`), make(chan AgentEvent, 4)); err != nil || handled {
		t.Errorf("unregistered tool must fall through: handled=%v err=%v", handled, err)
	}
}

func TestComputerGateBadArgsFallThrough(t *testing.T) {
	a := computerGateAgent(t)
	tc := computerSnapshotCall(`{`)
	if _, handled, err := a.checkComputerPermission(t.Context(), tc, make(chan AgentEvent, 4)); err != nil || handled {
		t.Errorf("bad args must fall through to the tool: handled=%v err=%v", handled, err)
	}
}

func TestClearSessionDropsComputerApprovals(t *testing.T) {
	a := computerGateAgent(t)
	a.AllowComputerAppForSession("com.apple.Notes")
	if !a.PermState.computerAppAllowed("com.apple.Notes") {
		t.Fatal("approval was not recorded")
	}
	a.ClearSession()
	if a.PermState.computerAppAllowed("com.apple.Notes") {
		t.Error("a new conversation must ask again")
	}
}

func TestComputerModeToolViewKeepsBashHidesBrowser(t *testing.T) {
	a := computerGateAgent(t)
	a.Frontend.BrowserToolsEnabled = true
	a.Config.FullConfig.Browser.Enabled = true
	a.RegisterTools()

	// 常规模式下不注册电脑操作工具，浏览器与命令行正常可见。
	if a.resolve(t.Context()).visible(tools.ToolNameComputerAct) {
		t.Fatal("normal mode must not expose computer-use tools")
	}
	if !a.resolve(t.Context()).visible(tools.ToolNameBrowserOpen) || !a.resolve(t.Context()).visible(tools.ToolNameBash) {
		t.Fatal("normal mode should keep browser and bash tools")
	}

	// 电脑模式的 run view：电脑操作 + Bash + Read/Write/AskUser/NotifyUser，屏蔽浏览器与写代码工具。
	view := buildToolView(applyRunOptions([]RunOption{
		WithToolSet(tools.ToolNameRead, tools.ToolNameWrite, tools.ToolNameBash, tools.ToolNameAskUser, tools.ToolNameNotifyUser),
		WithExtraTools(
			tools.ComputerListWindowsTool{},
			tools.ComputerSnapshotTool{},
			tools.ComputerActTool{},
			tools.ComputerHandoffTool{},
			tools.ComputerLaunchAppTool{},
			tools.NewSendFileTool(),
		),
	}))
	ctx := withToolView(t.Context(), view)
	r := a.resolve(ctx)
	for _, want := range []string{
		tools.ToolNameComputerListWindows,
		tools.ToolNameComputerSnapshot,
		tools.ToolNameComputerAct,
		tools.ToolNameComputerHandoff,
		tools.ToolNameComputerLaunchApp,
		tools.ToolNameBash,
		tools.ToolNameRead,
		tools.ToolNameWrite,
		tools.ToolNameAskUser,
		tools.ToolNameSendFile,
	} {
		if !r.visible(want) {
			t.Errorf("computer mode should expose %s", want)
		}
	}
	for _, hide := range []string{
		tools.ToolNameBrowserOpen,
		tools.ToolNameBrowserSnapshot,
		tools.ToolNameBrowserAct,
		tools.ToolNameWebFetch,
		tools.ToolNameEdit,
		tools.ToolNameGlob,
		tools.ToolNameGrep,
	} {
		if r.visible(hide) {
			t.Errorf("computer mode must hide %s", hide)
		}
	}
	if view.admitsMCP() {
		t.Error("computer mode must not admit MCP tools")
	}
}

type stubReminderMemory struct{}

func (stubReminderMemory) ProfileAndCatalog(context.Context) (*memory.ProfileAndCatalog, error) {
	return &memory.ProfileAndCatalog{GlobalProfile: []string{"remembered coding rule"}, Fingerprint: "cm-fp"}, nil
}

func (stubReminderMemory) AutoMatch(context.Context, string, map[string]struct{}, int) ([]memory.Entry, error) {
	return []memory.Entry{{ID: "#g1", Domain: memory.DomainGlobal, Title: "Rule", Content: "remembered coding rule", Timestamp: time.Now().Unix()}}, nil
}

func (stubReminderMemory) GetByIDs(context.Context, []string) ([]memory.Entry, error) {
	return nil, nil
}
func (stubReminderMemory) SearchArchive(context.Context, string, int) ([]memory.Entry, error) {
	return nil, nil
}
func (stubReminderMemory) SearchSessions(context.Context, string, int, int) ([]memory.SessionHit, error) {
	return nil, nil
}
func (stubReminderMemory) Mutate(context.Context, memory.MutateRequest) (*memory.MutateResult, error) {
	return &memory.MutateResult{}, nil
}
func (stubReminderMemory) RecordHits(context.Context, []string) error { return nil }

type stubReminderTerminals struct{}

func (stubReminderTerminals) ListUserTerminals(string) []tools.UserTerminalInfo {
	return []tools.UserTerminalInfo{{Name: "dev-shell", Dir: "/tmp", Running: true}}
}

func (stubReminderTerminals) ReadUserTerminal(string, string) (*tools.UserTerminalSnapshot, error) {
	return &tools.UserTerminalSnapshot{}, nil
}

type stubRunningTasks struct{}

func (stubRunningTasks) RunningTasks(string) []systemreminder.RunningTask {
	return []systemreminder.RunningTask{{Name: "bg-1", Command: "sleep 60"}}
}

func TestComputerModeSuppressesIncompatibleRemindersAndDefersFirstMessage(t *testing.T) {
	work := t.TempDir()
	// 1. .tachi.md
	if err := os.WriteFile(filepath.Join(work, ".tachi.md"), []byte("# Repo Rules\nAlways test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2. Active plan file belonging to session "sess-cm"
	planDir := filepath.Join(work, ".tachi", "plans")
	if err := os.MkdirAll(planDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planJSON := `{"title":"Refactor foo","plan_id":"p-1","steps":[{"status":"pending"}]}`
	if err := os.WriteFile(filepath.Join(planDir, "foo-sess-cm.json"), []byte(planJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3. Project skill
	skillDir := filepath.Join(work, ".tachi", "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: demo-skill\ndescription: demo skill desc\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	// 4. Git repo (best-effort if git is installed)
	hasGit := false
	if _, err := exec.LookPath("git"); err == nil {
		runGit := func(args ...string) bool {
			cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
			return cmd.Run() == nil
		}
		if runGit("init", "--quiet", "-b", "main", ".") &&
			runGit("-c", "user.email=test@example.invalid", "-c", "user.name=test", "commit", "--quiet", "--allow-empty", "-m", "init") {
			hasGit = true
		}
	}

	a := computerGateAgent(t)
	a.Frontend.PlanToolEnabled = true
	a.Config.SkillStore = skill.NewStore(work)
	a.Config.UserTerminals = stubReminderTerminals{}
	a.Config.Memory = &MemoryState{Backend: stubReminderMemory{}}
	a.initSkills()
	a.buildReminderCollectorFrom(SystemReminderConfig{
		Pprof: &config.PprofConfig{Enabled: true, Port: 6061},
	})
	// Inject a running background task provider so RunningTasksReminder has something to report.
	a.runningTasksReminder.Provider = stubRunningTasks{}

	computerView := buildToolView(applyRunOptions([]RunOption{
		WithToolSet(tools.ToolNameRead, tools.ToolNameWrite, tools.ToolNameAskUser, tools.ToolNameNotifyUser),
		WithExtraTools(tools.ComputerActTool{}),
	}))
	baseCtx := wdctx.WithDir(t.Context(), work)
	cmCtx := withToolView(baseCtx, computerView)

	// Turn 1 starts in Computer Mode (IsFirstMessage = true): every incompatible or
	// coding/project reminder must stay silent, and memory recall must be skipped.
	rctx1 := a.buildReminderContext(cmCtx, true, false)
	rctx1.SessionID = "sess-cm"
	rctx1.LogicalConversation = "sess-cm"
	rctx1.CurrentPrompt = "点一下左边那个按钮"
	cmBlock := a.collectReminders(cmCtx, rctx1)
	for _, forbidden := range []string{
		"demo-skill",
		"SavePlan",
		"ReadTerminal",
		"Bash(wait_name",
		"Pprof debug server",
		"Repo Rules",
		"Git branch:",
		"remembered coding rule",
	} {
		if strings.Contains(cmBlock, forbidden) {
			t.Errorf("computer mode leaked forbidden reminder %q in:\n%s", forbidden, cmBlock)
		}
	}

	// Turn 2 exits Computer Mode (IsFirstMessage = false, unrestricted ctx):
	// deferred first-message reminders (.tachi.md, git) and unconsumed catalog/state
	// reminders (Skill, Plan, UserTerminals, RunningTasks, Memory) must all appear.
	rctx2 := a.buildReminderContext(baseCtx, false, false)
	rctx2.SessionID = "sess-cm"
	rctx2.LogicalConversation = "sess-cm"
	rctx2.CurrentPrompt = "继续帮我看代码重构"
	normalBlock := a.collectReminders(baseCtx, rctx2)
	wantList := []string{
		"demo-skill",
		"SavePlan",
		"ReadTerminal",
		"Bash(wait_name",
		"Pprof debug server",
		"Repo Rules",
		"User profile",
		"remembered coding rule",
	}
	if hasGit {
		wantList = append(wantList, "Git branch: main")
	}
	for _, want := range wantList {
		if !strings.Contains(normalBlock, want) {
			t.Errorf("normal mode after exiting computer mode missing %q in:\n%s", want, normalBlock)
		}
	}

	// Turn 3 stays in normal mode: one-shot / deferred-first reminders must not repeat.
	rctx3 := a.buildReminderContext(baseCtx, false, false)
	rctx3.SessionID = "sess-cm"
	rctx3.LogicalConversation = "sess-cm"
	rctx3.CurrentPrompt = "再检查一下"
	repeatBlock := a.collectReminders(baseCtx, rctx3)
	for _, once := range []string{"demo-skill", "Pprof debug server", "Repo Rules", "Git branch:"} {
		if strings.Contains(repeatBlock, once) {
			t.Errorf("one-shot reminder %q repeated on turn 3:\n%s", once, repeatBlock)
		}
	}

	// Restricted non-computer run without Grep: memory recall still runs, but omits the Grep hint.
	noGrepCtx := withToolView(baseCtx, buildToolView(applyRunOptions([]RunOption{
		WithToolSet(tools.ToolNameRead),
	})))
	rctx4 := a.buildReminderContext(noGrepCtx, false, false)
	rctx4.SessionID = "sess-cm"
	rctx4.CurrentPrompt = "回顾下之前约定"
	noGrepBlock := a.collectReminders(noGrepCtx, rctx4)
	if !strings.Contains(noGrepBlock, "remembered coding rule") {
		t.Errorf("non-computer restricted run should still recall memory:\n%s", noGrepBlock)
	}
	if strings.Contains(noGrepBlock, "using the Grep tool") {
		t.Errorf("restricted run without Grep must not advertise Grep:\n%s", noGrepBlock)
	}
}

// TestComputerGateVoiceHoldDeliversCorrection：常驻语音监听一开口按下的暂停（PauseForVoice）不是
// 「用户按的暂停」——那条工具调用要在 gate 这门上等它说完；说完是指令就把那句话作为「用户打断」
// 交回给模型，而不是像用户按的暂停那样被一句「paused by the user」拒绝掉（那样纠正就丢了）。
func TestComputerGateVoiceHoldDeliversCorrection(t *testing.T) {
	a := computerGateAgent(t)
	a.AllowComputerAppForSession(computerTestWindow.Bundle)
	if !computer.BeginOperation(computerTestWindow, false) {
		t.Fatal("BeginOperation failed")
	}
	defer computer.EndOperation()
	if !computer.PauseForVoice() {
		t.Fatal("PauseForVoice should hold an active operation")
	}

	type gateResult struct {
		tr      tools.ToolResult
		handled bool
		err     error
	}
	done := make(chan gateResult, 1)
	go func() {
		tr, handled, err := a.gateComputerWindow(context.Background(), computerSnapshotCall(`{"window_id":215267}`), computerTestWindow)
		done <- gateResult{tr, handled, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("gate should wait while the voice hold is active, returned: %+v", r)
	case <-time.After(60 * time.Millisecond):
	}
	computer.Correct("点左边那个")
	select {
	case r := <-done:
		if r.err != nil || !r.handled {
			t.Fatalf("after correction: handled=%v err=%v", r.handled, r.err)
		}
		if r.tr.Status != tools.ToolResultSuccess || !strings.Contains(r.tr.Output, "点左边那个") {
			t.Fatalf("correction not delivered: status=%v output=%q", r.tr.Status, r.tr.Output)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gate still blocked after the correction")
	}
}

// TestComputerGateVoiceHoldReleaseProceeds：说完是杂音（ResumeVoicePause）就放行这次调用——
// 不是拒绝，也不消耗它。
func TestComputerGateVoiceHoldReleaseProceeds(t *testing.T) {
	a := computerGateAgent(t)
	a.AllowComputerAppForSession(computerTestWindow.Bundle)
	if !computer.BeginOperation(computerTestWindow, false) {
		t.Fatal("BeginOperation failed")
	}
	defer computer.EndOperation()
	if !computer.PauseForVoice() {
		t.Fatal("PauseForVoice should hold an active operation")
	}
	done := make(chan struct {
		handled bool
		err     error
	}, 1)
	go func() {
		_, handled, err := a.gateComputerWindow(context.Background(), computerSnapshotCall(`{"window_id":215267}`), computerTestWindow)
		done <- struct {
			handled bool
			err     error
		}{handled, err}
	}()
	time.Sleep(60 * time.Millisecond)
	computer.ResumeVoicePause()
	select {
	case r := <-done:
		if r.err != nil || r.handled {
			t.Fatalf("after the hold released: handled=%v err=%v, want pass-through (false, nil)", r.handled, r.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("gate still blocked after ResumeVoicePause")
	}
}

// TestComputerGateConsumesPendingCorrection：纠正落下时没有人在等（模型正在流式输出），
// 下一条电脑工具调用（比如 ComputerSnapshot，它自己不走 WaitWhilePaused）要把它拿走，
// 而不是照常执行。
func TestComputerGateConsumesPendingCorrection(t *testing.T) {
	a := computerGateAgent(t)
	a.AllowComputerAppForSession(computerTestWindow.Bundle)
	if !computer.BeginOperation(computerTestWindow, false) {
		t.Fatal("BeginOperation failed")
	}
	defer computer.EndOperation()
	computer.Correct("打开那个标签页")
	tr, handled, err := a.gateComputerWindow(t.Context(), computerSnapshotCall(`{"window_id":215267}`), computerTestWindow)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if tr.Status != tools.ToolResultSuccess || !strings.Contains(tr.Output, "打开那个标签页") {
		t.Fatalf("pending correction not delivered: status=%v output=%q", tr.Status, tr.Output)
	}
}
