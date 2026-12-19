package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/session"
	"github.com/stretchr/testify/require"
)

// fakeSubagentLister implements tools.SubagentRunner and tools.BackgroundSubagentLister
// for testing desktop background task listing, stopping, and change binding.
type fakeSubagentLister struct {
	mu       sync.Mutex
	runs     map[string]tools.RunningSubagentInfo
	stopped  []string
	onChange func()
}

func newFakeSubagentLister(items ...tools.RunningSubagentInfo) *fakeSubagentLister {
	m := make(map[string]tools.RunningSubagentInfo, len(items))
	for _, it := range items {
		m[it.ID] = it
	}
	return &fakeSubagentLister{runs: m}
}

func (f *fakeSubagentLister) RunSubagent(context.Context, tools.SubagentArgs) (string, string, *tools.SubagentResult, error) {
	return "", "", nil, nil
}

func (f *fakeSubagentLister) AvailableToolNames() []string { return nil }
func (f *fakeSubagentLister) MaxOutputChars() int          { return 0 }

func (f *fakeSubagentLister) RunningSubagents() []tools.RunningSubagentInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]tools.RunningSubagentInfo, 0, len(f.runs))
	for _, r := range f.runs {
		out = append(out, r)
	}
	return out
}

func (f *fakeSubagentLister) StopSubagent(id string) error {
	f.mu.Lock()
	if _, ok := f.runs[id]; !ok {
		f.mu.Unlock()
		return fmt.Errorf("no running sub-agent with id %q", id)
	}
	delete(f.runs, id)
	f.stopped = append(f.stopped, id)
	cb := f.onChange
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

func (f *fakeSubagentLister) BindChange(fn func()) {
	f.mu.Lock()
	f.onChange = fn
	f.mu.Unlock()
}

func TestListBackgroundTasksEmptyWithoutAgent(t *testing.T) {
	d := newDesktopApp()
	svc := &AgentService{desk: d}

	got := svc.ListBackgroundTasks("never-opened")
	require.NotNil(t, got, "must return empty slice, not nil")
	require.Empty(t, got)
	require.Equal(t, "没有在跑的会话", svc.StopBackgroundTask("never-opened", bgKindProcess, "p1"))
}

func TestListBackgroundTasksMergesAndSortsOldestFirst(t *testing.T) {
	d := newDesktopApp()
	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)

	// Start a process now, and register one older and one newer sub-agent so the
	// merged list must interleave both sources chronologically rather than
	// grouping by kind or following random map order.
	_, err := pm.Start(context.Background(), "sleeper", "sleep 30")
	require.NoError(t, err)

	now := time.Now()
	lister := newFakeSubagentLister(
		tools.RunningSubagentInfo{ID: "sub-new", Prompt: "newer task", StartedAt: now.Add(10 * time.Second)},
		tools.RunningSubagentInfo{ID: "sub-old", Prompt: "older task", StartedAt: now.Add(-2 * time.Minute)},
	)

	d.mu.Lock()
	r := d.getRun("s1")
	r.agent = &agent.AIAgent{Config: agent.AgentConfig{
		ProcessManager: pm,
		SubagentRunner: lister,
	}}
	d.mu.Unlock()

	svc := &AgentService{desk: d}
	got := svc.ListBackgroundTasks("s1")
	require.Len(t, got, 3)

	require.Equal(t, bgKindSubagent, got[0].Kind)
	require.Equal(t, "sub-old", got[0].Name)
	require.Equal(t, "older task", got[0].Title)
	require.NotEmpty(t, got[0].Uptime)

	require.Equal(t, bgKindProcess, got[1].Kind)
	require.Equal(t, "sleeper", got[1].Name)
	require.Equal(t, "sleep 30", got[1].Title)

	require.Equal(t, bgKindSubagent, got[2].Kind)
	require.Equal(t, "sub-new", got[2].Name)
	require.Equal(t, "newer task", got[2].Title)
}

func TestStopBackgroundTaskHandlesProcessSubagentAndErrors(t *testing.T) {
	d := newDesktopApp()
	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)
	_, err := pm.Start(context.Background(), "worker", "sleep 30")
	require.NoError(t, err)

	lister := newFakeSubagentLister(
		tools.RunningSubagentInfo{ID: "sub-1", Prompt: "analyze", StartedAt: time.Now()},
	)

	d.mu.Lock()
	r := d.getRun("s1")
	r.agent = &agent.AIAgent{Config: agent.AgentConfig{
		ProcessManager: pm,
		SubagentRunner: lister,
	}}
	d.mu.Unlock()

	svc := &AgentService{desk: d}

	require.Equal(t, "已停止 worker", svc.StopBackgroundTask("s1", bgKindProcess, "worker"))
	require.Empty(t, pm.List())
	notes := r.agent.TakeNotices()
	require.Len(t, notes, 1)
	require.Contains(t, notes[0], "manually stopped")
	require.Contains(t, notes[0], "worker")
	require.Contains(t, notes[0], "sleep 30")
	require.Empty(t, r.agent.TakeNotices())

	// Stopping again reports the manager's refusal rather than claiming success,
	// and must not queue another notice.
	require.Contains(t, svc.StopBackgroundTask("s1", bgKindProcess, "worker"), "not found")
	require.Empty(t, r.agent.TakeNotices())

	require.Equal(t, "已停止子任务 sub-1", svc.StopBackgroundTask("s1", bgKindSubagent, "sub-1"))
	require.Empty(t, lister.RunningSubagents())
	require.Contains(t, svc.StopBackgroundTask("s1", bgKindSubagent, "sub-1"), "no running sub-agent")

	require.Equal(t, "不认识的类型：weird", svc.StopBackgroundTask("s1", "weird", "x"))
}

func TestStopAllTasksStopsBothProcessesAndSubagentsAndPausesWake(t *testing.T) {
	d, store := cronTestApp(t)
	s := addSession(t, store, &session.Session{ID: "s1", Title: "conversation"})
	sm := session.NewManagerWithStore(store, nil)
	_, err := sm.Load(s.ID)
	require.NoError(t, err)

	pm := tools.NewProcessManager()
	t.Cleanup(pm.KillAll)
	_, err = pm.Start(context.Background(), "p1", "sleep 30")
	require.NoError(t, err)

	lister := newFakeSubagentLister(
		tools.RunningSubagentInfo{ID: "sub-a", Prompt: "first", StartedAt: time.Now()},
		tools.RunningSubagentInfo{ID: "sub-b", Prompt: "second", StartedAt: time.Now()},
	)

	d.mu.Lock()
	r := d.getRun(s.ID)
	r.sm = sm
	r.agent = &agent.AIAgent{Config: agent.AgentConfig{
		ProcessManager: pm,
		SubagentRunner: lister,
	}}
	d.mu.Unlock()

	q := d.taskQueueFor(s.ID)
	require.False(t, q.Paused())

	svc := &AgentService{desk: d}
	res := svc.StopAllBackgroundTasks(s.ID)
	require.Equal(t, "已停止 3 个后台任务", res)
	require.Empty(t, pm.List())
	require.Empty(t, lister.RunningSubagents())
	require.True(t, q.Paused(), "stopAll must hold automatic waking until the user speaks again")
	notes := r.agent.TakeNotices()
	require.Len(t, notes, 1)
	require.Contains(t, notes[0], "manually stopped")
	require.Contains(t, notes[0], "p1")

	// Calling again when nothing is left reports cleanly and posts no notice.
	require.Equal(t, "没有在跑的后台任务", svc.StopAllBackgroundTasks(s.ID))
	require.Empty(t, r.agent.TakeNotices())
}

func TestFormatUptime(t *testing.T) {
	require.Equal(t, "0 秒", formatUptime(-5*time.Second))
	require.Equal(t, "42 秒", formatUptime(42*time.Second))
	require.Equal(t, "3 分", formatUptime(3*time.Minute+15*time.Second))
	require.Equal(t, "2 小时 5 分", formatUptime(2*time.Hour+5*time.Minute+9*time.Second))
}
