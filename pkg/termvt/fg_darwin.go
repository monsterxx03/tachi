//go:build darwin

package termvt

import (
	"bytes"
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
	raw := make([]byte, len(kp.Proc.P_comm))
	for i, c := range kp.Proc.P_comm {
		raw[i] = byte(c)
	}
	if idx := bytes.IndexByte(raw, 0); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(string(raw))
}
