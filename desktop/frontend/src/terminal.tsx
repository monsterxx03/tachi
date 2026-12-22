// Right-side terminal panel: displays live colored output (rendered by
// libghostty-vt on the backend) for running AI commands, user-opened auxiliary
// shells, and recently finished terminal snapshots of the active session.
//
// Supports direct click-to-type keyboard interaction on the terminal screen
// (Tab completion, arrows, Ctrl+C/D/L/R, IME, clipboard paste, auto-resize),
// OS-level canonical echo-off password detection with a dedicated masked bar,
// manual AI privacy protection, waiting-for-input prompts, copy/quote
// selection, stop, and dismissing finished tabs.

import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { ArrowDown, Check, Copy, Lock, MessageSquarePlus, Plus, Shield, Square, Terminal, X } from 'lucide-react'
import {
  AgentService,
  type TerminalEntryVO,
  type TerminalFrameVO,
} from '../bindings/github.com/monsterxx03/tachi/desktop'
import { localTerminalBackend, type TerminalBackend } from './terminalapi'
import { FindBar, FindButton, useFind } from './find'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { clampPanelWidth as clampSharedWidth, copyText, imeActive, widePanelRoom } from './lib'
import { IS_MAC, isMod, MOD_KEY } from './platform'
import { SelectionAsk } from './selask'
import { keyEventToTerminalBytes, normalizeTerminalPaste, shouldLetBrowserHandle } from './termkeys'
import { extractTerminalLinkAt, terminalTabLabel } from './termlinks'
import type { OpenFile } from './useFileTree'
import { CloseButton } from './viewer'

const HL_TERM_LINK = 'tachi-term-link'
const SCROLL_BOTTOM_THRESHOLD = 48

// Mouse reporting numbers sent to desktop/agent_terminal.go (see pkg/termvt/mouse.go).
const MOUSE_ACTION_PRESS = 0
const MOUSE_ACTION_RELEASE = 1
const MOUSE_ACTION_MOTION = 2
const MOUSE_BTN_LEFT = 1
const MOUSE_BTN_RIGHT = 2
const MOUSE_BTN_MIDDLE = 3
const MOUSE_BTN_WHEEL_UP = 4
const MOUSE_BTN_WHEEL_DOWN = 5
const MOUSE_MOD_SHIFT = 1
const MOUSE_MOD_CTRL = 2
const MOUSE_MOD_ALT = 4
const MOUSE_MOD_SUPER = 8
const WHEEL_STEP_PX = 40

// Width bounds mirrored by desktop/agent_terminal.go (terminalPanelMinWidth / MaxWidth).
// Uses the same wide-panel rule as the built-in browser: up to 1600px, reserving a
// compact 320px floor for the chat column instead of capping at 50% / 560px.
export const TERMINAL_PANEL_DEFAULT_WIDTH = 440
export const TERMINAL_PANEL_MIN_WIDTH = 320
const TERMINAL_PANEL_MAX_WIDTH = 1600
const TERMINAL_CHAT_MIN_WIDTH = 320
const TERMINAL_PANEL_KEY_STEP = 24
const MAX_AI_QUOTE_LINES = 120
const MAX_AI_QUOTE_CHARS = 8000

interface CachedTerminalView {
  frame: TerminalFrameVO
  style: string
  rows: string[]
}

// Cache the last viewed entries/frame per session so closing and reopening
// the panel with Cmd+J paints the previous tabs and screen immediately instead
// of flashing through an empty/loading state while watch() resolves.
const sessionPanelCache = new Map<string, { entries: TerminalEntryVO[]; frames: Map<string, CachedTerminalView> }>()

function getCachedSession(sid: string) {
  if (!sid) return undefined
  return sessionPanelCache.get(sid)
}

function setCachedEntries(sid: string, entries: TerminalEntryVO[]) {
  if (!sid) return
  const cur = sessionPanelCache.get(sid) ?? { entries: [], frames: new Map() }
  cur.entries = entries
  sessionPanelCache.set(sid, cur)
}

function setCachedFrame(sid: string, name: string, view: CachedTerminalView | null) {
  if (!sid || !name) return
  const cur = sessionPanelCache.get(sid) ?? { entries: [], frames: new Map() }
  if (view) cur.frames.set(name, view)
  else cur.frames.delete(name)
  sessionPanelCache.set(sid, cur)
}
const MIN_TERM_COLS = 20
const MAX_TERM_COLS = 400
const MIN_TERM_ROWS = 5
const MAX_TERM_ROWS = 200
const RESIZE_DEBOUNCE_MS = 80

interface CellMetrics {
  w: number
  h: number
  cols: number
  rows: number
  viewH: number
}

const panelRoom = () => widePanelRoom(TERMINAL_PANEL_MIN_WIDTH, TERMINAL_PANEL_MAX_WIDTH, TERMINAL_CHAT_MIN_WIDTH)
const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, TERMINAL_PANEL_MIN_WIDTH)
const clampInt = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, v))

function trimTerminalQuote(plain: string): string {
  const trimmed = plain.replace(/\s+$/, '')
  if (!trimmed) return ''
  const lines = trimmed.split('\n')
  let out = lines.length > MAX_AI_QUOTE_LINES ? lines.slice(-MAX_AI_QUOTE_LINES).join('\n') : trimmed
  if (out.length > MAX_AI_QUOTE_CHARS) {
    out = out.slice(-MAX_AI_QUOTE_CHARS)
  }
  return out
}

function terminalSourceLabel(snap: Pick<TerminalFrameVO, 'name' | 'kind' | 'dir'>): string {
  if (snap.kind === 'shell') {
    return snap.dir ? `辅助终端 ${snap.name} (${snap.dir})` : `辅助终端 ${snap.name}`
  }
  return `终端 ${snap.name}`
}

// Width of a non-ASCII code point in terminal cells (wcwidth's wide table, plus
// the zero-width marks a cell never occupies). Ghostty's grid already counts them
// this way; the browser needs the same answer to pin each rune to its column.
function isWideRune(cp: number): boolean {
  return (
    (cp >= 0x1100 && cp <= 0x115f) || cp === 0x2329 || cp === 0x232a ||
    (cp >= 0x2e80 && cp <= 0x303e) || (cp >= 0x3041 && cp <= 0x33ff) ||
    (cp >= 0x3400 && cp <= 0x4dbf) || (cp >= 0x4e00 && cp <= 0xa4cf) ||
    (cp >= 0xa960 && cp <= 0xa97f) || (cp >= 0xac00 && cp <= 0xd7a3) ||
    (cp >= 0xf900 && cp <= 0xfaff) || (cp >= 0xfe10 && cp <= 0xfe19) ||
    (cp >= 0xfe30 && cp <= 0xfe6f) || (cp >= 0xff00 && cp <= 0xff60) ||
    (cp >= 0xffe0 && cp <= 0xffe6) || (cp >= 0x1f300 && cp <= 0x1f64f) ||
    (cp >= 0x1f680 && cp <= 0x1f6ff) || (cp >= 0x1f900 && cp <= 0x1f9ff) ||
    (cp >= 0x1fa70 && cp <= 0x1faff) || (cp >= 0x20000 && cp <= 0x3fffd)
  )
}

function runeWidth(cp: number): number {
  if (cp < 0x20 || (cp >= 0x7f && cp < 0xa0) || cp === 0x200b || cp === 0x200c || cp === 0x200d || cp === 0xfeff) return 0
  if ((cp >= 0x300 && cp <= 0x36f) || (cp >= 0xfe00 && cp <= 0xfe0f) || (cp >= 0xe0100 && cp <= 0xe01ef)) return 0
  if (cp >= 0x1f3fb && cp <= 0x1f3ff) return 0
  return isWideRune(cp) ? 2 : 1
}

function lineDisplayWidth(s: string): number {
  let w = 0
  for (const ch of s) w += runeWidth(ch.codePointAt(0)!)
  return w
}

function cellSpan(content: string, cp: number): string {
  const w = runeWidth(cp)
  if (w === 0) return content
  return `<span class="terminal-cell" style="width:${w}ch">${content}</span>`
}

const ROW_TOKEN_RE = /<[^>]*>|&#x[0-9a-fA-F]+;|&#\d+;|[^<&]+|&/g

// Pin every non-ASCII rune of a row to its grid column. Ghostty's HTML formatter
// emits styled runs as raw text and escapes non-ASCII runes as numeric entities;
// in the monospace stack those runes are usually drawn by a fallback font whose
// advance is not one cell (➜ is ~1.7 cells wide, ✭ ~2.7), so the rest of the row
// drifts right while the cursor overlay stays on exact grid columns. An
// inline-block of exactly w·ch puts every following character back on its column
// (a wider glyph simply overflows into its neighbour, the way a terminal does).
// Pure-ASCII runs are left alone, so the common case costs no extra elements.
function wrapRowCells(row: string): string {
  return row.replace(ROW_TOKEN_RE, (tok) => {
    if (tok[0] === '<') return tok
    if (tok[0] === '&') {
      const m = /^&#(?:x([0-9a-fA-F]+)|(\d+));$/.exec(tok)
      if (!m) return tok
      const cp = m[1] ? parseInt(m[1], 16) : parseInt(m[2], 10)
      if (cp < 0x80) return tok
      return cellSpan(tok, cp)
    }
    let out = ''
    for (const ch of tok) {
      const cp = ch.codePointAt(0)!
      out += cp < 0x80 ? ch : cellSpan(ch, cp)
    }
    return out
  })
}

// Strip HTML tags and decode entities from a single row when measuring progress
// bar text width (only invoked when cursorX === 0).
function stripRowHTML(row: string): string {
  if (!row) return ''
  return row
    .replace(/<[^>]*>/g, '')
    .replace(/&#x([0-9a-fA-F]+);/g, (_, hex) => String.fromCodePoint(parseInt(hex, 16)))
    .replace(/&#(\d+);/g, (_, dec) => String.fromCodePoint(parseInt(dec, 10)))
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'")
    .replace(/&amp;/g, '&')
}

function renderRowInnerHTML(raw: string): string {
  return raw ? wrapRowCells(raw) : '<br>'
}

function createRowElement(raw: string): HTMLDivElement {
  const div = document.createElement('div')
  div.className = 'terminal-row'
  div.innerHTML = renderRowInnerHTML(raw)
  return div
}

function paintAllRows(host: HTMLDivElement, rows: string[]) {
  if (rows.length === 0) {
    host.textContent = ''
    return
  }
  const tpl = document.createElement('template')
  let html = ''
  for (let i = 0; i < rows.length; i++) {
    html += `<div class="terminal-row">${renderRowInnerHTML(rows[i])}</div>`
  }
  tpl.innerHTML = html
  host.replaceChildren(tpl.content)
}

function applyRowDiffToDOM(
  host: HTMLDivElement,
  dropTop: number,
  totalRows: number,
  patches: Array<{ i: number; h: string }> | null | undefined,
) {
  if (dropTop > 0) {
    let n = Math.min(dropTop, host.childElementCount)
    while (n > 0 && host.firstElementChild) {
      host.removeChild(host.firstElementChild)
      n--
    }
  }
  while (host.childElementCount > totalRows && host.lastElementChild) {
    host.removeChild(host.lastElementChild)
  }
  if (host.childElementCount < totalRows) {
    const frag = document.createDocumentFragment()
    for (let i = host.childElementCount; i < totalRows; i++) {
      frag.appendChild(createRowElement(''))
    }
    host.appendChild(frag)
  }
  if (patches) {
    for (const p of patches) {
      const child = host.children[p.i] as HTMLDivElement | undefined
      if (child) {
        child.innerHTML = renderRowInnerHTML(p.h)
      }
    }
  }
}

function statusLabel(entry: Pick<TerminalEntryVO, 'running' | 'waitingInput' | 'waitingReason' | 'status' | 'exitCode'>): string {
  if (entry.running && entry.waitingInput) return entry.waitingReason || '等待输入'
  if (entry.running) return '运行中'
  if (entry.status === 'killed') return '已停止'
  if (entry.exitCode === 0) return '已完成'
  return `退出 ${entry.exitCode}`
}

export const TerminalPanel = memo(function TerminalPanel({
  sessionId,
  selectedName,
  onSelectName,
  width,
  onResizeCommit,
  onStopProcess,
  onQuoteToComposer,
  onOpenFile,
  onClose,
  backend = localTerminalBackend,
}: {
  sessionId: string
  selectedName: string
  onSelectName: (name: string) => void
  width: number
  onResizeCommit: (px: number) => void
  onStopProcess: (name: string) => Promise<void>
  onQuoteToComposer?: (source: string, text: string) => void
  onOpenFile?: (file: OpenFile) => void
  onClose: () => void
  backend?: TerminalBackend
}) {
  const [entries, setEntries] = useState<TerminalEntryVO[]>(() => getCachedSession(sessionId)?.entries ?? [])
  const [listLoaded, setListLoaded] = useState(() => Boolean(getCachedSession(sessionId)))
  const initialCachedView = useMemo(() => {
    const cached = getCachedSession(sessionId)
    if (!cached || !selectedName) return null
    return cached.frames.get(selectedName) ?? null
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  const [snapshot, setSnapshot] = useState<TerminalFrameVO | null>(() => initialCachedView?.frame ?? null)
  const [frameTick, setFrameTick] = useState(0)
  const [startingShell, setStartingShell] = useState(false)
  const [stopping, setStopping] = useState(false)
  const [copied, setCopied] = useState(false)
  const [sentToAI, setSentToAI] = useState(false)
  const [inputErr, setInputErr] = useState('')
  const [termFocused, setTermFocused] = useState(false)
  const [scrolledUp, setScrolledUp] = useState(false)
  const [linkHovered, setLinkHovered] = useState(false)
  const [metrics, setMetrics] = useState<CellMetrics>({ w: 0, h: 0, cols: 0, rows: 0, viewH: 0 })

  const panelRef = useRef<HTMLElement>(null)
  const tabstripRef = useRef<HTMLDivElement>(null)
  const screenRef = useRef<HTMLDivElement>(null)
  const rowsHostRef = useRef<HTMLDivElement>(null)
  const termStyleRef = useRef<HTMLStyleElement>(null)
  const rulerRef = useRef<HTMLSpanElement>(null)
  const termInputRef = useRef<HTMLTextAreaElement>(null)
  const composingRef = useRef(false)
  const stickBottomRef = useRef(true)
  const switchingTabRef = useRef(false)
  // Row-level state mirrored in refs so incremental frames patch DOM nodes
  // directly without re-rendering untouched scrollback lines.
  const rowsRef = useRef<string[]>(initialCachedView?.rows ? initialCachedView.rows.slice() : [])
  const styleRef = useRef<string>(initialCachedView?.style ?? '')
  const frameVerRef = useRef<number>(0)
  const domPaintedKeyRef = useRef<string>('')
  const domNeedsFullPaintRef = useRef<boolean>(Boolean(initialCachedView))
  // Leading-edge coalescing input queue: sends immediately when idle and merges
  // rapid keystrokes that arrive while a write is in flight.
  const pendingInputRef = useRef<{ sid: string; name: string; buf: string }>({ sid: '', name: '', buf: '' })
  const inputInFlightRef = useRef(false)
  const lastResizedRef = useRef<{ name: string; cols: number; rows: number } | null>(null)
  const selectedNameRef = useRef(selectedName)
  selectedNameRef.current = selectedName
  const sessionIdRef = useRef(sessionId)
  sessionIdRef.current = sessionId
  const entriesRef = useRef(entries)
  entriesRef.current = entries
  const onSelectNameRef = useRef(onSelectName)
  onSelectNameRef.current = onSelectName
  const watchReqRef = useRef(0)
  const [dragging, setDragging] = useState(false)
  const [room, setRoom] = useState(panelRoom)
  const find = useFind(screenRef, '.terminal-html, .terminal-plain', !!snapshot)
  const prevFindOpenRef = useRef(false)
  const lastLinkPointRef = useRef<{ x: number; y: number } | null>(null)
  // Pointer state for terminal-program mouse reporting: which button is held,
  // the last motion cell (so repeated moves in one cell stay local), wheel delta
  // accumulator, and the current screen geometry for mapping a point to a cell.
  const mousePressedRef = useRef(0)
  const lastMouseMotionRef = useRef('')
  const wheelAccumRef = useRef(0)
  const lastMousePosRef = useRef({ clientX: 0, clientY: 0, shiftKey: false, ctrlKey: false, altKey: false, metaKey: false })
  const mouseGeomRef = useRef({ scrollback: 0, cellW: 0, cellH: 0, cols: 0, rows: 0, padLeft: 0, padTop: 0 })
  const mouseTargetRef = useRef({ sessionId: '', name: '' })
  mouseTargetRef.current = { sessionId, name: snapshot?.name || '' }
  const mouseTracking = !!(snapshot && snapshot.running && snapshot.interactive && snapshot.mouseTracking)
  const mouseAnyMotion = !!(mouseTracking && snapshot.mouseAnyMotion)

  // Hand a pointer event to the running program when it asked for mouse
  // reporting. Callers decide local-vs-program first (Shift selects text and
  // Cmd/Ctrl opens links locally). Coordinates map onto the active grid.
  const sendTerminalMouse = useCallback(
    (action: number, button: number, e: { clientX: number; clientY: number; shiftKey: boolean; ctrlKey: boolean; altKey: boolean; metaKey: boolean }): boolean => {
      const { sessionId: sid, name } = mouseTargetRef.current
      if (!sid || !name || !mouseTracking) return false
      const el = screenRef.current
      if (!el) return false
      const g = mouseGeomRef.current
      if (g.cellW <= 0 || g.cellH <= 0) return false
      const rect = el.getBoundingClientRect()
      const x = e.clientX - rect.left + el.scrollLeft - g.padLeft
      const y = e.clientY - rect.top + el.scrollTop - g.padTop
      const col = clampInt(Math.floor(x / g.cellW), 0, Math.max(0, g.cols - 1))
      const row = clampInt(Math.floor(y / g.cellH) - g.scrollback, 0, Math.max(0, g.rows - 1))
      if (action === MOUSE_ACTION_MOTION) {
        const key = `${col},${row},${button}`
        if (lastMouseMotionRef.current === key) return true
        lastMouseMotionRef.current = key
      }
      lastMousePosRef.current = {
        clientX: e.clientX,
        clientY: e.clientY,
        shiftKey: e.shiftKey,
        ctrlKey: e.ctrlKey,
        altKey: e.altKey,
        metaKey: e.metaKey,
      }
      const mods =
        (e.shiftKey ? MOUSE_MOD_SHIFT : 0) |
        (e.ctrlKey ? MOUSE_MOD_CTRL : 0) |
        (e.altKey ? MOUSE_MOD_ALT : 0) |
        (e.metaKey ? MOUSE_MOD_SUPER : 0)
      void backend.mouse(
        sid,
        name,
        action,
        button,
        mods,
        col,
        row,
        Math.max(1, Math.round(g.cellW)),
        Math.max(1, Math.round(g.cellH)),
      ).catch(() => {})
      return true
    },
    [mouseTracking, backend],
  )

  const releaseTerminalMouse = useCallback(
    (e: { clientX: number; clientY: number; shiftKey: boolean; ctrlKey: boolean; altKey: boolean; metaKey: boolean }) => {
      const btn = mousePressedRef.current
      if (!btn) return
      mousePressedRef.current = 0
      sendTerminalMouse(MOUSE_ACTION_RELEASE, btn, e)
    },
    [sendTerminalMouse],
  )

  // Release can land outside the terminal (and outside the panel), so it is
  // observed on the window; blur drops a held button rather than leaving the
  // program stuck mid-drag.
  useEffect(() => {
    const onUp = (e: MouseEvent) => releaseTerminalMouse(e)
    const onBlur = () => {
      releaseTerminalMouse(lastMousePosRef.current)
    }
    window.addEventListener('mouseup', onUp)
    window.addEventListener('blur', onBlur)
    return () => {
      window.removeEventListener('mouseup', onUp)
      window.removeEventListener('blur', onBlur)
    }
  }, [releaseTerminalMouse])

  // Switching terminals or leaving mouse-reporting mode starts with a clean slate.
  useEffect(() => {
    mousePressedRef.current = 0
    lastMouseMotionRef.current = ''
    wheelAccumRef.current = 0
  }, [snapshot?.name, mouseTracking])

  // Wheel over a mouse-reporting program becomes wheel button events instead
  // of local scrollback scrolling; holding Shift still scrolls the buffer.
  useEffect(() => {
    const el = screenRef.current
    if (!el || !mouseTracking) return
    const onWheel = (e: WheelEvent) => {
      if (e.shiftKey || e.metaKey || e.ctrlKey || e.deltaY === 0) return
      e.preventDefault()
      const deltaY = e.deltaMode === 1 ? e.deltaY * WHEEL_STEP_PX : e.deltaY
      wheelAccumRef.current += deltaY
      let ticks = Math.trunc(wheelAccumRef.current / WHEEL_STEP_PX)
      if (ticks === 0) return
      wheelAccumRef.current -= ticks * WHEEL_STEP_PX
      ticks = Math.max(-20, Math.min(20, ticks))
      const button = ticks > 0 ? MOUSE_BTN_WHEEL_DOWN : MOUSE_BTN_WHEEL_UP
      const count = Math.abs(ticks)
      for (let i = 0; i < count; i++) sendTerminalMouse(MOUSE_ACTION_PRESS, button, e)
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [mouseTracking, sendTerminalMouse])

  const focusTerminal = useCallback(() => {
    termInputRef.current?.focus({ preventScroll: true })
  }, [])

  const clearLinkHighlight = useCallback(() => {
    setLinkHovered(false)
    if (typeof CSS !== 'undefined' && CSS.highlights) {
      CSS.highlights.delete(HL_TERM_LINK)
    }
  }, [])

  // Return focus to direct terminal input when the find bar closes.
  useEffect(() => {
    if (prevFindOpenRef.current && !find.open && snapshot?.interactive) {
      termInputRef.current?.focus({ preventScroll: true })
    }
    prevFindOpenRef.current = find.open
  }, [find.open, snapshot?.interactive])

  // Underline link/path immediately when Cmd/Ctrl is pressed over one, and
  // clear hover state on release or window blur.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((IS_MAC ? e.key === 'Meta' : e.key === 'Control') && lastLinkPointRef.current) {
        const { x, y } = lastLinkPointRef.current
        const match = extractTerminalLinkAt(screenRef.current, x, y)
        if (match && typeof CSS !== 'undefined' && CSS.highlights) {
          setLinkHovered(true)
          CSS.highlights.set(HL_TERM_LINK, new Highlight(match.range))
        }
      }
    }
    const onKeyUp = (e: KeyboardEvent) => {
      if (e.key === 'Meta' || e.key === 'Control') clearLinkHighlight()
    }
    const onBlur = () => clearLinkHighlight()
    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('keyup', onKeyUp)
    window.addEventListener('blur', onBlur)
    return () => {
      window.removeEventListener('keydown', onKeyDown)
      window.removeEventListener('keyup', onKeyUp)
      window.removeEventListener('blur', onBlur)
      clearLinkHighlight()
    }
  }, [clearLinkHighlight])

  useEffect(() => {
    const measure = () => setRoom(panelRoom())
    window.addEventListener('resize', measure)
    const sidebar = document.querySelector('.sidebar')
    const ro = sidebar && typeof ResizeObserver !== 'undefined' ? new ResizeObserver(measure) : null
    if (sidebar && ro) ro.observe(sidebar)
    return () => {
      window.removeEventListener('resize', measure)
      ro?.disconnect()
    }
  }, [])

  // Switch to English input method as soon as the right-side terminal panel opens.
  useEffect(() => {
    void AgentService.SetInputMethod('en').catch(() => {})
  }, [])

  // Esc closes the panel, mirroring OneOffPanel: it is listened for on the window because the
  // gesture must work wherever the reader's attention is inside the panel. An Escape somebody
  // already claimed is not ours (defaultPrevented): a modal surface above it runs in the capture
  // phase, the find bar claims it first, and — the case that matters here — the terminal's own
  // capture textarea turns Escape into \x1b and preventDefaults it, so while the terminal has
  // focus Esc still goes to the process (vim, readline) instead of closing the pane.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || imeActive(e)) return
      e.preventDefault()
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const handleNewShellRef = useRef<() => Promise<void>>(async () => {})

  // Keyboard shortcuts while the terminal panel is open:
  // - Cmd+T (Ctrl+Shift+T on non-Mac): open a new auxiliary terminal tab
  // - Cmd+Shift+[ / ] (Ctrl+Shift+[ / ]): previous / next tab
  // - Cmd+Shift+← / → and Cmd+1..9: previous / next / direct tab when panel has focus
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.altKey || !isMod(e)) return
      if (IS_MAC ? e.ctrlKey : e.metaKey) return

      const newShellChord = IS_MAC
        ? (!e.shiftKey && e.key.toLowerCase() === 't')
        : (e.shiftKey && e.key.toLowerCase() === 't')
      if (newShellChord) {
        e.preventDefault()
        e.stopPropagation()
        void handleNewShellRef.current()
        return
      }

      if (entries.length < 2) return

      const panel = panelRef.current
      const inPanel = !!(panel && document.activeElement && panel.contains(document.activeElement))

      let delta = 0
      if (e.shiftKey) {
        if (e.code === 'BracketLeft' || e.key === '[' || e.key === '{') delta = -1
        else if (e.code === 'BracketRight' || e.key === ']' || e.key === '}') delta = 1
        else if (inPanel && e.key === 'ArrowLeft') delta = -1
        else if (inPanel && e.key === 'ArrowRight') delta = 1
      }
      if (delta !== 0) {
        e.preventDefault()
        e.stopPropagation()
        const curIdx = entries.findIndex((item) => item.name === selectedNameRef.current)
        const nextIdx = curIdx < 0 ? 0 : (curIdx + delta + entries.length) % entries.length
        onSelectNameRef.current(entries[nextIdx].name)
        return
      }

      if (inPanel && !e.shiftKey && e.code >= 'Digit1' && e.code <= 'Digit9') {
        const idx = Number(e.code.slice(5)) - 1
        if (idx >= 0 && idx < entries.length) {
          e.preventDefault()
          e.stopPropagation()
          onSelectNameRef.current(entries[idx].name)
        }
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [entries])

  // Keep the active tab visible in the horizontal tabstrip after keyboard switching.
  useEffect(() => {
    const active = tabstripRef.current?.querySelector<HTMLElement>('.terminal-tab-wrap.is-active')
    active?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  }, [selectedName])

  const shownWidth = clampPanelWidth(width, room)

  const loadList = useCallback(async (sid: string): Promise<TerminalEntryVO[] | null> => {
    if (!sid) {
      setEntries([])
      setListLoaded(true)
      return []
    }
    try {
      const list = (await backend.list(sid)) || []
      const prevEntries = entriesRef.current
      setCachedEntries(sid, list)
      setEntries(list)
      setListLoaded(true)
      const curSelected = selectedNameRef.current
      if (list.length > 0) {
        const stillThere = curSelected && list.some((e) => e.name === curSelected)
        if (!stillThere) {
          const oldIdx = curSelected ? prevEntries.findIndex((e) => e.name === curSelected) : -1
          const pickIdx = oldIdx >= 0 ? Math.min(oldIdx, list.length - 1) : 0
          onSelectNameRef.current(list[pickIdx].name)
        }
      } else {
        if (curSelected) onSelectNameRef.current('')
        setSnapshot(null)
      }
      return list
    } catch {
      /* backend unavailable — keep current list */
      return null
    }
  }, [backend])

  const watchTerminalRef = useRef<(sid: string, name: string) => Promise<void>>(async () => {})

  const applyFrame = useCallback((frame: TerminalFrameVO) => {
    const sid = sessionIdRef.current
    const curName = selectedNameRef.current
    if (!sid || !curName || frame.name !== curName) return
    if (frame.sessionId && frame.sessionId !== sid) return

    const termKey = `${sid}\0${frame.name}`
    const sameRenderedTerm = domPaintedKeyRef.current === termKey

    if (!frame.full) {
      if (frameVerRef.current === 0 || frame.baseVersion !== frameVerRef.current) {
        // Missed a frame or just switched tabs — re-watch to receive a full sync frame.
        void watchTerminalRef.current(sid, curName)
        return
      }
    }

    frameVerRef.current = frame.version

    if (frame.style !== undefined && frame.style !== null) {
      styleRef.current = frame.style
      if (termStyleRef.current && termStyleRef.current.textContent !== frame.style) {
        termStyleRef.current.textContent = frame.style
      }
    }

    const host = rowsHostRef.current
    if (frame.full) {
      const nextRows = frame.rowHtml ? frame.rowHtml.slice() : []
      rowsRef.current = nextRows
      if (host) {
        if (termStyleRef.current && termStyleRef.current.textContent !== styleRef.current) {
          termStyleRef.current.textContent = styleRef.current
        }
        paintAllRows(host, nextRows)
        domPaintedKeyRef.current = termKey
        domNeedsFullPaintRef.current = false
      } else {
        domNeedsFullPaintRef.current = true
      }
    } else {
      const dropTop = frame.dropTop || 0
      const totalRows = frame.totalRows || 0
      const curRows = rowsRef.current
      if (dropTop > 0) curRows.splice(0, dropTop)
      if (curRows.length > totalRows) curRows.length = totalRows
      while (curRows.length < totalRows) curRows.push('')
      if (frame.patches) {
        for (const p of frame.patches) {
          if (p.i >= 0 && p.i < curRows.length) curRows[p.i] = p.h
        }
      }
      if (host && sameRenderedTerm && !domNeedsFullPaintRef.current) {
        applyRowDiffToDOM(host, dropTop, totalRows, frame.patches)
      } else if (host) {
        if (termStyleRef.current && termStyleRef.current.textContent !== styleRef.current) {
          termStyleRef.current.textContent = styleRef.current
        }
        paintAllRows(host, curRows)
        domPaintedKeyRef.current = termKey
        domNeedsFullPaintRef.current = false
      } else {
        domNeedsFullPaintRef.current = true
      }
    }

    setCachedFrame(sid, frame.name, {
      frame,
      style: styleRef.current,
      rows: rowsRef.current.slice(),
    })
    setSnapshot(frame)
    setFrameTick((t) => t + 1)
  }, [])

  const watchTerminal = useCallback(async (sid: string, name: string) => {
    const reqId = ++watchReqRef.current
    if (!sid || !name) {
      switchingTabRef.current = false
      frameVerRef.current = 0
      rowsRef.current = []
      styleRef.current = ''
      domPaintedKeyRef.current = ''
      domNeedsFullPaintRef.current = false
      backend.unwatch()
      setSnapshot(null)
      return
    }
    try {
      const initial = await backend.watch(sid, name)
      if (watchReqRef.current !== reqId) return
      if (initial) {
        applyFrame(initial)
      }
    } catch {
      switchingTabRef.current = false
      /* transient error */
    }
  }, [backend, applyFrame])
  watchTerminalRef.current = watchTerminal

  // Initial load and reload on session switch only (never on tab switch).
  // Opening the terminal panel with no auxiliary terminal yet starts one by itself — the panel is
  // empty otherwise, and a reader who asked to see the terminal meant to have a prompt. It only
  // fires on THIS first load: closing the last tab later while the panel stays open must not
  // immediately spawn another one behind the reader's back.
  useEffect(() => {
    stickBottomRef.current = true
    switchingTabRef.current = true
    lastResizedRef.current = null
    pendingInputRef.current = { sid: '', name: '', buf: '' }
    const cached = getCachedSession(sessionId)
    setEntries(cached?.entries ?? [])
    setListLoaded(Boolean(cached))
    const cachedView = selectedNameRef.current ? cached?.frames.get(selectedNameRef.current) ?? null : null
    if (cachedView) {
      rowsRef.current = cachedView.rows.slice()
      styleRef.current = cachedView.style
      frameVerRef.current = 0
      domNeedsFullPaintRef.current = true
      setSnapshot(cachedView.frame)
    } else {
      rowsRef.current = []
      styleRef.current = ''
      frameVerRef.current = 0
      domPaintedKeyRef.current = ''
      domNeedsFullPaintRef.current = false
      setSnapshot(null)
    }
    setInputErr('')
    let alive = true
    void (async () => {
      const list = await loadList(sessionId)
      if (alive && list && list.length === 0) void handleNewShellRef.current()
    })()
    return () => { alive = false }
  }, [sessionId, loadList])

  // Watch the selected terminal so the backend pushes live row diffs; unwatch
  // automatically when the panel closes or switches away.
  useEffect(() => {
    stickBottomRef.current = true
    switchingTabRef.current = true
    lastResizedRef.current = null
    pendingInputRef.current = { sid: '', name: '', buf: '' }
    frameVerRef.current = 0
    setInputErr('')
    if (!sessionId || !selectedName) {
      switchingTabRef.current = false
      rowsRef.current = []
      styleRef.current = ''
      domPaintedKeyRef.current = ''
      domNeedsFullPaintRef.current = false
      backend.unwatch()
      setSnapshot(null)
      return
    }
    const cachedView = getCachedSession(sessionId)?.frames.get(selectedName)
    if (cachedView) {
      rowsRef.current = cachedView.rows.slice()
      styleRef.current = cachedView.style
      domNeedsFullPaintRef.current = true
      setSnapshot(cachedView.frame)
      setFrameTick((t) => t + 1)
    }
    void watchTerminal(sessionId, selectedName)
    return () => {
      backend.unwatch()
    }
  }, [sessionId, selectedName, watchTerminal, backend])

  // Live frames, close notices, and list changes pushed from the backend.
  const eventHandlersRef = useRef({
    onFrame: (_frame: TerminalFrameVO) => {},
    onClosed: (_sid: string, _name: string) => {},
    onListChanged: (_sid: string, _name: string) => {},
    onRefresh: (_sid: string) => {},
  })
  eventHandlersRef.current = {
    onFrame: (frame) => {
      applyFrame(frame)
    },
    onClosed: (sid, name) => {
      if (!sessionId || (sid && sid !== sessionId)) return
      if (name && name === selectedName) {
        frameVerRef.current = 0
        rowsRef.current = []
        setCachedFrame(sessionId, name, null)
        setSnapshot(null)
      }
      void loadList(sessionId)
    },
    onListChanged: (sid, name) => {
      if (!sessionId || (sid && sid !== sessionId)) return
      void loadList(sessionId)
      if (!selectedName && name) {
        onSelectName(name)
      }
    },
    onRefresh: (sid) => {
      if (!sessionId || (sid && sid !== sessionId)) return
      void loadList(sessionId)
      if (selectedName) {
        void watchTerminal(sessionId, selectedName)
      }
    },
  }
  useEffect(() => {
    return backend.subscribe({
      onFrame: (f) => eventHandlersRef.current.onFrame(f),
      onClosed: (sid, name) => eventHandlersRef.current.onClosed(sid, name),
      onListChanged: (sid, name) => eventHandlersRef.current.onListChanged(sid, name),
      onRefresh: (sid) => eventHandlersRef.current.onRefresh(sid),
    })
  }, [backend])

  // Measure monospace cell dimensions and available grid cols/rows whenever
  // the screen container resizes or font scale changes.
  const measureGrid = useCallback(() => {
    const screen = screenRef.current
    const ruler = rulerRef.current
    if (!screen || !ruler) return
    const rect = ruler.getBoundingClientRect()
    const cellW = rect.width / 10
    const cellH = Math.ceil(rect.height)
    if (cellW <= 0 || cellH <= 0) return
    const style = getComputedStyle(screen)
    const padLeft = parseFloat(style.paddingLeft) || 0
    const padTop = parseFloat(style.paddingTop) || 0
    mouseGeomRef.current.padLeft = padLeft
    mouseGeomRef.current.padTop = padTop
    const padX = padLeft + (parseFloat(style.paddingRight) || 0)
    const padY = padTop + (parseFloat(style.paddingBottom) || 0)
    const innerW = Math.max(0, screen.clientWidth - padX)
    const innerH = Math.max(0, screen.clientHeight - padY)
    const cols = clampInt(Math.floor(innerW / cellW), MIN_TERM_COLS, MAX_TERM_COLS)
    const rows = clampInt(Math.floor(innerH / cellH), MIN_TERM_ROWS, MAX_TERM_ROWS)
    setMetrics((prev) => {
      if (
        Math.abs(prev.w - cellW) < 0.05 &&
        Math.abs(prev.h - cellH) < 0.05 &&
        prev.cols === cols &&
        prev.rows === rows &&
        prev.viewH === innerH
      ) {
        return prev
      }
      return { w: cellW, h: cellH, cols, rows, viewH: innerH }
    })
  }, [])

  const hasSnapshot = Boolean(snapshot)
  useEffect(() => {
    const screen = screenRef.current
    const ruler = rulerRef.current
    if (!screen) return
    measureGrid()
    const ro = new ResizeObserver(() => measureGrid())
    ro.observe(screen)
    if (ruler) ro.observe(ruler)
    // Font scale adjustments mutate attributes on <html>; re-measure when they change.
    const mo = new MutationObserver(() => measureGrid())
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ['style', 'class', 'data-font-scale'] })
    void document.fonts?.ready?.then(() => measureGrid())
    return () => {
      ro.disconnect()
      mo.disconnect()
    }
  }, [measureGrid, hasSnapshot])

  // Sync live PTY grid size to the measured panel dimensions (debounced).
  useEffect(() => {
    if (!sessionId || !snapshot?.name || !snapshot.interactive) return
    if (metrics.cols <= 0 || metrics.rows <= 0) return
    const prev = lastResizedRef.current
    if (
      (snapshot.cols === metrics.cols && snapshot.rows === metrics.rows) ||
      (prev && prev.name === snapshot.name && prev.cols === metrics.cols && prev.rows === metrics.rows)
    ) {
      return
    }
    const termName = snapshot.name
    const targetCols = metrics.cols
    const targetRows = metrics.rows
    const timer = window.setTimeout(async () => {
      lastResizedRef.current = { name: termName, cols: targetCols, rows: targetRows }
      try {
        await backend.resize(sessionId, termName, targetCols, targetRows)
      } catch {
        /* ignore transient resize failures */
      }
    }, RESIZE_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [sessionId, snapshot?.name, snapshot?.interactive, snapshot?.cols, snapshot?.rows, metrics.cols, metrics.rows, backend])

  // Paint initial/switched terminal rows once the host div mounts, and keep the
  // viewport pinned to bottom unless the user scrolled up.
  useLayoutEffect(() => {
    const host = rowsHostRef.current
    if (host && snapshot && domNeedsFullPaintRef.current) {
      if (termStyleRef.current && termStyleRef.current.textContent !== styleRef.current) {
        termStyleRef.current.textContent = styleRef.current
      }
      paintAllRows(host, rowsRef.current)
      domPaintedKeyRef.current = `${sessionId}\0${snapshot.name}`
      domNeedsFullPaintRef.current = false
    }
    const el = screenRef.current
    if (!el) return
    if (stickBottomRef.current) {
      el.scrollTop = el.scrollHeight
      setScrolledUp(false)
    } else {
      const dist = el.scrollHeight - el.scrollTop - el.clientHeight
      setScrolledUp(dist > SCROLL_BOTTOM_THRESHOLD)
    }
    if (switchingTabRef.current) {
      window.requestAnimationFrame(() => {
        switchingTabRef.current = false
      })
    }
  }, [sessionId, snapshot, frameTick, metrics.h, metrics.viewH])

  // Auto-focus direct terminal input when the panel opens, switches to an
  // interactive terminal, or a terminal starts waiting for user input.
  useEffect(() => {
    if (!snapshot?.interactive || find.open) return
    termInputRef.current?.focus({ preventScroll: true })
  }, [snapshot?.name, snapshot?.interactive, snapshot?.waitingInput, find.open])

  const onScreenScroll = useCallback(() => {
    if (switchingTabRef.current) return
    const el = screenRef.current
    if (!el) return
    const distFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
    stickBottomRef.current = distFromBottom <= 24
    setScrolledUp(distFromBottom > SCROLL_BOTTOM_THRESHOLD)
  }, [])

  const scrollToBottom = useCallback(() => {
    const el = screenRef.current
    if (!el) return
    stickBottomRef.current = true
    el.scrollTop = el.scrollHeight
    setScrolledUp(false)
    if (snapshot?.interactive) {
      termInputRef.current?.focus({ preventScroll: true })
    }
  }, [snapshot?.interactive])

  // Pointer drag resize along the left edge (same pattern as OneOffPanel / FileTreePanel).
  const onDragStart = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    const panel = panelRef.current
    if (!panel) return
    const startX = e.clientX
    const startW = panel.getBoundingClientRect().width
    const maxW = panelRoom()
    let latest = startW
    setDragging(true)
    document.body.classList.add('is-resizing')

    const onMove = (ev: PointerEvent) => {
      latest = clampPanelWidth(startW + (startX - ev.clientX), maxW)
      panel.style.width = `${latest}px`
    }
    const onUp = () => {
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', onUp)
      window.removeEventListener('pointercancel', onUp)
      document.body.classList.remove('is-resizing')
      setDragging(false)
      onResizeCommit(Math.round(latest))
    }
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', onUp)
    window.addEventListener('pointercancel', onUp)
  }, [onResizeCommit])

  const onResizerKey = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    const maxW = panelRoom()
    if (e.key === 'ArrowLeft') {
      e.preventDefault()
      onResizeCommit(clampPanelWidth(shownWidth + TERMINAL_PANEL_KEY_STEP, maxW))
    } else if (e.key === 'ArrowRight') {
      e.preventDefault()
      onResizeCommit(clampPanelWidth(shownWidth - TERMINAL_PANEL_KEY_STEP, maxW))
    }
  }, [shownWidth, onResizeCommit])

  // Leading-edge coalescing input queue: sends immediately when idle (0ms delay),
  // and merges any keystrokes typed while a write is in flight into the next batch.
  const drainInput = useCallback(async () => {
    if (inputInFlightRef.current) return
    inputInFlightRef.current = true
    try {
      while (pendingInputRef.current.buf) {
        const { sid, name, buf } = pendingInputRef.current
        pendingInputRef.current.buf = ''
        const res = await backend.write(sid, name, buf)
        if (res && res !== 'ok') {
          setInputErr(res)
          pendingInputRef.current.buf = ''
          break
        }
      }
    } catch {
      pendingInputRef.current.buf = ''
    } finally {
      inputInFlightRef.current = false
    }
  }, [backend])

  const sendRawInput = useCallback((data: string) => {
    if (!sessionId || !snapshot?.name || !snapshot.interactive || !data) return
    stickBottomRef.current = true
    setInputErr('')
    const cur = pendingInputRef.current
    if (cur.sid === sessionId && cur.name === snapshot.name) {
      cur.buf += data
    } else {
      pendingInputRef.current = { sid: sessionId, name: snapshot.name, buf: data }
    }
    void drainInput()
  }, [sessionId, snapshot?.name, snapshot?.interactive, drainInput])

  // Direct typing handlers on the hidden <textarea> anchored at the terminal cursor.
  const handleTermKeyDown = useCallback((e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (imeActive(e) || composingRef.current) return
    if (shouldLetBrowserHandle(e)) return
    const seq = keyEventToTerminalBytes(e)
    if (seq !== null) {
      e.preventDefault()
      e.stopPropagation()
      void sendRawInput(seq)
      return
    }
    // Keep printable keys out of window-level listeners while letting <textarea>
    // collect text and IME compositions cleanly.
    e.stopPropagation()
  }, [sendRawInput])

  const handleTermChange = useCallback((e: React.ChangeEvent<HTMLTextAreaElement>) => {
    if (composingRef.current) return
    const text = e.currentTarget.value
    if (!text) return
    e.currentTarget.value = ''
    void sendRawInput(text)
  }, [sendRawInput])

  const handleTermCompositionStart = useCallback(() => {
    composingRef.current = true
  }, [])

  const handleTermCompositionEnd = useCallback((e: React.CompositionEvent<HTMLTextAreaElement>) => {
    composingRef.current = false
    const text = e.currentTarget.value || e.data || ''
    e.currentTarget.value = ''
    if (text) {
      void sendRawInput(text)
    }
  }, [sendRawInput])

  const handleTermPaste = useCallback((e: React.ClipboardEvent<HTMLTextAreaElement>) => {
    e.preventDefault()
    e.stopPropagation()
    const raw = e.clipboardData?.getData('text') || ''
    if (raw) {
      void sendRawInput(normalizeTerminalPaste(raw))
    }
  }, [sendRawInput])

  // Cmd/Ctrl+hover underlines URLs and file paths; Cmd/Ctrl+click opens them.
  // Motion is also forwarded to mouse-reporting programs while dragging, or on
  // hover when the program asked for any-event tracking (mode 1003).
  const handleScreenMouseMove = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    lastLinkPointRef.current = { x: e.clientX, y: e.clientY }
    if (isMod(e)) {
      const match = extractTerminalLinkAt(screenRef.current, e.clientX, e.clientY)
      if (!match) {
        clearLinkHighlight()
      } else {
        setLinkHovered(true)
        if (typeof CSS !== 'undefined' && CSS.highlights) {
          CSS.highlights.set(HL_TERM_LINK, new Highlight(match.range))
        }
      }
    } else if (linkHovered) {
      clearLinkHighlight()
    }

    if (!mouseTracking) return
    const btn = mousePressedRef.current
    if (btn) {
      e.preventDefault()
      sendTerminalMouse(MOUSE_ACTION_MOTION, btn, e)
    } else if (mouseAnyMotion && !e.shiftKey && !isMod(e)) {
      sendTerminalMouse(MOUSE_ACTION_MOTION, 0, e)
    }
  }, [linkHovered, clearLinkHighlight, mouseTracking, mouseAnyMotion, sendTerminalMouse])

  // In mouse-reporting mode a plain press belongs to the program, not to text
  // selection; Shift still starts a local selection and Cmd/Ctrl still opens
  // links. Keeping the keyboard focus on the terminal keeps typing working.
  const handleScreenMouseDown = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    if (!mouseTracking || e.shiftKey || isMod(e) || e.button > 2) return
    const btn = e.button === 0 ? MOUSE_BTN_LEFT : e.button === 1 ? MOUSE_BTN_MIDDLE : MOUSE_BTN_RIGHT
    e.preventDefault()
    mousePressedRef.current = btn
    lastMouseMotionRef.current = ''
    focusTerminal()
    sendTerminalMouse(MOUSE_ACTION_PRESS, btn, e)
  }, [mouseTracking, focusTerminal, sendTerminalMouse])

  // Double-click would otherwise select a word from under the program.
  const handleScreenDoubleClick = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    if (!mouseTracking || e.shiftKey || isMod(e)) return
    e.preventDefault()
  }, [mouseTracking])

  // Right-click in mouse-reporting mode is the program's input, not a browser menu.
  const handleScreenContextMenu = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    if (!mouseTracking || e.shiftKey || isMod(e)) return
    e.preventDefault()
  }, [mouseTracking])

  const handleScreenMouseLeave = useCallback(() => {
    lastLinkPointRef.current = null
    lastMouseMotionRef.current = ''
    clearLinkHighlight()
  }, [clearLinkHighlight])

  const handleScreenClick = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    if (!isMod(e)) return
    const sel = window.getSelection()
    if (sel && !sel.isCollapsed && sel.toString().length > 0) return
    const match = extractTerminalLinkAt(screenRef.current, e.clientX, e.clientY)
    if (!match) return
    e.preventDefault()
    e.stopPropagation()
    clearLinkHighlight()
    if (match.kind === 'url') {
      void backend.openURL(match.target).catch(() => {})
      return
    }
    // A file path lives on the machine the terminal runs on. The remote backend has no
    // openPath, so a path click there does nothing rather than opening a path on THIS machine.
    if (!backend.openPath) return
    const termDir = snapshot?.dir || ''
    void backend.openPath(sessionId, termDir, match.target, onOpenFile).catch(() => {})
  }, [sessionId, snapshot?.dir, onOpenFile, clearLinkHighlight, backend])

  // Click on the screen focuses direct input unless the user dragged a selection.
  const handleScreenMouseUp = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    if (isMod(e)) return
    if (!snapshot?.interactive) return
    const sel = window.getSelection()
    if (sel && !sel.isCollapsed && sel.toString().length > 0) return
    focusTerminal()
  }, [snapshot?.interactive, focusTerminal])

  const handleTogglePrivacy = useCallback(async () => {
    if (!sessionId || !snapshot?.name || !snapshot.running) return
    const next = !snapshot.privacy
    await backend.privacy(sessionId, snapshot.name, next)
  }, [sessionId, snapshot, backend])

  const handleNewShell = useCallback(async () => {
    if (!sessionId || startingShell) return
    setStartingShell(true)
    setInputErr('')
    try {
      const res = await backend.startShell(sessionId)
      if (res?.error) {
        setInputErr(res.error)
        return
      }
      if (res?.name) {
        onSelectName(res.name)
        await loadList(sessionId)
        window.setTimeout(() => termInputRef.current?.focus({ preventScroll: true }), 30)
      }
    } finally {
      setStartingShell(false)
    }
  }, [sessionId, startingShell, onSelectName, loadList, backend])
  handleNewShellRef.current = handleNewShell

  const handleSendToAI = useCallback(async () => {
    if (!sessionId || !snapshot || !onQuoteToComposer || snapshot.privacy || snapshot.echoOff) return
    const plain = await backend.plain(sessionId, snapshot.name).catch(() => '')
    const text = trimTerminalQuote(plain)
    if (!text) return
    onQuoteToComposer(terminalSourceLabel(snapshot), text)
    setSentToAI(true)
    window.setTimeout(() => setSentToAI(false), 1500)
  }, [sessionId, snapshot, onQuoteToComposer, backend])

  const handleCopyPlain = useCallback(async () => {
    if (!sessionId || !snapshot?.name) return
    const plain = await backend.plain(sessionId, snapshot.name).catch(() => '')
    if (!plain) return
    copyText(plain)
    setCopied(true)
    window.setTimeout(() => setCopied(false), 1500)
  }, [sessionId, snapshot?.name, backend])

  const handleStop = useCallback(async () => {
    if (!snapshot?.name || !snapshot.running || stopping) return
    setStopping(true)
    try {
      await onStopProcess(snapshot.name)
    } finally {
      setStopping(false)
      void loadList(sessionId)
    }
  }, [snapshot, stopping, onStopProcess, loadList, sessionId])

  const handleDismiss = useCallback(async (name: string) => {
    if (!sessionId || !name) return
    const res = await backend.dismiss(sessionId, name)
    if (res !== 'ok') return
    const oldIdx = entries.findIndex((e) => e.name === name)
    const nextList = entries.filter((e) => e.name !== name)
    setCachedEntries(sessionId, nextList)
    setCachedFrame(sessionId, name, null)
    setEntries(nextList)
    if (selectedName === name) {
      if (nextList.length > 0) {
        const pickIdx = oldIdx >= 0 ? Math.min(oldIdx, nextList.length - 1) : 0
        onSelectName(nextList[pickIdx].name)
      } else {
        onSelectName('')
        setSnapshot(null)
      }
    }
  }, [sessionId, entries, selectedName, onSelectName, backend])

  const rowCount = snapshot?.totalRows ?? 0
  const canSendToAI = !!(onQuoteToComposer && snapshot?.hasOutput)
  const sendBlockedByPrivacy = !!(snapshot?.privacy || snapshot?.echoOff)

  const showCursor = !!(
    snapshot?.running &&
    snapshot.interactive &&
    snapshot.cursorVisible &&
    metrics.w > 0 &&
    metrics.h > 0
  )
  // scrollbackRows is how many lines sit above the visible screen; clamp it to
  // the rows actually rendered above the cursor so a trimmed HTML can't push the
  // cursor overlay past the last row.
  const effectiveScrollback = snapshot
    ? Math.max(0, Math.min(snapshot.scrollbackRows, rowCount > 0 ? rowCount - 1 - snapshot.cursorY : snapshot.scrollbackRows))
    : 0
  // A program that repaints its line in place (git push progress, curl, ...) writes
  // its text and then returns the cursor to column 0 with \r, waiting for the next
  // frame. The terminal cursor really is at column 0 there, but showing the block
  // there makes it sit at the line start while the progress text is further right.
  // Keep it at the end of the text it is about to redraw instead.
  const cursorCol = useMemo(() => {
    if (!snapshot || snapshot.cursorX !== 0) return snapshot?.cursorX ?? 0
    const rawRow = rowsRef.current[effectiveScrollback + snapshot.cursorY] || ''
    const line = stripRowHTML(rawRow)
    if (!line || line.trim() === '') return 0
    return Math.min(lineDisplayWidth(line), Math.max(0, snapshot.cols - 1))
  }, [snapshot, frameTick, effectiveScrollback])
  const cursorLeft = showCursor ? cursorCol * metrics.w : 0
  const cursorTop = showCursor ? (effectiveScrollback + snapshot.cursorY) * metrics.h : 0
  mouseGeomRef.current = {
    ...mouseGeomRef.current,
    scrollback: effectiveScrollback,
    cellW: metrics.w,
    cellH: metrics.h,
    cols: snapshot?.cols ?? 0,
    rows: snapshot?.rows ?? 0,
  }
  // Reserve exact viewport height below scrollback so clear / scroll-to-bottom pushes
  // every prior scrollback line cleanly above the top edge with zero peeking.
  const canvasMinHeight =
    snapshot?.running && metrics.h > 0 && metrics.viewH > 0
      ? effectiveScrollback * metrics.h + metrics.viewH
      : undefined
  const canvasStyle: CSSProperties | undefined =
    metrics.h > 0 || canvasMinHeight
      ? ({
          ...(metrics.h > 0 ? { '--term-line-h': `${metrics.h}px` } : {}),
          ...(canvasMinHeight ? { minHeight: `${canvasMinHeight}px` } : {}),
        } as CSSProperties)
      : undefined

  return (
    <aside
      ref={panelRef}
      className="terminal-panel"
      style={{ width: `${shownWidth}px` }}
      tabIndex={-1}
      aria-label="终端面板"
    >
      <div
        className={`terminal-resizer ${dragging ? 'is-dragging' : ''}`}
        role="separator"
        aria-orientation="vertical"
        aria-label="调整终端面板宽度"
        tabIndex={0}
        onPointerDown={onDragStart}
        onKeyDown={onResizerKey}
      />

      <header className="terminal-panel-head">
        {entries.length > 0 ? (
          <div ref={tabstripRef} className="terminal-tabstrip" role="tablist" aria-label="本会话终端列表">
            {entries.map((entry) => {
              const active = entry.name === selectedName
              const dotClass = entry.running
                ? (entry.waitingInput ? 'is-waiting' : 'is-running')
                : entry.exitCode === 0 ? 'is-ok' : 'is-err'
              const label = terminalTabLabel(entry)
              const detail = entry.kind === 'shell' && entry.dir
                ? `辅助终端 · ${entry.name}${entry.foreground ? ` · ${entry.foreground}` : ''} · ${entry.dir}`
                : `${entry.name}${entry.foreground ? ` · ${entry.foreground}` : ''} · ${entry.command}`
              const tabTitle = `${statusLabel(entry)} · ${detail}`
              return (
                <div
                  key={entry.name}
                  className={`terminal-tab-wrap ${active ? 'is-active' : ''}`}
                >
                  <button
                    role="tab"
                    aria-selected={active}
                    className="terminal-tab"
                    onClick={() => {
                      if (active) focusTerminal()
                      else onSelectName(entry.name)
                    }}
                    title={tabTitle}
                  >
                    <span className={`terminal-tab-dot ${dotClass}`} />
                    <span className="terminal-tab-name">{label}</span>
                  </button>
                  {!entry.running || entry.kind === 'shell' ? (
                    <button
                      className="terminal-tab-close"
                      onClick={() => void handleDismiss(entry.name)}
                      title={entry.running ? `停止并关闭 ${entry.name}` : `关闭 ${entry.name}`}
                      aria-label={`关闭 ${entry.name}`}
                    >
                      <Icon as={X} size={ICON_XS} />
                    </button>
                  ) : null}
                </div>
              )
            })}
            {sessionId ? (
              <button
                className="terminal-icon-btn"
                onClick={() => void handleNewShell()}
                disabled={startingShell}
                title={`在当前会话目录新建辅助终端（${IS_MAC ? `${MOD_KEY}T` : `${MOD_KEY}+Shift+T`}）`}
                aria-label="新建辅助终端"
              >
                <Icon as={Plus} size={ICON_SM} />
              </button>
            ) : null}
          </div>
        ) : (
          <div className="terminal-panel-title">
            <Icon as={Terminal} size={ICON_SM} />
            <span>终端</span>
          </div>
        )}

        <div className="terminal-panel-actions">
          {snapshot ? (
            <>
              <FindButton find={find} />
              {canSendToAI ? (
                <button
                  className="terminal-icon-btn is-accent"
                  onClick={() => void handleSendToAI()}
                  disabled={sendBlockedByPrivacy}
                  title={sendBlockedByPrivacy
                    ? '隐私保护或密码输入期间无法发给 AI'
                    : sentToAI ? '已放入输入框' : '把当前终端画面发给 AI'}
                  aria-label="发给 AI"
                >
                  <Icon as={sentToAI ? Check : MessageSquarePlus} size={ICON_SM} />
                </button>
              ) : null}
              {snapshot.hasOutput ? (
                <button
                  className="terminal-icon-btn"
                  onClick={() => void handleCopyPlain()}
                  title={copied ? '已复制' : '复制终端纯文本'}
                  aria-label="复制终端纯文本"
                >
                  <Icon as={copied ? Check : Copy} size={ICON_SM} />
                </button>
              ) : null}
              {snapshot.running && snapshot.interactive ? (
                <button
                  className={`terminal-icon-btn ${snapshot.privacy ? 'is-privacy' : ''}`}
                  onClick={() => void handleTogglePrivacy()}
                  title={snapshot.privacy
                    ? '隐私保护已开启：AI 暂时看不到此终端内容（点击关闭）'
                    : '开启隐私保护：让 AI 暂时看不到此终端内容'}
                  aria-label={snapshot.privacy ? '关闭隐私保护' : '开启隐私保护'}
                >
                  <Icon as={Shield} size={ICON_SM} />
                </button>
              ) : null}
              {snapshot.running && snapshot.kind !== 'shell' ? (
                <button
                  className="terminal-icon-btn is-danger"
                  onClick={() => void handleStop()}
                  disabled={stopping}
                  title={`停止 ${snapshot.name}`}
                  aria-label={`停止 ${snapshot.name}`}
                >
                  <Icon as={Square} size={ICON_XS} />
                </button>
              ) : null}
              <span className="terminal-head-sep" aria-hidden="true" />
            </>
          ) : sessionId ? (
            <button
              className="terminal-icon-btn"
              onClick={() => void handleNewShell()}
              disabled={startingShell}
              title={`在当前会话目录新建辅助终端（${IS_MAC ? `${MOD_KEY}T` : `${MOD_KEY}+Shift+T`}）`}
              aria-label="新建辅助终端"
            >
              <Icon as={Plus} size={ICON_SM} />
            </button>
          ) : null}
          <CloseButton onClose={onClose} />
        </div>
      </header>

      {snapshot ? (
        <>

          {snapshot.running && (snapshot.echoOff || snapshot.privacy) ? (
            <div className="terminal-banner is-privacy" role="status">
              <Icon as={Lock} size={ICON_XS} />
              <span className="terminal-banner-text">
                {snapshot.echoOff
                  ? '检测到密码输入：直接输入即可，内容已自动隐藏，不会回显或进入 AI 上下文'
                  : '隐私保护已开启：AI 暂时看不到此终端内容'}
              </span>
              {snapshot.privacy ? (
                <button className="terminal-banner-action" onClick={() => void handleTogglePrivacy()}>
                  恢复可见
                </button>
              ) : null}
            </div>
          ) : snapshot.running && snapshot.waitingInput ? (
            <div className="terminal-banner is-waiting" role="status">
              <span className="terminal-banner-text">
                需要你操作：{snapshot.waitingReason || '等待输入'}，直接输入即可
              </span>
            </div>
          ) : null}
          {inputErr ? (
            <div className="terminal-banner is-error" role="alert">
              <span className="terminal-banner-text">{inputErr}</span>
            </div>
          ) : null}

          <div className={`terminal-screen-wrap ${snapshot.interactive ? 'is-interactive' : ''} ${termFocused ? 'is-focused' : ''} ${linkHovered ? 'is-link-hover' : ''}`}>
            {find.open ? <FindBar find={find} className="is-terminal" /> : null}
            <div
              ref={screenRef}
              className="terminal-screen"
              tabIndex={-1}
              title={linkHovered ? `点击打开（按住 ${MOD_KEY} 点击链接或文件路径）` : undefined}
              onScroll={onScreenScroll}
              onMouseMove={handleScreenMouseMove}
              onMouseLeave={handleScreenMouseLeave}
              onMouseDown={handleScreenMouseDown}
              onDoubleClick={handleScreenDoubleClick}
              onContextMenu={handleScreenContextMenu}
              onClick={handleScreenClick}
              onMouseUp={handleScreenMouseUp}
            >
              <SelectionAsk hostRef={screenRef} source={terminalSourceLabel(snapshot)} />
              <div
                className="terminal-canvas"
                style={canvasStyle}
              >
                <span ref={rulerRef} className="terminal-ruler" data-find-skip aria-hidden="true">0000000000</span>
                {snapshot.interactive ? (
                  <textarea
                    ref={termInputRef}
                    className="terminal-capture"
                    data-find-skip
                    style={{ left: `${cursorLeft}px`, top: `${cursorTop}px` }}
                    aria-label={`终端 ${snapshot.name} 键盘输入`}
                    autoCapitalize="off"
                    autoComplete="off"
                    autoCorrect="off"
                    spellCheck={false}
                    rows={1}
                    onFocus={() => {
                      setTermFocused(true)
                      void AgentService.SetInputMethod('en').catch(() => {})
                    }}
                    onBlur={() => setTermFocused(false)}
                    onKeyDown={handleTermKeyDown}
                    onChange={handleTermChange}
                    onCompositionStart={handleTermCompositionStart}
                    onCompositionEnd={handleTermCompositionEnd}
                    onPaste={handleTermPaste}
                  />
                ) : null}
                <style ref={termStyleRef} />
                <div className="terminal-html">
                  <div ref={rowsHostRef} />
                </div>
                {showCursor ? (
                  <span
                    className={`terminal-cursor ${termFocused ? 'is-focused' : ''}`}
                    style={{
                      left: `${cursorLeft}px`,
                      top: `${cursorTop}px`,
                      width: `${metrics.w}px`,
                      height: `${metrics.h}px`,
                    }}
                    aria-hidden="true"
                  />
                ) : null}
              </div>
            </div>
            {scrolledUp ? (
              <button
                type="button"
                className="terminal-jump-bottom"
                onClick={scrollToBottom}
                title="回到底部最新输出"
                aria-label="回到底部"
              >
                <Icon as={ArrowDown} size={ICON_XS} />
                <span>回到底部</span>
              </button>
            ) : null}
          </div>
        </>
      ) : listLoaded && entries.length === 0 ? (
        <div className="terminal-empty">
          <div className="terminal-empty-title">当前会话还没有终端</div>
          <div className="terminal-empty-sub">
            AI 运行命令时画面会显示在这里；你也可以随时新建一个辅助终端，在当前项目目录里直接敲命令，再一键发给 AI。
          </div>
          {sessionId ? (
            <button
              type="button"
              className="terminal-empty-btn"
              onClick={() => void handleNewShell()}
              disabled={startingShell}
            >
              <Icon as={Plus} size={ICON_XS} />
              <span>{startingShell ? '启动中…' : '新建辅助终端'}</span>
            </button>
          ) : null}
          {inputErr ? <div className="terminal-input-err">{inputErr}</div> : null}
        </div>
      ) : (
        <div className="terminal-loading" aria-busy="true" />
      )}
    </aside>
  )
})
