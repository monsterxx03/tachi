package termvt

// Mouse reporting support: queries the terminal's mouse modes and encodes
// pointer events into the escape sequences the running program expects
// (X10, UTF-8, SGR, URxvt, SGR-Pixels) using libghostty-vt's mouse encoder.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/tetratelabs/wazero/api"
)

// MouseAction is what the pointer did. Values match the numbers the desktop
// frontend sends over the binding (desktop/frontend/src/terminal.tsx).
type MouseAction int

const (
	MouseActionPress MouseAction = iota
	MouseActionRelease
	MouseActionMotion
)

// MouseButton identifies the pointer button; wheel up/down use buttons 4/5 as
// xterm-encoded mouse reporting expects.
type MouseButton int

const (
	MouseButtonNone      MouseButton = 0
	MouseButtonLeft      MouseButton = 1
	MouseButtonRight     MouseButton = 2
	MouseButtonMiddle    MouseButton = 3
	MouseButtonWheelUp   MouseButton = 4
	MouseButtonWheelDown MouseButton = 5
)

// MouseMods is the Ghostty modifier bitmask that accompanies a mouse event.
type MouseMods uint8

const (
	MouseModShift MouseMods = 1 << 0
	MouseModCtrl  MouseMods = 1 << 1
	MouseModAlt   MouseMods = 1 << 2
	MouseModSuper MouseMods = 1 << 3
)

// MouseEvent describes one pointer action in grid cell coordinates (0-based).
// CellWPx / CellHPx carry the rendered cell size for programs that request
// pixel-precise reporting (mode 1016); zero falls back to 1 pixel per cell.
type MouseEvent struct {
	Action  MouseAction
	Button  MouseButton
	Mods    MouseMods
	Col     int
	Row     int
	CellWPx int
	CellHPx int
}

// mouseReportAnyMotionMode is DEC private mode 1003 (any-event tracking), the
// only mode that reports pointer motion while no button is held.
const mouseReportAnyMotionMode uint16 = 1003

// MouseState reports whether the running program has requested mouse reporting
// in any mode, and whether it wants motion events even with no button held
// (mode 1003).
func (s *Screen) MouseState() (tracking, anyMotion bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, false, ErrClosed
	}
	return s.mouseStateLocked(context.Background())
}

func (s *Screen) mouseStateLocked(ctx context.Context) (tracking, anyMotion bool, err error) {
	tracking, err = s.getBool(ctx, terminalDataMouseTracking)
	if err != nil {
		return false, false, err
	}
	anyMotion, err = s.getModeLocked(ctx, mouseReportAnyMotionMode)
	if err != nil {
		return tracking, false, err
	}
	return tracking, anyMotion, nil
}

func (s *Screen) getModeLocked(ctx context.Context, mode uint16) (bool, error) {
	// GhosttyTerminalModeConfig on wasm32: GhosttyMode (uint16) at offset 0,
	// bool value at offset 2 (4 bytes with alignment).
	const size = 4
	addr, err := s.wasmAlloc(ctx, size)
	if err != nil {
		return false, err
	}
	defer s.wasmFree(ctx, addr, size)

	buf := make([]byte, size)
	binary.LittleEndian.PutUint16(buf[0:2], mode)
	if !s.mod.Memory().Write(addr, buf) {
		return false, errors.New("termvt: memory write mode failed")
	}
	res, err := s.fnTermGet.Call(ctx, uint64(s.term), uint64(terminalDataMode), uint64(addr))
	if err != nil {
		return false, fmt.Errorf("termvt: terminal_get(mode): %w", err)
	}
	if err := checkResult("ghostty_terminal_get(mode)", res[0]); err != nil {
		return false, err
	}
	val, ok := s.mod.Memory().ReadByte(addr + 2)
	if !ok {
		return false, errors.New("termvt: read mode value failed")
	}
	return val != 0, nil
}

// EncodeMouse turns a pointer event into the escape sequence the terminal's
// running program expects, following the mouse tracking mode and encoding it
// has enabled. Events the current mode does not report encode to no bytes.
func (s *Screen) EncodeMouse(ev MouseEvent) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	ctx := context.Background()
	if err := s.ensureMouseLocked(ctx); err != nil {
		return nil, err
	}
	res, err := s.fnMouseEncSetFromTerminal.Call(ctx, uint64(s.mouseEnc), uint64(s.term))
	if err != nil {
		return nil, fmt.Errorf("termvt: mouse_encoder_set_from_terminal: %w", err)
	}
	if err := checkResult("ghostty_mouse_encoder_set_from_terminal", res[0]); err != nil {
		return nil, err
	}

	cellW, cellH := ev.CellWPx, ev.CellHPx
	if cellW <= 0 {
		cellW = 1
	}
	if cellH <= 0 {
		cellH = 1
	}
	// Keep the geometry multiplication inside uint32 and sane for pixel modes.
	if cellW > maxMouseCellPx {
		cellW = maxMouseCellPx
	}
	if cellH > maxMouseCellPx {
		cellH = maxMouseCellPx
	}
	cols, rows := int(s.cols), int(s.rows)
	if err := s.setMouseSizeLocked(ctx, uint32(cols*cellW), uint32(rows*cellH), uint32(cellW), uint32(cellH)); err != nil {
		return nil, err
	}

	buttonPressed := ev.Action == MouseActionPress ||
		(ev.Action == MouseActionMotion && ev.Button != MouseButtonNone)
	if err := s.setMouseBoolOptLocked(ctx, mouseEncOptAnyButtonPressed, buttonPressed); err != nil {
		return nil, err
	}

	col := clampIntRange(ev.Col, 0, max(0, cols-1))
	row := clampIntRange(ev.Row, 0, max(0, rows-1))
	if err := s.setMouseEventLocked(ctx, ev, col, row, cellW, cellH); err != nil {
		return nil, err
	}

	bufLen := uint32(mouseEventBufBytes)
	for range 2 {
		outPtr, err := s.wasmAlloc(ctx, bufLen)
		if err != nil {
			return nil, err
		}
		writtenPtr, err := s.wasmAlloc(ctx, 4)
		if err != nil {
			s.wasmFree(ctx, outPtr, bufLen)
			return nil, err
		}
		res, callErr := s.fnMouseEncEncode.Call(ctx, uint64(s.mouseEnc), uint64(s.mouseEv),
			uint64(outPtr), uint64(bufLen), uint64(writtenPtr))
		written, okW := s.mod.Memory().ReadUint32Le(writtenPtr)
		s.wasmFree(ctx, writtenPtr, 4)
		if callErr != nil {
			s.wasmFree(ctx, outPtr, bufLen)
			return nil, fmt.Errorf("termvt: mouse_encoder_encode: %w", callErr)
		}
		if int32(res[0]) == ghosttyOutOfSpace && written > bufLen {
			// Needed size reported in the out parameter; retry once with it.
			s.wasmFree(ctx, outPtr, bufLen)
			bufLen = written
			continue
		}
		if err := checkResult("ghostty_mouse_encoder_encode", res[0]); err != nil {
			s.wasmFree(ctx, outPtr, bufLen)
			return nil, err
		}
		var out []byte
		if written > 0 && okW {
			raw, ok := s.mod.Memory().Read(outPtr, written)
			if ok {
				out = append([]byte(nil), raw...)
			}
		}
		s.wasmFree(ctx, outPtr, bufLen)
		return out, nil
	}
	return nil, errors.New("termvt: mouse_encoder_encode: output buffer too small")
}

func (s *Screen) ensureMouseLocked(ctx context.Context) error {
	if s.mouseEnc == 0 {
		slot, err := s.allocOpaque(ctx)
		if err != nil {
			return err
		}
		defer s.freeOpaque(ctx, slot)
		res, err := s.fnMouseEncNew.Call(ctx, 0, uint64(slot))
		if err != nil {
			return fmt.Errorf("termvt: mouse_encoder_new: %w", err)
		}
		if err := checkResult("ghostty_mouse_encoder_new", res[0]); err != nil {
			return err
		}
		h, err := s.takeOpaque(ctx, slot)
		if err != nil {
			return err
		}
		s.mouseEnc = h
		if err := s.setMouseBoolOptLocked(ctx, mouseEncOptTrackLastCell, true); err != nil {
			return err
		}
	}
	if s.mouseEv == 0 {
		slot, err := s.allocOpaque(ctx)
		if err != nil {
			return err
		}
		defer s.freeOpaque(ctx, slot)
		res, err := s.fnMouseEvNew.Call(ctx, 0, uint64(slot))
		if err != nil {
			return fmt.Errorf("termvt: mouse_event_new: %w", err)
		}
		if err := checkResult("ghostty_mouse_event_new", res[0]); err != nil {
			return err
		}
		h, err := s.takeOpaque(ctx, slot)
		if err != nil {
			return err
		}
		s.mouseEv = h
	}
	return nil
}

func (s *Screen) setMouseBoolOptLocked(ctx context.Context, opt uint32, v bool) error {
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
	res, err := s.fnMouseEncSet.Call(ctx, uint64(s.mouseEnc), uint64(opt), uint64(ptr))
	if err != nil {
		return fmt.Errorf("termvt: mouse_encoder_set(%d): %w", opt, err)
	}
	return checkResult("ghostty_mouse_encoder_set", res[0])
}

// setMouseSizeLocked updates the encoder's geometry only when something
// changed: repeating an unchanged size is cheap, but the encoder forgets its
// motion cell history whenever the size option changes.
func (s *Screen) setMouseSizeLocked(ctx context.Context, screenW, screenH, cellW, cellH uint32) error {
	want := [4]uint32{screenW, screenH, cellW, cellH}
	if s.mouseSizeSet && s.mouseSize == want {
		return nil
	}
	ptr, err := s.wasmAlloc(ctx, mouseSizeStructBytes)
	if err != nil {
		return err
	}
	defer s.wasmFree(ctx, ptr, mouseSizeStructBytes)
	buf := make([]byte, mouseSizeStructBytes)
	// GhosttyMouseEncoderSize on wasm32: size_t size (4) + 8 x uint32.
	binary.LittleEndian.PutUint32(buf[0:], mouseSizeStructBytes)
	binary.LittleEndian.PutUint32(buf[4:], screenW)
	binary.LittleEndian.PutUint32(buf[8:], screenH)
	binary.LittleEndian.PutUint32(buf[12:], cellW)
	binary.LittleEndian.PutUint32(buf[16:], cellH)
	if !s.mod.Memory().Write(ptr, buf) {
		return errors.New("termvt: memory write mouse size failed")
	}
	res, err := s.fnMouseEncSet.Call(ctx, uint64(s.mouseEnc), uint64(mouseEncOptSize), uint64(ptr))
	if err != nil {
		return fmt.Errorf("termvt: mouse_encoder_set(size): %w", err)
	}
	if err := checkResult("ghostty_mouse_encoder_set(size)", res[0]); err != nil {
		return err
	}
	s.mouseSize = want
	s.mouseSizeSet = true
	return nil
}

func (s *Screen) setMouseEventLocked(ctx context.Context, ev MouseEvent, col, row, cellW, cellH int) error {
	call := func(name string, fn api.Function, args ...uint64) error {
		res, err := fn.Call(ctx, args...)
		if err != nil {
			return fmt.Errorf("termvt: %s: %w", name, err)
		}
		return checkResult(name, res[0])
	}
	if err := call("ghostty_mouse_event_set_action", s.fnMouseEvSetAction,
		uint64(s.mouseEv), uint64(int(ev.Action))); err != nil {
		return err
	}
	if ev.Button == MouseButtonNone {
		if err := call("ghostty_mouse_event_clear_button", s.fnMouseEvClearButton, uint64(s.mouseEv)); err != nil {
			return err
		}
	} else {
		if err := call("ghostty_mouse_event_set_button", s.fnMouseEvSetButton,
			uint64(s.mouseEv), uint64(int(ev.Button))); err != nil {
			return err
		}
	}
	if err := call("ghostty_mouse_event_set_mods", s.fnMouseEvSetMods,
		uint64(s.mouseEv), uint64(ev.Mods)); err != nil {
		return err
	}
	// Position is surface-space pixels; with the size option above, the
	// encoder maps it back to the cell (or pixel-coordinate) it reports.
	posPtr, err := s.wasmAlloc(ctx, 8)
	if err != nil {
		return err
	}
	defer s.wasmFree(ctx, posPtr, 8)
	pos := make([]byte, 8)
	binary.LittleEndian.PutUint32(pos[0:], math.Float32bits(float32(col)*float32(cellW)+float32(cellW)/2))
	binary.LittleEndian.PutUint32(pos[4:], math.Float32bits(float32(row)*float32(cellH)+float32(cellH)/2))
	if !s.mod.Memory().Write(posPtr, pos) {
		return errors.New("termvt: memory write mouse position failed")
	}
	return call("ghostty_mouse_event_set_position", s.fnMouseEvSetPosition,
		uint64(s.mouseEv), uint64(posPtr))
}

func clampIntRange(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
