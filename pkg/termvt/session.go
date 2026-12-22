//go:build unix

package termvt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
)

const (
	ptyReadBufSize   = 4096
	closeGracePeriod = 2 * time.Second
	defaultTermEnv   = "xterm-256color"
	defaultColorTerm = "truecolor"
)

// StartOptions configures a live PTY-backed terminal session.
type StartOptions struct {
	Command      string
	Args         []string
	Dir          string
	Env          []string
	Cols         uint16
	Rows         uint16
	DisablePager bool
	OnUpdate     func()
}

// LiveState captures lightweight terminal metadata and plain text without
// rendering HTML, suitable for frequent list refreshes and prompt detection.
type LiveState struct {
	Plain      string
	Title      string
	Foreground string
	EchoOff    bool
	Running    bool
}

// Snapshot captures both the clean AI view and styled UI view of a terminal.
type Snapshot struct {
	Plain          string      `json:"plain"`
	HTML           string      `json:"html"`
	Cursor         CursorState `json:"cursor"`
	ScrollbackRows uint32      `json:"scrollbackRows"`
	Title          string      `json:"title,omitempty"`
	Foreground     string      `json:"foreground,omitempty"`
	Cols           uint16      `json:"cols"`
	Rows           uint16      `json:"rows"`
	EchoOff        bool        `json:"echoOff"`
	Running        bool        `json:"running"`
	ExitCode       int         `json:"exitCode"`
	MouseTracking  bool        `json:"mouseTracking,omitempty"`
	MouseAnyMotion bool        `json:"mouseAnyMotion,omitempty"`
}

// Session owns a running command attached to a PTY and a libghostty-vt Screen.
// When the command exits, the final screen remains readable via Snapshot until
// Close is called.
type Session struct {
	screen   *Screen
	cmd      *exec.Cmd
	ptmx     *os.File
	onUpdate func()

	mu       sync.Mutex
	closed   bool
	running  atomic.Bool
	exitCode atomic.Int32
	exitErr  error
	done     chan struct{}
	readDone chan struct{}
}

// Start launches Command inside a real PTY and pipes its output into a
// libghostty-vt virtual screen.
func Start(ctx context.Context, opts StartOptions) (*Session, error) {
	if opts.Command == "" {
		return nil, errors.New("termvt: command is required")
	}
	cols := opts.Cols
	if cols == 0 {
		cols = defaultCols
	}
	rows := opts.Rows
	if rows == 0 {
		rows = defaultRows
	}

	screen, err := NewScreen(cols, rows)
	if err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, opts.Command, opts.Args...)
	cmd.Dir = opts.Dir
	cmd.Env = ensureTermEnv(opts.Env, opts.DisablePager)

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		_ = screen.Close()
		return nil, fmt.Errorf("termvt: start pty: %w", err)
	}

	s := &Session{
		screen:   screen,
		cmd:      cmd,
		ptmx:     ptmx,
		onUpdate: opts.OnUpdate,
		done:     make(chan struct{}),
		readDone: make(chan struct{}),
	}
	s.running.Store(true)

	go s.readLoop()
	go s.waitLoop()

	return s, nil
}

var noPagerEnvVars = [][2]string{
	{"PAGER", "cat"},
	{"GIT_PAGER", "cat"},
	{"MANPAGER", "cat"},
	{"SYSTEMD_PAGER", "cat"},
	{"GH_PAGER", "cat"},
	{"GLAB_PAGER", "cat"},
	{"AWS_PAGER", ""},
	{"BAT_PAGER", ""},
	{"PSQL_PAGER", "cat"},
	{"DELTA_PAGER", "cat"},
	{"LESS", "-FRX"},
}

func isNoPagerKey(kv string) bool {
	eq := strings.IndexByte(kv, '=')
	if eq <= 0 {
		return false
	}
	key := kv[:eq]
	for _, pair := range noPagerEnvVars {
		if key == pair[0] {
			return true
		}
	}
	return false
}

func isUTF8Locale(v string) bool {
	u := strings.ToUpper(v)
	return strings.Contains(u, "UTF-8") || strings.Contains(u, "UTF8")
}

func ensureTermEnv(env []string, disablePager bool) []string {
	base := env
	if len(base) == 0 {
		base = os.Environ()
	}
	extraCap := 3
	if disablePager {
		extraCap += len(noPagerEnvVars)
	}
	out := make([]string, 0, len(base)+extraCap)
	hasColorTerm := false
	hasCLIColor := false
	var lcAll, lcCtype, lang string
	for _, kv := range base {
		switch {
		case strings.HasPrefix(kv, "TERM="):
			// Always replace inherited TERM (GUI apps often inherit empty or "dumb").
			continue
		case disablePager && isNoPagerKey(kv):
			continue
		case strings.HasPrefix(kv, "COLORTERM="):
			hasColorTerm = true
		case strings.HasPrefix(kv, "CLICOLOR="):
			hasCLIColor = true
		case strings.HasPrefix(kv, "LC_ALL="):
			lcAll = strings.TrimPrefix(kv, "LC_ALL=")
		case strings.HasPrefix(kv, "LC_CTYPE="):
			lcCtype = strings.TrimPrefix(kv, "LC_CTYPE=")
		case strings.HasPrefix(kv, "LANG="):
			lang = strings.TrimPrefix(kv, "LANG=")
		}
		out = append(out, kv)
	}
	// GUI-launched apps inherit no locale (or a C/POSIX one). In that locale zsh
	// counts non-ASCII prompt glyphs (➜, ✭) by their byte length, so its cursor
	// lands a few columns left of the real prompt end and typed text overwrites
	// the prompt. Force a UTF-8 LC_CTYPE (or LC_ALL when that is what is set)
	// whenever the effective locale would not be UTF-8.
	effective := lcAll
	if effective == "" {
		effective = lcCtype
	}
	if effective == "" {
		effective = lang
	}
	if !isUTF8Locale(effective) {
		if lcAll != "" {
			out = append(out, "LC_ALL="+defaultUTF8Locale)
		} else {
			out = append(out, "LC_CTYPE="+defaultUTF8Locale)
		}
	}
	out = append(out, "TERM="+defaultTermEnv)
	if !hasColorTerm {
		out = append(out, "COLORTERM="+defaultColorTerm)
	}
	if !hasCLIColor {
		out = append(out, "CLICOLOR=1")
	}
	if disablePager {
		for _, pair := range noPagerEnvVars {
			out = append(out, pair[0]+"="+pair[1])
		}
	}
	return out
}

func (s *Session) readLoop() {
	defer close(s.readDone)
	buf := make([]byte, ptyReadBufSize)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			if _, werr := s.screen.Write(buf[:n]); werr == nil && s.onUpdate != nil {
				s.onUpdate()
			}
		}
		if err != nil {
			// On Linux, reading from PTY master returns EIO once slave closes;
			// EOF and ErrClosed are also expected on shutdown.
			return
		}
	}
}

func (s *Session) waitLoop() {
	err := s.cmd.Wait()
	// Wait briefly for any final buffered bytes to drain through readLoop.
	// Closing ptmx unblocks readLoop if a child inherited the slave fd.
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	s.mu.Lock()
	s.exitErr = err
	s.mu.Unlock()
	s.exitCode.Store(int32(code))
	s.running.Store(false)

	// Drain remaining output before signalling done.
	select {
	case <-s.readDone:
	case <-time.After(200 * time.Millisecond):
		_ = s.ptmx.Close()
		<-s.readDone
	}

	if s.onUpdate != nil {
		s.onUpdate()
	}
	close(s.done)
}

// SendMouse delivers a pointer event to the running program, encoded for the
// mouse tracking mode and format that program has enabled. When the program
// is not listening for mouse events, nothing is written and (0, nil) returned.
func (s *Session) SendMouse(ev MouseEvent) (int, error) {
	if !s.running.Load() || s.isClosed() {
		return 0, nil
	}
	out, err := s.screen.EncodeMouse(ev)
	if err != nil || len(out) == 0 {
		return 0, err
	}
	n, err := s.ptmx.Write(out)
	if err != nil {
		return n, fmt.Errorf("termvt: write mouse event: %w", err)
	}
	return n, nil
}

// WriteInput sends keystrokes or bytes to the running terminal process.
// When the user presses Ctrl+L on the primary screen (not in nvim/htop/less),
// scrollback is cleared immediately so clearing is instant and old output
// never reappears after switching tabs.
func (s *Session) WriteInput(p []byte) (int, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return 0, ErrClosed
	}
	if bytes.IndexByte(p, 0x0c) >= 0 {
		if alt, err := s.screen.IsAltScreen(); err == nil && !alt {
			if err := s.screen.ClearScrollback(); err == nil && s.onUpdate != nil {
				s.onUpdate()
			}
		}
	}
	return s.ptmx.Write(p)
}

// Resize updates both the OS PTY window size and the virtual terminal grid.
func (s *Session) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return errors.New("termvt: resize dimensions must be non-zero")
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if err := pty.Setsize(s.ptmx, &pty.Winsize{Rows: rows, Cols: cols}); err != nil {
		return fmt.Errorf("termvt: resize pty: %w", err)
	}
	return s.screen.Resize(cols, rows)
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return closed
}

// IsEchoOff reports whether the PTY currently has terminal echo disabled
// (e.g. sudo, ssh, or read -s waiting for a password).
func (s *Session) IsEchoOff() bool {
	if !s.running.Load() || s.isClosed() {
		return false
	}
	rawConn, err := s.ptmx.SyscallConn()
	if err != nil {
		return false
	}
	var echoOff bool
	_ = rawConn.Control(func(fd uintptr) {
		echoOff = isPTYEchoOff(int(fd))
	})
	return echoOff
}

// ForegroundProcess returns the base name of the process currently owning the
// PTY foreground process group (e.g. "nvim", "python3", "zsh"), or "".
func (s *Session) ForegroundProcess() string {
	if !s.running.Load() || s.isClosed() {
		return ""
	}
	rawConn, err := s.ptmx.SyscallConn()
	if err != nil {
		return ""
	}
	var name string
	_ = rawConn.Control(func(fd uintptr) {
		name = ptyForegroundProcess(int(fd))
	})
	return name
}

// Title returns the current OSC 0/2 terminal title, or "".
func (s *Session) Title() string {
	title, err := s.screen.Title()
	if err != nil {
		return ""
	}
	return title
}

// Done is closed once the process has exited and its output has been drained.
func (s *Session) Done() <-chan struct{} {
	return s.done
}

// PID returns the child process ID, or 0 if unavailable.
func (s *Session) PID() int {
	if s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Wait blocks until the command finishes and returns its exit code and error.
func (s *Session) Wait() (int, error) {
	<-s.done
	s.mu.Lock()
	err := s.exitErr
	s.mu.Unlock()
	return int(s.exitCode.Load()), err
}

// LiveState returns plain text and process metadata without formatting HTML.
func (s *Session) LiveState() (LiveState, error) {
	plain, err := s.screen.PlainText()
	if err != nil {
		return LiveState{}, err
	}
	title, err := s.screen.Title()
	if err != nil {
		return LiveState{}, err
	}
	return LiveState{
		Plain:      plain,
		Title:      title,
		Foreground: s.ForegroundProcess(),
		EchoOff:    s.IsEchoOff(),
		Running:    s.running.Load(),
	}, nil
}

// PlainText returns only the clean unwrapped plain text of the screen without
// formatting HTML, used for on-demand copy and quote-to-AI actions.
func (s *Session) PlainText() (string, error) {
	return s.screen.PlainText()
}

// RenderSnapshot returns the styled HTML screen and metadata without formatting
// plain text, cutting WASM work for live UI frame pushes.
func (s *Session) RenderSnapshot() (Snapshot, error) {
	sc, err := s.screen.RenderSnapshot()
	if err != nil {
		return Snapshot{}, err
	}
	return s.wrapSnapshot(sc), nil
}

// Snapshot returns the current screen state for both AI and desktop UI.
func (s *Session) Snapshot() (Snapshot, error) {
	sc, err := s.screen.Snapshot()
	if err != nil {
		return Snapshot{}, err
	}
	return s.wrapSnapshot(sc), nil
}

func (s *Session) wrapSnapshot(sc ScreenSnapshot) Snapshot {
	running := s.running.Load()
	return Snapshot{
		Plain:          sc.Plain,
		HTML:           sc.HTML,
		Cursor:         sc.Cursor,
		ScrollbackRows: sc.ScrollbackRows,
		Title:          sc.Title,
		Foreground:     s.ForegroundProcess(),
		Cols:           sc.Cols,
		Rows:           sc.Rows,
		EchoOff:        s.IsEchoOff(),
		Running:        running,
		ExitCode:       int(s.exitCode.Load()),
		MouseTracking:  running && sc.MouseTracking,
		MouseAnyMotion: running && sc.MouseAnyMotion,
	}
}

// Close terminates the running process group (if still alive), waits for I/O
// cleanup and exit notification, and frees the underlying virtual screen.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	if s.running.Load() && s.cmd.Process != nil {
		pid := s.cmd.Process.Pid
		// pty.StartWithSize puts the child in its own session / process group.
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-s.done:
		case <-time.After(closeGracePeriod):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-s.done
		}
	}

	_ = s.ptmx.Close()
	<-s.readDone
	// Always wait for waitLoop to finish so onUpdate never fires after Close returns.
	<-s.done
	return s.screen.Close()
}
