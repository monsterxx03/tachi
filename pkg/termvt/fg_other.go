//go:build !darwin && !linux

package termvt

func ptyForegroundProcess(_ int) string {
	return ""
}
