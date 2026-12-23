//go:build darwin && !headless

package main

import (
	"os/exec"
	"sync"

	"github.com/monsterxx03/tachi/computer"
)

// 应用目录扫描、Info.plist/本地化名读取、空环境 open 都在 root module 的 computer 包里
// （computer/apps_scan_darwin.go）——桌面启动器和 ComputerLaunchApp 共用同一套。这里留着
// 旧名字的薄封装，launcher.go、启动器面板与它们的测试不用改。

// runningBundle answers ownBundlePath. It is a variable so a test can stand in for the running
// application without being one.
var runningBundle = ownBundlePath

func ownBundlePath() string { return computer.OwnBundlePath() }

func bundleOf(exe string) string { return computer.BundleOf(exe) }

// scanAppBundles lists the installed bundles, with the running bundle passed in from the
// launcher's own variable (tests stand in for it).
func scanAppBundles() []string { return computer.ScanAppBundles(runningBundle()) }

// isOwnBundle reports whether a row is that very bundle: the app itself, already running.
func isOwnBundle(path string) bool {
	own := runningBundle()
	return own != "" && computer.ResolvedPath(path) == computer.ResolvedPath(own)
}

func localizedName(contents string) string { return computer.LocalizedName(contents) }

func bundleRoot(appPath string) string { return computer.BundleRoot(appPath) }

func readAppName(appPath string) (name string, aliases []string, bundleID string, stamp int64) {
	id := computer.ReadAppIdentity(appPath)
	return id.Name, id.Aliases, id.BundleID, id.Stamp
}

func plutilJSON(path string) map[string]any { return computer.PlistJSON(path) }

func plutilJSONValue(path string) any { return computer.PlistJSONValue(path) }

// cleanOpen is the launcher's one way into `open` (empty environment — see computer.CleanOpen).
func cleanOpen(args ...string) *exec.Cmd { return computer.CleanOpen(args...) }

// openApp launches a bundle through LaunchServices — the same call the Finder makes, so an app
// that is already running is brought forward instead of opened twice. A variable so a test can
// see what would be started without starting it.
var openApp = func(path string) error {
	return cleanOpen("-a", path).Run()
}

// plistWorkers is how many bundles are read at once (each read is a subprocess; the System
// Settings pane catalog uses the same concurrency).
const plistWorkers = 8

// readApps reads every bundle's name in parallel. Order follows paths.
func readApps(paths []string) []*launcherApp {
	apps := make([]*launcherApp, len(paths))
	slots := make(chan struct{}, plistWorkers)
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int, path string) {
			defer wg.Done()
			defer func() { <-slots }()
			apps[i] = newLauncherApp(path)
		}(i, path)
	}
	wg.Wait()
	return apps
}
