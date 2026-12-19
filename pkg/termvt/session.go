//go:build unix

package termvt

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	Command  string
	Args     []string
	Dir      string
	Env      []string
	Cols     uint16
	Rows     uint16
	OnUpdate func()
}

// Snapshot captures both the clean AI view and styled UI view of a terminal.
type Snapshot struct {
	Plain    string      `json:"plain"`
	HTML     string      `json:"html"`
	Cursor   CursorState `json:"cursor"`
	Title    string      `json:"title,omitempty"`
	Cols     uint16      `json:"cols"`
	Rows     uint16      `json:"rows"`
	EchoOff  bool        `json:"echoOff"`
	Running  bool        `json:"running"`
	ExitCode int         `json:"exitCode"`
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
	cmd.Env = ensureTermEnv(opts.Env)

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

func ensureTermEnv(env []string) []string {
	base := env
	if len(base) == 0 {
		base = os.Environ()
	}
	out := make([]string, 0, len(base)+3)
	hasColorTerm := false
	hasCLIColor := false
	for _, kv := range base {
		switch {
		case strings.HasPrefix(kv, "TERM="):
			// Always replace inherited TERM (GUI apps often inherit empty or "dumb").
			continue
		case strings.HasPrefix(kv, "COLORTERM="):
			hasColorTerm = true
		case strings.HasPrefix(kv, "CLICOLOR="):
			hasCLIColor = true
		}
		out = append(out, kv)
	}
	out = append(out, "TERM="+defaultTermEnv)
	if !hasColorTerm {
		out = append(out, "COLORTERM="+defaultColorTerm)
	}
	if !hasCLIColor {
		out = append(out, "CLICOLOR=1")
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
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				// On Linux, reading from PTY master returns EIO once slave closes.
				var errno syscall.Errno
				if !errors.As(err, &errno) || errno != syscall.EIO {
					_ = err
				}
			}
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

// WriteInput sends keystrokes or bytes to the running terminal process.
func (s *Session) WriteInput(p []byte) (int, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return 0, ErrClosed
	}
	return s.ptmx.Write(p)
}

// Resize updates both the OS PTY window size and the virtual terminal grid.
func (s *Session) Resize(cols, rows uint16) error {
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

// IsEchoOff reports whether the PTY currently has terminal echo disabled
// (e.g. sudo, ssh, or read -s waiting for a password).
func (s *Session) IsEchoOff() bool {
	if !s.running.Load() {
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

// Snapshot returns the current screen state for both AI and desktop UI.
func (s *Session) Snapshot() (Snapshot, error) {
	plain, err := s.screen.PlainText()
	if err != nil {
		return Snapshot{}, err
	}
	html, err := s.screen.HTML()
	if err != nil {
		return Snapshot{}, err
	}
	cursor, err := s.screen.Cursor()
	if err != nil {
		return Snapshot{}, err
	}
	title, err := s.screen.Title()
	if err != nil {
		return Snapshot{}, err
	}
	cols, rows := s.screen.Size()
	return Snapshot{
		Plain:    plain,
		HTML:     html,
		Cursor:   cursor,
		Title:    title,
		Cols:     cols,
		Rows:     rows,
		EchoOff:  s.IsEchoOff(),
		Running:  s.running.Load(),
		ExitCode: int(s.exitCode.Load()),
	}, nil
}

// Close terminates the running process group (if still alive), waits for I/O
// cleanup, and frees the underlying virtual screen.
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
	return s.screen.Close()
}
