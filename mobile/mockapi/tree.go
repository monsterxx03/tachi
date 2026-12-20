package main

import (
	"net/http"
	"strings"
)

// 假服务端的文件树：一棵写在内存里的小树，让手机端把「浏览 → 进目录 → 点文件预览」整条路
// 在模拟器 / 网页预览里走一遍。真实服务端的 /roots 和 /tree 读的是会话的工作目录。
const mockTreeRoot = "/mock/workspace/tachi"

func node(name string, isDir bool, size int64) map[string]any {
	p := mockTreeRoot + "/" + name
	m := map[string]any{"name": name, "path": p, "isDir": isDir}
	if size > 0 {
		m["size"] = size
	}
	return m
}

func nodeIn(dir, name string, isDir bool, size int64) map[string]any {
	m := map[string]any{"name": name, "path": mockTreeRoot + "/" + dir + "/" + name, "isDir": isDir}
	if size > 0 {
		m["size"] = size
	}
	return m
}

var mockTree = map[string][]map[string]any{
	mockTreeRoot: {
		node("docs", true, 0),
		node("src", true, 0),
		node("README.md", false, 428),
		node("go.mod", false, 96),
	},
	mockTreeRoot + "/docs": {
		nodeIn("docs", "design.md", false, 1204),
	},
	mockTreeRoot + "/src": {
		nodeIn("src", "main.go", false, 1830),
		nodeIn("src", "ui.tsx", false, 2411),
	},
}

var mockFileBodies = map[string]string{
	mockTreeRoot + "/README.md":      "# tachi\n\n在手机上翻文件树的示例仓库。\n\n- 点文件夹进下一层\n- 点文件直接预览\n",
	mockTreeRoot + "/go.mod":         "module example.com/demo\n\ngo 1.24\n",
	mockTreeRoot + "/docs/design.md": "# 设计\n\n文件树按需一层一层读：一次请求只列一个目录。\n",
	mockTreeRoot + "/src/main.go":    "package main\n\nfunc main() {\n\tprintln(\"hello from the mock tree\")\n}\n",
	mockTreeRoot + "/src/ui.tsx":     "export function Tree() {\n  return null\n}\n",
}

func (s *Server) handleRoots(w http.ResponseWriter, r *http.Request) {
	if s.get(r.PathValue("id")) == nil {
		fail(w, http.StatusNotFound, "no_session")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"primary": mockTreeRoot,
		"roots": []map[string]any{
			{"path": mockTreeRoot, "label": "", "exists": true},
		},
	})
}

func (s *Server) handleTree(w http.ResponseWriter, r *http.Request) {
	if s.get(r.PathValue("id")) == nil {
		fail(w, http.StatusNotFound, "no_session")
		return
	}
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" || !strings.HasPrefix(p, "/") {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	if p != mockTreeRoot && !strings.HasPrefix(p, mockTreeRoot+"/") {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	entries, ok := mockTree[p]
	out := map[string]any{
		"path":    p,
		"root":    mockTreeRoot,
		"entries": []map[string]any{},
		"total":   0,
	}
	if !ok {
		out["error"] = "读取目录失败：没有这个目录"
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["entries"] = entries
	out["total"] = len(entries)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	if s.get(r.PathValue("id")) == nil {
		fail(w, http.StatusNotFound, "no_session")
		return
	}
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	body, ok := mockFileBodies[p]
	if !ok {
		fail(w, http.StatusNotFound, "no_such_file")
		return
	}
	if strings.HasSuffix(p, ".md") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	_, _ = w.Write([]byte(body))
}
