package termvt

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestScreen_ProgressBarColorsAndTitle(t *testing.T) {
	sc, err := NewScreen(80, 24)
	require.NoError(t, err)
	defer sc.Close()

	// Feed ANSI colored progress bar that overwrites the same line with \r + ESC[2K,
	// plus an OSC 2 title update.
	stream := "\x1b]2;build-check\x07" +
		"\x1b[33mBuilding 10%\x1b[0m\r\x1b[2K" +
		"\x1b[33mBuilding 50%\x1b[0m\r\x1b[2K" +
		"\x1b[1;32mBuild OK 100%\x1b[0m\r\n"

	n, err := sc.Write([]byte(stream))
	require.NoError(t, err)
	require.Equal(t, len(stream), n)

	plain, err := sc.PlainText()
	require.NoError(t, err)
	require.Equal(t, "Build OK 100%", strings.TrimSpace(plain))
	require.NotContains(t, plain, "10%")
	require.NotContains(t, plain, "50%")
	require.NotContains(t, plain, "\x1b[")

	htmlOut, err := sc.HTML()
	require.NoError(t, err)
	require.Contains(t, htmlOut, "Build OK 100%")
	require.Contains(t, htmlOut, "color: var(--vt-palette-")

	vtOut, err := sc.VT()
	require.NoError(t, err)
	require.Contains(t, vtOut, "Build OK 100%")

	title, err := sc.Title()
	require.NoError(t, err)
	require.Equal(t, "build-check", title)

	cur, err := sc.Cursor()
	require.NoError(t, err)
	require.Equal(t, uint16(0), cur.X)
	require.Equal(t, uint16(1), cur.Y)
	require.True(t, cur.Visible)

	require.NoError(t, sc.Resize(100, 30))
	cols, rows := sc.Size()
	require.Equal(t, uint16(100), cols)
	require.Equal(t, uint16(30), rows)

	snap, err := sc.Snapshot()
	require.NoError(t, err)
	require.Equal(t, uint16(100), snap.Cols)
	require.Equal(t, uint16(30), snap.Rows)
	require.Equal(t, "build-check", snap.Title)
	require.Contains(t, snap.Plain, "Build OK 100%")
	require.Contains(t, snap.HTML, "Build OK 100%")
}

func TestSession_RealCommandAndFinalSnapshot(t *testing.T) {
	var updates atomic.Int32
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", `printf '\033[33mstep 1\033[0m\r\033[2K\033[32mstep done\033[0m\n'`},
		Cols:    80,
		Rows:    24,
		OnUpdate: func() {
			updates.Add(1)
		},
	})
	require.NoError(t, err)
	defer sess.Close()

	code, err := sess.Wait()
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.Greater(t, updates.Load(), int32(0))

	// Snapshot stays readable after process exits.
	snap, err := sess.Snapshot()
	require.NoError(t, err)
	require.False(t, snap.Running)
	require.Equal(t, 0, snap.ExitCode)
	require.Equal(t, "step done", strings.TrimSpace(snap.Plain))
	require.NotContains(t, snap.Plain, "step 1")
	require.Contains(t, snap.HTML, "step done")
	require.Contains(t, snap.HTML, "color: var(--vt-palette-")
}

func TestSession_InteractiveTakeover(t *testing.T) {
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", `printf 'Continue (yes/no)? '; read ans; printf 'RESULT:%s\n' "$ans"`},
		Cols:    80,
		Rows:    24,
	})
	require.NoError(t, err)
	defer sess.Close()

	require.Eventually(t, func() bool {
		snap, serr := sess.Snapshot()
		return serr == nil && strings.Contains(snap.Plain, "Continue (yes/no)?")
	}, 5*time.Second, 25*time.Millisecond)

	_, err = sess.WriteInput([]byte("yes\n"))
	require.NoError(t, err)

	code, err := sess.Wait()
	require.NoError(t, err)
	require.Equal(t, 0, code)

	snap, err := sess.Snapshot()
	require.NoError(t, err)
	require.Contains(t, snap.Plain, "RESULT:yes")
}

func TestSession_PasswordEchoOffDetection(t *testing.T) {
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", `stty -echo; printf 'Password: '; read secret; stty echo; printf '\nOK len=%d\n' "${#secret}"`},
		Cols:    80,
		Rows:    24,
	})
	require.NoError(t, err)
	defer sess.Close()

	require.Eventually(t, func() bool {
		snap, serr := sess.Snapshot()
		return serr == nil && strings.Contains(snap.Plain, "Password:") && snap.EchoOff
	}, 5*time.Second, 25*time.Millisecond)

	_, err = sess.WriteInput([]byte("topsecret\n"))
	require.NoError(t, err)

	code, err := sess.Wait()
	require.NoError(t, err)
	require.Equal(t, 0, code)

	snap, err := sess.Snapshot()
	require.NoError(t, err)
	require.Contains(t, snap.Plain, "OK len=9")
	require.NotContains(t, snap.Plain, "topsecret")
}

func TestSession_RawModeDoesNotTriggerPasswordEchoOff(t *testing.T) {
	// Interactive shells (zsh/bash) and TUIs (vim/htop) disable both ICANON and
	// ECHO while managing their own line editing. They must NOT trigger EchoOff.
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", `stty -icanon -echo; printf 'RAW_READY\n'; sleep 30`},
		Cols:    80,
		Rows:    24,
	})
	require.NoError(t, err)
	defer sess.Close()

	require.Eventually(t, func() bool {
		snap, serr := sess.Snapshot()
		return serr == nil && strings.Contains(snap.Plain, "RAW_READY")
	}, 5*time.Second, 25*time.Millisecond)

	snap, err := sess.Snapshot()
	require.NoError(t, err)
	require.False(t, snap.EchoOff, "raw/cbreak mode (-icanon -echo) must not be misclassified as a password prompt")
}

func TestScreen_ScrollbackRowsTracksViewportOffset(t *testing.T) {
	sc, err := NewScreen(40, 6)
	require.NoError(t, err)
	defer sc.Close()

	_, err = sc.Write([]byte("line1\r\nline2"))
	require.NoError(t, err)
	sb, err := sc.ScrollbackRows()
	require.NoError(t, err)
	require.Equal(t, uint32(0), sb)

	// Push 5 lines into scrollback, then clear active viewport.
	_, err = sc.Write([]byte("\r\n3\r\n4\r\n5\r\n6\r\n7\r\n8\r\n9\r\n10\r\n11\x1b[2J\x1b[H$ "))
	require.NoError(t, err)
	sb, err = sc.ScrollbackRows()
	require.NoError(t, err)
	require.Equal(t, uint32(5), sb)
	cur, err := sc.Cursor()
	require.NoError(t, err)
	require.Equal(t, uint16(2), cur.X)
	require.Equal(t, uint16(0), cur.Y)

	// Alt screen has zero scrollback.
	_, err = sc.Write([]byte("\x1b[?1049h\x1b[3;5Hhi"))
	require.NoError(t, err)
	sb, err = sc.ScrollbackRows()
	require.NoError(t, err)
	require.Equal(t, uint32(0), sb)
	alt, err := sc.IsAltScreen()
	require.NoError(t, err)
	require.True(t, alt)

	// Leaving alt screen restores primary scrollback; ClearScrollback drops it cleanly.
	_, err = sc.Write([]byte("\x1b[?1049l"))
	require.NoError(t, err)
	alt, err = sc.IsAltScreen()
	require.NoError(t, err)
	require.False(t, alt)
	sb, err = sc.ScrollbackRows()
	require.NoError(t, err)
	require.Equal(t, uint32(5), sb)
	require.NoError(t, sc.ClearScrollback())
	sb, err = sc.ScrollbackRows()
	require.NoError(t, err)
	require.Equal(t, uint32(0), sb)
}

func TestSession_ColorEnvOverridesDumbTerm(t *testing.T) {
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", `printf 'TERM=%s COLORTERM=%s CLICOLOR=%s\n' "$TERM" "$COLORTERM" "$CLICOLOR"`},
		Env:     []string{"PATH=/usr/bin:/bin", "TERM=dumb"},
		Cols:    80,
		Rows:    24,
	})
	require.NoError(t, err)
	defer sess.Close()

	code, err := sess.Wait()
	require.NoError(t, err)
	require.Equal(t, 0, code)

	snap, err := sess.Snapshot()
	require.NoError(t, err)
	require.Equal(t, "TERM=xterm-256color COLORTERM=truecolor CLICOLOR=1", strings.TrimSpace(snap.Plain))
}

func TestSession_InjectsUTF8LocaleWhenMissingOrC(t *testing.T) {
	run := func(env []string) string {
		t.Helper()
		sess, err := Start(context.Background(), StartOptions{
			Command: "/bin/sh",
			Args:    []string{"-c", `printf 'LC_ALL=%s LC_CTYPE=%s LANG=%s' "$LC_ALL" "$LC_CTYPE" "$LANG"`},
			Env:     env,
			Cols:    120,
			Rows:    24,
		})
		require.NoError(t, err)
		defer sess.Close()
		code, err := sess.Wait()
		require.NoError(t, err)
		require.Equal(t, 0, code)
		snap, err := sess.Snapshot()
		require.NoError(t, err)
		return strings.TrimSpace(snap.Plain)
	}

	// No locale at all (a GUI-launched app) and an explicit C locale both get a
	// UTF-8 LC_CTYPE; a real UTF-8 LANG is left alone.
	base := []string{"PATH=/usr/bin:/bin"}
	require.Equal(t, "LC_ALL= LC_CTYPE="+defaultUTF8Locale+" LANG=", run(base))
	require.Equal(t, "LC_ALL= LC_CTYPE="+defaultUTF8Locale+" LANG=C", run([]string{"PATH=/usr/bin:/bin", "LANG=C"}))
	require.Equal(t, "LC_ALL= LC_CTYPE= LANG=en_US.UTF-8", run([]string{"PATH=/usr/bin:/bin", "LANG=en_US.UTF-8"}))
}

func TestSession_DisablePagerOverridesInheritedPagers(t *testing.T) {
	sess, err := Start(context.Background(), StartOptions{
		Command:      "/bin/sh",
		Args:         []string{"-c", `printf 'PAGER=%s GIT_PAGER=%s MANPAGER=%s AWS_PAGER=<%s>\n' "$PAGER" "$GIT_PAGER" "$MANPAGER" "$AWS_PAGER"`},
		Env:          []string{"PATH=/usr/bin:/bin", "PAGER=less", "GIT_PAGER=delta", "MANPAGER=less", "AWS_PAGER=less"},
		Cols:         120,
		Rows:         24,
		DisablePager: true,
	})
	require.NoError(t, err)
	defer sess.Close()

	code, err := sess.Wait()
	require.NoError(t, err)
	require.Equal(t, 0, code)

	snap, err := sess.Snapshot()
	require.NoError(t, err)
	require.Equal(t, "PAGER=cat GIT_PAGER=cat MANPAGER=cat AWS_PAGER=<>", strings.TrimSpace(snap.Plain))
}

func TestSession_CloseStopsRunningProcess(t *testing.T) {
	sess, err := Start(context.Background(), StartOptions{
		Command: "/bin/sh",
		Args:    []string{"-c", "echo started; sleep 30"},
		Cols:    80,
		Rows:    24,
	})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		snap, serr := sess.Snapshot()
		return serr == nil && strings.Contains(snap.Plain, "started")
	}, 5*time.Second, 25*time.Millisecond)

	require.Eventually(t, func() bool {
		fg := sess.ForegroundProcess()
		return fg == "sleep" || fg == "sh" || fg == "bash"
	}, 2*time.Second, 25*time.Millisecond)

	start := time.Now()
	require.NoError(t, sess.Close())
	require.Less(t, time.Since(start), 3*time.Second)

	_, err = sess.Snapshot()
	require.ErrorIs(t, err, ErrClosed)
}
