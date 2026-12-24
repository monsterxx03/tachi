// The right-hand file preview column: one file, read beside the conversation.
//
// Every "look at this file" gesture in the app lands here — a SendFile attachment card, a file
// link in a reply, the diff panel's 预览, the plan panel — so there is ONE place a preview opens
// and one set of controls around it (open / reveal / find / close). It occupies the right
// column, the same slot as the file tree, terminal and side-channel panel; opening a preview
// replaces whichever of those was there, and closing it hands the column back to what it covered
// (App keeps their open flags while the preview stands).
//
// The body itself is FileBody (filepreview.tsx), the same renderer the file view uses: a kind
// cannot look right in one surface and wrong in another.

import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { AgentService, type FilePreviewVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { FileBody } from './filepreview'
import { FindBar, FindButton, useFind } from './find'
import { CloseButton, ImageViewer } from './viewer'
import { MarkdownBlock } from './markdown'
import { SelectionAsk } from './selask'
import { clampPanelWidth as clampSharedWidth, copyText, fmtBytes, panelRoom as panelRoomFor, stepPanelWidth, toLocalAsset } from './lib'
import { REVEAL_LABEL } from './platform'
import type { PreviewTarget } from './previewopen'

// The column's width and its bounds. Mirrored by Go (desktop/preview.go's filePreviewPanelMinWidth
// / MaxWidth), which refuses to store a width outside them — a hand-edited desktop_ui.json is not
// trusted with a number the layout could not honour.
export const PREVIEW_PANEL_DEFAULT_WIDTH = 480
export const PREVIEW_PANEL_MIN_WIDTH = 320
const PREVIEW_PANEL_MAX_WIDTH = 1000

const panelRoom = () => panelRoomFor(PREVIEW_PANEL_MIN_WIDTH, PREVIEW_PANEL_MAX_WIDTH)
const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, PREVIEW_PANEL_MIN_WIDTH)

/** One ⌘[ / ⌘] step for the preview column (see lib.ts's stepPanelWidth). */
export function stepPreviewWidth(width: number, delta: number): number {
  return stepPanelWidth(width, delta, panelRoom(), PREVIEW_PANEL_MIN_WIDTH)
}

export function PreviewPanel({ target, width, onResizeCommit, onClose }: {
  target: PreviewTarget
  /** The width the reader chose (persisted by App in desktop_ui.json); what is SHOWN is clamped to the room there is. */
  width: number
  onResizeCommit: (px: number) => void
  onClose: () => void
}) {
  const path = target.kind === 'file' ? target.path : (target.source || '')
  const title = target.kind === 'markdown' ? target.title : (target.name || target.path.split('/').pop() || target.path)
  const [meta, setMeta] = useState<FilePreviewVO | null>(null)
  const [zoom, setZoom] = useState(false)
  const bodyRef = useRef<HTMLDivElement>(null)
  const find = useFind(bodyRef)

  // One read per target. The preview column is opened because the reader asked to look at this
  // file, so the content comes with the metadata (unlike the card's mount-time stat).
  const effectKey = target.kind === 'markdown' ? `md:${target.source || ''}:${target.title}:${target.text.length}` : `file:${target.path}`
  useEffect(() => {
    setZoom(false)
    if (target.kind !== 'file') { setMeta(null); return }
    let alive = true
    setMeta(null)
    AgentService.PreviewFile(target.path, true)
      .then((vo) => { if (alive) setMeta(vo || null) })
      .catch(() => {
        if (alive) {
          setMeta({
            path: target.path, name: title, kind: 'missing', size: 0, language: '',
            previewable: false, text: '', rows: [], truncated: false, error: '读取失败',
          } as FilePreviewVO)
        }
      })
    return () => { alive = false }
    // effectKey stands in for the whole target: same file = same read, whatever object it came in.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [effectKey])

  // Esc closes the column — the × says the same thing. Same two rules the side-channel panel
  // keeps: an Escape somebody claimed is not ours (find bar / menus / composer), and a focused
  // field inside the column owns the first press.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented) return
      const el = document.activeElement
      if (el instanceof HTMLElement && bodyRef.current?.contains(el) &&
        (el.tagName === 'TEXTAREA' || el.tagName === 'INPUT' || el.isContentEditable)) {
        e.preventDefault()
        el.blur()
        return
      }
      e.preventDefault()
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  // ── Resizing ──────────────────────────────────────────────────────────────
  // Same two-number split as the other right columns: the reader's choice lives in App (and on
  // disk), the room is measured here, and the in-flight drag writes the element's width directly
  // instead of re-rendering per pointermove.
  const [room, setRoom] = useState(() => panelRoom())
  useEffect(() => {
    const measure = () => setRoom(panelRoom())
    window.addEventListener('resize', measure)
    const sidebar = document.querySelector('.sidebar')
    const ro = sidebar && typeof ResizeObserver !== 'undefined' ? new ResizeObserver(measure) : null
    if (sidebar && ro) ro.observe(sidebar)
    return () => { window.removeEventListener('resize', measure); ro?.disconnect() }
  }, [])
  const [dragging, setDragging] = useState(false)
  const panelRef = useRef<HTMLElement | null>(null)
  const dragPxRef = useRef<number | null>(null)
  useLayoutEffect(() => {
    if (dragPxRef.current !== null && panelRef.current) {
      panelRef.current.style.width = `${dragPxRef.current}px`
    }
  })
  const shownWidth = clampPanelWidth(width, room)
  const dragRef = useRef<{ x: number; w: number } | null>(null)
  const detachRef = useRef<(() => void) | null>(null)
  useEffect(() => () => detachRef.current?.(), [])

  const startDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    dragRef.current = { x: e.clientX, w: shownWidth }
    dragPxRef.current = shownWidth
    setDragging(true)
    const widthAt = (clientX: number) => {
      const d = dragRef.current
      return d ? clampPanelWidth(d.w + (d.x - clientX), room) : null
    }
    let raf = 0
    let pendingX: number | null = null
    const applyAt = (clientX: number) => {
      const px = widthAt(clientX)
      if (px === null || px === dragPxRef.current) return
      dragPxRef.current = px
      if (panelRef.current) panelRef.current.style.width = `${px}px`
    }
    const move = (ev: PointerEvent) => {
      if (!raf) {
        applyAt(ev.clientX)
        raf = window.requestAnimationFrame(() => {
          raf = 0
          if (pendingX !== null) {
            const x = pendingX
            pendingX = null
            applyAt(x)
          }
        })
      } else {
        pendingX = ev.clientX
      }
    }
    const finish = (ev: PointerEvent) => {
      const px = widthAt(ev.clientX)
      dragRef.current = null
      dragPxRef.current = null
      detach()
      setDragging(false)
      if (px !== null) onResizeCommit(px)
    }
    const detach = () => {
      if (raf) { window.cancelAnimationFrame(raf); raf = 0 }
      pendingX = null
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', finish)
      window.removeEventListener('pointercancel', finish)
      document.body.classList.remove('is-resizing')
      detachRef.current = null
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', finish)
    window.addEventListener('pointercancel', finish)
    document.body.classList.add('is-resizing')
    detachRef.current = detach
  }
  const onHandleKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const delta = e.key === 'ArrowLeft' ? 1 : e.key === 'ArrowRight' ? -1 : 0
    if (!delta) return
    e.preventDefault()
    onResizeCommit(stepPanelWidth(width, delta, room, PREVIEW_PANEL_MIN_WIDTH))
  }

  const note = target.kind === 'file' && meta
    ? meta.kind === 'missing' ? '文件已不存在（可能已被移动或删除）'
      : meta.kind === 'dir' ? '目录本身不是一个可预览的文件'
        : meta.error ? `无法读取：${meta.error}`
          : !meta.previewable ? '不支持预览，用「打开」' : ''
    : ''

  return (
    <aside className="preview-panel" aria-label="文件预览" ref={panelRef} style={{ width: shownWidth }}>
      <div className={`preview-resizer${dragging ? ' is-dragging' : ''}`} role="separator"
        aria-orientation="vertical" aria-label="调整预览面板宽度" tabIndex={0}
        title="拖动调整宽度（← → 也可以）"
        onPointerDown={startDrag} onKeyDown={onHandleKey} />
      <header className="preview-head">
        <span className="preview-title" title={path || title}>{title}</span>
        {target.kind === 'file' && meta && meta.size > 0 ? <span className="fileview-size">{fmtBytes(meta.size)}</span> : null}
        <span className="preview-actions">
          {path ? (
            <>
              <button type="button" className="file-btn" title="用系统默认应用打开"
                onClick={() => { AgentService.OpenPath(path).catch(() => {}) }}>打开</button>
              <button type="button" className="file-btn" title="在文件夹中显示"
                onClick={() => { AgentService.RevealPath(path).catch(() => {}) }}>{REVEAL_LABEL}</button>
              <button type="button" className="file-btn" title="复制绝对路径"
                onClick={() => copyText(path)}>复制路径</button>
            </>
          ) : null}
          <FindButton find={find} />
          <CloseButton onClose={onClose} />
        </span>
      </header>
      <div className="preview-body" ref={bodyRef}>
        {find.open ? <FindBar find={find} className="is-view" /> : null}
        {target.kind === 'markdown' ? (
          <div className="fileview-doc"><MarkdownBlock text={target.text} workDir={target.workDir || ''} /></div>
        ) : !meta ? (
          <div className="fileview-empty">读取中…</div>
        ) : note ? (
          <div className="fileview-empty">
            <div>{note}</div>
            {meta.error ? <div className="fileview-hint">{meta.error}</div> : null}
          </div>
        ) : (
          <FileBody meta={meta} path={path} name={title} onExpand={() => setZoom(true)} />
        )}
      </div>
      {zoom && target.kind === 'file' ? (
        <ImageViewer src={toLocalAsset(target.path, '')} alt={title} onClose={() => setZoom(false)} />
      ) : null}
      {/* 选中的文字可以复制、也可以就它提问 — the same menu the file view and the transcript
          host. The source is the absolute path (or the plan's path for a markdown preview) so
          the model gets a path it can read. */}
      <SelectionAsk hostRef={bodyRef} source={path || title} />
    </aside>
  )
}
