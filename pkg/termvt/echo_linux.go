//go:build linux

package termvt

import "golang.org/x/sys/unix"

func isPTYEchoOff(fd int) bool {
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return false
	}
	return t.Lflag&unix.ECHO == 0
}
