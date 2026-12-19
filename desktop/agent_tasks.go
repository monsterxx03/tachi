package main

// Background tasks of one conversation: what is still running right now, and the
// one way to stop a single one of them (or all of them).
//
// The desktop already had a way to stop EVERYTHING (`/stopall`) and no way to
// see anything. A background command and a background sub-agent both outlive the
// turn that started them, so the transcript shows a tool call and then nothing
// — the only hint that work is still in flight is the wake that reports its
// result, which arrives when it is over. `/stopall` also could not reach a
// sub-agent at all until runners exposed a cancel handle.
//
// Two sources feed this view, and both are already the authority on their own
// set: the agent's ProcessManager for commands, and its sub-agent runner for
// background runs (see agent/subagent/executor.go). Nothing here keeps a second
// list — a task that finished between two reads simply is not in the next one.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/agent"
	"github.com/monsterxx03/tachi/agent/tools"
	"github.com/monsterxx03/tachi/session"
)

// tasksChangedEvent is emitted whenever a conversation's set of running
// background tasks changes (process start/exit/stop, sub-agent dispatch/finish).
const tasksChangedEvent = "agent:tasks_changed"

// Kinds a background task can be. The kind is what tells StopBackgroundTask
// which source owns the name, so the two vocabularies never have to be told
// apart by looking at the name itself.
const (
	bgKindProcess  = "process"
	bgKindSubagent = "subagent"
)

// BackgroundTaskVO is one thing this conversation is still running.
type BackgroundTaskVO struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Title     string `json:"title"`
	StartedAt string `json:"startedAt"`
	Uptime    string `json:"uptime,omitempty"`
}

// ListBackgroundTasks answers what session id is running in the background.
// A session that was never opened has no agent and therefore nothing running.
func (s *AgentService) ListBackgroundTasks(id string) []BackgroundTaskVO {
	a, _ := s.desk.agentOf(id)
	if a == nil {
		return []BackgroundTaskVO{}
	}
	return backgroundTasksOf(a)
}

// backgroundTasksOf reads both sources of one agent. The order is oldest first
// (tie-broken by kind then name), so a list that is re-read while the user
// looks at it does not reshuffle.
func backgroundTasksOf(a *agent.AIAgent) []BackgroundTaskVO {
	type entry struct {
		vo      BackgroundTaskVO
		started time.Time
	}
	var items []entry
	if pm := a.Config.ProcessManager; pm != nil {
		for _, p := range pm.List() {
			ts, err := time.Parse(time.RFC3339, p.StartedAt)
			uptime := p.Uptime
			if err == nil {
				uptime = formatUptime(time.Since(ts))
			}
			items = append(items, entry{
				vo: BackgroundTaskVO{
					Kind:      bgKindProcess,
					Name:      p.Name,
					Title:     p.Command,
					StartedAt: p.StartedAt,
					Uptime:    uptime,
				},
				started: ts,
			})
		}
	}
	if lister, ok := a.Config.SubagentRunner.(tools.BackgroundSubagentLister); ok {
		for _, r := range lister.RunningSubagents() {
			items = append(items, entry{
				vo: BackgroundTaskVO{
					Kind:      bgKindSubagent,
					Name:      r.ID,
					Title:     r.Prompt,
					StartedAt: r.StartedAt.Format(time.RFC3339),
					Uptime:    formatUptime(time.Since(r.StartedAt)),
				},
				started: r.StartedAt,
			})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].started.Equal(items[j].started) {
			return items[i].started.Before(items[j].started)
		}
		if items[i].vo.Kind != items[j].vo.Kind {
			return items[i].vo.Kind < items[j].vo.Kind
		}
		return items[i].vo.Name < items[j].vo.Name
	})
	out := make([]BackgroundTaskVO, len(items))
	for i, it := range items {
		out[i] = it.vo
	}
	return out
}

// StopBackgroundTask stops exactly one background task of session id. It
// returns what happened, in words — the same contract as the other actions that
// can refuse (a task that finished a moment ago is not an error to explain
// away, it is the answer).
func (s *AgentService) StopBackgroundTask(id, kind, name string) string {
	a, _ := s.desk.agentOf(id)
	if a == nil {
		return "没有在跑的会话"
	}
	switch kind {
	case bgKindProcess:
		if a.Config.ProcessManager == nil {
			return "没有在跑的后台任务"
		}
		info, err := a.Config.ProcessManager.Stop(name)
		if err != nil {
			return err.Error()
		}
		cmd := ""
		if info != nil {
			cmd = info.Command
		}
		a.PostNotice(manualStopProcessNotice(name, cmd))
		return "已停止 " + name
	case bgKindSubagent:
		lister, ok := a.Config.SubagentRunner.(tools.BackgroundSubagentLister)
		if !ok {
			return "这个会话的子代理不可单独停止"
		}
		if err := lister.StopSubagent(name); err != nil {
			return err.Error()
		}
		return "已停止子任务 " + name
	default:
		return "不认识的类型：" + kind
	}
}

// StopAllBackgroundTasks stops every running background process and sub-agent
// of session id and pauses automatic wake — the panel's counterpart of /stopall.
func (s *AgentService) StopAllBackgroundTasks(id string) string {
	return s.desk.stopAllTasks(id)
}

// bindTaskChange wires one session's background-task sources to the window, so
// the view refreshes when something starts or ends instead of polling. It is
// bound once per agent, right after the agent joins its run: an entry point owns
// this notification, and a later bind replaces an earlier one by design (see
// tools.BackgroundSubagentLister).
//
// The session ID is read from sm.Current() at emit time rather than captured
// statically, so an auto-compaction moving the conversation into a child
// session keeps routing notifications to the session on screen.
func (d *desktopApp) bindTaskChange(a *agent.AIAgent, sm *session.Manager, fallbackID string) {
	if a == nil {
		return
	}
	notify := func() {
		sid := fallbackID
		if sm != nil {
			if cur := sm.Current(); cur != nil && cur.ID != "" {
				sid = cur.ID
			}
		}
		d.emit(tasksChangedEvent, map[string]any{"sessionId": sid})
	}
	if pm := a.Config.ProcessManager; pm != nil {
		pm.BindChange(notify)
	}
	d.bindTerminalUpdates(a, sm, fallbackID)
	if lister, ok := a.Config.SubagentRunner.(tools.BackgroundSubagentLister); ok {
		lister.BindChange(notify)
	}
}

func manualStopProcessNotice(name, command string) string {
	if command != "" {
		return fmt.Sprintf("The user manually stopped background task %q (%s). It is no longer running; do not restart it unless the user asks.", name, command)
	}
	return fmt.Sprintf("The user manually stopped background task %q. It is no longer running; do not restart it unless the user asks.", name)
}

func manualStopProcessesNotice(procs []tools.ManagedProcessInfo) string {
	if len(procs) == 0 {
		return ""
	}
	if len(procs) == 1 {
		return manualStopProcessNotice(procs[0].Name, procs[0].Command)
	}
	parts := make([]string, 0, len(procs))
	for _, p := range procs {
		if p.Command != "" {
			parts = append(parts, fmt.Sprintf("%q (%s)", p.Name, p.Command))
		} else {
			parts = append(parts, fmt.Sprintf("%q", p.Name))
		}
	}
	return fmt.Sprintf("The user manually stopped %d background tasks: %s. They are no longer running; do not restart them unless the user asks.", len(procs), strings.Join(parts, "; "))
}

// formatUptime renders a duration the way the panel shows it: whole seconds
// under a minute, whole minutes under an hour, then hours and minutes.
func formatUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + " 秒"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " 分"
	default:
		return strconv.Itoa(int(d.Hours())) + " 小时 " + strconv.Itoa(int(d.Minutes())%60) + " 分"
	}
}
