//go:build !darwin || !cgo

package computer

// 没有 cgo、或者不是 macOS：这组能力不存在。无头宿主（CGO_ENABLED=0）落在这里，
// 所以它没有这组能力是由构建本身决定的，不是靠某个调用点记得判断。

func nativeAvailable() bool { return false }

func nativeStatus() Permissions { return Permissions{} }

func nativeWindows() ([]Window, error) { return nil, ErrUnsupported }

func nativeSnapshot(Window, TreeOptions) (*WindowTree, error) { return nil, ErrUnsupported }

func nativeRefCenter(uint32, string) (float64, float64, error) { return 0, 0, ErrUnsupported }
func nativeRefHasAction(uint32, string, string) bool           { return false }
func nativePressRef(uint32, string) error                      { return ErrUnsupported }
func nativeSetRefValue(uint32, string, string) error           { return ErrUnsupported }
func nativePressMenuItem(int32, []string) error                { return ErrUnsupported }

func nativeClickAt(float64, float64, MouseButton, int) error { return ErrUnsupported }
func nativeDrag(float64, float64, float64, float64) error    { return ErrUnsupported }
func nativeScroll(float64, float64, int, int) error          { return ErrUnsupported }
func nativePressKey(uint16, uint64) error                    { return ErrUnsupported }
func nativeTypeText(string) error                            { return ErrUnsupported }
func nativePostText(int32, string) error                     { return ErrUnsupported }
func nativePressElementAtPoint(Window, float64, float64) (string, error) {
	return "", ErrUnsupported
}
func nativeActivate(Window) error { return ErrUnsupported }

func nativeFrontmostPID() int32              { return 0 }
func nativeFocusedWindowMatches(Window) bool { return false }

func nativeWatchStart() bool { return false }
func nativeWatchRun()        {}
func nativeWatchStop()       {}
func nativeWatchTake() (string, bool) { return "", false }
func nativeWatchReanchor()   {}

func PasteText(string) error { return ErrUnsupported }

func nativeWindowFingerprint(Window) (uint64, error) { return 0, ErrUnsupported }

func nativeSetWindowFrame(Window, bool, float64, float64, bool, float64, float64) error {
	return ErrUnsupported
}

func nativeVirtualDisplayAvailable() bool                     { return false }
func nativeVirtualDisplayStart(int, int, int) (uint32, error) { return 0, ErrUnsupported }
func nativeVirtualDisplayStop()                               {}
func nativeVirtualDisplayAlive(uint32) bool                   { return false }
func nativeVirtualDisplayBounds(uint32) Bounds                { return Bounds{} }

func nativeDisplayCaptureAvailable() bool                            { return false }
func nativeCaptureDisplayJPEG(uint32, int, int, int) ([]byte, error) { return nil, ErrUnsupported }
func nativeCaptureWindowJPEG(uint32, int, int, int) ([]byte, error)  { return nil, ErrUnsupported }
func nativeCaptureWindowLuma(uint32, int, int) ([]byte, error)       { return nil, ErrUnsupported }
