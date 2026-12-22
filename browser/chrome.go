package browser

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// chromeCandidates lists, per platform, where a Chrome/Chromium binary usually
// lives. TACHI_BROWSER_PATH overrides the search entirely.
func chromeCandidates() []string {
	if p := os.Getenv("TACHI_BROWSER_PATH"); p != "" {
		return []string{p}
	}
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		}
	default:
		return []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"microsoft-edge",
		}
	}
}

// findChrome returns the first existing Chrome-like binary.
func findChrome() (string, error) {
	var tried []string
	for _, c := range chromeCandidates() {
		tried = append(tried, c)
		if strings.ContainsRune(c, filepath.Separator) {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c, nil
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no Chrome/Chromium found (set TACHI_BROWSER_PATH); tried: %s", strings.Join(tried, ", "))
}

// chromeMajorVersion returns the browser's major version (e.g. "159") by
// running `<chrome> --version`, or "" when it cannot be determined.
func chromeMajorVersion(chromePath string) string {
	out, err := exec.Command(chromePath, "--version").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return ""
	}
	v := fields[len(fields)-1]
	if i := strings.IndexByte(v, '.'); i > 0 {
		v = v[:i]
	}
	if v == "" {
		return ""
	}
	for _, r := range v {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return v
}

// realisticUserAgent builds a normal headed-Chrome user-agent string so the
// managed browser does not announce itself as HeadlessChrome.
func realisticUserAgent(chromePath string) string {
	major := chromeMajorVersion(chromePath)
	if major == "" {
		return ""
	}
	osPart := "X11; Linux x86_64"
	switch runtime.GOOS {
	case "darwin":
		osPart = "Macintosh; Intel Mac OS X 10_15_7"
	case "windows":
		osPart = "Windows NT 10.0; Win64; x64"
	}
	return fmt.Sprintf("Mozilla/5.0 (%s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36", osPart, major)
}

// launchChrome starts a headless Chrome with its own profile under dir and
// returns the process, its exit channel (closed/signalled when Wait reaps it),
// and the browser-level websocket URL from DevToolsActivePort.
// --remote-debugging-port=0 lets the kernel pick a port and Chrome writes both
// the port and the ws path to that file, so nothing ever opens a fixed
// debugging port.
func launchChrome(chromePath, dir string) (*exec.Cmd, <-chan error, string, error) {
	profile := filepath.Join(dir, "profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return nil, nil, "", fmt.Errorf("create browser profile dir: %w", err)
	}
	portFile := filepath.Join(profile, "DevToolsActivePort")
	_ = os.Remove(portFile)
	reapStaleProfileHolder(profile)

	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--remote-allow-origins=*",
		"--user-data-dir=" + profile,
		// The managed browser has its own profile and must never touch the user's
		// macOS keychain (otherwise Chrome pops a "keychain not found" dialog).
		"--use-mock-keychain",
		"--password-store=basic",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-extensions",
		"--disable-default-apps",
		"--disable-component-update",
		"--disable-blink-features=AutomationControlled",
		// Keep headless windows actively painting and handling input even when
		// multiple scoped windows exist or the host window is backgrounded.
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
		"--disable-background-timer-throttling",
		"--hide-scrollbars",
		"--window-size=1280,800",
		"about:blank",
	}
	// Strip the "HeadlessChrome/..." token out of the user-agent; it is the most
	// direct bot signal a page can read, and Chrome's client hints are already
	// clean (they report "Google Chrome").
	if ua := realisticUserAgent(chromePath); ua != "" {
		args = append(args[:len(args)-1], append([]string{"--user-agent=" + ua}, args[len(args)-1:]...)...)
	}
	cmd := exec.Command(chromePath, args...)
	// Chrome's stderr is chatty; discard it so a broken launch shows up as the
	// timeout below rather than as noise in Tachi's logs.
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, nil, "", fmt.Errorf("start chrome: %w", err)
	}
	// Wait in a goroutine: it reaps the child (so a killed Chrome never stays a
	// zombie) and its result is the only reliable early-exit signal — without it
	// cmd.ProcessState is never set and a Chrome that dies immediately would be
	// waited out for the whole timeout.
	exitCh := make(chan error, 1)
	go func() { exitCh <- cmd.Wait() }()

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if port, wsPath, err := readDevToolsActivePort(portFile); err == nil {
			return cmd, exitCh, fmt.Sprintf("ws://127.0.0.1:%s%s", port, wsPath), nil
		}
		select {
		case exitErr := <-exitCh:
			return nil, nil, "", fmt.Errorf("chrome exited before writing DevToolsActivePort: %v", exitErr)
		default:
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	return nil, nil, "", fmt.Errorf("timed out waiting for Chrome DevToolsActivePort (%s)", portFile)
}

// reapStaleProfileHolder kills a Chrome process that still holds the profile
// lock from a previous Tachi run (quit without closing it). Without this the
// new Chrome silently refuses to start (it hands off to the running instance
// and writes no DevToolsActivePort), and every browser tool times out.
//
// It only kills when the lock's pid is alive AND its command line really
// carries our profile dir, so a recycled pid belonging to something else is
// never touched.
func reapStaleProfileHolder(profile string) {
	link, err := os.Readlink(filepath.Join(profile, "SingletonLock"))
	if err != nil {
		return
	}
	i := strings.LastIndex(link, "-")
	if i < 0 {
		return
	}
	pid, err := strconv.Atoi(link[i+1:])
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil || !strings.Contains(string(out), profile) {
		return
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = p.Kill()
	// SingletonLock is a symlink whose target does not exist on disk, so os.Stat
	// always fails immediately; poll the PID with signal 0 until it is gone, then
	// clear any dangling lock file left behind by SIGKILL.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := p.Signal(syscall.Signal(0)); err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = os.Remove(filepath.Join(profile, "SingletonLock"))
}

func readDevToolsActivePort(path string) (port, wsPath string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var lines []string
	for sc.Scan() {
		lines = append(lines, strings.TrimSpace(sc.Text()))
		if len(lines) == 2 {
			break
		}
	}
	if len(lines) < 2 || lines[0] == "" || lines[1] == "" {
		return "", "", fmt.Errorf("DevToolsActivePort not ready")
	}
	return lines[0], lines[1], nil
}
