//go:build !darwin && !linux

package termvt

func isPTYEchoOff(_ int) bool {
	return false
}
