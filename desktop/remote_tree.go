package main

// 远端的文件树与文件预览：协议里本来就有（手机端的文件页用的就是这三个端点），这里只是桌面
// 作为客户端去读 —— 列一层目录、读一份文件，没有写、没有 diff、没有 git 状态。
//
// 路径永远是**那台机器上**的绝对路径：桌面这一侧的对话框/打开文件都没有意义（文件不在这台
// 机器上），所以这里的调用只回答数据，不碰本机的文件系统。

import (
	"context"
	"net/http"
	"net/url"
)

// RemoteFilePreviewVO is PreviewFile's answer about a file on ANOTHER machine: the same fields a
// local FilePreviewVO has (the preview column's FileBody renders the text kinds of both), plus
// DataURL — an image's bytes inline, because the webview has no /local route for the other
// machine's tree. HTML rides in Text and is drawn sandboxed via srcDoc; a PDF is not previewable
// here and the page says so.
type RemoteFilePreviewVO struct {
	Path        string     `json:"path"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Size        int64      `json:"size"`
	Language    string     `json:"language"`
	Previewable bool       `json:"previewable"`
	Text        string     `json:"text"`
	Rows        [][]string `json:"rows"`
	Truncated   bool       `json:"truncated"`
	Error       string     `json:"error"`
	DataURL     string     `json:"dataUrl,omitempty"`
}

// RemoteRoots reads the other machine's workspace roots for one session (GET /roots) and answers
// them in the desktop tree's own shape, so the remote page can mount the same tree column.
func (s *AgentService) RemoteRoots(hostID, sessionID string) (SessionRootsVO, string) {
	var empty SessionRootsVO
	e, _, why := s.remoteEndpoint(hostID)
	if why != "" {
		return empty, why
	}
	var out struct {
		Primary string `json:"primary"`
		Roots   []struct {
			Path   string `json:"path"`
			Label  string `json:"label"`
			Exists bool   `json:"exists"`
		} `json:"roots"`
	}
	if err := e.call(context.Background(), http.MethodGet, sessionPath(sessionID, "/roots"), nil, &out); err != nil {
		return empty, remoteReason(err)
	}
	vo := SessionRootsVO{Primary: out.Primary, Additional: []SessionRootVO{}}
	for _, r := range out.Roots {
		if r.Path == "" || r.Path == out.Primary {
			continue
		}
		vo.Additional = append(vo.Additional, SessionRootVO{Path: r.Path, Label: r.Label, Exists: r.Exists})
	}
	return vo, ""
}

// RemoteListDir lists ONE directory of the other machine's session workspace (GET /tree). The
// endpoint answers the same DirListingVO shape the local tree uses (same containment rule, same
// sort, same ignored marks), so the frontend rows are the same rows.
func (s *AgentService) RemoteListDir(hostID, sessionID, path string) (DirListingVO, string) {
	var empty DirListingVO
	e, _, why := s.remoteEndpoint(hostID)
	if why != "" {
		return empty, why
	}
	q := url.Values{}
	q.Set("path", path)
	var out DirListingVO
	if err := e.call(context.Background(), http.MethodGet, sessionPath(sessionID, "/tree")+"?"+q.Encode(), nil, &out); err != nil {
		return empty, remoteReason(err)
	}
	if out.Entries == nil {
		out.Entries = []FileNodeVO{}
	}
	return out, ""
}

// RemotePreviewFile reads one file from the other machine (GET /preview returns its bytes) and
// describes it in the same kind table the local preview uses. `path` is that machine's absolute
// path (relative ones resolve against its primary root on the server side).
func (s *AgentService) RemotePreviewFile(hostID, sessionID, path string) (RemoteFilePreviewVO, string) {
	var empty RemoteFilePreviewVO
	e, _, why := s.remoteEndpoint(hostID)
	if why != "" {
		return empty, why
	}
	q := url.Values{}
	q.Set("path", path)
	data, err := e.callBytes(context.Background(), http.MethodGet, sessionPath(sessionID, "/preview")+"?"+q.Encode(), nil, "")
	if err != nil {
		return empty, remoteReason(err)
	}
	return previewFromBytes(path, data), ""
}
