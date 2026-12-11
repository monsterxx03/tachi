package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/monsterxx03/tachi/agent/acpctx"
	"github.com/monsterxx03/tachi/llm"
)

func TestReadTool(t *testing.T) {
	tool := NewReadTool()

	// Create a test file
	content := "Hello, World!"
	path := filepath.Join(t.TempDir(), "test_read.txt")
	err := os.WriteFile(path, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// Test Read
	result, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("ReadTool.Execute failed: %v", err)
	}
	if result != content {
		t.Errorf("Expected %q, got %q", content, result)
	}
}

func TestReadToolNotFound(t *testing.T) {
	tool := NewReadTool()
	_, err := tool.ExecuteContext(context.TODO(), `{"path": "/nonexistent/file.txt"}`)
	if err == nil {
		t.Error("Expected error for nonexistent file")
	}
}

func TestReadToolWithOffsetAndLimit(t *testing.T) {
	tool := NewReadTool()

	// Create a test file with 10 lines
	var lines []string
	for i := 1; i <= 10; i++ {
		lines = append(lines, fmt.Sprintf("line%d", i))
	}
	content := strings.Join(lines, "\n")
	path := filepath.Join(t.TempDir(), "test_read_offset.txt")
	err := os.WriteFile(path, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	tests := []struct {
		name   string
		offset int
		limit  int
		want   string
	}{
		{"default (no offset/limit)", 0, 0, content},
		{"offset only", 3, 0, "line3\nline4\nline5\nline6\nline7\nline8\nline9\nline10"},
		{"limit only", 0, 5, "line1\nline2\nline3\nline4\nline5\n\n[Showing lines 1-5 of 10. Use offset=6 to continue.]"},
		{"offset and limit", 3, 4, "line3\nline4\nline5\nline6\n\n[Showing lines 3-6 of 10. Use offset=7 to continue.]"},
		{"offset 1 (1-indexed)", 1, 3, "line1\nline2\nline3\n\n[Showing lines 1-3 of 10. Use offset=4 to continue.]"},
		{"offset beyond end", 20, 0, "[Offset 20 is beyond the end of the file (10 lines total).]"},
		{"limit exceeds remaining", 8, 10, "line8\nline9\nline10"},
		{"tail offset", -3, 0, "line8\nline9\nline10"},
		{"tail offset with limit", -5, 3, "line6\nline7\nline8\n\n[Showing lines 6-8 of 10. Use offset=9 to continue.]"},
		{"tail offset beyond start", -100, 0, content},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var args string
			if tt.offset != 0 && tt.limit > 0 {
				args = fmt.Sprintf(`{"path": %q, "offset": %d, "limit": %d}`, path, tt.offset, tt.limit)
			} else if tt.offset != 0 {
				args = fmt.Sprintf(`{"path": %q, "offset": %d}`, path, tt.offset)
			} else if tt.limit > 0 {
				args = fmt.Sprintf(`{"path": %q, "limit": %d}`, path, tt.limit)
			} else {
				args = fmt.Sprintf(`{"path": %q}`, path)
			}

			result, err := tool.ExecuteContext(context.TODO(), args)
			if err != nil {
				t.Fatalf("ReadTool.Execute failed: %v", err)
			}
			if result != tt.want {
				t.Errorf("Expected %q, got %q", tt.want, result)
			}
		})
	}
}

func TestReadToolBinary(t *testing.T) {
	tool := NewReadTool()

	// Create a binary file with null bytes
	binaryContent := []byte{0x00, 0x01, 0x02, 'h', 'e', 'l', 'l', 'o'}
	path := filepath.Join(t.TempDir(), "test_binary.bin")
	err := os.WriteFile(path, binaryContent, 0644)
	if err != nil {
		t.Fatalf("Failed to create binary test file: %v", err)
	}

	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err == nil {
		t.Error("Expected error for binary file")
	}
	if !strings.Contains(err.Error(), "binary file") {
		t.Errorf("Expected binary file error, got: %v", err)
	}
}

func TestReadToolTooLarge(t *testing.T) {
	tool := NewReadTool()

	// Create a file larger than 256KB
	largeContent := make([]byte, 257*1024) // 257KB
	for i := range largeContent {
		largeContent[i] = 'a'
	}
	// Add line breaks so offset+limit reads work predictably
	// Fill the first 10 lines with distinct prefixes for offset testing
	prefix := "line01\nline02\nline03\nline04\nline05\nline06\nline07\nline08\nline09\nline10\n"
	copy(largeContent, prefix)
	// Fill the rest with 'a'
	for i := len(prefix); i < len(largeContent); i++ {
		largeContent[i] = 'a'
	}
	path := filepath.Join(t.TempDir(), "test_large.txt")
	err := os.WriteFile(path, largeContent, 0644)
	if err != nil {
		t.Fatalf("Failed to create large test file: %v", err)
	}

	// Full read (no limit) should still fail
	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err == nil {
		t.Error("Expected error for large file (full read)")
	}
	if !strings.Contains(err.Error(), "file too large") {
		t.Errorf("Expected 'file too large' error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "offset/limit") {
		t.Errorf("Expected offset/limit guidance in error, got: %v", err)
	}

	// Offset-only (no limit) should also fail — unbounded from offset to EOF
	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q, "offset": 5}`, path))
	if err == nil {
		t.Error("Expected error for large file with offset only (no limit)")
	}
	if !strings.Contains(err.Error(), "file too large") {
		t.Errorf("Expected 'file too large' error, got: %v", err)
	}

	// With offset+limit, should succeed — output is bounded
	result, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q, "offset": 2, "limit": 3}`, path))
	if err != nil {
		t.Fatalf("Large file with offset+limit should succeed: %v", err)
	}
	expected := "line02\nline03\nline04\n\n[Showing lines 2-4 of 11. Use offset=5 to continue.]"
	if result != expected {
		t.Errorf("Expected %q, got %q", expected, result)
	}

	// Limit-only (no offset) should also succeed
	result, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q, "limit": 2}`, path))
	if err != nil {
		t.Fatalf("Large file with limit-only should succeed: %v", err)
	}
	expected = "line01\nline02\n\n[Showing lines 1-2 of 11. Use offset=3 to continue.]"
	if result != expected {
		t.Errorf("Expected %q, got %q", expected, result)
	}
}

func TestReadToolAtLimit(t *testing.T) {
	tool := NewReadTool()

	// Create a file exactly at 256KB
	limitContent := make([]byte, 256*1024) // exactly 256KB
	for i := range limitContent {
		limitContent[i] = 'a'
	}
	path := filepath.Join(t.TempDir(), "test_at_limit.txt")
	err := os.WriteFile(path, limitContent, 0644)
	if err != nil {
		t.Fatalf("Failed to create limit test file: %v", err)
	}

	// Should not error - exactly at limit
	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Errorf("Should not error at exactly 256KB, got: %v", err)
	}
}

func TestReadToolCacheHit(t *testing.T) {
	tool := NewReadTool()

	content := "Hello, World!"
	path := filepath.Join(t.TempDir(), "test_read_cache.txt")
	err := os.WriteFile(path, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// First read — should return full content
	result1, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("First read failed: %v", err)
	}
	if result1 != content {
		t.Errorf("Expected %q, got %q", content, result1)
	}

	// Second read — file unchanged, should return cache hint
	result2, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("Second read failed: %v", err)
	}
	if !strings.Contains(result2, "File unchanged since last read") {
		t.Errorf("Expected cache hit message, got: %q", result2)
	}
	if strings.Contains(result2, content) {
		t.Error("Cache hit should not contain full file content")
	}
}

func TestReadToolCacheMissAfterModify(t *testing.T) {
	tool := NewReadTool()

	content1 := "Hello"
	path := filepath.Join(t.TempDir(), "test_read_modify.txt")
	err := os.WriteFile(path, []byte(content1), 0644)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// First read
	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("First read failed: %v", err)
	}

	// Modify file — sleep to ensure mtime changes
	time.Sleep(50 * time.Millisecond)
	content2 := "Hello, World!"
	err = os.WriteFile(path, []byte(content2), 0644)
	if err != nil {
		t.Fatalf("Failed to modify test file: %v", err)
	}

	// Second read — should return new content (cache miss)
	result, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("Second read failed: %v", err)
	}
	if result != content2 {
		t.Errorf("Expected %q, got %q", content2, result)
	}
}

func TestReadToolDifferentOffsetNotCached(t *testing.T) {
	tool := NewReadTool()

	// Create a 10-line file
	lines := make([]string, 10)
	for i := range lines {
		lines[i] = fmt.Sprintf("line%d", i+1)
	}
	content := strings.Join(lines, "\n")
	path := filepath.Join(t.TempDir(), "test_read_offset_cache.txt")
	err := os.WriteFile(path, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// Read full file
	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("First read failed: %v", err)
	}

	// Read with offset=5 — different cache key, should NOT hit cache
	result, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q, "offset": 5}`, path))
	if err != nil {
		t.Fatalf("Offset read failed: %v", err)
	}
	expected := "line5\nline6\nline7\nline8\nline9\nline10"
	if result != expected {
		t.Errorf("Expected %q, got %q", expected, result)
	}
}

func TestReadToolConcurrentCache(t *testing.T) {
	tool := NewReadTool()

	content := "concurrent test"
	path := filepath.Join(t.TempDir(), "test_read_concurrent.txt")
	err := os.WriteFile(path, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			result, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
			if err != nil {
				t.Errorf("Concurrent read failed: %v", err)
				return
			}
			if result == "" {
				t.Error("Got empty result")
			}
		})
	}
	wg.Wait()
}

// minimalPNG returns the bytes of a valid 1x1 pixel grayscale PNG.
// This is a hand-crafted minimal PNG to avoid importing image/png.
func minimalPNG() []byte {
	// Hex dump of a 1x1 grayscale PNG (68 bytes):
	png := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, // signature
		0x00, 0x00, 0x00, 0x0D, // IHDR length = 13
		0x49, 0x48, 0x44, 0x52, // "IHDR"
		0x00, 0x00, 0x00, 0x01, // width = 1
		0x00, 0x00, 0x00, 0x01, // height = 1
		0x08,                   // bit depth = 8
		0x00,                   // color type = grayscale
		0x00,                   // compression
		0x00,                   // filter
		0x00,                   // interlace
		0x6C, 0xE0, 0xDE, 0x2D, // IHDR CRC
		0x00, 0x00, 0x00, 0x0B, // IDAT length = 11
		0x49, 0x44, 0x41, 0x54, // "IDAT"
		0x78, 0x9C, 0x63, 0x60, 0x00, 0x00, 0x00, 0x02, 0x00, 0x01, // zlib data
		0x73, 0x75, 0x01, 0x8A, // IDAT CRC
		0x00, 0x00, 0x00, 0x00, // IEND length = 0
		0x49, 0x45, 0x4E, 0x44, // "IEND"
		0xAE, 0x42, 0x60, 0x82, // IEND CRC
	}
	return png
}

func TestReadToolImage(t *testing.T) {
	tool := NewReadTool()

	pngData := minimalPNG()
	path := filepath.Join(t.TempDir(), "test_read_image.png")
	err := os.WriteFile(path, pngData, 0644)
	if err != nil {
		t.Fatalf("Failed to create test image: %v", err)
	}

	// Use context with image carrier — similar to what Registry.Invoke does.
	ctx := WithImagePartsCarrier(context.TODO())
	result, err := tool.ExecuteContext(ctx, fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("ReadTool.Execute on image failed: %v", err)
	}

	// Should return a description, not the raw content
	if !strings.HasPrefix(result, "[Image:") {
		t.Errorf("Expected image description prefix, got: %q", result)
	}

	// Image parts should be in context
	parts := ImagePartsFromCtx(ctx)
	if len(parts) != 1 {
		t.Fatalf("Expected 1 image part, got %d", len(parts))
	}
	if parts[0].Type != llm.ContentPartImage {
		t.Errorf("Expected ContentPartImage, got %v", parts[0].Type)
	}
	if parts[0].MediaType != "image/png" {
		t.Errorf("Expected image/png, got %s", parts[0].MediaType)
	}
	if parts[0].Data == "" {
		t.Error("Expected non-empty base64 data")
	}
}

func TestDetectImageMime(t *testing.T) {
	pngData := minimalPNG()

	tests := []struct {
		name     string
		filePath string
		data     []byte
		want     string
	}{
		{"png", "test.png", pngData, "image/png"},
		{"PNG uppercase", "test.PNG", pngData, "image/png"},
		{"jpeg", "photo.jpg", []byte{0xFF, 0xD8, 0xFF, 0x00}, "image/jpeg"},
		{"jpeg ext", "photo.jpeg", []byte{0xFF, 0xD8, 0xFF, 0x00}, "image/jpeg"},
		{"gif", "anim.gif", []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61}, "image/gif"},
		{"webp", "img.webp", []byte("RIFF\x00\x00\x00\x00WEBP"), "image/webp"},
		{"bad magic png", "fake.png", []byte{0x00, 0x00, 0x00, 0x00}, ""},
		{"unknown ext", "doc.pdf", pngData, ""},
		{"bad webp", "bad.webp", []byte("RIFF\x00\x00\x00\x00XXXX"), ""},
		{"too short", "x.png", []byte{0x89}, ""},
		{"too short webp", "x.webp", []byte("RIFF"), ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := detectImageMime(tt.filePath, tt.data)
			if got != tt.want {
				t.Errorf("detectImageMime(%q) = %q, want %q", tt.filePath, got, tt.want)
			}
		})
	}
}

func TestReadToolImageUnknownExtBinary(t *testing.T) {
	tool := NewReadTool()

	// A binary file with an unrecognized extension should still error
	binaryContent := []byte{0x00, 0x01, 0x02, 'h', 'e', 'l', 'l', 'o'}
	path := filepath.Join(t.TempDir(), "test_not_image.bin")
	err := os.WriteFile(path, binaryContent, 0644)
	if err != nil {
		t.Fatalf("Failed to create binary test file: %v", err)
	}

	_, err = tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err == nil {
		t.Error("Expected error for non-image binary file")
	}
	if !strings.Contains(err.Error(), "binary file") {
		t.Errorf("Expected binary file error, got: %v", err)
	}
}

func TestReadToolLongLineTruncation(t *testing.T) {
	tool := NewReadTool()

	// A single line longer than maxLineChars plus a normal second line.
	long := strings.Repeat("x", maxLineChars+50)
	content := long + "\nnormal"
	path := filepath.Join(t.TempDir(), "test_longline.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	result, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if strings.Contains(result, strings.Repeat("x", maxLineChars+1)) {
		t.Error("Long line was not truncated")
	}
	if !strings.Contains(result, "...") {
		t.Errorf("Expected truncation marker, got: %q", result)
	}
	if !strings.Contains(result, "1 long line(s) truncated to 2000 chars") {
		t.Errorf("Expected truncation hint, got: %q", result)
	}
	if !strings.Contains(result, "normal") {
		t.Errorf("Expected second line preserved, got: %q", result)
	}
}

func TestReadToolTailOffsetWithTrailingNewline(t *testing.T) {
	tool := NewReadTool()

	// File ends with "\n" — strings.Split would yield a phantom trailing
	// empty element; line counting and tail offsets must ignore it.
	content := "line1\nline2\nline3\n"
	path := filepath.Join(t.TempDir(), "test_read_tail_nl.txt")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	tests := []struct {
		name   string
		offset int
		limit  int
		want   string
	}{
		{"tail last line", -1, 0, "line3"},
		{"tail whole file", -3, 0, "line1\nline2\nline3"},
		{"tail beyond start", -100, 0, "line1\nline2\nline3"},
		{"limit counts real lines", 0, 2, "line1\nline2\n\n[Showing lines 1-2 of 3. Use offset=3 to continue.]"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var args string
			if tt.offset != 0 && tt.limit > 0 {
				args = fmt.Sprintf(`{"path": %q, "offset": %d, "limit": %d}`, path, tt.offset, tt.limit)
			} else if tt.offset != 0 {
				args = fmt.Sprintf(`{"path": %q, "offset": %d}`, path, tt.offset)
			} else if tt.limit > 0 {
				args = fmt.Sprintf(`{"path": %q, "limit": %d}`, path, tt.limit)
			} else {
				args = fmt.Sprintf(`{"path": %q}`, path)
			}

			result, err := tool.ExecuteContext(context.TODO(), args)
			if err != nil {
				t.Fatalf("ReadTool.Execute failed: %v", err)
			}
			if result != tt.want {
				t.Errorf("Expected %q, got %q", tt.want, result)
			}
		})
	}
}

func TestReadToolDirectory(t *testing.T) {
	tool := NewReadTool()

	dir := t.TempDir()

	_, err := tool.ExecuteContext(context.TODO(), fmt.Sprintf(`{"path": %q}`, dir))
	if err == nil {
		t.Fatal("Expected error for directory read")
	}
	if !strings.Contains(err.Error(), "cannot read directory") {
		t.Errorf("Expected directory error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "glob") {
		t.Errorf("Expected glob guidance in error, got: %v", err)
	}
}

// fakeFileReader stands in for the ACP client connection (fs/read_text_file),
// recording requests so tests can tell whether a read was routed to the client
// or served locally.
type fakeFileReader struct {
	calls []acp.ReadTextFileRequest
	body  string
	err   error
}

func (f *fakeFileReader) ReadTextFile(_ context.Context, req acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	f.calls = append(f.calls, req)
	if f.err != nil {
		return acp.ReadTextFileResponse{}, f.err
	}
	return acp.ReadTextFileResponse{Content: f.body}, nil
}

// TestRouteToClient pins the ACP read routing: the client's filesystem is
// text-only by protocol design, so images must be read locally — routing an
// image through fs/read_text_file is what made image reads fail in Zed with
// "Binary files are not supported".
func TestRouteToClient(t *testing.T) {
	cases := []struct {
		name    string
		acpMode bool
		hasConn bool
		path    string
		want    bool
	}{
		{"acp client reads text", true, true, "/tmp/a.go", true},
		{"acp client never reads images", true, true, "/tmp/a.png", false},
		{"acp client never reads jpeg", true, true, "/tmp/a.JPEG", false},
		{"no client connection", true, false, "/tmp/a.go", false},
		{"not in acp mode", false, true, "/tmp/a.go", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := routeToClient(tc.acpMode, tc.hasConn, tc.path); got != tc.want {
				t.Errorf("routeToClient(%v, %v, %q) = %v, want %v", tc.acpMode, tc.hasConn, tc.path, got, tc.want)
			}
		})
	}
}

// TestReadToolACPImageReadsLocally covers the reported failure: in ACP mode an
// image must still produce a vision content part (and never trip the client's
// text-only rejection).
func TestReadToolACPImageReadsLocally(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(path, minimalPNG(), 0o644); err != nil {
		t.Fatalf("write image: %v", err)
	}

	tool := NewReadTool()
	tool.SetACPMode(true)

	ctx := WithImagePartsCarrier(context.Background())
	result, err := tool.ExecuteContext(ctx, fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("reading an image in ACP mode failed: %v", err)
	}
	if !strings.HasPrefix(result, "[Image:") {
		t.Errorf("expected an image description, got %q", result)
	}
	parts := ImagePartsFromCtx(ctx)
	if len(parts) != 1 || parts[0].MediaType != "image/png" || parts[0].Data == "" {
		t.Fatalf("expected one png content part, got %+v", parts)
	}
}

// TestReadToolViaClient covers the text path that stays on the client's fs,
// through the extracted helper.
func TestReadToolViaClient(t *testing.T) {
	fake := &fakeFileReader{body: "package main\n"}
	tool := NewReadTool()
	ctx := acpctx.WithSessionID(context.Background(), acp.SessionId("sess_test"))

	got, err := tool.readViaClient(ctx, fake, "/tmp/a.go", readArgs{})
	if err != nil {
		t.Fatalf("readViaClient: %v", err)
	}
	// formatReadOutput normalizes line endings, so the trailing newline is gone.
	if got != "package main" {
		t.Errorf("expected the client's content, got %q", got)
	}
	if len(fake.calls) != 1 || fake.calls[0].Path != "/tmp/a.go" || fake.calls[0].SessionId != acp.SessionId("sess_test") {
		t.Fatalf("unexpected client request: %+v", fake.calls)
	}
}

// TestReadToolViaClientBinaryRejected keeps the local binary guard on the client
// path, so a client that hands back raw bytes cannot smuggle them into context.
func TestReadToolViaClientBinaryRejected(t *testing.T) {
	fake := &fakeFileReader{body: "abc\x00def"}
	tool := NewReadTool()

	if _, err := tool.readViaClient(context.Background(), fake, "/tmp/a.bin", readArgs{}); err == nil {
		t.Fatal("expected binary content from the client to be rejected")
	}
}

// TestReadToolViaClientErrorPropagates surfaces client failures (e.g. Zed's
// "Binary files are not supported") as an error instead of empty content.
func TestReadToolViaClientErrorPropagates(t *testing.T) {
	fake := &fakeFileReader{err: errors.New("Binary files are not supported")}
	tool := NewReadTool()

	_, err := tool.readViaClient(context.Background(), fake, "/tmp/a.pdf", readArgs{})
	if err == nil || !strings.Contains(err.Error(), "Binary files are not supported") {
		t.Fatalf("expected the client error to propagate, got %v", err)
	}
}

// largeImage returns a valid PNG header followed by padding, i.e. a file of the
// requested size that still passes image detection (only the magic bytes are
// validated, and padding after the trailing chunk does not disturb them).
func largeImage(size int) []byte {
	png := minimalPNG()
	return append(png, bytes.Repeat([]byte{0x00}, size-len(png))...)
}

// TestReadToolImageAboveTextLimit covers a real screenshot: images are attached
// as content parts, so they must not be rejected by the 256KB text cap.
func TestReadToolImageAboveTextLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "screenshot.png")
	// Comfortably above maxFileSize, well below llm.MaxImageSize.
	if err := os.WriteFile(path, largeImage(600*1024), 0o644); err != nil {
		t.Fatalf("write image: %v", err)
	}

	tool := NewReadTool()
	ctx := WithImagePartsCarrier(context.Background())
	result, err := tool.ExecuteContext(ctx, fmt.Sprintf(`{"path": %q}`, path))
	if err != nil {
		t.Fatalf("a 600KB image must be readable, got: %v", err)
	}
	if !strings.HasPrefix(result, "[Image:") {
		t.Errorf("expected an image description, got %q", result)
	}
	if parts := ImagePartsFromCtx(ctx); len(parts) != 1 {
		t.Fatalf("expected one image part, got %d", len(parts))
	}
}

// TestReadToolImageTooLarge keeps an upper bound on the image budget.
func TestReadToolImageTooLarge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.png")
	if err := os.WriteFile(path, largeImage(llm.MaxImageSize+1), 0o644); err != nil {
		t.Fatalf("write image: %v", err)
	}

	tool := NewReadTool()
	if _, err := tool.ExecuteContext(context.Background(), fmt.Sprintf(`{"path": %q}`, path)); err == nil {
		t.Fatal("expected an oversized image to be rejected")
	}
}

// TestReadToolTextLimitUnchanged guards that text still uses the 256KB budget.
func TestReadToolTextLimitUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(path, bytes.Repeat([]byte("a"), maxFileSize+1), 0o644); err != nil {
		t.Fatalf("write text: %v", err)
	}

	tool := NewReadTool()
	if _, err := tool.ExecuteContext(context.Background(), fmt.Sprintf(`{"path": %q}`, path)); err == nil {
		t.Fatal("expected oversized text to be rejected")
	}
}

func TestReadTool_CacheIsolatedBySessionAndClearable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.txt")
	const body = "hello from file"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	tool := NewReadTool()
	args := fmt.Sprintf(`{"path": %q}`, path)

	ctxA := WithSessionID(context.Background(), "sess-a")
	ctxB := WithSessionID(context.Background(), "sess-b")

	out1, err := tool.ExecuteContext(ctxA, args)
	if err != nil {
		t.Fatalf("first read in sess-a: %v", err)
	}
	if out1 != body {
		t.Fatalf("got %q, want %q", out1, body)
	}

	// Second read in the SAME session hits cache.
	out2, err := tool.ExecuteContext(ctxA, args)
	if err != nil {
		t.Fatalf("second read in sess-a: %v", err)
	}
	if !strings.Contains(out2, "File unchanged since last read") {
		t.Fatalf("expected cache hit in sess-a, got %q", out2)
	}

	// Read in a DIFFERENT session must NOT see sess-a's cache hit.
	outB, err := tool.ExecuteContext(ctxB, args)
	if err != nil {
		t.Fatalf("first read in sess-b: %v", err)
	}
	if outB != body {
		t.Fatalf("expected full body in sess-b, got %q", outB)
	}

	// ClearCache invalidates all sessions (e.g. after /compact, /trim, /rewind, /new).
	tool.ClearCache()
	outAfterClear, err := tool.ExecuteContext(ctxA, args)
	if err != nil {
		t.Fatalf("read after ClearCache: %v", err)
	}
	if outAfterClear != body {
		t.Fatalf("expected full body after ClearCache, got %q", outAfterClear)
	}
}
