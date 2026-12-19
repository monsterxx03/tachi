//go:build darwin

package termvt

import (
	"strings"

	"golang.org/x/sys/unix"
)

func ptyForegroundProcess(fd int) string {
	pgid, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil || pgid <= 0 {
		return ""
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pgid)
	if err != nil || kp == nil {
		return ""
	}
	raw := kp.Proc.P_comm[:]
	buf := make([]byte, 0, len(raw))
	for _, c := range raw {
		if c == 0 {
			break
		}
		buf = append(buf, byte(c))
	}
	return strings.TrimSpace(string(buf))
}
