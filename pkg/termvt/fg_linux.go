//go:build linux

package termvt

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func ptyForegroundProcess(fd int) string {
	pgid, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil || pgid <= 0 {
		return ""
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pgid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
