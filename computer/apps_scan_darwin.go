//go:build darwin

package computer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// appDirs is where macOS keeps the applications a person launches — the desktop launcher's
// directory list does not live anywhere else.
func appDirs() []string {
	dirs := []string{
		"/Applications",
		"/Applications/Utilities",
		"/System/Applications",
		"/System/Applications/Utilities",
		// The system's own odds and ends: 钥匙串访问, 无线诊断, 归档实用工具, 关于本机…
		"/System/Library/CoreServices/Applications",
	}
	if home, err := os.UserHomeDir(); err == nil {
		// ~/Applications is where an app installed without an installer lands.
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return dirs
}

// systemBundles are the apps that live somewhere no directory scan can find (Finder).
var systemBundles = []string{
	"/System/Library/CoreServices/Finder.app",
}

// ScanAppBundles lists the .app bundles in those directories, plus the running bundle (ownBundle,
// passed in by the caller so the launcher can stand in for the running app in tests) and the
// systemBundles above. Two directories can name the same bundle through a symlink, so the result
// is de-duplicated by resolved path — the same app must never take two rows.
func ScanAppBundles(ownBundle string) []string {
	seen := make(map[string]bool)
	var paths []string
	if own := ownBundle; own != "" && IsDirOrLink(own) {
		seen[ResolvedPath(own)] = true
		paths = append(paths, own)
	}
	for _, path := range systemBundles {
		if IsDirOrLink(path) {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	for _, dir := range appDirs() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".app") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if !IsDirOrLink(path) {
				continue
			}
			resolved := ResolvedPath(path)
			if seen[resolved] {
				continue
			}
			seen[resolved] = true
			paths = append(paths, path)
		}
	}
	return paths
}

// IsDirOrLink reports whether path is a directory, following a symlink or not.
func IsDirOrLink(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// ResolvedPath is path with its symlinks followed, or path itself when that cannot be done.
func ResolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// BundleOf walks up from an executable to the .app that contains it — the innermost one.
func BundleOf(exe string) string {
	for dir := filepath.Dir(exe); ; {
		if strings.HasSuffix(dir, ".app") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// OwnBundlePath is the bundle this process is running from, or "" when it is not inside one.
func OwnBundlePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return BundleOf(ResolvedPath(exe))
}

// localizations are the Chinese resources to read a bundle's localized name from, in order.
var localizations = []string{"zh-Hans.lproj", "zh_CN.lproj"}

// LoctableLanguages are the keys a Chinese name sits under in Resources/InfoPlist.loctable —
// the system's own applications use this shape (Notes/备忘录): the key is the old-style zh_CN.
// 桌面启动器的系统设置面板也读这张表，所以它是导出的。
var LoctableLanguages = []string{"zh_CN"}

// LocalizedName is the Chinese name a bundle gives itself, from whichever of those two shapes it
// uses, or "" when it has neither. contents is the bundle's Contents (or WrappedBundle) directory.
func LocalizedName(contents string) string {
	resources := filepath.Join(contents, "Resources")
	for _, lproj := range localizations {
		if name := bundleNameOf(PlistJSON(filepath.Join(resources, lproj, "InfoPlist.strings"))); name != "" {
			return name
		}
	}
	table := PlistJSON(filepath.Join(resources, "InfoPlist.loctable"))
	for _, language := range LoctableLanguages {
		entry, ok := table[language].(map[string]any)
		if !ok {
			continue
		}
		if name := bundleNameOf(entry); name != "" {
			return name
		}
	}
	return ""
}

// bundleNameOf picks a display name out of a bundle's name fields.
func bundleNameOf(fields map[string]any) string {
	return firstNonEmpty(stringField(fields, "CFBundleDisplayName"), stringField(fields, "CFBundleName"))
}

// BundleRoot is the directory holding a bundle's Info.plist: Contents/, or WrappedBundle/ for an
// app ported from the iOS App Store (小宇宙.app and others have no Contents/ at all).
func BundleRoot(appPath string) string {
	for _, candidate := range []string{"Contents", "WrappedBundle"} {
		root := filepath.Join(appPath, candidate)
		if isFile(filepath.Join(root, "Info.plist")) {
			return root
		}
	}
	return filepath.Join(appPath, "Contents")
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ReadAppIdentity resolves what to CALL a bundle, plus the other names it answers to.
//
// The display name is the localized one when there is one, else Info.plist's, else the file name.
// Every other candidate becomes an alias, so 微信/WeChat/WeChat.app all find the same row. Stamp is
// the Info.plist's modification time, which is what the cache compares to notice an app update.
func ReadAppIdentity(appPath string) AppIdentity {
	contents := BundleRoot(appPath)
	infoPath := filepath.Join(contents, "Info.plist")
	var id AppIdentity
	if info, err := os.Stat(infoPath); err == nil {
		id.Stamp = info.ModTime().UnixNano()
	}

	base := strings.TrimSuffix(filepath.Base(appPath), ".app")
	info := PlistJSON(infoPath)
	name := bundleNameOf(info)
	id.BundleID = stringField(info, "CFBundleIdentifier")
	if zh := LocalizedName(contents); zh != "" {
		name = zh
	}
	if name == "" {
		name = base
	}
	id.Name = name
	for _, candidate := range []string{base, bundleNameOf(info)} {
		if candidate == "" || candidate == name {
			continue
		}
		duplicate := false
		for _, existing := range id.Aliases {
			if strings.EqualFold(existing, candidate) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			id.Aliases = append(id.Aliases, candidate)
		}
	}
	return id
}

// PlistJSON decodes a plist (binary or XML, Info.plist and .strings alike) through the system's
// own reader: `plutil -convert json` turns either into one shape.
func PlistJSON(path string) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), plistTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "plutil", "-convert", "json", "-o", "-", path).Output()
	if err != nil {
		return nil
	}
	var decoded map[string]any
	if json.Unmarshal(out, &decoded) != nil {
		return nil
	}
	return decoded
}

// PlistJSONValue is PlistJSON for a plist whose top level is not a dictionary.
func PlistJSONValue(path string) any {
	ctx, cancel := context.WithTimeout(context.Background(), plistTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "plutil", "-convert", "json", "-o", "-", path).Output()
	if err != nil {
		return nil
	}
	var decoded any
	if json.Unmarshal(out, &decoded) != nil {
		return nil
	}
	return decoded
}

// plistTimeout bounds one plutil call.
const plistTimeout = 5 * time.Second

// plistWorkers is how many bundles are read at once (each read is a subprocess).
const plistWorkers = 8

// CleanOpen is the one way into `open`, and the empty environment is the point of it:
// LaunchServices hands the caller's environment to the app it starts, so an inherited one would
// put this process's keys and proxy settings into every app picked from the launcher or launched
// by ComputerLaunchApp. Empty is what a double-click in the Finder delivers.
func CleanOpen(args ...string) *exec.Cmd {
	cmd := exec.Command("open", args...)
	cmd.Env = []string{}
	return cmd
}

// InstalledApps lists the installed .app bundles (standard folders + Finder + the running bundle),
// reading each one's localized name and identifier. Symlinked duplicates are de-duplicated; the
// name is what the user sees in Finder (「备忘录」 rather than "Notes"), so a Chinese name matches.
func InstalledApps() ([]AppInfo, error) {
	paths := ScanAppBundles(OwnBundlePath())
	identities := readAppIdentities(paths)
	out := make([]AppInfo, len(paths))
	for i, p := range paths {
		id := identities[i]
		out[i] = AppInfo{Name: id.Name, Aliases: id.Aliases, Bundle: id.BundleID, Path: p}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// readAppIdentities reads every bundle's identity in parallel, preserving path order.
func readAppIdentities(paths []string) []AppIdentity {
	out := make([]AppIdentity, len(paths))
	slots := make(chan struct{}, plistWorkers)
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int, path string) {
			defer wg.Done()
			defer func() { <-slots }()
			out[i] = ReadAppIdentity(path)
		}(i, path)
	}
	wg.Wait()
	return out
}

// LaunchApp opens (or activates) an application bundle through `open -a` with an empty
// environment (see CleanOpen) — the same path the launcher takes, and an app already running is
// brought forward instead of opened twice. It returns once the request has been handed over.
//
// background=true 走 `open -g -a`：启动不会把新应用带到前台（不抢用户焦点）——
// config computer.background_only 打开时用这个，否则 `open -a` 会把焦点抢走。
func LaunchApp(app AppInfo, background bool) error {
	if app.Path == "" {
		return fmt.Errorf("computer: application %q has no path", app.Name)
	}
	var err error
	if background {
		err = CleanOpen("-g", "-a", app.Path).Run()
	} else {
		err = CleanOpen("-a", app.Path).Run()
	}
	if err != nil {
		return fmt.Errorf("could not launch %s: %w", app.Name, err)
	}
	return nil
}

func stringField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
