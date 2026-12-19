// Pure helpers for terminal tab display names and Cmd/Ctrl+click link/path
// extraction across libghostty-vt ANSI-styled rows.

import type { TerminalEntryVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

const SHELL_NAMES = new Set([
  'zsh', 'bash', 'sh', 'fish', 'dash', 'csh', 'tcsh', 'ksh', 'nu', 'login',
])

const USER_HOST_TITLE_RE = /^[^@\s]+@[^:\s]+:/
const AUTO_BASH_NAME_RE = /^bash-\d+$/
const URL_RE = /(?:https?:\/\/|mailto:)[^\s"'<>`]+/gi
const TOKEN_BOUNDARY_RE = /[\s"'`<>()[\]{},;=|]/

export interface TerminalLinkMatch {
  kind: 'url' | 'path'
  /** Normalized URL or raw path token (may include :line[:col] / #Lline). */
  target: string
  range: Range
}

function isShellProcess(name: string): boolean {
  const clean = name.trim().replace(/^-/, '').toLowerCase()
  return !clean || SHELL_NAMES.has(clean)
}

function cleanOscTitle(raw: string): string {
  const t = raw.trim()
  if (!t) return ''
  if (USER_HOST_TITLE_RE.test(t)) return ''
  if (t.startsWith('~/') || t.startsWith('/')) return ''
  return t
}

function shortCommandLabel(cmd: string): string {
  const first = cmd.trim().split(/\n/, 1)[0]?.trim() || ''
  if (!first) return ''
  return first.length > 24 ? `${first.slice(0, 23)}…` : first
}

/**
 * terminalTabLabel returns a human-friendly tab label that automatically
 * tracks the foreground program (e.g. nvim, pnpm dev, sleep 2, python3)
 * while keeping idle shell tabs distinguishable (shell-1, shell-2).
 */
export function terminalTabLabel(
  entry: Pick<TerminalEntryVO, 'name' | 'kind' | 'running' | 'foreground' | 'title' | 'command'>,
): string {
  const fg = (entry.foreground || '').trim()
  const title = cleanOscTitle(entry.title || '')

  if (entry.kind === 'shell') {
    if (entry.running && fg && !isShellProcess(fg)) {
      return title || fg
    }
    return entry.name
  }

  // Named background tasks (e.g. "dev", "server") keep the name chosen by AI.
  if (AUTO_BASH_NAME_RE.test(entry.name)) {
    if (entry.running && fg && !isShellProcess(fg)) {
      return title || fg
    }
    return title || shortCommandLabel(entry.command || '') || entry.name
  }
  return entry.name
}

function trimUrlTrailing(url: string): string {
  let out = url
  while (out.length > 0) {
    const last = out[out.length - 1]
    if (/[.,;:!?'"`]/.test(last)) {
      out = out.slice(0, -1)
      continue
    }
    if (last === ')' || last === ']' || last === '}') {
      const open = last === ')' ? '(' : last === ']' ? '[' : '{'
      const opens = out.split(open).length - 1
      const closes = out.split(last).length - 1
      if (closes > opens) {
        out = out.slice(0, -1)
        continue
      }
    }
    break
  }
  return out
}

function looksLikeFilePath(raw: string): boolean {
  if (!raw || raw.length > 260) return false
  if (/^[a-zA-Z]+:\/\//.test(raw)) return false

  // Strip trailing :line[:col] or #Lline when checking path shape.
  const base = raw
    .replace(/:\d+(?::\d+)?$/, '')
    .replace(/#L\d+(?:C\d+)?$/, '')
  if (!base || base === '.' || base === '..') return false
  if (/^\d+(?:\.\d+)*$/.test(base)) return false
  if (base.startsWith('/') || base.startsWith('~/') || base.startsWith('./') || base.startsWith('../')) {
    return base.length > 1
  }
  // Ignore URL-like host:port pairs without a path separator or extension.
  if (/^localhost:\d+$/.test(raw)) return false
  if (base.includes('/') && !base.includes('//')) return true
  if (base !== raw) return true // explicit file:line reference like Makefile:12
  return /^[A-Za-z0-9_.-]+\.[A-Za-z0-9]{1,10}$/.test(base)
}

interface TextSegment {
  node: Text
  start: number
  end: number
}

function collectRowText(rowEl: Element): { text: string; segments: TextSegment[] } {
  const segments: TextSegment[] = []
  let text = ''
  const walker = document.createTreeWalker(rowEl, NodeFilter.SHOW_TEXT)
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const t = n as Text
    const len = t.data.length
    if (len === 0) continue
    segments.push({ node: t, start: text.length, end: text.length + len })
    text += t.data
  }
  return { text, segments }
}

function linearOffset(segments: TextSegment[], node: Node, offset: number): number {
  for (const seg of segments) {
    if (seg.node === node) {
      return seg.start + Math.max(0, Math.min(offset, seg.node.data.length))
    }
  }
  return -1
}

function rangeFromLinear(segments: TextSegment[], start: number, end: number): Range | null {
  let startNode: Text | null = null
  let startOff = 0
  let endNode: Text | null = null
  let endOff = 0
  for (const seg of segments) {
    if (!startNode && start >= seg.start && start < seg.end) {
      startNode = seg.node
      startOff = start - seg.start
    }
    if (!endNode && end > seg.start && end <= seg.end) {
      endNode = seg.node
      endOff = end - seg.start
    }
    if (startNode && endNode) break
  }
  if (!startNode || !endNode) return null
  const range = document.createRange()
  range.setStart(startNode, startOff)
  range.setEnd(endNode, endOff)
  return range
}

function caretNodeAtPoint(x: number, y: number): { node: Node; offset: number } | null {
  const doc = document as Document & {
    caretRangeFromPoint?: (px: number, py: number) => Range | null
    caretPositionFromPoint?: (px: number, py: number) => { offsetNode: Node; offset: number } | null
  }
  if (typeof doc.caretRangeFromPoint === 'function') {
    const r = doc.caretRangeFromPoint(x, y)
    if (r) return { node: r.startContainer, offset: r.startOffset }
  }
  if (typeof doc.caretPositionFromPoint === 'function') {
    const p = doc.caretPositionFromPoint(x, y)
    if (p) return { node: p.offsetNode, offset: p.offset }
  }
  return null
}

/**
 * extractTerminalLinkAt finds a URL or file-path token beneath screen point
 * (clientX, clientY) inside rootEl, even when ANSI color spans split the token.
 */
export function extractTerminalLinkAt(
  rootEl: HTMLElement | null,
  clientX: number,
  clientY: number,
): TerminalLinkMatch | null {
  if (!rootEl) return null
  const caret = caretNodeAtPoint(clientX, clientY)
  if (!caret || caret.node.nodeType !== Node.TEXT_NODE) return null
  const parent = caret.node.parentElement
  if (!parent || !rootEl.contains(parent)) return null

  const rowEl = parent.closest('.terminal-row') || parent.closest('.terminal-plain')
  if (!rowEl || !rootEl.contains(rowEl)) return null

  const { text, segments } = collectRowText(rowEl)
  if (!text) return null
  const pos = linearOffset(segments, caret.node, caret.offset)
  if (pos < 0 || pos > text.length) return null

  // 1. Check URLs first so URLs aren't split or misread as paths.
  URL_RE.lastIndex = 0
  let m: RegExpExecArray | null
  while ((m = URL_RE.exec(text)) !== null) {
    const cleaned = trimUrlTrailing(m[0])
    const start = m.index
    const end = start + cleaned.length
    if (cleaned && pos >= start && pos <= end) {
      const range = rangeFromLinear(segments, start, end)
      if (range) return { kind: 'url', target: cleaned, range }
    }
  }

  // 2. Check candidate file path token around pos.
  if (pos >= text.length && pos === 0) return null
  const anchor = pos < text.length && !TOKEN_BOUNDARY_RE.test(text[pos]) ? pos : pos - 1
  if (anchor < 0 || TOKEN_BOUNDARY_RE.test(text[anchor])) return null

  let start = anchor
  while (start > 0 && !TOKEN_BOUNDARY_RE.test(text[start - 1])) start--
  let end = anchor + 1
  while (end < text.length && !TOKEN_BOUNDARY_RE.test(text[end])) end++

  let raw = text.slice(start, end)
  while (raw.length > 0 && /[.:]$/.test(raw)) {
    raw = raw.slice(0, -1)
    end--
  }
  if (!looksLikeFilePath(raw)) return null

  const range = rangeFromLinear(segments, start, end)
  if (!range) return null
  return { kind: 'path', target: raw, range }
}
