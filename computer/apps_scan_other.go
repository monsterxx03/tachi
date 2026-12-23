//go:build !darwin

package computer

import "path/filepath"

// 非 macOS：没有应用包目录可扫（桌面启动器在 Linux 上本来也是空列表）。

func ScanAppBundles(string) []string { return nil }

func IsDirOrLink(string) bool { return false }

func ResolvedPath(path string) string { return path }

func BundleOf(string) string { return "" }

func OwnBundlePath() string { return "" }

func LocalizedName(string) string { return "" }

func BundleRoot(appPath string) string { return filepath.Join(appPath, "Contents") }

func ReadAppIdentity(appPath string) AppIdentity { return AppIdentity{Name: appPath} }

func PlistJSON(string) map[string]any { return nil }

func PlistJSONValue(string) any { return nil }

func InstalledApps() ([]AppInfo, error) { return nil, ErrUnsupported }

func LaunchApp(AppInfo, bool) error { return ErrUnsupported }
