package main

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"
)

type mockTerminal struct {
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Dir           string   `json:"dir,omitempty"`
	Command       string   `json:"command"`
	Status        string   `json:"status"`
	Running       bool     `json:"running"`
	Interactive   bool     `json:"interactive"`
	ExitCode      int      `json:"exitCode"`
	StartedAt     string   `json:"startedAt"`
	FinishedAt    string   `json:"finishedAt,omitempty"`
	Title         string   `json:"title,omitempty"`
	Foreground    string   `json:"foreground,omitempty"`
	Cols          int      `json:"cols"`
	Rows          int      `json:"rows"`
	CursorX       int      `json:"cursorX"`
	CursorY       int      `json:"cursorY"`
	CursorVisible bool     `json:"cursorVisible"`
	EchoOff       bool     `json:"echoOff,omitempty"`
	Privacy       bool     `json:"privacy,omitempty"`
	WaitingInput  bool     `json:"waitingInput,omitempty"`
	WaitingReason string   `json:"waitingReason,omitempty"`
	MouseTracking bool     `json:"mouseTracking,omitempty"`
	lines         []string // rendered history + active prompt
	pending       string   // typed line buffer
	history       []string
	histIdx       int
}

func (t *mockTerminal) entry() map[string]any {
	return map[string]any{
		"name":          t.Name,
		"kind":          t.Kind,
		"dir":           t.Dir,
		"command":       t.Command,
		"status":        t.Status,
		"running":       t.Running,
		"interactive":   t.Interactive,
		"exitCode":      t.ExitCode,
		"startedAt":     t.StartedAt,
		"finishedAt":    t.FinishedAt,
		"title":         t.Title,
		"foreground":    t.Foreground,
		"echoOff":       t.EchoOff,
		"privacy":       t.Privacy,
		"waitingInput":  t.WaitingInput,
		"waitingReason": t.WaitingReason,
		"mouseTracking": t.MouseTracking,
	}
}

func (t *mockTerminal) snapshot() map[string]any {
	plain := strings.Join(t.lines, "\n")
	if t.Running && t.Kind == "shell" {
		plain += t.pending
	}
	var sb strings.Builder
	sb.WriteString(`<style>.mock-g{color:#69be8c}.mock-a{color:#e2a556}.mock-c{color:#8cb4de}.mock-d{color:#9da5b4}</style><div class="mock-vt">`)
	allLines := strings.Split(plain, "\n")
	for _, line := range allLines {
		esc := html.EscapeString(line)
		switch {
		case strings.Contains(line, "READY") || strings.Contains(line, "OK") || strings.Contains(line, "PASS"):
			sb.WriteString(`<span class="mock-g">` + esc + "</span>\n")
		case strings.Contains(line, "Password:") || strings.Contains(line, "[sudo]"):
			sb.WriteString(`<span class="mock-a">` + esc + "</span>\n")
		case strings.HasPrefix(line, "➜") || strings.HasPrefix(line, "$"):
			sb.WriteString(`<span class="mock-c">` + esc + "</span>\n")
		default:
			sb.WriteString(esc + "\n")
		}
	}
	sb.WriteString(`</div>`)
	out := t.entry()
	out["cols"] = t.Cols
	out["rows"] = t.Rows
	lastLine := ""
	if len(allLines) > 0 {
		lastLine = allLines[len(allLines)-1]
	}
	out["cursorX"] = len([]rune(lastLine))
	out["cursorY"] = max(0, len(allLines)-1)
	out["cursorVisible"] = t.Running
	out["scrollbackRows"] = 0
	out["plain"] = plain
	out["html"] = sb.String()
	return out
}

func seedMockTerminals() map[string][]*mockTerminal {
	now := time.Now().Format(time.RFC3339)
	return map[string][]*mockTerminal{
		"s1": {
			{
				Name:          "sudo-deploy",
				Kind:          "task",
				Dir:           "/Users/dev/tachi",
				Command:       "sudo ./scripts/deploy.sh prod",
				Status:        "running",
				Running:       true,
				Interactive:   true,
				StartedAt:     now,
				Foreground:    "sudo",
				Cols:          80,
				Rows:          24,
				EchoOff:       true,
				WaitingInput:  true,
				WaitingReason: "等待输入密码",
				lines: []string{
					"$ sudo ./scripts/deploy.sh prod",
					"[sudo] password for dev:",
					"Password: ",
				},
			},
			{
				Name:        "dev-server",
				Kind:        "task",
				Dir:         "/Users/dev/tachi",
				Command:     "pnpm dev",
				Status:      "running",
				Running:     true,
				Interactive: true,
				StartedAt:   now,
				Foreground:  "node",
				Cols:        80,
				Rows:        24,
				lines: []string{
					"$ pnpm dev",
					"VITE v8.0.5  ready in 312 ms",
					"➜  Local:   http://localhost:5173/",
					"PASS  build clean (0 errors)",
				},
			},
		},
		"s2": {
			{
				Name:        "build",
				Kind:        "task",
				Dir:         "/Users/dev/tachi",
				Command:     "go test ./...",
				Status:      "exited",
				Running:     false,
				Interactive: false,
				ExitCode:    0,
				StartedAt:   now,
				FinishedAt:  now,
				Cols:        80,
				Rows:        24,
				lines: []string{
					"$ go test ./...",
					"ok  github.com/monsterxx03/tachi/pkg/termvt 0.42s",
					"PASS",
				},
			},
		},
	}
}

func (s *Server) notifyTerminal(sessionID, name string) {
	s.broadcast(sessionID, Event{Type: "terminal_updated", Name: name})
}

func (s *Server) findMockTerminal(sessionID, name string) *mockTerminal {
	for _, t := range s.terms[sessionID] {
		if t.Name == name {
			return t
		}
	}
	return nil
}

func (s *Server) handleTerminals(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	if _, ok := s.byID[id]; !ok {
		s.mu.Unlock()
		fail(w, http.StatusNotFound, "no_session")
		return
	}
	list := make([]map[string]any, 0, len(s.terms[id]))
	for _, t := range s.terms[id] {
		list = append(list, t.entry())
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"terminals": list})
}

func (s *Server) handleTerminalSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	s.mu.Lock()
	t := s.findMockTerminal(id, name)
	var snap map[string]any
	if t != nil {
		snap = t.snapshot()
	}
	s.mu.Unlock()
	if snap == nil {
		fail(w, http.StatusNotFound, "no_terminal")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"terminal": snap})
}

func (s *Server) handleStartShell(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	if _, ok := s.byID[id]; !ok {
		s.mu.Unlock()
		fail(w, http.StatusNotFound, "no_session")
		return
	}
	s.termSeq[id]++
	name := fmt.Sprintf("shell-%d", s.termSeq[id])
	t := &mockTerminal{
		Name:        name,
		Kind:        "shell",
		Dir:         "/Users/dev/tachi",
		Command:     "zsh",
		Status:      "running",
		Running:     true,
		Interactive: true,
		StartedAt:   time.Now().Format(time.RFC3339),
		Foreground:  "zsh",
		Cols:        80,
		Rows:        24,
		lines:       []string{"➜ tachi % "},
		history:     []string{"ls", "pwd", "echo hello"},
	}
	t.histIdx = len(t.history)
	s.terms[id] = append(s.terms[id], t)
	s.mu.Unlock()
	s.notifyTerminal(id, name)
	writeJSON(w, http.StatusOK, map[string]any{"name": name})
}

func (s *Server) handleTerminalInput(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	var req struct {
		Data string `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if !s.writeMockTerminalInput(id, name, req.Data) {
		fail(w, http.StatusConflict, "terminal_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) writeMockTerminalInput(id, name, data string) bool {
	s.mu.Lock()
	t := s.findMockTerminal(id, name)
	if t == nil || !t.Running {
		s.mu.Unlock()
		return false
	}

	if data == "\x03" {
		if t.Kind == "task" {
			t.lines = append(t.lines, "^C")
			t.Running = false
			t.Interactive = false
			t.EchoOff = false
			t.WaitingInput = false
			t.WaitingReason = ""
			t.Status = "killed"
			t.ExitCode = -1
			t.FinishedAt = time.Now().Format(time.RFC3339)
		} else {
			t.lines[len(t.lines)-1] += t.pending + "^C"
			t.pending = ""
			t.lines = append(t.lines, "➜ tachi % ")
		}
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}

	if data == "\x0c" {
		if t.Kind == "shell" {
			t.lines = []string{"➜ tachi % "}
		} else {
			t.lines = t.lines[len(t.lines)-1:]
		}
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}

	if data == "\x04" && t.Kind == "shell" && t.pending == "" {
		s.removeMockTerminal(id, name)
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}

	if data == "\x1b[A" && t.Kind == "shell" && len(t.history) > 0 {
		if t.histIdx > 0 {
			t.histIdx--
		}
		t.pending = t.history[t.histIdx]
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}
	if data == "\x1b[B" && t.Kind == "shell" && len(t.history) > 0 {
		if t.histIdx < len(t.history)-1 {
			t.histIdx++
			t.pending = t.history[t.histIdx]
		} else {
			t.histIdx = len(t.history)
			t.pending = ""
		}
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}
	if data == "\t" && t.Kind == "shell" {
		if strings.HasPrefix("mobile/", t.pending) {
			t.pending = "mobile/"
		}
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}

	if t.EchoOff {
		if strings.ContainsAny(data, "\r\n") {
			secret := strings.TrimRight(data, "\r\n")
			t.EchoOff = false
			t.WaitingInput = false
			t.WaitingReason = ""
			t.lines = append(t.lines, fmt.Sprintf("AUTH_OK len=%d", len(secret)), "PASS deploy finished")
			t.Running = false
			t.Interactive = false
			t.Status = "exited"
			t.ExitCode = 0
			t.FinishedAt = time.Now().Format(time.RFC3339)
		}
		s.mu.Unlock()
		s.notifyTerminal(id, name)
		return true
	}

	if t.Kind == "shell" {
		if strings.ContainsAny(data, "\r\n") {
			for _, r := range data {
				if r == '\x7f' {
					rs := []rune(t.pending)
					if len(rs) > 0 {
						t.pending = string(rs[:len(rs)-1])
					}
				} else if r != '\r' && r != '\n' {
					t.pending += string(r)
				}
			}
			cmd := strings.TrimSpace(t.pending)
			t.lines[len(t.lines)-1] += cmd
			t.pending = ""
			if cmd != "" {
				t.history = append(t.history, cmd)
			}
			t.histIdx = len(t.history)
			switch {
			case cmd == "exit":
				s.removeMockTerminal(id, name)
				s.mu.Unlock()
				s.notifyTerminal(id, name)
				return true
			case cmd == "clear":
				t.lines = []string{"➜ tachi % "}
			case cmd == "pwd":
				t.lines = append(t.lines, "/Users/dev/tachi", "➜ tachi % ")
			case cmd == "ls":
				t.lines = append(t.lines, "agent  desktop  mobile  pkg  tui", "➜ tachi % ")
			case strings.HasPrefix(cmd, "echo "):
				t.lines = append(t.lines, strings.TrimPrefix(cmd, "echo "), "➜ tachi % ")
			case cmd == "":
				t.lines = append(t.lines, "➜ tachi % ")
			default:
				t.lines = append(t.lines, "ok: "+cmd, "➜ tachi % ")
			}
		} else {
			for _, r := range data {
				if r == '\x7f' {
					rs := []rune(t.pending)
					if len(rs) > 0 {
						t.pending = string(rs[:len(rs)-1])
					}
				} else {
					t.pending += string(r)
				}
			}
		}
	} else {
		t.lines = append(t.lines, strings.TrimRight(data, "\r\n"))
		t.WaitingInput = false
		t.WaitingReason = ""
	}
	s.mu.Unlock()
	s.notifyTerminal(id, name)
	return true
}

func (s *Server) removeMockTerminal(id, name string) {
	list := s.terms[id]
	for i, item := range list {
		if item.Name == name {
			s.terms[id] = append(list[:i], list[i+1:]...)
			return
		}
	}
}

func (s *Server) handleTerminalResize(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	var req struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.mu.Lock()
	if t := s.findMockTerminal(id, name); t != nil {
		if req.Cols > 0 {
			t.Cols = req.Cols
		}
		if req.Rows > 0 {
			t.Rows = req.Rows
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTerminalStop(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	s.mu.Lock()
	t := s.findMockTerminal(id, name)
	if t == nil {
		s.mu.Unlock()
		fail(w, http.StatusNotFound, "no_terminal")
		return
	}
	if t.Kind == "shell" {
		s.removeMockTerminal(id, name)
	} else {
		t.Running = false
		t.Interactive = false
		t.EchoOff = false
		t.WaitingInput = false
		t.WaitingReason = ""
		t.Status = "killed"
		t.ExitCode = -1
		t.FinishedAt = time.Now().Format(time.RFC3339)
	}
	s.mu.Unlock()
	s.notifyTerminal(id, name)
	writeJSON(w, http.StatusOK, map[string]any{"message": "已停止 " + name})
}

func (s *Server) handleTerminalDismiss(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	s.mu.Lock()
	s.removeMockTerminal(id, name)
	s.mu.Unlock()
	s.notifyTerminal(id, name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTerminalPrivacy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	s.mu.Lock()
	t := s.findMockTerminal(id, name)
	if t != nil {
		t.Privacy = req.Enabled
	}
	s.mu.Unlock()
	s.notifyTerminal(id, name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTerminalMouse(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	var req struct {
		Action int `json:"action"`
		Button int `json:"button"`
		Mods   int `json:"mods"`
		Col    int `json:"col"`
		Row    int `json:"row"`
		CellW  int `json:"cellW"`
		CellH  int `json:"cellH"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	s.mu.Lock()
	t := s.findMockTerminal(id, name)
	running := t != nil && t.Running
	s.mu.Unlock()
	if !running {
		fail(w, http.StatusConflict, "terminal_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
