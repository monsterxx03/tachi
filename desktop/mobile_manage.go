package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/monsterxx03/tachi/cron"
	"github.com/monsterxx03/tachi/session"
)

// 手机改会话列表的那一半：置顶、新建、列出项目。
//
// 这里每一条都遵守协议的不变量 7 —— **手机不改变桌面正在显示的会话**：新建只写记录，不碰
// activeID、不建 agent、不发状态事件。手机建好的对话由 `sessions_changed` 让两块屏各自重读
// 列表；手机点开它时，第一条消息才走 loadSessionForRemote 把 agent 建起来。

// mobileSetPinned pins or unpins a conversation from the phone. It goes through the SAME
// SetSessionPinned the sidebar uses, so the two screens can never disagree about where a row
// sits, and the event it broadcasts brings every other screen in step.
func (d *desktopApp) mobileSetPinned(id string, pinned bool) (int, string) {
	if d.sessionRecord(id) == nil {
		return http.StatusNotFound, "no_session"
	}
	if res := (&AgentService{desk: d}).SetSessionPinned(id, pinned); res != "ok" {
		return http.StatusInternalServerError, "pin_failed"
	}
	return 0, ""
}

// mobileCreateSession creates a conversation from the phone.
//
// projectID names a project (its roots become the session's snapshot, exactly as the window's
// NewSession binds it). Without one, workingDir is the workspace — the phone has no file
// picker, so "~" and "~/x" are expanded on THIS machine, and an empty value means
// ~/workspace. The directory is created when missing: the phone cannot browse for another one,
// and "没有这个目录" is not something the reader could act on.
//
// It deliberately does not build an agent. Building one costs provider setup, tool registration
// and an MCP root resolution, all for a conversation nobody has said anything in yet — and it
// would run against whatever the window is doing. The first send prepares it.
func (d *desktopApp) mobileCreateSession(projectID, workingDir string) (mobileSessionSummary, int, string) {
	if d.sm == nil {
		return mobileSessionSummary{}, http.StatusInternalServerError, "no_session_manager"
	}
	pname := ""
	if cfg := d.config(); cfg != nil {
		pname = cfg.DefaultProviderName()
	}
	wd := ""
	// proj is the project whose roots get COPIED into the new session (creation only — see
	// copyProjectRoots); nil means an ordinary session at workingDir.
	var proj *project
	if strings.TrimSpace(projectID) != "" {
		p, primary, ok := d.projects.drives(projectID)
		if !ok {
			// The picker offered it a moment ago; a project that vanished (or whose directory
			// went away) is a real refusal, not something to silently turn into a loose session.
			return mobileSessionSummary{}, http.StatusConflict, "no_project"
		}
		wd = primary
		proj = &p
	} else {
		raw := strings.TrimSpace(workingDir)
		if raw == "" {
			raw = "~/workspace"
		}
		abs, err := expandRootPath(raw)
		if err != nil {
			return mobileSessionSummary{}, http.StatusBadRequest, "bad_working_dir"
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return mobileSessionSummary{}, http.StatusConflict, "bad_working_dir"
		}
		wd = abs
	}

	sm := d.newSessionManager()
	if sm == nil {
		return mobileSessionSummary{}, http.StatusInternalServerError, "no_session_manager"
	}
	sess, err := sm.New(pname, wd)
	if err != nil {
		return mobileSessionSummary{}, http.StatusInternalServerError, "create_failed"
	}
	if proj != nil {
		copyProjectRoots(sess, *proj, wd)
		if err := sm.UpdateMeta(sess); err != nil {
			// The session exists; its binding did not stick. Report it rather than hand back a
			// row that claims a project it is not bound to.
			return mobileSessionSummary{}, http.StatusInternalServerError, "create_failed"
		}
	}
	d.emitSessionsChanged(sess.ID)
	return d.mobileSummary(sess, d.busySessions()), 0, ""
}

// mobileProject is the phone's project picker row. The primary directory rides along so the
// caller can show what the session will actually run in.
type mobileProject struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Primary    string   `json:"primary"`
	Additional []string `json:"additional,omitempty"`
	Runnable   bool     `json:"runnable"`
}

// mobileProjects lists the projects a new conversation can be created in. A project whose
// primary directory is gone is still listed (it is the user's own entry) but marked unrunnable,
// which is what the picker needs to disable it instead of letting the tap fail.
func (d *desktopApp) mobileProjects() []mobileProject {
	all := d.projects.list()
	out := make([]mobileProject, 0, len(all))
	for _, p := range all {
		_, primary, ok := d.projects.drives(p.ID)
		if primary == "" {
			primary = p.WorkingDir
		}
		out = append(out, mobileProject{
			ID:         p.ID,
			Name:       p.Name,
			Primary:    primary,
			Additional: p.AdditionalDirs,
			Runnable:   ok,
		})
	}
	return out
}

// mobileCreateProject creates a project from the phone.
//
// Like mobileCreateSession, "~" is expanded on THIS machine and a missing primary directory is
// created after verifying it is not a wide root (like "/" or "$HOME"), because the phone has no
// folder picker. Additional directories, when supplied, must already exist.
func (d *desktopApp) mobileCreateProject(name, primary string, additional []string) (mobileProject, int, string, string) {
	rawPrimary := strings.TrimSpace(primary)
	if rawPrimary == "" {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", "请填写主目录"
	}
	absPrimary, err := expandRootPath(rawPrimary)
	if err != nil {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", err.Error()
	}
	if reason := wideRootReason(absPrimary); reason != "" {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", reason
	}
	trimmedName := strings.TrimSpace(name)
	if trimmedName != "" && d.projects.nameTaken(trimmedName, "") {
		return mobileProject{}, http.StatusConflict, "project_name_taken", fmt.Sprintf("已存在同名项目「%s」", trimmedName)
	}
	var cleanExtra []string
	for _, dir := range additional {
		if s := strings.TrimSpace(dir); s != "" {
			cleanExtra = append(cleanExtra, s)
		}
	}
	if len(cleanExtra) > 0 {
		if _, err := validateRootPaths(cleanExtra); err != nil {
			return mobileProject{}, http.StatusBadRequest, "bad_project_dir", err.Error()
		}
	}
	if info, err := os.Stat(absPrimary); err != nil {
		if !os.IsNotExist(err) {
			return mobileProject{}, http.StatusConflict, "bad_project_dir", fmt.Sprintf("无法访问目录：%v", err)
		}
		if mkErr := os.MkdirAll(absPrimary, 0o755); mkErr != nil {
			return mobileProject{}, http.StatusConflict, "bad_project_dir", fmt.Sprintf("创建目录失败：%v", mkErr)
		}
	} else if !info.IsDir() {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", fmt.Sprintf("%s 不是目录", absPrimary)
	}

	absPrimary, absAdditional, err := usableProjectRoots(absPrimary, cleanExtra)
	if err != nil {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", err.Error()
	}
	if trimmedName == "" {
		trimmedName = d.projects.projectNameFor(absPrimary)
	}
	now := time.Now()
	p := project{
		ID:             session.GenerateID(),
		Name:           trimmedName,
		WorkingDir:     absPrimary,
		AdditionalDirs: absAdditional,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := d.projects.upsert(p); err != nil {
		return mobileProject{}, http.StatusInternalServerError, "project_create_failed", fmt.Sprintf("保存项目失败：%v", err)
	}
	d.notifyMCPRootsChanged()
	d.emitWorkspaceChanged(p.ID, "")
	return mobileProject{ID: p.ID, Name: p.Name, Primary: absPrimary, Additional: absAdditional, Runnable: true}, 0, "", ""
}

// mobileUpdateProject edits a project's name and roots from the phone. Existing sessions keep
// their own workspace snapshots (design invariant); only the project's label and future sessions'
// starting roots change.
func (d *desktopApp) mobileUpdateProject(id, name, primary string, additional []string) (mobileProject, int, string, string) {
	p, ok := d.projects.get(strings.TrimSpace(id))
	if !ok {
		return mobileProject{}, http.StatusNotFound, "no_project", "项目不存在"
	}
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return mobileProject{}, http.StatusBadRequest, "bad_request", "项目名不能为空"
	}
	if d.projects.nameTaken(trimmedName, p.ID) {
		return mobileProject{}, http.StatusConflict, "project_name_taken", fmt.Sprintf("已存在同名项目「%s」", trimmedName)
	}
	rawPrimary := strings.TrimSpace(primary)
	if rawPrimary == "" {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", "请填写主目录"
	}
	absPrimary, err := expandRootPath(rawPrimary)
	if err != nil {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", err.Error()
	}
	if reason := wideRootReason(absPrimary); reason != "" {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", reason
	}
	var cleanExtra []string
	for _, dir := range additional {
		if s := strings.TrimSpace(dir); s != "" {
			cleanExtra = append(cleanExtra, s)
		}
	}
	if len(cleanExtra) > 0 {
		if _, err := validateRootPaths(cleanExtra); err != nil {
			return mobileProject{}, http.StatusBadRequest, "bad_project_dir", err.Error()
		}
	}
	if info, err := os.Stat(absPrimary); err != nil {
		if !os.IsNotExist(err) {
			return mobileProject{}, http.StatusConflict, "bad_project_dir", fmt.Sprintf("无法访问目录：%v", err)
		}
		if mkErr := os.MkdirAll(absPrimary, 0o755); mkErr != nil {
			return mobileProject{}, http.StatusConflict, "bad_project_dir", fmt.Sprintf("创建目录失败：%v", mkErr)
		}
	} else if !info.IsDir() {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", fmt.Sprintf("%s 不是目录", absPrimary)
	}

	absPrimary, absAdditional, err := usableProjectRoots(absPrimary, cleanExtra)
	if err != nil {
		return mobileProject{}, http.StatusBadRequest, "bad_project_dir", err.Error()
	}
	renamed := p.Name != trimmedName
	p.Name = trimmedName
	p.WorkingDir = absPrimary
	p.AdditionalDirs = absAdditional
	p.UpdatedAt = time.Now()
	if err := d.projects.upsert(p); err != nil {
		return mobileProject{}, http.StatusInternalServerError, "project_update_failed", fmt.Sprintf("保存项目失败：%v", err)
	}
	d.notifyMCPRootsChanged()
	d.emitWorkspaceChanged(p.ID, "")
	if renamed {
		d.emitSessionsChanged("")
	}
	return mobileProject{ID: p.ID, Name: p.Name, Primary: absPrimary, Additional: absAdditional, Runnable: true}, 0, "", ""
}

// mobileDeleteProject deletes a project from the phone and detaches its member sessions (same
// rules as desktop DeleteProject: refused while any member is running a turn).
func (d *desktopApp) mobileDeleteProject(id string) (int, string, string) {
	id = strings.TrimSpace(id)
	if _, ok := d.projects.get(id); !ok {
		return http.StatusNotFound, "no_project", "项目不存在"
	}
	members := d.memberSessions(id)
	if reason := d.detachMembers(members); reason != "" {
		if reason == refuseDeleteProjectRunning {
			return http.StatusConflict, "project_running", reason
		}
		return http.StatusInternalServerError, "project_delete_failed", reason
	}
	if err := d.projects.remove(id); err != nil {
		return http.StatusInternalServerError, "project_delete_failed", fmt.Sprintf("删除项目失败：%v", err)
	}
	d.notifyMCPRootsChanged()
	d.emitWorkspaceChanged(id, "")
	if len(members) > 0 {
		d.emitSessionsChanged("")
	}
	return 0, "", ""
}

// mobileSessionByID resolves one session record for the phone or answers no_session. Shared by
// the writers above and by the panels, so the refusal is spelled once.
func (d *desktopApp) mobileSessionByID(id string) (*session.Session, int, string) {
	if strings.TrimSpace(id) == "" {
		return nil, http.StatusNotFound, "no_session"
	}
	ss := d.sessionRecord(id)
	if ss == nil {
		return nil, http.StatusNotFound, "no_session"
	}
	return ss, 0, ""
}

// ---------------------------------------------------------------------------
// 会话面板：MCP / 可委派的 agent / 定时任务
// ---------------------------------------------------------------------------

// mobileMCPPanel is one MCP server as the phone lists it: the counts, not the tool contracts.
// A phone screen cannot use a JSON schema; what it can answer is "是否连上、载入了几个工具".
type mobileMCPPanel struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Connected bool   `json:"connected"`
	NeedsAuth bool   `json:"needsAuth"`
	Loaded    int    `json:"loaded"`
	Tools     int    `json:"tools"`
}

// mobileAgentPanel is the peer board, minus the parts only the window can act on (authorizing an
// MCP server, opening a card, inserting a reference).
type mobileAgentPanel struct {
	Peers      []mobileAgentRow `json:"peers"`
	CheckedAt  string           `json:"checkedAt"`
	AnyChecked bool             `json:"anyChecked"`
}

type mobileAgentRow struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// ID is the node's pinned identity — the one thing a peer cannot claim, and the only thing a
	// `#a:` reference resolves by (agentref.ResolveID). Empty when this machine has never called
	// that node outbound, and a row without an identity is a row the phone must not offer as a
	// reference: a bare `#a:` looks like one and expands to nothing.
	ID     string   `json:"id"`
	URL    string   `json:"url"`
	Note   string   `json:"note"`
	Reach  string   `json:"reach"`
	Skills []string `json:"skills"`
	Err    string   `json:"err"`
}

// mobileCronRow is one scheduled job as the phone lists it.
type mobileCronRow struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ScheduleText string `json:"scheduleText"`
	// Type says whether the schedule is a repeating one ("recurring") or a single moment
	// ("oneshot": fires once, then deletes itself). The phone needs it because for an oneshot the
	// cron expression says nothing a reader wants — "30 13 1 11 *" is how the wire spells
	// "11 月 1 日 13:30 跑一次".
	Type          string `json:"type"`
	Status        string `json:"status"`
	TargetKind    string `json:"targetKind"`
	TargetTitle   string `json:"targetTitle"`
	NextRun       string `json:"nextRun"`
	LastRunStatus string `json:"lastRunStatus"`
	LastRunError  string `json:"lastRunError"`
	Running       bool   `json:"running"`
}

// mobilePanels is the whole panel screen in one answer: three lists that are all read-only.
type mobilePanels struct {
	MCP    []mobileMCPPanel `json:"mcp"`
	Agents mobileAgentPanel `json:"agents"`
	Cron   []mobileCronRow  `json:"cron"`
}

// mobileSessionPanels answers the three panels for ONE conversation. It is a read: no agent is
// built, no probe is forced beyond what the board already caches, and the desk's view is
// untouched. The MCP half is the session's own loaded set (listMCPServersFor), because "this
// session can call these tools" is the question the panel exists to answer.
func (d *desktopApp) mobileSessionPanels(sessionID string) (*mobilePanels, int, string) {
	if _, status, code := d.mobileSessionByID(sessionID); code != "" {
		return nil, status, code
	}
	svc := &AgentService{desk: d}
	out := &mobilePanels{
		MCP:    make([]mobileMCPPanel, 0, 4),
		Cron:   make([]mobileCronRow, 0, 4),
		Agents: mobileAgentPanel{Peers: make([]mobileAgentRow, 0, 4)},
	}

	for _, s := range svc.listMCPServersFor(sessionID) {
		loaded := 0
		for _, t := range s.Tools {
			if t.Loaded {
				loaded++
			}
		}
		out.MCP = append(out.MCP, mobileMCPPanel{
			Name: s.Name, Type: s.Type, Connected: s.Connected, NeedsAuth: s.NeedsAuth,
			Loaded: loaded, Tools: len(s.Tools),
		})
	}

	board := svc.PeerBoard()
	out.Agents.CheckedAt = board.CheckedAt
	out.Agents.AnyChecked = board.AnyChecked
	for _, p := range board.Peers {
		row := mobileAgentRow{
			Name: p.Name, Label: p.Label, ID: p.NodeID, URL: p.URL, Note: p.Note, Reach: p.Reach, Err: p.Err,
			Skills: make([]string, 0, 4),
		}
		if p.Card != nil {
			for _, sk := range p.Card.Skills {
				row.Skills = append(row.Skills, sk.Name)
			}
		}
		out.Agents.Peers = append(out.Agents.Peers, row)
	}

	for _, j := range svc.ListCronJobs() {
		out.Cron = append(out.Cron, mobileCronRow{
			ID: j.ID, Name: j.Name, ScheduleText: j.ScheduleText, Status: j.Status,
			Type:       mobileJobType(cron.JobType(j.Type)),
			TargetKind: j.TargetKind, TargetTitle: j.TargetTitle,
			NextRun:       mobileStamp(j.NextRun),
			LastRunStatus: j.LastRunState, LastRunError: j.LastRunError, Running: j.Running,
		})
	}

	// A conversation a channel owns has scheduled jobs of ITS OWN — created from inside that
	// conversation, firing back into its thread. Before this the phone could not see them at all
	// (ListCronJobs deliberately excludes channel jobs), so a job you set up in discord was
	// invisible from the phone even while reading the very conversation it fires into.
	//
	// Read-only HERE: running one needs the channel runtime that owns the thread, and creating or
	// editing one belongs to that conversation's own commands — the same line the desktop panel
	// already draws for channel jobs.
	if ss, _, code := d.mobileSessionByID(sessionID); code == "" && ss.ThreadID != "" {
		// The SAME name resolution the row tag uses (record first, live mapping second), so a job and
		// the conversation it fires into can never name their channel differently.
		platform := d.mobileChannelName(ss)
		if platform == "" {
			platform = "渠道会话"
		}
		out.Cron = append(out.Cron, d.mobileChannelCronRows(ss.ThreadID, platform)...)
	}
	return out, 0, ""
}

// mobileChannelCronRows lists one channel thread's scheduled jobs for the phone's panel.
//
// An empty TargetType reads as "channel": every job written before the desktop could schedule is one
// of these (cron/job.go says so, and the channel's own scheduler reads it the same way).
func (d *desktopApp) mobileChannelCronRows(threadID, platform string) []mobileCronRow {
	jobs, err := d.cronJobRecords()
	if err != nil {
		return nil
	}
	var out []mobileCronRow
	for _, job := range jobs {
		if job.TargetThreadID != threadID {
			continue
		}
		if job.TargetType != "" && job.TargetType != cron.TargetTypeChannel {
			continue
		}
		row := mobileCronRow{
			ID:            job.ID,
			Name:          job.Name,
			ScheduleText:  cron.DescribeSchedule(job.Schedule),
			Type:          mobileJobType(job.Type),
			Status:        string(job.Status),
			TargetKind:    "channel",
			TargetTitle:   platform,
			LastRunStatus: job.LastRunStatus,
			LastRunError:  job.LastRunError,
		}
		if job.Status == cron.JobStatusActive {
			if next, nerr := cron.NextRun(job.Schedule, job.Timezone, time.Now()); nerr == nil {
				row.NextRun = mobileStamp(next)
			}
		}
		out = append(out, row)
	}
	return out
}

// mobileJobType spells a job's type for the wire. An empty type reads as oneshot, which is what
// Scheduler.Create has always defaulted it to — so a job written before the field existed is one
// too, and the phone must not fall back to drawing its cron expression.
func mobileJobType(t cron.JobType) string {
	if t == "" {
		return string(cron.JobTypeOneshot)
	}
	return string(t)
}

// mobileStamp renders a time for the wire, or "" when the job has never run / has no next run.
func mobileStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// ---------------------------------------------------------------------------
// 定时任务：运行一次 / 暂停 / 删除
// ---------------------------------------------------------------------------

// mobileCronResult maps a cron write's answer to the phone's (status, code). The three writers in
// cron.go answer with a Chinese sentence (it is what the window shows verbatim), so the mapping
// belongs here rather than in a second implementation: one refusal, one behaviour.
func mobileCronResult(res string) (int, string) {
	switch res {
	case "ok":
		return 0, ""
	case "任务不存在":
		return http.StatusNotFound, "no_job"
	case "定时任务已在设置里关闭":
		return http.StatusConflict, "cron_disabled"
	case "这个任务不属于 desktop":
		return http.StatusConflict, "not_desktop"
	}
	return http.StatusInternalServerError, "cron_failed"
}

// mobileCronRun runs one job now. The run itself is asynchronous: the phone gets "accepted", and
// the job's 运行中 state arrives through the cron_changed broadcast this path already emits.
func (d *desktopApp) mobileCronRun(id string) (int, string) {
	return mobileCronResult((&AgentService{desk: d}).RunCronJobNow(id))
}

// mobileCronPause pauses or resumes a job.
func (d *desktopApp) mobileCronPause(id string, paused bool) (int, string) {
	return mobileCronResult((&AgentService{desk: d}).SetCronJobPaused(id, paused))
}

// mobileCronDelete removes a job. Same writer as the window's 删除: the conversation it wrote into
// and its records stay where they are.
func (d *desktopApp) mobileCronDelete(id string) (int, string) {
	return mobileCronResult((&AgentService{desk: d}).DeleteCronJob(id))
}

// mobileRename sets a conversation's title from the phone and answers the protocol's (status, code).
//
// It goes through RenameSession — the window's own writer — so there is one place that decides what
// a rename means, and the sessions_changed it emits is how the OTHER screens hear about it. That
// broadcast is the whole point here: a row's title is its identity in the list, and a phone that
// renamed a conversation must not leave the window showing the old name (nor the reverse).
//
// A title is cosmetic, so a conversation another task owns can still be renamed — the same rule the
// sidebar follows. Only an EMPTY one is refused: a row with no name at all is worse than the old one.
func (d *desktopApp) mobileRename(id, title string) (int, string) {
	title = strings.TrimSpace(title)
	if title == "" {
		return http.StatusBadRequest, "bad_request"
	}
	if d.sessionRecord(id) == nil {
		return http.StatusNotFound, "no_session"
	}
	switch res := (&AgentService{desk: d}).RenameSession(id, title); res {
	case "ok":
		return 0, ""
	case "no session manager":
		return http.StatusInternalServerError, "rename_failed"
	default:
		return http.StatusNotFound, "no_session"
	}
}
