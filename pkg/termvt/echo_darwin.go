//go:build darwin

package termvt

import "golang.org/x/sys/unix"

func isPTYEchoOff(fd int) bool {
	t, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return false
	}
	return t.Lflag&unix.ECHO == 0
}
