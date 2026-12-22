package browser

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxRecentDownloads = 10

// DownloadInfo describes a file download tracked by the managed browser.
type DownloadInfo struct {
	ID            string  `json:"id"`
	Filename      string  `json:"filename"`
	URL           string  `json:"url"`
	Path          string  `json:"path,omitempty"`
	State         string  `json:"state"` // inProgress | completed | canceled
	ReceivedBytes float64 `json:"receivedBytes"`
	TotalBytes    float64 `json:"totalBytes"`
	dismissed     bool
	lastNotify    time.Time
}

// DownloadDir returns the directory where the managed browser saves downloads.
func (m *Manager) DownloadDir() string {
	return filepath.Join(m.dir, "downloads")
}

func (m *Manager) configureDownloadsLocked(conn *cdpConn, attached bool) {
	if attached {
		// Do not override the user's daily Chrome download directory; only
		// observe download events.
		_ = conn.call("", "Browser.setDownloadBehavior", map[string]any{
			"behavior":      "default",
			"eventsEnabled": true,
		}, nil)
		return
	}
	dlDir := m.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		return
	}
	_ = conn.call("", "Browser.setDownloadBehavior", map[string]any{
		"behavior":      "allow",
		"downloadPath":  dlDir,
		"eventsEnabled": true,
	}, nil)
}

func (m *Manager) onDownloadWillBegin(guid, url, filename string) {
	if guid == "" {
		return
	}
	if filename == "" {
		filename = "download"
	}
	m.dlMu.Lock()
	dl := m.findDownloadLocked(guid)
	if dl == nil {
		dl = &DownloadInfo{ID: guid}
		m.downloads = append(m.downloads, dl)
		if len(m.downloads) > maxRecentDownloads {
			m.downloads = m.downloads[len(m.downloads)-maxRecentDownloads:]
		}
	}
	dl.Filename = filename
	dl.URL = url
	dl.State = "inProgress"
	dl.dismissed = false
	dl.lastNotify = time.Now()
	m.dlMu.Unlock()
	m.notifyState()
}

func (m *Manager) onDownloadProgress(guid string, totalBytes, receivedBytes float64, state, filePath string) {
	if guid == "" {
		return
	}
	notify := false
	m.dlMu.Lock()
	dl := m.findDownloadLocked(guid)
	if dl == nil {
		dl = &DownloadInfo{ID: guid, Filename: filepath.Base(filePath)}
		m.downloads = append(m.downloads, dl)
		if len(m.downloads) > maxRecentDownloads {
			m.downloads = m.downloads[len(m.downloads)-maxRecentDownloads:]
		}
	}
	prevState := dl.State
	dl.TotalBytes = totalBytes
	dl.ReceivedBytes = receivedBytes
	if state != "" {
		dl.State = state
	}
	if filePath != "" {
		dl.Path = filePath
		if dl.Filename == "" || dl.Filename == "download" {
			dl.Filename = filepath.Base(filePath)
		}
	} else if dl.State == "completed" && dl.Path == "" && dl.Filename != "" {
		dl.Path = filepath.Join(m.DownloadDir(), dl.Filename)
	}
	if dl.State != prevState || time.Since(dl.lastNotify) >= 250*time.Millisecond {
		dl.lastNotify = time.Now()
		notify = true
	}
	m.dlMu.Unlock()
	if notify {
		m.notifyState()
	}
}

func (m *Manager) findDownloadLocked(id string) *DownloadInfo {
	for _, d := range m.downloads {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// Downloads returns all tracked downloads (newest first).
func (m *Manager) Downloads() []DownloadInfo {
	return m.listDownloads(true)
}

func (m *Manager) visibleDownloads() []DownloadInfo {
	return m.listDownloads(false)
}

func (m *Manager) listDownloads(includeDismissed bool) []DownloadInfo {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	if len(m.downloads) == 0 {
		return nil
	}
	var out []DownloadInfo
	for i := len(m.downloads) - 1; i >= 0; i-- {
		if includeDismissed || !m.downloads[i].dismissed {
			out = append(out, *m.downloads[i])
		}
	}
	return out
}

// DismissDownload hides a download item from the browser panel shelf (without
// deleting the file on disk).
func (m *Manager) DismissDownload(id string) {
	m.dlMu.Lock()
	changed := false
	for _, d := range m.downloads {
		if id == "" || d.ID == id {
			if !d.dismissed {
				d.dismissed = true
				changed = true
			}
		}
	}
	m.dlMu.Unlock()
	if changed {
		m.notifyState()
	}
}

// FormatDownloads formats tracked downloads for BrowserSnapshot(mode="downloads").
func (m *Manager) FormatDownloads() string {
	list := m.Downloads()
	if len(list) == 0 {
		return "(no downloads)"
	}
	var b strings.Builder
	for _, d := range list {
		fmt.Fprintf(&b, "- %s [%s]", d.Filename, d.State)
		if d.Path != "" {
			fmt.Fprintf(&b, " -> %s", d.Path)
		} else if d.ReceivedBytes > 0 {
			if d.TotalBytes > 0 {
				fmt.Fprintf(&b, " (%.0f / %.0f bytes)", d.ReceivedBytes, d.TotalBytes)
			} else {
				fmt.Fprintf(&b, " (%.0f bytes)", d.ReceivedBytes)
			}
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// downloadSnapshot captures the current state of each download ID so Act can
// report downloads that started or completed while actions ran.
func (m *Manager) downloadSnapshot() map[string]string {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	snap := make(map[string]string, len(m.downloads))
	for _, d := range m.downloads {
		snap[d.ID] = d.State
	}
	return snap
}

func (m *Manager) formatNewDownloads(before map[string]string) string {
	m.dlMu.Lock()
	defer m.dlMu.Unlock()
	var lines []string
	for _, d := range m.downloads {
		prev, existed := before[d.ID]
		if !existed || prev != d.State {
			line := fmt.Sprintf("[Download %s] %s", d.State, d.Filename)
			if d.Path != "" {
				line += " -> " + d.Path
			}
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
