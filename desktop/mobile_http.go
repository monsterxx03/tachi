package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/strutil"
	"github.com/monsterxx03/tachi/session"
)

// HTTP 端点：命令走这里（能独立重试、能用 curl 调），过程走 WebSocket。
// 端点、请求体与返回形状以 docs/agents/mobile-protocol.md 为准。

// mobileVersion is what /v1/ping reports. The pairing page only uses it to show what answered;
// there is no compatibility negotiation in V1.
const mobileVersion = "0.1"

// pairingURLs is every address a phone can dial to reach this listener, primary first.
//
// It exists so the phone can SELF-HEAL: an address appears or disappears when a laptop joins a
// different network or starts Tailscale, and a phone that paired yesterday would otherwise never
// learn the new one. Ping is the one call every connection makes, so the list rides on it.
//
// It asks the same candidate list the pairing card does (desk.mobileCandidates), so the
// embedded tailnet node's address — which is not on any OS interface — is in ping too, not
// only in the QR.
func (m *mobileServer) pairingURLs() []string {
	cands := m.desk.mobileCandidates(m.pairingPort())
	want := ""
	if st, ok, _ := readMobileTokenFile(); ok {
		want = st.Interface
	}
	chosen := ""
	if c, ok := chooseMobileCandidate(cands, want); ok {
		chosen = c.URL
	}
	return mobilePairingURLs(cands, chosen)
}

func (m *mobileServer) handlePing(w http.ResponseWriter, r *http.Request) {
	// No token: the pairing page is verifying the address AND the token, so it has to be able
	// to reach something first. It reveals nothing a LAN scan would not.
	// hostname is what a phone with several saved computers labels this one with. It is the
	// MACHINE's name, not the product's: "name" answers "what is this app", which is the same string
	// on every install.
	// urls is the same set the QR code carried (see pairingURLs): a phone that has one address uses
	// this to learn the rest, so pairing once is enough even as networks come and go.
	mobileWriteJSON(w, map[string]any{
		"ok":       true,
		"name":     "tachi-desktop",
		"hostname": m.hostname,
		"version":  mobileVersion,
		"urls":     m.pairingURLs(),
		// deviceId is the machine's stable identity on the phone's side: a push notification
		// names a session ON A MACHINE, and the phone may remember several. It is the same value
		// the QR payload carries, so a phone paired a while ago learns it on its next ping.
		"deviceId": machineID(),
		// maxUploadMb is this machine's ceiling for a file the phone sends. It rides on ping
		// because a picker should be able to refuse a 90 MB video BEFORE spending the upload: the
		// number is the machine's configuration, and the phone has no way to know it otherwise.
		"maxUploadMb": m.desk.mobileAttachmentLimit() / (1024 * 1024),
	})
}

func (m *mobileServer) handlePair(w http.ResponseWriter, r *http.Request) {
	// Tailnet auto-pairing (protocol): a phone that found this machine through its own
	// embedded tailnet node asks for the pairing token here, without a QR code or a typed
	// token. The caller has no bearer token yet, so the credential is the connection
	// itself: only a connection forwarded by this machine's tailnet node carries a
	// verified TAILNET-PEER line (mobile_tailnet.go). Membership in the user's tailnet is
	// the trust boundary: every device in it may pair.
	peer := tailnetPeerOf(r)
	if peer == "" {
		mobileFail(w, http.StatusForbidden, "tailnet_only")
		return
	}
	m.mu.Lock()
	token := m.token
	m.mu.Unlock()
	if token == "" {
		mobileFail(w, http.StatusServiceUnavailable, "no_token")
		return
	}
	mobileWriteJSON(w, map[string]any{
		"ok":       true,
		"token":    token,
		"deviceId": machineID(),
		"hostname": m.hostname,
	})
}

func (m *mobileServer) handleSessions(w http.ResponseWriter, r *http.Request) {
	list, err := m.desk.mobileSessions()
	if err != nil {
		mobileFail(w, http.StatusInternalServerError, err.Error())
		return
	}
	mobileWriteJSON(w, map[string]any{"sessions": list})
}

func (m *mobileServer) handleProviders(w http.ResponseWriter, r *http.Request) {
	cfg := m.desk.config()
	type providerVO struct {
		Name  string `json:"name"`
		Model string `json:"model"`
	}
	out := make([]providerVO, 0)
	if cfg != nil {
		for _, p := range cfg.Providers {
			out = append(out, providerVO{Name: p.Name, Model: p.Model})
		}
	}
	mobileWriteJSON(w, map[string]any{"providers": out})
}

func (m *mobileServer) handlePage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	before := 0
	if v := q.Get("before"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			mobileFail(w, http.StatusBadRequest, "bad_request")
			return
		}
		before = n
	}
	messages, hasMore, ss, err := m.desk.mobilePage(r.PathValue("id"), before, limit)
	if err != nil {
		mobileFail(w, http.StatusNotFound, "no_session")
		return
	}
	mobileWriteJSON(w, map[string]any{
		"messages": messages,
		"hasMore":  hasMore,
		"session":  m.desk.mobileSummary(ss, m.desk.busySessions()),
	})
}

type mobileMessageReq struct {
	Text string `json:"text"`
	Mode string `json:"mode"`
	// Attachments are the NAMES uploads answered with, in the order the reader attached them.
	// Never paths: the server joins each onto this session's own uploads directory, so holding the
	// token cannot name a file the phone never sent (docs/agents/mobile-protocol.md).
	Attachments []string `json:"attachments"`
}

func (m *mobileServer) handleMessage(w http.ResponseWriter, r *http.Request) {
	var req mobileMessageReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	msg, status, code := m.desk.mobileSendWithReply(r.PathValue("id"), req.Text, req.Mode, req.Attachments)
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	resp := map[string]any{"accepted": true}
	if msg != "" {
		resp["message"] = msg
	}
	mobileWriteJSON(w, resp)
}

func (m *mobileServer) handleStop(w http.ResponseWriter, r *http.Request) {
	if status, code := m.desk.mobileStop(r.PathValue("id")); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

// handleDeleteSession removes a conversation. The phone and the desktop share one delete path,
// and the list event it broadcasts brings every other screen back in step.
func (m *mobileServer) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	if status, code := m.desk.mobileDeleteSession(r.PathValue("id")); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobileProviderReq struct {
	Name string `json:"name"`
}

func (m *mobileServer) handleProvider(w http.ResponseWriter, r *http.Request) {
	var req mobileProviderReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	id := r.PathValue("id")
	if m.desk.sessionRecord(id) == nil {
		mobileFail(w, http.StatusNotFound, "no_session")
		return
	}
	if ss := m.desk.sessionRecord(id); ss != nil && ss.Kind != "" {
		mobileFail(w, http.StatusConflict, "read_only")
		return
	}
	if err := m.desk.switchProviderFor(id, req.Name); err != nil {
		// The reason itself is the useful thing (an unknown provider name names the name);
		// handing back a generic code would leave the reader nothing to act on.
		mobileFail(w, http.StatusConflict, err.Error())
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobileSkipReq struct {
	Skip bool `json:"skip"`
}

func (m *mobileServer) handleSkipApproval(w http.ResponseWriter, r *http.Request) {
	var req mobileSkipReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	id := r.PathValue("id")
	ss := m.desk.sessionRecord(id)
	if ss == nil {
		mobileFail(w, http.StatusNotFound, "no_session")
		return
	}
	if ss.Kind != "" {
		mobileFail(w, http.StatusConflict, "read_only")
		return
	}
	if err := m.desk.setSkipApprovalFor(id, req.Skip); err != nil {
		mobileFail(w, http.StatusConflict, err.Error())
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobileNotifyReq struct {
	Off bool `json:"off"`
}

// handleNotify flips this conversation's push switch from the phone. Same shape as
// skip-approval: the record is the truth, and the event it broadcasts updates every screen.
func (m *mobileServer) handleNotify(w http.ResponseWriter, r *http.Request) {
	var req mobileNotifyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	id := r.PathValue("id")
	ss := m.desk.sessionRecord(id)
	if ss == nil {
		mobileFail(w, http.StatusNotFound, "no_session")
		return
	}
	if ss.Kind != "" {
		mobileFail(w, http.StatusConflict, "read_only")
		return
	}
	if err := m.desk.setNotifyOffFor(id, req.Off); err != nil {
		mobileFail(w, http.StatusConflict, err.Error())
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobilePermissionReq struct {
	Decision string `json:"decision"`
}

func (m *mobileServer) handlePermission(w http.ResponseWriter, r *http.Request) {
	var req mobilePermissionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if status, code := m.desk.mobileAnswerPermission(r.PathValue("id"), r.PathValue("toolId"), req.Decision); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobileQuestionsReq struct {
	Answers map[string]string `json:"answers"`
	Decline bool              `json:"decline"`
}

func (m *mobileServer) handleQuestions(w http.ResponseWriter, r *http.Request) {
	var req mobileQuestionsReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if status, code := m.desk.mobileAnswerQuestions(r.PathValue("id"), req.Answers, req.Decline); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

func (m *mobileServer) handleFile(w http.ResponseWriter, r *http.Request) {
	m.desk.serveMobileAttachment(w, r, r.PathValue("id"), r.PathValue("attachmentId"))
}

// handleUploadFile serves one file the phone uploaded earlier, by the name the upload endpoint
// answered with. The name is resolved inside THIS session's uploads directory and nowhere else —
// the same rule as mobileUploadRefs, and it is what lets the transcript draw the photo the reader
// just sent without handing out a path.
func (m *mobileServer) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	m.desk.serveMobileUpload(w, r, r.PathValue("id"), r.PathValue("name"))
}

// handleUpload stores a file the phone sends into the session's own directory and answers the name
// to cite when the message goes out.
//
// multipart/form-data, not JSON+base64: a phone's picker hands over a FILE (a uri on disk), and
// multipart lets the platform stream it from there. Base64 would make the phone build a third
// larger copy in JavaScript memory before the first byte left — 67 MB for a 50 MB document, on the
// device least able to spare it. The server side is bounded either way (see below).
//
// The body is bounded BEFORE anything is read or spilled to disk: this listener is reachable by
// anything on the network that holds the token, and an unbounded body is free disk and memory to
// take. mobileUpload applies the configured limit itself, once, so the two cannot drift apart.
func (m *mobileServer) handleUpload(w http.ResponseWriter, r *http.Request) {
	limit := m.desk.mobileAttachmentLimit()
	// The extra megabyte is multipart framing (boundaries, headers), never file bytes.
	r.Body = http.MaxBytesReader(w, r.Body, limit+1<<20)
	overLimit := func(err error) bool {
		var tooBig *http.MaxBytesError
		return errors.As(err, &tooBig) || strings.Contains(err.Error(), "request body too large")
	}
	// 32 MiB stays in memory, the rest spills to a temp file — the parse itself must not be the
	// thing that decides how much memory an upload costs.
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		if overLimit(err) {
			mobileFail(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("文件太大（上限 %s）", strutil.HumanBytes(limit)))
			return
		}
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	f, header, err := r.FormFile("file")
	if err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		if overLimit(err) {
			mobileFail(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("文件太大（上限 %s）", strutil.HumanBytes(limit)))
			return
		}
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	// The part's own filename and type: that is what the picker called the file, and what the
	// phone shows back while the message is being written.
	vo, status, code := m.desk.mobileUpload(r.PathValue("id"), header.Filename, header.Header.Get("Content-Type"), raw)
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"file": vo})
}

type mobileTitleReq struct {
	Title string `json:"title"`
}

// handleRename is the phone's 重命名. The row's title is a list fact, so the success answer is the
// usual accepted + the sessions_changed broadcast every screen re-reads.
func (m *mobileServer) handleRename(w http.ResponseWriter, r *http.Request) {
	var req mobileTitleReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if status, code := m.desk.mobileRename(r.PathValue("id"), req.Title); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobilePinReq struct {
	Pinned bool `json:"pinned"`
}

// handlePin is the phone's 置顶 / 取消置顶. The row's position is a list fact, so the success
// answer is the usual accepted + the sessions_changed broadcast every screen re-reads.
func (m *mobileServer) handlePin(w http.ResponseWriter, r *http.Request) {
	var req mobilePinReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if status, code := m.desk.mobileSetPinned(r.PathValue("id"), req.Pinned); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

type mobileNewSessionReq struct {
	ProjectID  string `json:"projectId"`
	WorkingDir string `json:"workingDir"`
}

// handleCreateSession creates a conversation from the phone and answers with the row the list
// would show, so the caller does not have to wait for its own sessions_changed to see it.
func (m *mobileServer) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req mobileNewSessionReq
	// An empty body is legal: it means "无项目、默认工作目录".
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			mobileFail(w, http.StatusBadRequest, "bad_request")
			return
		}
	}
	row, status, code := m.desk.mobileCreateSession(req.ProjectID, req.WorkingDir)
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"session": row})
}

// handlePanels answers the session's MCP / agent / scheduled-job panels. All three are reads.
func (m *mobileServer) handlePanels(w http.ResponseWriter, r *http.Request) {
	panels, status, code := m.desk.mobileSessionPanels(r.PathValue("id"))
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"panels": panels})
}

// handleCommands answers the slash commands mobile supports plus this session's enabled skills.
func (m *mobileServer) handleCommands(w http.ResponseWriter, r *http.Request) {
	commands, skills, status, code := m.desk.mobileSessionCommands(r.PathValue("id"))
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"commands": commands, "skills": skills})
}

type mobilePauseReq struct {
	Paused bool `json:"paused"`
}

// handleCronRun / handleCronPause / handleCronDelete are the phone's three actions on one
// scheduled job. They go through the SAME writers the window uses, and each one emits
// cron_changed — which is how the other screen hears about it.
func (m *mobileServer) handleCronRun(w http.ResponseWriter, r *http.Request) {
	if status, code := m.desk.mobileCronRun(r.PathValue("id")); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

func (m *mobileServer) handleCronPause(w http.ResponseWriter, r *http.Request) {
	var req mobilePauseReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if status, code := m.desk.mobileCronPause(r.PathValue("id"), req.Paused); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

func (m *mobileServer) handleCronDelete(w http.ResponseWriter, r *http.Request) {
	if status, code := m.desk.mobileCronDelete(r.PathValue("id")); code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

// handleProjects lists what the phone's project picker offers.
func (m *mobileServer) handleProjects(w http.ResponseWriter, r *http.Request) {
	mobileWriteJSON(w, map[string]any{"projects": m.desk.mobileProjects()})
}

type mobileNewProjectReq struct {
	Name       string   `json:"name"`
	Primary    string   `json:"primary"`
	Additional []string `json:"additional,omitempty"`
}

// handleCreateProject creates a project from the phone and returns the created row so the caller
// can immediately select it without waiting for projects_changed.
func (m *mobileServer) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req mobileNewProjectReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	proj, status, code, msg := m.desk.mobileCreateProject(req.Name, req.Primary, req.Additional)
	if code != "" {
		mobileFailMessage(w, status, code, msg)
		return
	}
	mobileWriteJSON(w, map[string]any{"project": proj})
}

func (m *mobileServer) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	var req mobileNewProjectReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	proj, status, code, msg := m.desk.mobileUpdateProject(r.PathValue("id"), req.Name, req.Primary, req.Additional)
	if code != "" {
		mobileFailMessage(w, status, code, msg)
		return
	}
	mobileWriteJSON(w, map[string]any{"project": proj})
}

func (m *mobileServer) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	if status, code, msg := m.desk.mobileDeleteProject(r.PathValue("id")); code != "" {
		mobileFailMessage(w, status, code, msg)
		return
	}
	mobileWriteJSON(w, map[string]any{"accepted": true})
}

// ── 保持唤醒 ─────────────────────────────────────────────────────────────────
//
// 这台电脑的一个开关，不属于任何一段会话（awake.go）。两个端点都没有 id：托盘的勾选和这里是
// 同一个值的两块屏，谁改的都会经 awake_changed 落到另一块上。

// handleAwake answers the switch's current state, which is what the phone's card draws.
func (m *mobileServer) handleAwake(w http.ResponseWriter, r *http.Request) {
	mobileWriteJSON(w, map[string]any{"awake": m.desk.awakeState()})
}

type mobileAwakeReq struct {
	On bool `json:"on"`
	// DurationMin is optional: omit it to keep the stored preference (and let a 开启 use it as it
	// is). Send it to change the preference AND this 开启's length — that is what the phone's
	// 时长 chips do.
	DurationMin *int `json:"durationMin"`
}

// handleSetAwake is the phone's half of the switch. The write goes through the same
// desktopApp.setAwake the tray menu calls, so neither screen can invent a state the other does
// not have; the answer is the state the machine is ACTUALLY in, which is off when the operating
// system refused the assertion.
func (m *mobileServer) handleSetAwake(w http.ResponseWriter, r *http.Request) {
	var req mobileAwakeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	st, err := m.desk.setAwake(req.On, req.DurationMin)
	if err != nil {
		if errors.Is(err, errAwakeDuration) {
			mobileFail(w, http.StatusBadRequest, "bad_request")
			return
		}
		// The machine (or its desktop environment) would not hold the assertion. The phone shows
		// "这台电脑没能保持唤醒" and re-reads, so its switch falls back to off instead of lying.
		mobileFail(w, http.StatusInternalServerError, "awake_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"awake": st})
}

// ── 电脑模式（状态、开关与暂停/继续/纠正/停止）──────────────────────────────

func (m *mobileServer) handleComputerState(w http.ResponseWriter, r *http.Request) {
	mobileWriteJSON(w, map[string]any{"computer": m.desk.mobileComputerState()})
}

type mobileComputerModeReq struct {
	Enabled bool `json:"enabled"`
}

func (m *mobileServer) handleComputerMode(w http.ResponseWriter, r *http.Request) {
	var req mobileComputerModeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	id := r.PathValue("id")
	st, status, code := m.desk.mobileSetComputerMode(id, req.Enabled)
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"computer": st})
}

type mobileComputerControlReq struct {
	Action string `json:"action"` // pause / resume / stop / correct
	Text   string `json:"text,omitempty"`
}

func (m *mobileServer) handleComputerControl(w http.ResponseWriter, r *http.Request) {
	var req mobileComputerControlReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	st, status, code := m.desk.mobileComputerControl(req.Action, req.Text)
	if code != "" {
		mobileFail(w, status, code)
		return
	}
	mobileWriteJSON(w, map[string]any{"computer": st})
}

// ── 终端 ─────────────────────────────────────────────────────────────────────
//
// 手机端远程查看、接管、新建、停止和关闭会话终端，全部直接复用 AgentService 的实现，
// 所以电脑和手机看到的是同一批终端、同一套权限和隐私语义。

func (m *mobileServer) requireMobileSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if _, status, code := m.desk.mobileSessionByID(id); code != "" {
		mobileFail(w, status, code)
		return "", false
	}
	return id, true
}

func (m *mobileServer) handlePlan(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	mobileWriteJSON(w, map[string]any{"plan": svc.GetPlan(id, "")})
}

func (m *mobileServer) handleTerminals(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	mobileWriteJSON(w, map[string]any{"terminals": svc.ListSessionTerminals(id)})
}

func (m *mobileServer) handleTerminalPlain(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if ut := m.desk.findUserShell(id, name); ut != nil {
		mobileWriteJSON(w, map[string]any{"plain": ut.plainText()})
		return
	}
	a, _ := m.desk.agentOf(id)
	if a == nil || a.Config.ProcessManager == nil {
		mobileFail(w, http.StatusNotFound, "no_terminal")
		return
	}
	plain, found := a.Config.ProcessManager.TerminalPlain(name)
	if !found {
		mobileFail(w, http.StatusNotFound, "no_terminal")
		return
	}
	mobileWriteJSON(w, map[string]any{"plain": plain})
}

func (m *mobileServer) handleTerminalSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	snap := svc.GetTerminalSnapshot(id, r.PathValue("name"))
	if snap == nil {
		mobileFail(w, http.StatusNotFound, "no_terminal")
		return
	}
	mobileWriteJSON(w, map[string]any{"terminal": snap})
}

func (m *mobileServer) handleStartShell(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	res := svc.StartSessionShell(id)
	if res.Error != "" {
		mobileFail(w, http.StatusConflict, "terminal_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"name": res.Name})
}

type mobileTermInputReq struct {
	Data string `json:"data"`
}

func (m *mobileServer) handleTerminalInput(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	var req mobileTermInputReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Data) > 64*1024 {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	svc := &AgentService{desk: m.desk}
	if res := svc.WriteSessionTerminal(id, r.PathValue("name"), req.Data); res != "ok" {
		mobileFail(w, http.StatusConflict, "terminal_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"ok": true})
}

type mobileTermResizeReq struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

func (m *mobileServer) handleTerminalResize(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	var req mobileTermResizeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	svc := &AgentService{desk: m.desk}
	if res := svc.ResizeSessionTerminal(id, r.PathValue("name"), req.Cols, req.Rows); res != "ok" {
		mobileFail(w, http.StatusConflict, "terminal_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"ok": true})
}

func (m *mobileServer) handleTerminalStop(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	msg := svc.StopSessionTerminal(id, r.PathValue("name"))
	mobileWriteJSON(w, map[string]any{"message": msg})
}

func (m *mobileServer) handleTerminalDismiss(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	if res := svc.DismissSessionTerminal(id, r.PathValue("name")); res != "ok" {
		mobileFail(w, http.StatusConflict, "terminal_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"ok": true})
}

type mobileTermPrivacyReq struct {
	Enabled bool `json:"enabled"`
}

func (m *mobileServer) handleTerminalPrivacy(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	var req mobileTermPrivacyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	svc := &AgentService{desk: m.desk}
	if res := svc.SetSessionTerminalPrivacy(id, r.PathValue("name"), req.Enabled); res != "ok" {
		mobileFail(w, http.StatusConflict, "terminal_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"ok": true})
}

// mobileTermMouseReq carries one pointer event for a terminal that asked for mouse
// reporting. Numbers match pkg/termvt/mouse.go (action 0/1/2, buttons 1..5, mods bitmask);
// coordinates are 0-based grid cells plus the rendered cell size for pixel formats.
type mobileTermMouseReq struct {
	Action int `json:"action"`
	Button int `json:"button"`
	Mods   int `json:"mods"`
	Col    int `json:"col"`
	Row    int `json:"row"`
	CellW  int `json:"cellW"`
	CellH  int `json:"cellH"`
}

func (m *mobileServer) handleTerminalMouse(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	var req mobileTermMouseReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	svc := &AgentService{desk: m.desk}
	res := svc.SendSessionTerminalMouse(id, r.PathValue("name"), req.Action, req.Button, req.Mods, req.Col, req.Row, req.CellW, req.CellH)
	if res != "ok" {
		mobileFail(w, http.StatusConflict, "terminal_failed")
		return
	}
	mobileWriteJSON(w, map[string]any{"ok": true})
}

// ── 受限文件预览 ─────────────────────────────────────────────────────────────
//
// 仅放行三种来源：会话工作区根目录内、本会话自己的目录内、或本会话历史助手消息里
// 显式以 file:// 链接提到过的精确文件。拒绝任意路径遍历和越界符号链接。

var mobileFileLinkRe = regexp.MustCompile(`file://[^\s)\]"'` + "`" + `<>]+`)

func canonicalFilePath(raw string) (string, bool) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" || !filepath.IsAbs(cleaned) {
		return "", false
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	return resolved, true
}

func isWithinDir(target, dir string) bool {
	if dir == "" {
		return false
	}
	cleanDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		cleanDir = filepath.Clean(dir)
	}
	if cleanDir == string(os.PathSeparator) {
		return false
	}
	return target == cleanDir || strings.HasPrefix(target, cleanDir+string(os.PathSeparator))
}

func (d *desktopApp) isMobilePreviewAllowed(sessionID, resolved string) bool {
	primary, additional := d.sessionRoots(sessionID)
	for _, root := range append([]string{primary}, additional...) {
		if isWithinDir(resolved, root) {
			return true
		}
	}
	if sessDir, err := config.SessionDir(); err == nil && sessDir != "" {
		if isWithinDir(resolved, filepath.Join(sessDir, sessionID)) {
			return true
		}
	}
	if d.sm != nil {
		if raw, err := d.sm.LoadSessionMessages(sessionID); err == nil {
			for _, msg := range raw {
				if msg.Type != session.MessageTypeAssistant || !strings.Contains(msg.Content, "file://") {
					continue
				}
				for _, match := range mobileFileLinkRe.FindAllString(msg.Content, -1) {
					withoutScheme := strings.TrimPrefix(match, "file://")
					if i := strings.IndexAny(withoutScheme, "?#"); i >= 0 {
						withoutScheme = withoutScheme[:i]
					}
					decoded, err := url.PathUnescape(withoutScheme)
					if err != nil {
						decoded = withoutScheme
					}
					if cand, ok := canonicalFilePath(decoded); ok && cand == resolved {
						return true
					}
				}
			}
		}
	}
	return false
}

func previewMimeType(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if mt := mime.TypeByExtension(ext); mt != "" {
		return mt
	}
	switch ext {
	case ".md", ".markdown", ".txt", ".log", ".go", ".ts", ".tsx", ".js", ".jsx", ".json", ".yaml", ".yml", ".toml", ".sh", ".css", ".html", ".xml", ".sql":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func (m *mobileServer) handlePreviewFile(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if !filepath.IsAbs(rawPath) {
		primary, _ := m.desk.sessionRoots(id)
		if primary == "" {
			mobileFail(w, http.StatusBadRequest, "bad_request")
			return
		}
		rawPath = filepath.Join(primary, rawPath)
	}
	resolved, ok := canonicalFilePath(rawPath)
	if !ok {
		mobileFail(w, http.StatusNotFound, "no_such_file")
		return
	}
	if !m.desk.isMobilePreviewAllowed(id, resolved) {
		mobileFail(w, http.StatusForbidden, "forbidden")
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		mobileFail(w, http.StatusNotFound, "no_such_file")
		return
	}
	if info.Size() > m.desk.mobileAttachmentLimit() {
		mobileFail(w, http.StatusRequestEntityTooLarge, "file_too_large")
		return
	}
	f, err := os.Open(resolved)
	if err != nil {
		mobileFail(w, http.StatusNotFound, "no_such_file")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", previewMimeType(resolved))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Content-Disposition", "inline; filename="+filepath.Base(resolved))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, f)
}

// mobileRootVO is one workspace root the phone's file tree can start in.
type mobileRootVO struct {
	Path string `json:"path"`
	// Label is how the root is named (a base name, or the full path when two roots share one) —
	// the same string the desktop tree shows (rootLabels), computed by the same rule.
	Label  string `json:"label,omitempty"`
	Exists bool   `json:"exists"`
}

// mobileRootsVO is where the phone's file browser starts: the session's workspace roots, primary
// first. A session with one root needs nothing more than that path.
type mobileRootsVO struct {
	Primary string         `json:"primary"`
	Roots   []mobileRootVO `json:"roots"`
}

// handleRoots answers this session's workspace roots (primary + additional), each with the label
// and whether it still exists on disk.
func (m *mobileServer) handleRoots(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	primary, additional := m.desk.sessionRoots(id)
	labels := rootLabels(primary, additional)
	out := mobileRootsVO{Primary: primary, Roots: []mobileRootVO{}}
	for _, dir := range append([]string{primary}, additional...) {
		if dir == "" {
			continue
		}
		info, err := os.Stat(dir)
		out.Roots = append(out.Roots, mobileRootVO{
			Path:   dir,
			Label:  labels[dir],
			Exists: err == nil && info.IsDir(),
		})
	}
	mobileWriteJSON(w, out)
}

// handleTree lists ONE directory of this session's workspace for the phone's file tree. It is the
// same one-layer listing the desktop column uses (listWorkspaceDir), so the two cannot disagree
// about containment, sort order, .git hiding or the ignored marks — and a path outside the
// session's roots is the same 403 the preview route answers. A directory that cannot be read
// still answers 200 with Error set (a sentence the phone shows), because the path WAS allowed:
// "this directory is gone / unreadable" is not the same fact as "you may not look here".
func (m *mobileServer) handleTree(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" || !filepath.IsAbs(raw) {
		mobileFail(w, http.StatusBadRequest, "bad_request")
		return
	}
	primary, additional := m.desk.sessionRoots(id)
	if primary == "" {
		mobileWriteJSON(w, m.desk.listWorkspaceDir(id, raw))
		return
	}
	if _, ok := rootContaining(append([]string{primary}, additional...), filepath.Clean(raw)); !ok {
		mobileFail(w, http.StatusForbidden, "forbidden")
		return
	}
	mobileWriteJSON(w, m.desk.listWorkspaceDir(id, raw))
}

// handleChanges answers uncommitted git changes under this session's workspace roots, using the
// exact same working-tree diff logic the desktop changes panel uses.
func (m *mobileServer) handleChanges(w http.ResponseWriter, r *http.Request) {
	id, ok := m.requireMobileSession(w, r)
	if !ok {
		return
	}
	svc := &AgentService{desk: m.desk}
	vo := svc.GetWorkingTreeChanges(id)
	if vo.Files == nil {
		vo.Files = []FileDiffVO{}
	}
	mobileWriteJSON(w, vo)
}

type mobileBrowseDirEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	DisplayPath string `json:"displayPath"`
	Hidden      bool   `json:"hidden,omitempty"`
}

type mobileBrowseDirResp struct {
	Path               string                 `json:"path"`
	DisplayPath        string                 `json:"displayPath"`
	Parent             string                 `json:"parent,omitempty"`
	Home               string                 `json:"home,omitempty"`
	CanSelect          bool                   `json:"canSelect"`
	CannotSelectReason string                 `json:"cannotSelectReason,omitempty"`
	Entries            []mobileBrowseDirEntry `json:"entries"`
	Truncated          bool                   `json:"truncated,omitempty"`
	Error              string                 `json:"error,omitempty"`
}

func mobileDisplayPath(abs, home string) string {
	if home == "" {
		return abs
	}
	if abs == home {
		return "~"
	}
	if strings.HasPrefix(abs, home+string(os.PathSeparator)) {
		return "~" + abs[len(home):]
	}
	return abs
}

// handleBrowseDirs lists subdirectories on this computer for the phone's folder picker when
// creating a project or choosing a working directory. Empty path starts at $HOME.
func (m *mobileServer) handleBrowseDirs(w http.ResponseWriter, r *http.Request) {
	home, _ := os.UserHomeDir()
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		if home != "" {
			raw = home
		} else {
			raw = string(os.PathSeparator)
		}
	}
	abs, err := expandRootPath(raw)
	if err != nil {
		mobileWriteJSON(w, mobileBrowseDirResp{
			Path:    raw,
			Home:    home,
			Entries: []mobileBrowseDirEntry{},
			Error:   err.Error(),
		})
		return
	}
	abs = filepath.Clean(abs)
	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	reason := wideRootReason(abs)
	resp := mobileBrowseDirResp{
		Path:               abs,
		DisplayPath:        mobileDisplayPath(abs, home),
		Parent:             parent,
		Home:               home,
		CanSelect:          reason == "",
		CannotSelectReason: reason,
		Entries:            []mobileBrowseDirEntry{},
	}
	dirEntries, err := os.ReadDir(abs)
	if err != nil {
		resp.Error = "读取目录失败：" + err.Error()
		mobileWriteJSON(w, resp)
		return
	}
	const maxBrowseDirs = 500
	var out []mobileBrowseDirEntry
	for _, de := range dirEntries {
		name := de.Name()
		if name == ".git" {
			continue
		}
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if info, statErr := os.Stat(filepath.Join(abs, name)); statErr == nil && info.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		full := filepath.Join(abs, name)
		out = append(out, mobileBrowseDirEntry{
			Name:        name,
			Path:        full,
			DisplayPath: mobileDisplayPath(full, home),
			Hidden:      strings.HasPrefix(name, "."),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hidden != out[j].Hidden {
			return !out[i].Hidden
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	if len(out) > maxBrowseDirs {
		out = out[:maxBrowseDirs]
		resp.Truncated = true
	}
	resp.Entries = out
	mobileWriteJSON(w, resp)
}
