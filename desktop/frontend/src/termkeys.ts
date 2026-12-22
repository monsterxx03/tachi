// Maps browser KeyboardEvents to VT/ANSI byte sequences for direct interactive
// terminal input. Printable characters and IME text are intentionally left to
// the hidden <textarea>'s onChange / compositionend handlers so macOS/Linux
// CJK input methods and dead-key layouts work natively.

import type { KeyboardEvent } from 'react'
import { IS_MAC } from './platform'

const FUNCTION_KEYS: Record<string, string> = {
  F1: '\x1bOP',
  F2: '\x1bOQ',
  F3: '\x1bOR',
  F4: '\x1bOS',
  F5: '\x1b[15~',
  F6: '\x1b[17~',
  F7: '\x1b[18~',
  F8: '\x1b[19~',
  F9: '\x1b[20~',
  F10: '\x1b[21~',
  F11: '\x1b[23~',
  F12: '\x1b[24~',
}

const ARROW_SUFFIX: Record<string, string> = {
  ArrowUp: 'A',
  ArrowDown: 'B',
  ArrowRight: 'C',
  ArrowLeft: 'D',
}

function xtermMod(e: Pick<KeyboardEvent, 'shiftKey' | 'altKey' | 'ctrlKey'>): number {
  return 1 + (e.shiftKey ? 1 : 0) + (e.altKey ? 2 : 0) + (e.ctrlKey ? 4 : 0)
}

// shouldLetBrowserHandle reports shortcuts that belong to OS/app chrome
// (e.g. Cmd+J/K/E/B/C/V on macOS, Ctrl+Shift+C/V on Linux/Windows) and must
// not be intercepted by the terminal screen.
export function shouldLetBrowserHandle(e: KeyboardEvent): boolean {
  if (IS_MAC && e.metaKey && !e.ctrlKey && !e.altKey) {
    // Allow macOS line-editing conveniences (Cmd+ArrowLeft/Right/Backspace,
    // without Shift) to go into the terminal; everything else (Cmd+C/V/J/K/
    // Shift+[/]/Shift+Arrow/1..9/...) passes through to app/OS shortcuts.
    if (!e.shiftKey && (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'Backspace')) {
      return false
    }
    return true
  }
  if (!IS_MAC && e.ctrlKey && !e.altKey && !e.metaKey) {
    const k = e.key.toLowerCase()
    if (e.shiftKey && (k === 'b' || k === 'c' || k === 'v' || k === 't' || e.code === 'BracketLeft' || e.code === 'BracketRight' || e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
      return true
    }
    if (!e.shiftKey && e.code >= 'Digit1' && e.code <= 'Digit9') {
      return true
    }
    if ((!e.shiftKey && (e.key === '=' || e.key === '-' || e.key === '0')) || (e.shiftKey && e.key === '+')) {
      return true
    }
  }
  return false
}

// keyEventToTerminalBytes translates control/navigation/function keys into VT
// sequences. Returns null for regular printable keys (handled by <textarea>
// input/composition events) and OS/app shortcuts.
export function keyEventToTerminalBytes(e: KeyboardEvent): string | null {
  if (shouldLetBrowserHandle(e)) return null

  const { key, ctrlKey, altKey, shiftKey, metaKey } = e

  // Ignore bare modifier presses.
  if (key === 'Shift' || key === 'Control' || key === 'Alt' || key === 'Meta' || key === 'CapsLock') {
    return null
  }

  // macOS Command line-navigation conveniences inside the terminal.
  if (IS_MAC && metaKey && !ctrlKey && !altKey) {
    if (key === 'ArrowLeft') return '\x01' // Ctrl+A (line start)
    if (key === 'ArrowRight') return '\x05' // Ctrl+E (line end)
    if (key === 'Backspace') return '\x15' // Ctrl+U (kill line)
    return null
  }

  // Standard Ctrl+<key> control codes (Ctrl+A..Z, Ctrl+[, Ctrl+\, Ctrl+], etc.).
  if (ctrlKey && !metaKey && !altKey) {
    const lower = key.length === 1 ? key.toLowerCase() : ''
    if (lower >= 'a' && lower <= 'z') {
      return String.fromCharCode(lower.charCodeAt(0) - 96)
    }
    if (key === ' ' || key === '@') return '\x00'
    if (key === '[') return '\x1b'
    if (key === '\\') return '\x1c'
    if (key === ']') return '\x1d'
    if (key === '^' || key === '6') return '\x1e'
    if (key === '_' || key === '-' || key === '/') return '\x1f'
  }

  if (key === 'Enter') return '\r'
  if (key === 'Backspace') return altKey ? '\x1b\x7f' : '\x7f'
  if (key === 'Tab') return shiftKey ? '\x1b[Z' : '\t'
  if (key === 'Escape') return '\x1b'
  if (key === 'Delete') return '\x1b[3~'
  if (key === 'Insert') return '\x1b[2~'
  if (key === 'Home') return '\x1b[H'
  if (key === 'End') return '\x1b[F'
  if (key === 'PageUp') return '\x1b[5~'
  if (key === 'PageDown') return '\x1b[6~'

  const arrow = ARROW_SUFFIX[key]
  if (arrow) {
    if (altKey && !ctrlKey && !shiftKey) {
      if (key === 'ArrowLeft') return '\x1bb'
      if (key === 'ArrowRight') return '\x1bf'
    }
    const mod = xtermMod(e)
    return mod > 1 ? `\x1b[1;${mod}${arrow}` : `\x1b[${arrow}`
  }

  if (FUNCTION_KEYS[key]) {
    return FUNCTION_KEYS[key]
  }

  return null
}

// normalizeTerminalPaste converts clipboard line breaks into carriage returns
// expected by interactive shells and PTY line disciplines.
export function normalizeTerminalPaste(text: string): string {
  return text.replace(/\r\n|\n/g, '\r')
}
