// 行内图文（文本 + 缩略引用块）输入框的 DOM 读写与光标工具。
//
// 为什么不把 React 子节点直接放进 contenteditable：用户每打一个字、按回车、或用中文输入法
// 选词时，浏览器都会直接改写 contenteditable 里面的 Text 节点和换行；如果 React 同时去比对
// 和重建这些子节点，光标会跳回开头，输入法候选框也会被打断。
//
// 这里的做法是把 contenteditable 容器交由本文件的纯 DOM 工具维护：
// - 用户打字时由浏览器原生处理，我们只在需要时把 DOM 解析成 DraftSegment[] 同步给状态；
// - 插入引用块、整块删除、切换会话恢复草稿、清空输入框等外部变更，才由这里更新 DOM。

const ZWS = '\u200B'
const SENTINEL_ATTR = 'data-sentinel'
const QUOTE_ATTR = 'data-quote-id'

export type QuoteBlock = {
  id: string
  source: string
  text: string
}

export type DraftSegment =
  | { type: 'text'; text: string }
  | { type: 'quote'; quote: QuoteBlock }

export type ChipCallbacks = {
  onRemove: (id: string, chipEl: HTMLElement) => void
  onInspect: (quote: QuoteBlock, chipEl: HTMLElement) => void
}

export function baseName(path: string): string {
  const i = path.lastIndexOf('/')
  return i >= 0 ? path.slice(i + 1) : path
}

// quoteSnippet 把多行/长段选中文字压成单行缩略预览，并避免出现 "”" 破坏展示标记边界。
export function quoteSnippet(text: string, maxChars = 12): string {
  const clean = text.replace(/\s+/g, ' ').trim().replace(/”/g, '"')
  if (!clean) return ''
  const chars = Array.from(clean)
  return chars.length > maxChars ? chars.slice(0, maxChars).join('') + '…' : clean
}

export function quoteSourceLabel(source: string): string {
  return source ? baseName(source) : '引用'
}

// buildDraftModelText 把草稿片段拼成发给 AI 的完整消息（含完整来源路径与完整选中原文）。
export function buildDraftModelText(segments: readonly DraftSegment[]): string {
  let hasQuote = false
  let hasUserText = false
  const parts: string[] = []
  for (const seg of segments) {
    if (seg.type === 'text') {
      if (seg.text.trim()) hasUserText = true
      parts.push(seg.text)
      continue
    }
    hasQuote = true
    const raw = seg.quote.text.trim()
    const multi = raw.includes('\n')
    const head = seg.quote.source
      ? (seg.quote.source.startsWith('网页元素') ? `引用${seg.quote.source}` : `引用文件 ${seg.quote.source}`)
      : '引用对话'
    parts.push(multi ? `[${head}：\n“${raw}”]` : `[${head}：“${raw}”]`)
  }
  const joined = parts.join('').trim()
  if (!joined) return ''
  if (hasQuote && !hasUserText) return `${joined}\n\n解释一下？`
  return joined
}

// buildDraftDisplayText 把草稿片段拼成气泡/待发送栏展示的缩略文本。
export function buildDraftDisplayText(segments: readonly DraftSegment[]): string {
  const parts: string[] = []
  for (const seg of segments) {
    if (seg.type === 'text') {
      parts.push(seg.text)
      continue
    }
    const snip = quoteSnippet(seg.quote.text)
    parts.push(seg.quote.source
      ? `[引用 ${baseName(seg.quote.source)}：“${snip}”]`
      : `[引用：“${snip}”]`)
  }
  return parts.join('').trim()
}

export function plainTextFromSegments(segments: readonly DraftSegment[]): string {
  let out = ''
  for (const seg of segments) {
    if (seg.type === 'text') out += seg.text
  }
  return out
}

export function hasDraftContent(segments: readonly DraftSegment[]): boolean {
  return segments.some((s) => (s.type === 'quote' ? true : s.text.trim().length > 0))
}

export function segmentsHaveQuotes(segments: readonly DraftSegment[]): boolean {
  return segments.some((s) => s.type === 'quote')
}

export type DisplayToken =
  | { type: 'text'; text: string }
  | { type: 'quote'; source: string; snippet: string }

const DISPLAY_QUOTE_RE = /\[引用(?:\s+([^：\]]+))?：“([^”]*)”\]/g

// parseDisplayTokens 把气泡里的缩略引用标记拆成结构化片段，供 UserBubble 渲染成小标签。
export function parseDisplayTokens(text: string): DisplayToken[] {
  const out: DisplayToken[] = []
  let last = 0
  DISPLAY_QUOTE_RE.lastIndex = 0
  let m: RegExpExecArray | null
  while ((m = DISPLAY_QUOTE_RE.exec(text)) !== null) {
    if (m.index > last) out.push({ type: 'text', text: text.slice(last, m.index) })
    out.push({ type: 'quote', source: m[1] || '', snippet: m[2] || '' })
    last = m.index + m[0].length
  }
  if (last < text.length) out.push({ type: 'text', text: text.slice(last) })
  return out
}

function isQuoteEl(node: Node | null): boolean {
  return node instanceof HTMLElement && node.hasAttribute(QUOTE_ATTR)
}

function isSentinelBr(node: Node | null): node is HTMLBRElement {
  return node instanceof HTMLBRElement && node.hasAttribute(SENTINEL_ATTR)
}

function stripZws(s: string): string {
  return s.replace(/\u200B/g, '')
}

// createQuoteChip 创建不可编辑的行内缩略引用块 DOM。
export function createQuoteChip(quote: QuoteBlock, callbacks: ChipCallbacks): HTMLSpanElement {
  const chip = document.createElement('span')
  chip.className = 'composer-quote'
  chip.contentEditable = 'false'
  chip.setAttribute(QUOTE_ATTR, quote.id)
  chip.title = quote.source ? `${quote.source}\n\n${quote.text}` : quote.text

  const src = document.createElement('span')
  src.className = 'composer-quote-src'
  src.textContent = quoteSourceLabel(quote.source)

  const sep = document.createElement('span')
  sep.className = 'composer-quote-sep'
  sep.textContent = '·'

  const txt = document.createElement('span')
  txt.className = 'composer-quote-text'
  txt.textContent = `“${quoteSnippet(quote.text)}”`

  const del = document.createElement('button')
  del.type = 'button'
  del.className = 'composer-quote-del'
  del.tabIndex = -1
  del.setAttribute('aria-label', '删除引用')
  del.title = '删除这段引用'
  del.textContent = '×'

  del.addEventListener('mousedown', (e) => {
    e.preventDefault()
    e.stopPropagation()
  })
  del.addEventListener('click', (e) => {
    e.preventDefault()
    e.stopPropagation()
    callbacks.onRemove(quote.id, chip)
  })

  chip.addEventListener('mousedown', (e) => {
    if (e.target === del) return
    e.preventDefault()
  })
  chip.addEventListener('click', (e) => {
    if (e.target === del) return
    e.stopPropagation()
    callbacks.onInspect(quote, chip)
  })

  chip.append(src, sep, txt, del)
  return chip
}

// ensureChipAnchors 保证每个不可编辑引用块左右都有文本节点（无文字时用零宽空格兜底），
// 这样 WebKit 永远能把光标停在任意两块之间、块前或块后。
export function ensureChipAnchors(editor: HTMLElement): void {
  const children = Array.from(editor.childNodes)
  for (const child of children) {
    if (isSentinelBr(child)) child.remove()
  }

  for (const child of Array.from(editor.childNodes)) {
    if (!isQuoteEl(child)) continue
    if (!(child.previousSibling instanceof Text)) {
      editor.insertBefore(document.createTextNode(ZWS), child)
    } else if (child.previousSibling.data === '') {
      child.previousSibling.data = ZWS
    }
    if (!(child.nextSibling instanceof Text)) {
      editor.insertBefore(document.createTextNode(ZWS), child.nextSibling)
    } else if (child.nextSibling.data === '') {
      child.nextSibling.data = ZWS
    }
  }

  // 清理已经不再紧邻引用块的孤立零宽空格；已有普通字符的文本节点也剥掉多余的零宽空格。
  for (const child of Array.from(editor.childNodes)) {
    if (!(child instanceof Text)) continue
    const nextToQuote = isQuoteEl(child.previousSibling) || isQuoteEl(child.nextSibling)
    const clean = stripZws(child.data)
    if (clean) {
      if (child.data !== clean) child.data = clean
    } else if (nextToQuote) {
      if (child.data !== ZWS) child.data = ZWS
    } else {
      child.remove()
    }
  }

  // 合并相邻的普通 Text 节点。
  for (let n = editor.firstChild; n; n = n.nextSibling) {
    while (n instanceof Text && n.nextSibling instanceof Text) {
      const merged = stripZws(n.data) + stripZws(n.nextSibling.data)
      n.data = merged || ZWS
      n.nextSibling.remove()
    }
  }

  // 如果整段末尾是换行符 '\n'，WebKit 需要一个尾随 <br> 才能把最后那一行空行撑开。
  const tail = editor.lastChild
  if (tail instanceof Text && tail.data.endsWith('\n')) {
    const br = document.createElement('br')
    br.setAttribute(SENTINEL_ATTR, '1')
    editor.appendChild(br)
  }
}

// parseEditorDom 把 contenteditable DOM 读取为规范化的 DraftSegment[]。
export function parseEditorDom(editor: HTMLElement, quotesById: ReadonlyMap<string, QuoteBlock>): DraftSegment[] {
  const raw: DraftSegment[] = []
  let textBuf = ''

  const flushText = () => {
    if (!textBuf) return
    const prev = raw[raw.length - 1]
    if (prev && prev.type === 'text') prev.text += textBuf
    else raw.push({ type: 'text', text: textBuf })
    textBuf = ''
  }

  const walk = (node: Node, isBlockChild: boolean) => {
    if (node instanceof Text) {
      textBuf += stripZws(node.data)
      return
    }
    if (!(node instanceof HTMLElement)) return
    if (isSentinelBr(node)) return
    if (isQuoteEl(node)) {
      const id = node.getAttribute(QUOTE_ATTR) || ''
      const quote = quotesById.get(id)
      if (quote) {
        flushText()
        raw.push({ type: 'quote', quote })
      }
      return
    }
    if (node.tagName === 'BR') {
      textBuf += '\n'
      return
    }
    const block = isBlockChild && (node.tagName === 'DIV' || node.tagName === 'P' || node.tagName === 'LI')
    if (block && (textBuf.length > 0 || raw.length > 0) && !textBuf.endsWith('\n')) {
      textBuf += '\n'
    }
    for (const child of Array.from(node.childNodes)) {
      walk(child, true)
    }
  }

  for (const child of Array.from(editor.childNodes)) {
    walk(child, true)
  }
  flushText()
  return raw
}

export function renderSegmentsIntoEditor(
  editor: HTMLElement,
  segments: readonly DraftSegment[],
  quotesById: Map<string, QuoteBlock>,
  callbacks: ChipCallbacks,
): void {
  editor.innerHTML = ''
  for (const seg of segments) {
    if (seg.type === 'text') {
      if (seg.text) editor.appendChild(document.createTextNode(seg.text))
    } else {
      quotesById.set(seg.quote.id, seg.quote)
      editor.appendChild(createQuoteChip(seg.quote, callbacks))
    }
  }
  ensureChipAnchors(editor)
}

export function isCaretInsideEditor(editor: HTMLElement): boolean {
  const sel = window.getSelection()
  if (!sel || sel.rangeCount === 0) return false
  return editor.contains(sel.anchorNode)
}

export function setCaretAtEnd(editor: HTMLElement): void {
  const sel = window.getSelection()
  if (!sel) return
  const range = document.createRange()
  const last = editor.lastChild
  if (last instanceof Text) {
    range.setStart(last, last.data.length)
  } else if (isSentinelBr(last)) {
    if (last.previousSibling instanceof Text) {
      range.setStart(last.previousSibling, last.previousSibling.data.length)
    } else {
      const idx = Array.prototype.indexOf.call(editor.childNodes, last)
      range.setStart(editor, idx)
    }
  } else {
    range.setStart(editor, editor.childNodes.length)
  }
  range.collapse(true)
  sel.removeAllRanges()
  sel.addRange(range)
}

// syncSentinels 清理不再位于末尾换行后的残留 sentinel <br>，并在删字回到末尾 '\n' 时补上，
// 避免 WebKit 在末尾换行后继续打字时把 sentinel <br> 夹在中间撑出一行空行。
export function syncSentinels(editor: HTMLElement): void {
  // WebKit 在删除换行后的最后一个字符时，会自动补一个无属性的尾随 <br> 撑住空行；
  // 把它认作 sentinel，避免 parseEditorDom 把它多算成一个 '\n'。
  const rawTail = editor.lastChild
  if (rawTail instanceof HTMLBRElement && !rawTail.hasAttribute(SENTINEL_ATTR) &&
    rawTail.previousSibling instanceof Text && rawTail.previousSibling.data.endsWith('\n')) {
    rawTail.setAttribute(SENTINEL_ATTR, '1')
  }
  for (const child of Array.from(editor.childNodes)) {
    if (!isSentinelBr(child)) continue
    const keep = child === editor.lastChild &&
      child.previousSibling instanceof Text &&
      child.previousSibling.data.endsWith('\n')
    if (!keep) child.remove()
  }
  const tail = editor.lastChild
  if (tail instanceof Text && tail.data.endsWith('\n')) {
    const br = document.createElement('br')
    br.setAttribute(SENTINEL_ATTR, '1')
    editor.appendChild(br)
    // 如果光标原本落在容器末尾（追加 <br> 后位于其前/后），把它拉回文本节点末尾（<br> 之前）。
    const sel = window.getSelection()
    if (sel && sel.isCollapsed && sel.anchorNode === editor && sel.anchorOffset >= editor.childNodes.length - 1) {
      setCaretInNode(tail, tail.data.length)
    }
  }
}

function setCaretInNode(node: Node, offset: number): void {
  const sel = window.getSelection()
  if (!sel) return
  const range = document.createRange()
  range.setStart(node, offset)
  range.collapse(true)
  sel.removeAllRanges()
  sel.addRange(range)
}

// findQuoteAdjacentToCaret 判断紧挨着当前光标左/右侧是不是引用块，供 Backspace/Delete/左右键使用。
function findQuoteAdjacentToCaret(editor: HTMLElement, dir: 'before' | 'after'): HTMLElement | null {
  const sel = window.getSelection()
  if (!sel || !sel.isCollapsed || sel.rangeCount === 0) return null
  const range = sel.getRangeAt(0)
  const container = range.startContainer
  const offset = range.startOffset
  if (!editor.contains(container)) return null

  if (container === editor) {
    const cand = dir === 'before' ? editor.childNodes[offset - 1] : editor.childNodes[offset]
    return isQuoteEl(cand || null) ? (cand as HTMLElement) : null
  }
  if (container instanceof Text) {
    if (dir === 'before') {
      if (stripZws(container.data.slice(0, offset)) === '' && isQuoteEl(container.previousSibling)) {
        return container.previousSibling as HTMLElement
      }
    } else {
      if (stripZws(container.data.slice(offset)) === '' && isQuoteEl(container.nextSibling)) {
        return container.nextSibling as HTMLElement
      }
    }
  }
  return null
}

// removeChipEl 从编辑器删掉一块引用，并把光标安放在它原本的位置（不主动抢焦点）。
export function removeChipEl(editor: HTMLElement, chipEl: HTMLElement, keepCaret: boolean): void {
  const prev = chipEl.previousSibling
  const next = chipEl.nextSibling
  chipEl.remove()
  // 如果左右都是零宽空格，只留一个占位或交由 ensureChipAnchors 清理。
  if (prev instanceof Text && stripZws(prev.data) === '' && next instanceof Text && stripZws(next.data) === '') {
    next.remove()
  }
  ensureChipAnchors(editor)
  if (!keepCaret) return
  if (prev instanceof Text && editor.contains(prev)) {
    const pos = stripZws(prev.data).length
    setCaretInNode(prev, Math.min(pos, prev.data.length))
  } else if (next instanceof Text && editor.contains(next)) {
    setCaretInNode(next, next.data.startsWith(ZWS) ? 1 : 0)
  } else {
    setCaretAtEnd(editor)
  }
}

// handleChipKeyDown 处理围绕引用块的 Backspace / Delete / 左右方向键，保证整块删除、光标不被卡住。
export function handleChipKeyDown(
  e: React.KeyboardEvent<HTMLDivElement>,
  editor: HTMLElement,
  onMutated: () => void,
): boolean {
  if (e.key === 'Backspace') {
    const chip = findQuoteAdjacentToCaret(editor, 'before')
    if (!chip) return false
    e.preventDefault()
    removeChipEl(editor, chip, true)
    onMutated()
    return true
  }
  if (e.key === 'Delete') {
    const chip = findQuoteAdjacentToCaret(editor, 'after')
    if (!chip) return false
    e.preventDefault()
    removeChipEl(editor, chip, true)
    onMutated()
    return true
  }
  if (e.key === 'ArrowLeft' && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey) {
    const chip = findQuoteAdjacentToCaret(editor, 'before')
    if (!chip) return false
    const prev = chip.previousSibling
    if (prev instanceof Text) {
      e.preventDefault()
      setCaretInNode(prev, prev.data.endsWith(ZWS) ? Math.max(0, prev.data.length - 1) : prev.data.length)
      return true
    }
  }
  if (e.key === 'ArrowRight' && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey) {
    const chip = findQuoteAdjacentToCaret(editor, 'after')
    if (!chip) return false
    const next = chip.nextSibling
    if (next instanceof Text) {
      e.preventDefault()
      setCaretInNode(next, next.data.startsWith(ZWS) ? Math.min(1, next.data.length) : 0)
      return true
    }
  }
  return false
}

// insertNewlineAtCaret 在光标处插入一个可预测的 '\n'（配合 sentinel <br> 渲染尾随空行），
// 并把光标精确落回文本节点的新换行之后（sentinel <br> 之前），避免继续输入时在中间多出一行空行。
export function insertNewlineAtCaret(editor: HTMLElement): void {
  insertTextAtCaretInEditor(editor, '\n', true)
}

// insertTextAtCaretInEditor 把纯文本插在当前光标处（或末尾），不引入 HTML 标签。
export function insertTextAtCaretInEditor(editor: HTMLElement, text: string, focusEditor: boolean): void {
  if (!text) return
  if (focusEditor) editor.focus()
  const sel = window.getSelection()
  if (!sel || sel.rangeCount === 0 || !editor.contains(sel.anchorNode)) {
    editor.appendChild(document.createTextNode(text))
    ensureChipAnchors(editor)
    if (focusEditor) setCaretAtEnd(editor)
    return
  }

  const range = sel.getRangeAt(0)
  range.deleteContents()

  // 记录插入点在所属连续文本段中的逻辑偏移，ensureChipAnchors 合并文本节点后可精确复原光标。
  let prevNonText: Node | null = null
  let charsBefore = 0
  let directChild = false

  if (range.startContainer instanceof Text && range.startContainer.parentNode === editor) {
    directChild = true
    const tn = range.startContainer
    charsBefore = stripZws(tn.data.slice(0, range.startOffset)).length
    let p = tn.previousSibling
    while (p instanceof Text) {
      charsBefore += stripZws(p.data).length
      p = p.previousSibling
    }
    prevNonText = p
    tn.insertData(range.startOffset, text)
  } else if (range.startContainer === editor) {
    directChild = true
    let idx = range.startOffset
    // 若光标意外落在尾随 sentinel <br> 之后，拉回它之前再插，防止新文字落到 <br> 后面。
    while (idx > 0 && isSentinelBr(editor.childNodes[idx - 1] || null)) {
      idx--
    }
    let i = idx - 1
    while (i >= 0 && editor.childNodes[i] instanceof Text) {
      charsBefore += stripZws((editor.childNodes[i] as Text).data).length
      i--
    }
    prevNonText = i >= 0 ? editor.childNodes[i] : null
    editor.insertBefore(document.createTextNode(text), editor.childNodes[idx] || null)
  } else {
    const node = document.createTextNode(text)
    range.insertNode(node)
    if (focusEditor) setCaretInNode(node, node.data.length)
    syncSentinels(editor)
    return
  }

  if (directChild) {
    ensureChipAnchors(editor)
    if (focusEditor) {
      const target = prevNonText ? prevNonText.nextSibling : editor.firstChild
      const added = stripZws(text).length
      if (target instanceof Text) {
        setCaretInNode(target, Math.min(charsBefore + added, target.data.length))
      } else {
        setCaretAtEnd(editor)
      }
    }
  }
}

// getTextRunAtCaret 读取光标所在那一段连续文本（遇到引用块截断），用于 @/# 自动补全。
export function getTextRunAtCaret(editor: HTMLElement): { text: string; caret: number; nodes: Text[] } | null {
  const sel = window.getSelection()
  if (!sel || !sel.isCollapsed || sel.rangeCount === 0) return null
  const { anchorNode, anchorOffset } = sel
  if (!anchorNode || !editor.contains(anchorNode)) return null

  if (anchorNode === editor) {
    const prev = editor.childNodes[anchorOffset - 1]
    if (prev instanceof Text) {
      return collectTextRun(prev, stripZws(prev.data).length)
    }
    const next = editor.childNodes[anchorOffset]
    if (next instanceof Text) {
      return collectTextRun(next, 0)
    }
    return { text: '', caret: 0, nodes: [] }
  }
  if (anchorNode instanceof Text) {
    const caretInNode = stripZws(anchorNode.data.slice(0, anchorOffset)).length
    return collectTextRun(anchorNode, caretInNode)
  }
  return null
}

// getTrailingTextRun 读取末尾那一段连续文本，用于非聚焦下的编程式设值触发 @/# 补全。
export function getTrailingTextRun(editor: HTMLElement): { text: string; caret: number; nodes: Text[] } | null {
  let last = editor.lastChild
  if (isSentinelBr(last)) last = last.previousSibling
  if (last instanceof Text) {
    const run = collectTextRun(last, stripZws(last.data).length)
    return { ...run, caret: run.text.length }
  }
  return null
}

function collectTextRun(node: Text, caretInNode: number): { text: string; caret: number; nodes: Text[] } {
  const nodes: Text[] = [node]
  let caret = caretInNode
  for (let p = node.previousSibling; p; p = p.previousSibling) {
    if (isQuoteEl(p)) break
    if (p instanceof Text) {
      nodes.unshift(p)
      caret += stripZws(p.data).length
    } else if (p instanceof HTMLBRElement && !isSentinelBr(p)) {
      caret += 1
    }
  }
  let text = ''
  for (const n of nodes) text += stripZws(n.data)
  for (let q = node.nextSibling; q; q = q.nextSibling) {
    if (isQuoteEl(q)) break
    if (q instanceof Text) {
      nodes.push(q)
      text += stripZws(q.data)
    }
  }
  return { text, caret, nodes }
}

// replaceTextInCurrentRun 把当前连续文本段里的 [start, end) 替换成 replacement（用于 @/# 选中补全）。
export function replaceTextInCurrentRun(
  editor: HTMLElement,
  start: number,
  end: number,
  replacement: string,
): void {
  const run = getTextRunAtCaret(editor)
  if (!run || run.nodes.length === 0) {
    insertTextAtCaretInEditor(editor, replacement, true)
    return
  }
  const nextText = run.text.slice(0, start) + replacement + run.text.slice(end)
  const first = run.nodes[0]
  first.data = nextText
  for (let i = 1; i < run.nodes.length; i++) run.nodes[i].remove()
  ensureChipAnchors(editor)
  const targetCaret = start + replacement.length
  setCaretInNode(first, Math.min(targetCaret, first.data.length))
}

// insertQuoteAtCaretOrEnd 把缩略引用块插到记忆的光标位置（或末尾），绝不抢当前焦点（「留在原处」）。
// 返回更新后的 Range（位于新引用块之后），方便连续引用多段时按顺序排在一起。
export function insertQuoteAtSavedRange(
  editor: HTMLElement,
  quote: QuoteBlock,
  savedRange: Range | null,
  quotesById: Map<string, QuoteBlock>,
  callbacks: ChipCallbacks,
): Range {
  quotesById.set(quote.id, quote)
  const chip = createQuoteChip(quote, callbacks)

  const canUseRange = savedRange && editor.contains(savedRange.startContainer)
  if (canUseRange && savedRange) {
    const r = savedRange.cloneRange()
    r.deleteContents()
    // 如果紧挨着前一个引用块，中间插一个空格方便停光标和视觉间隔
    const beforeChip = r.startContainer instanceof Text
      ? stripZws(r.startContainer.data.slice(0, r.startOffset)) === '' && isQuoteEl(r.startContainer.previousSibling)
      : isQuoteEl(editor.childNodes[r.startOffset - 1] || null)
    if (beforeChip) {
      const sp = document.createTextNode(' ')
      r.insertNode(sp)
      r.setStartAfter(sp)
      r.collapse(true)
    }
    r.insertNode(chip)
  } else {
    if (isQuoteEl(editor.lastChild) || (editor.lastChild instanceof Text && stripZws(editor.lastChild.data) === '' && isQuoteEl(editor.lastChild.previousSibling))) {
      editor.appendChild(document.createTextNode(' '))
    }
    editor.appendChild(chip)
  }

  ensureChipAnchors(editor)

  // 把记忆的光标位置推进到新引用块右侧，连续选多段时按顺序向后排列。
  const nextRange = document.createRange()
  const after = chip.nextSibling
  if (after instanceof Text) {
    nextRange.setStart(after, after.data.startsWith(ZWS) ? Math.min(1, after.data.length) : 0)
  } else {
    nextRange.setStartAfter(chip)
  }
  nextRange.collapse(true)
  return nextRange
}
