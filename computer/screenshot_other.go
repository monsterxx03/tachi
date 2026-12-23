//go:build !darwin

package computer

// Screenshot is unimplemented off macOS.
func Screenshot(uint32) ([]byte, error) { return nil, ErrUnsupported }
