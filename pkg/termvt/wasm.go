package termvt

import (
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

//go:embed ghostty-vt.wasm
var ghosttyVTWasm []byte

const (
	defaultCols uint16 = 80
	defaultRows uint16 = 24

	// GhosttyResult codes (include/ghostty/vt/types.h).
	ghosttySuccess int32 = 0

	// GhosttyFormatterFormat values (include/ghostty/vt/types.h).
	formatterFormatPlain int32 = 0
	formatterFormatVT    int32 = 1
	formatterFormatHTML  int32 = 2

	// GhosttyFormatterOption values (include/ghostty/vt/formatter.h).
	formatterOptEmit   uint32 = 1
	formatterOptUnwrap uint32 = 2
	formatterOptTrim   uint32 = 3

	// GhosttyTerminalData values (include/ghostty/vt/terminal.h).
	terminalDataCursorX        uint32 = 3
	terminalDataCursorY        uint32 = 4
	terminalDataActiveScreen   uint32 = 6
	terminalDataCursorVisible  uint32 = 7
	terminalDataMouseTracking  uint32 = 11
	terminalDataTitle          uint32 = 12
	terminalDataScrollbackRows uint32 = 15
	terminalDataMode           uint32 = 37

	// Mouse encoder options (include/ghostty/vt/mouse/encoder.h).
	mouseEncOptSize             uint32 = 3
	mouseEncOptAnyButtonPressed uint32 = 4
	mouseEncOptTrackLastCell    uint32 = 5

	// GhosttyMouseEncoderSize on wasm32: size_t + 8 x uint32.
	mouseSizeStructBytes = 36
	mouseEventBufBytes   = 128
	maxMouseCellPx       = 1024

	// GhosttyResult values (include/ghostty/vt/types.h).
	ghosttyOutOfSpace int32 = -3

	// wasm32 pointer / size_t width in bytes.
	wasmPtrSize uint32 = 4
)

var (
	// ErrClosed is returned when operating on a closed Screen.
	ErrClosed = errors.New("termvt: screen closed")

	compileOnce    sync.Once
	sharedRuntime  wazero.Runtime
	sharedCompiled wazero.CompiledModule
	compileErr     error
)

func loadCompiledModule() (wazero.Runtime, wazero.CompiledModule, error) {
	compileOnce.Do(func() {
		ctx := context.Background()
		rt := wazero.NewRuntime(ctx)
		mod, err := rt.CompileModule(ctx, ghosttyVTWasm)
		if err != nil {
			_ = rt.Close(ctx)
			compileErr = fmt.Errorf("termvt: compile ghostty-vt wasm: %w", err)
			return
		}
		sharedRuntime = rt
		sharedCompiled = mod
	})
	return sharedRuntime, sharedCompiled, compileErr
}

// CursorState describes the current terminal cursor position and visibility.
type CursorState struct {
	X       uint16 `json:"x"`
	Y       uint16 `json:"y"`
	Visible bool   `json:"visible"`
}

// ScreenSnapshot captures the full screen state of a Screen atomically.
type ScreenSnapshot struct {
	Plain          string
	HTML           string
	Cursor         CursorState
	ScrollbackRows uint32
	Title          string
	Cols           uint16
	Rows           uint16
	MouseTracking  bool
	MouseAnyMotion bool
}

// Screen wraps a single libghostty-vt terminal instance backed by an isolated
// WebAssembly module instance. All methods are safe for concurrent use.
type Screen struct {
	mu     sync.Mutex
	closed bool

	mod      api.Module
	term     uint32
	fmtPlain uint32
	fmtHTML  uint32
	fmtVT    uint32
	cols     uint16
	rows     uint16

	fnAlloc       api.Function
	fnFree        api.Function
	fnGhosttyFree api.Function
	fnAllocOpaque api.Function
	fnFreeOpaque  api.Function
	fnTakeOpaque  api.Function
	fnTermNew     api.Function
	fnTermFree    api.Function
	fnTermReset   api.Function
	fnTermResize  api.Function
	fnTermWrite   api.Function
	fnTermGet     api.Function
	fnFmtNew      api.Function
	fnFmtSet      api.Function
	fnFmtAlloc    api.Function
	fnFmtFree     api.Function

	fnMouseEncNew             api.Function
	fnMouseEncFree            api.Function
	fnMouseEncSet             api.Function
	fnMouseEncSetFromTerminal api.Function
	fnMouseEncEncode          api.Function
	fnMouseEvNew              api.Function
	fnMouseEvFree             api.Function
	fnMouseEvSetAction        api.Function
	fnMouseEvSetButton        api.Function
	fnMouseEvClearButton      api.Function
	fnMouseEvSetMods          api.Function
	fnMouseEvSetPosition      api.Function

	// Mouse encoder/event opaque handles and the last geometry given to the
	// encoder, all guarded by mu.
	mouseEnc     uint32
	mouseEv      uint32
	mouseSize    [4]uint32
	mouseSizeSet bool
}

// NewScreen creates a virtual terminal screen of cols x rows cells.
// Zero dimensions fall back to 80x24.
func NewScreen(cols, rows uint16) (*Screen, error) {
	if cols == 0 {
		cols = defaultCols
	}
	if rows == 0 {
		rows = defaultRows
	}

	rt, compiled, err := loadCompiledModule()
	if err != nil {
		return nil, err
	}

	ctx := context.Background()
	mod, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName(""))
	if err != nil {
		return nil, fmt.Errorf("termvt: instantiate wasm: %w", err)
	}

	s := &Screen{
		mod:           mod,
		cols:          cols,
		rows:          rows,
		fnAlloc:       mod.ExportedFunction("ghostty_wasm_alloc"),
		fnFree:        mod.ExportedFunction("ghostty_wasm_free"),
		fnGhosttyFree: mod.ExportedFunction("ghostty_free"),
		fnAllocOpaque: mod.ExportedFunction("ghostty_wasm_alloc_opaque"),
		fnFreeOpaque:  mod.ExportedFunction("ghostty_wasm_free_opaque"),
		fnTakeOpaque:  mod.ExportedFunction("ghostty_wasm_take_opaque"),
		fnTermNew:     mod.ExportedFunction("ghostty_terminal_new"),
		fnTermFree:    mod.ExportedFunction("ghostty_terminal_free"),
		fnTermReset:   mod.ExportedFunction("ghostty_terminal_reset"),
		fnTermResize:  mod.ExportedFunction("ghostty_terminal_resize"),
		fnTermWrite:   mod.ExportedFunction("ghostty_terminal_vt_write"),
		fnTermGet:     mod.ExportedFunction("ghostty_terminal_get"),
		fnFmtNew:      mod.ExportedFunction("ghostty_formatter_terminal_new"),
		fnFmtSet:      mod.ExportedFunction("ghostty_formatter_set"),
		fnFmtAlloc:    mod.ExportedFunction("ghostty_formatter_format_alloc"),
		fnFmtFree:     mod.ExportedFunction("ghostty_formatter_free"),

		fnMouseEncNew:             mod.ExportedFunction("ghostty_mouse_encoder_new"),
		fnMouseEncFree:            mod.ExportedFunction("ghostty_mouse_encoder_free"),
		fnMouseEncSet:             mod.ExportedFunction("ghostty_mouse_encoder_set"),
		fnMouseEncSetFromTerminal: mod.ExportedFunction("ghostty_mouse_encoder_set_from_terminal"),
		fnMouseEncEncode:          mod.ExportedFunction("ghostty_mouse_encoder_encode"),
		fnMouseEvNew:              mod.ExportedFunction("ghostty_mouse_event_new"),
		fnMouseEvFree:             mod.ExportedFunction("ghostty_mouse_event_free"),
		fnMouseEvSetAction:        mod.ExportedFunction("ghostty_mouse_event_set_action"),
		fnMouseEvSetButton:        mod.ExportedFunction("ghostty_mouse_event_set_button"),
		fnMouseEvClearButton:      mod.ExportedFunction("ghostty_mouse_event_clear_button"),
		fnMouseEvSetMods:          mod.ExportedFunction("ghostty_mouse_event_set_mods"),
		fnMouseEvSetPosition:      mod.ExportedFunction("ghostty_mouse_event_set_position"),
	}

	if err := s.validateExports(); err != nil {
		_ = mod.Close(ctx)
		return nil, err
	}

	if err := s.initHandles(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Screen) validateExports() error {
	required := map[string]api.Function{
		"ghostty_wasm_alloc":                      s.fnAlloc,
		"ghostty_wasm_free":                       s.fnFree,
		"ghostty_free":                            s.fnGhosttyFree,
		"ghostty_wasm_alloc_opaque":               s.fnAllocOpaque,
		"ghostty_wasm_free_opaque":                s.fnFreeOpaque,
		"ghostty_wasm_take_opaque":                s.fnTakeOpaque,
		"ghostty_terminal_new":                    s.fnTermNew,
		"ghostty_terminal_free":                   s.fnTermFree,
		"ghostty_terminal_reset":                  s.fnTermReset,
		"ghostty_terminal_resize":                 s.fnTermResize,
		"ghostty_terminal_vt_write":               s.fnTermWrite,
		"ghostty_terminal_get":                    s.fnTermGet,
		"ghostty_formatter_terminal_new":          s.fnFmtNew,
		"ghostty_formatter_set":                   s.fnFmtSet,
		"ghostty_formatter_format_alloc":          s.fnFmtAlloc,
		"ghostty_formatter_free":                  s.fnFmtFree,
		"ghostty_mouse_encoder_new":               s.fnMouseEncNew,
		"ghostty_mouse_encoder_free":              s.fnMouseEncFree,
		"ghostty_mouse_encoder_set":               s.fnMouseEncSet,
		"ghostty_mouse_encoder_set_from_terminal": s.fnMouseEncSetFromTerminal,
		"ghostty_mouse_encoder_encode":            s.fnMouseEncEncode,
		"ghostty_mouse_event_new":                 s.fnMouseEvNew,
		"ghostty_mouse_event_free":                s.fnMouseEvFree,
		"ghostty_mouse_event_set_action":          s.fnMouseEvSetAction,
		"ghostty_mouse_event_set_button":          s.fnMouseEvSetButton,
		"ghostty_mouse_event_clear_button":        s.fnMouseEvClearButton,
		"ghostty_mouse_event_set_mods":            s.fnMouseEvSetMods,
		"ghostty_mouse_event_set_position":        s.fnMouseEvSetPosition,
	}
	for name, fn := range required {
		if fn == nil {
			return fmt.Errorf("termvt: missing wasm export %q", name)
		}
	}
	return nil
}

func (s *Screen) initHandles(ctx context.Context) error {
	slot, err := s.allocOpaque(ctx)
	if err != nil {
		return err
	}
	defer s.freeOpaque(ctx, slot)

	res, err := s.fnTermNew.Call(ctx, 0, uint64(slot), uint64(s.cols), uint64(s.rows))
	if err != nil {
		return fmt.Errorf("termvt: terminal_new call: %w", err)
	}
	if err := checkResult("ghostty_terminal_new", res[0]); err != nil {
		return err
	}
	s.term, err = s.takeOpaque(ctx, slot)
	if err != nil {
		return err
	}

	if s.fmtPlain, err = s.newFormatter(ctx, slot, formatterFormatPlain, true, true); err != nil {
		return err
	}
	if s.fmtHTML, err = s.newFormatter(ctx, slot, formatterFormatHTML, false, true); err != nil {
		return err
	}
	// fmtVT is initialized lazily on first VT() call since live sessions only
	// need plain text and HTML.
	return nil
}

func (s *Screen) newFormatter(ctx context.Context, slot uint32, format int32, unwrap, trim bool) (uint32, error) {
	res, err := s.fnFmtNew.Call(ctx, 0, uint64(slot), uint64(s.term))
	if err != nil {
		return 0, fmt.Errorf("termvt: formatter_new call: %w", err)
	}
	if err := checkResult("ghostty_formatter_terminal_new", res[0]); err != nil {
		return 0, err
	}
	h, err := s.takeOpaque(ctx, slot)
	if err != nil {
		return 0, err
	}

	if err := s.setFormatterInt32(ctx, h, formatterOptEmit, format); err != nil {
		_, _ = s.fnFmtFree.Call(ctx, uint64(h))
		return 0, err
	}
	if err := s.setFormatterBool(ctx, h, formatterOptUnwrap, unwrap); err != nil {
		_, _ = s.fnFmtFree.Call(ctx, uint64(h))
		return 0, err
	}
	if err := s.setFormatterBool(ctx, h, formatterOptTrim, trim); err != nil {
		_, _ = s.fnFmtFree.Call(ctx, uint64(h))
		return 0, err
	}
	return h, nil
}

func (s *Screen) setFormatterInt32(ctx context.Context, h, opt uint32, v int32) error {
	ptr, err := s.wasmAlloc(ctx, wasmPtrSize)
	if err != nil {
		return err
	}
	defer s.wasmFree(ctx, ptr, wasmPtrSize)

	if !s.mod.Memory().WriteUint32Le(ptr, uint32(v)) {
		return errors.New("termvt: memory write int32 failed")
	}
	res, err := s.fnFmtSet.Call(ctx, uint64(h), uint64(opt), uint64(ptr))
	if err != nil {
		return fmt.Errorf("termvt: formatter_set call: %w", err)
	}
	return checkResult("ghostty_formatter_set", res[0])
}

func (s *Screen) setFormatterBool(ctx context.Context, h, opt uint32, v bool) error {
	ptr, err := s.wasmAlloc(ctx, 1)
	if err != nil {
		return err
	}
	defer s.wasmFree(ctx, ptr, 1)

	var b byte
	if v {
		b = 1
	}
	if !s.mod.Memory().WriteByte(ptr, b) {
		return errors.New("termvt: memory write bool failed")
	}
	res, err := s.fnFmtSet.Call(ctx, uint64(h), uint64(opt), uint64(ptr))
	if err != nil {
		return fmt.Errorf("termvt: formatter_set call: %w", err)
	}
	return checkResult("ghostty_formatter_set", res[0])
}

// Write feeds raw VT / terminal output bytes into the virtual screen.
func (s *Screen) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrClosed
	}

	ctx := context.Background()
	ptr, err := s.wasmAlloc(ctx, uint32(len(p)))
	if err != nil {
		return 0, err
	}
	defer s.wasmFree(ctx, ptr, uint32(len(p)))

	if !s.mod.Memory().Write(ptr, p) {
		return 0, errors.New("termvt: failed to write input bytes into wasm memory")
	}
	if _, err := s.fnTermWrite.Call(ctx, uint64(s.term), uint64(ptr), uint64(len(p))); err != nil {
		return 0, fmt.Errorf("termvt: vt_write call: %w", err)
	}
	return len(p), nil
}

// Resize updates the virtual screen dimensions.
func (s *Screen) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return errors.New("termvt: resize dimensions must be non-zero")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}

	ctx := context.Background()
	res, err := s.fnTermResize.Call(ctx, uint64(s.term), uint64(cols), uint64(rows), 0, 0)
	if err != nil {
		return fmt.Errorf("termvt: resize call: %w", err)
	}
	if err := checkResult("ghostty_terminal_resize", res[0]); err != nil {
		return err
	}
	s.cols = cols
	s.rows = rows
	return nil
}

// Reset performs a full terminal reset (RIS).
func (s *Screen) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if _, err := s.fnTermReset.Call(context.Background(), uint64(s.term)); err != nil {
		return fmt.Errorf("termvt: reset call: %w", err)
	}
	return nil
}

// Size returns the current terminal width (cols) and height (rows).
func (s *Screen) Size() (cols, rows uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cols, s.rows
}

// PlainText returns the current terminal screen formatted as clean plain text
// with escape sequences stripped, wrapped lines unwrapped, and trailing
// whitespace trimmed — suitable for feeding directly to an AI agent.
func (s *Screen) PlainText() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}
	return s.formatWithLocked(context.Background(), s.fmtPlain)
}

// HTML returns the current terminal screen rendered with inline colors and
// text styles — suitable for desktop display and history snapshots.
func (s *Screen) HTML() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}
	return s.formatWithLocked(context.Background(), s.fmtHTML)
}

// VT returns VT escape sequences that recreate the current styled screen.
func (s *Screen) VT() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}
	ctx := context.Background()
	if s.fmtVT == 0 {
		slot, err := s.allocOpaque(ctx)
		if err != nil {
			return "", err
		}
		defer s.freeOpaque(ctx, slot)
		h, err := s.newFormatter(ctx, slot, formatterFormatVT, false, true)
		if err != nil {
			return "", err
		}
		s.fmtVT = h
	}
	return s.formatWithLocked(ctx, s.fmtVT)
}

// Snapshot captures plain text, HTML, cursor, scrollback, title, grid size, and
// mouse reporting state under a single lock so concurrent writes or resizes
// cannot produce a torn view.
func (s *Screen) Snapshot() (ScreenSnapshot, error) {
	return s.snapshot(true)
}

// RenderSnapshot captures the styled HTML screen and metadata without formatting
// plain text, cutting WASM work in half for live UI frame pushes.
func (s *Screen) RenderSnapshot() (ScreenSnapshot, error) {
	return s.snapshot(false)
}

func (s *Screen) snapshot(includePlain bool) (ScreenSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ScreenSnapshot{}, ErrClosed
	}
	ctx := context.Background()
	var plain string
	if includePlain {
		var err error
		plain, err = s.formatWithLocked(ctx, s.fmtPlain)
		if err != nil {
			return ScreenSnapshot{}, err
		}
	}
	html, err := s.formatWithLocked(ctx, s.fmtHTML)
	if err != nil {
		return ScreenSnapshot{}, err
	}
	cursor, err := s.cursorLocked(ctx)
	if err != nil {
		return ScreenSnapshot{}, err
	}
	scrollback, err := s.getUint32(ctx, terminalDataScrollbackRows)
	if err != nil {
		return ScreenSnapshot{}, err
	}
	title, err := s.titleLocked(ctx)
	if err != nil {
		return ScreenSnapshot{}, err
	}
	tracking, anyMotion, err := s.mouseStateLocked(ctx)
	if err != nil {
		return ScreenSnapshot{}, err
	}
	return ScreenSnapshot{
		Plain:          plain,
		HTML:           html,
		Cursor:         cursor,
		ScrollbackRows: scrollback,
		Title:          title,
		Cols:           s.cols,
		Rows:           s.rows,
		MouseTracking:  tracking,
		MouseAnyMotion: anyMotion,
	}, nil
}

func (s *Screen) formatWithLocked(ctx context.Context, formatter uint32) (string, error) {
	outPtrAddr, err := s.wasmAlloc(ctx, wasmPtrSize)
	if err != nil {
		return "", err
	}
	defer s.wasmFree(ctx, outPtrAddr, wasmPtrSize)

	outLenAddr, err := s.wasmAlloc(ctx, wasmPtrSize)
	if err != nil {
		return "", err
	}
	defer s.wasmFree(ctx, outLenAddr, wasmPtrSize)

	res, err := s.fnFmtAlloc.Call(ctx, uint64(formatter), 0, uint64(outPtrAddr), uint64(outLenAddr))
	if err != nil {
		return "", fmt.Errorf("termvt: format_alloc call: %w", err)
	}
	if err := checkResult("ghostty_formatter_format_alloc", res[0]); err != nil {
		return "", err
	}

	bufPtr, ok := s.mod.Memory().ReadUint32Le(outPtrAddr)
	if !ok {
		return "", errors.New("termvt: failed to read formatted buffer pointer")
	}
	bufLen, ok := s.mod.Memory().ReadUint32Le(outLenAddr)
	if !ok {
		return "", errors.New("termvt: failed to read formatted buffer length")
	}
	if bufPtr == 0 || bufLen == 0 {
		return "", nil
	}
	defer func() {
		_, _ = s.fnGhosttyFree.Call(ctx, 0, uint64(bufPtr), uint64(bufLen))
	}()

	raw, ok := s.mod.Memory().Read(bufPtr, bufLen)
	if !ok {
		return "", errors.New("termvt: failed to read formatted output bytes")
	}
	return string(raw), nil
}

// Cursor returns the cursor position and visibility.
func (s *Screen) Cursor() (CursorState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return CursorState{}, ErrClosed
	}
	return s.cursorLocked(context.Background())
}

func (s *Screen) cursorLocked(ctx context.Context) (CursorState, error) {
	x, err := s.getUint16(ctx, terminalDataCursorX)
	if err != nil {
		return CursorState{}, err
	}
	y, err := s.getUint16(ctx, terminalDataCursorY)
	if err != nil {
		return CursorState{}, err
	}
	vis, err := s.getBool(ctx, terminalDataCursorVisible)
	if err != nil {
		return CursorState{}, err
	}
	return CursorState{X: x, Y: y, Visible: vis}, nil
}

// ScrollbackRows returns the number of lines currently above the active viewport
// (0 on alternate screens or before scrollback begins).
func (s *Screen) ScrollbackRows() (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrClosed
	}
	return s.getUint32(context.Background(), terminalDataScrollbackRows)
}

// IsAltScreen reports whether the terminal is currently on the alternate screen
// buffer (e.g. nvim, vim, htop, less, tmux).
func (s *Screen) IsAltScreen() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, ErrClosed
	}
	v, err := s.getUint32(context.Background(), terminalDataActiveScreen)
	if err != nil {
		return false, err
	}
	return v != 0, nil
}

// ClearScrollback drops scrollback lines above the active viewport (CSI 3 J)
// without disturbing the active screen, cursor, or running process.
func (s *Screen) ClearScrollback() error {
	_, err := s.Write([]byte("\x1b[3J"))
	return err
}

// Title returns the terminal title set via OSC 0/2, or empty string if unset.
func (s *Screen) Title() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}
	return s.titleLocked(context.Background())
}

func (s *Screen) titleLocked(ctx context.Context) (string, error) {
	// GhosttyString on wasm32: { ptr: uint32, len: uint32 } = 8 bytes.
	const strStructSize = wasmPtrSize * 2
	outAddr, err := s.wasmAlloc(ctx, strStructSize)
	if err != nil {
		return "", err
	}
	defer s.wasmFree(ctx, outAddr, strStructSize)

	res, err := s.fnTermGet.Call(ctx, uint64(s.term), uint64(terminalDataTitle), uint64(outAddr))
	if err != nil {
		return "", fmt.Errorf("termvt: terminal_get(title): %w", err)
	}
	if err := checkResult("ghostty_terminal_get(title)", res[0]); err != nil {
		return "", err
	}
	pair, ok := s.mod.Memory().Read(outAddr, strStructSize)
	if !ok {
		return "", errors.New("termvt: read title GhosttyString failed")
	}
	ptr := binary.LittleEndian.Uint32(pair[0:4])
	length := binary.LittleEndian.Uint32(pair[4:8])
	if ptr == 0 || length == 0 {
		return "", nil
	}
	data, ok := s.mod.Memory().Read(ptr, length)
	if !ok {
		return "", errors.New("termvt: read title bytes failed")
	}
	return string(data), nil
}

// Close releases all native/WASM resources owned by the Screen.
func (s *Screen) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true

	ctx := context.Background()
	if s.fmtPlain != 0 && s.fnFmtFree != nil {
		_, _ = s.fnFmtFree.Call(ctx, uint64(s.fmtPlain))
		s.fmtPlain = 0
	}
	if s.fmtHTML != 0 && s.fnFmtFree != nil {
		_, _ = s.fnFmtFree.Call(ctx, uint64(s.fmtHTML))
		s.fmtHTML = 0
	}
	if s.fmtVT != 0 && s.fnFmtFree != nil {
		_, _ = s.fnFmtFree.Call(ctx, uint64(s.fmtVT))
		s.fmtVT = 0
	}
	if s.mouseEv != 0 && s.fnMouseEvFree != nil {
		_, _ = s.fnMouseEvFree.Call(ctx, uint64(s.mouseEv))
		s.mouseEv = 0
	}
	if s.mouseEnc != 0 && s.fnMouseEncFree != nil {
		_, _ = s.fnMouseEncFree.Call(ctx, uint64(s.mouseEnc))
		s.mouseEnc = 0
	}
	if s.term != 0 && s.fnTermFree != nil {
		_, _ = s.fnTermFree.Call(ctx, uint64(s.term))
		s.term = 0
	}
	if s.mod != nil {
		err := s.mod.Close(ctx)
		s.mod = nil
		return err
	}
	return nil
}

func (s *Screen) getUint16(ctx context.Context, key uint32) (uint16, error) {
	const size = 2
	addr, err := s.wasmAlloc(ctx, size)
	if err != nil {
		return 0, err
	}
	defer s.wasmFree(ctx, addr, size)

	res, err := s.fnTermGet.Call(ctx, uint64(s.term), uint64(key), uint64(addr))
	if err != nil {
		return 0, fmt.Errorf("termvt: terminal_get(%d): %w", key, err)
	}
	if err := checkResult("ghostty_terminal_get", res[0]); err != nil {
		return 0, err
	}
	v, ok := s.mod.Memory().ReadUint16Le(addr)
	if !ok {
		return 0, errors.New("termvt: read uint16 failed")
	}
	return v, nil
}

func (s *Screen) getUint32(ctx context.Context, key uint32) (uint32, error) {
	const size = 4
	addr, err := s.wasmAlloc(ctx, size)
	if err != nil {
		return 0, err
	}
	defer s.wasmFree(ctx, addr, size)

	res, err := s.fnTermGet.Call(ctx, uint64(s.term), uint64(key), uint64(addr))
	if err != nil {
		return 0, fmt.Errorf("termvt: terminal_get(%d): %w", key, err)
	}
	if err := checkResult("ghostty_terminal_get", res[0]); err != nil {
		return 0, err
	}
	v, ok := s.mod.Memory().ReadUint32Le(addr)
	if !ok {
		return 0, errors.New("termvt: read uint32 failed")
	}
	return v, nil
}

func (s *Screen) getBool(ctx context.Context, key uint32) (bool, error) {
	addr, err := s.wasmAlloc(ctx, 1)
	if err != nil {
		return false, err
	}
	defer s.wasmFree(ctx, addr, 1)

	res, err := s.fnTermGet.Call(ctx, uint64(s.term), uint64(key), uint64(addr))
	if err != nil {
		return false, fmt.Errorf("termvt: terminal_get(%d): %w", key, err)
	}
	if err := checkResult("ghostty_terminal_get", res[0]); err != nil {
		return false, err
	}
	b, ok := s.mod.Memory().ReadByte(addr)
	if !ok {
		return false, errors.New("termvt: read bool failed")
	}
	return b != 0, nil
}

func (s *Screen) wasmAlloc(ctx context.Context, size uint32) (uint32, error) {
	res, err := s.fnAlloc.Call(ctx, uint64(size))
	if err != nil {
		return 0, fmt.Errorf("termvt: wasm_alloc(%d): %w", size, err)
	}
	ptr := uint32(res[0])
	if ptr == 0 {
		return 0, fmt.Errorf("termvt: wasm_alloc(%d) returned null", size)
	}
	return ptr, nil
}

func (s *Screen) wasmFree(ctx context.Context, ptr, size uint32) {
	if ptr == 0 {
		return
	}
	_, _ = s.fnFree.Call(ctx, uint64(ptr), uint64(size))
}

func (s *Screen) allocOpaque(ctx context.Context) (uint32, error) {
	res, err := s.fnAllocOpaque.Call(ctx)
	if err != nil {
		return 0, fmt.Errorf("termvt: alloc_opaque: %w", err)
	}
	slot := uint32(res[0])
	if slot == 0 {
		return 0, errors.New("termvt: alloc_opaque returned null")
	}
	return slot, nil
}

func (s *Screen) takeOpaque(ctx context.Context, slot uint32) (uint32, error) {
	res, err := s.fnTakeOpaque.Call(ctx, uint64(slot))
	if err != nil {
		return 0, fmt.Errorf("termvt: take_opaque: %w", err)
	}
	h := uint32(res[0])
	if h == 0 {
		return 0, errors.New("termvt: take_opaque returned null handle")
	}
	return h, nil
}

func (s *Screen) freeOpaque(ctx context.Context, slot uint32) {
	if slot == 0 {
		return
	}
	_, _ = s.fnFreeOpaque.Call(ctx, uint64(slot))
}

func checkResult(op string, raw uint64) error {
	code := int32(raw)
	if code == ghosttySuccess {
		return nil
	}
	return fmt.Errorf("termvt: %s failed (code %d)", op, code)
}
