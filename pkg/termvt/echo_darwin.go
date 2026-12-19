//go:build darwin

package termvt

import "golang.org/x/sys/unix"

func isPTYEchoOff(fd int) bool {
	t, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return false
	}
	// Password prompts (sudo, ssh, read -s, getpass) disable ECHO while keeping
	// ICANON enabled. Interactive shells (zsh/bash) and full-screen TUIs (vim,
	// htop) disable both ICANON and ECHO so they can handle their own echoing.
	return t.Lflag&unix.ICANON != 0 && t.Lflag&unix.ECHO == 0
}
