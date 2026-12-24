// 远端的文件：右列的文件树，和中间列的文件视图（点树里的文件打开，和本地的 FileTreePanel +
// FileView 一样 —— 树在右边导航，文件用中间那列的宽度来读，对话留在底下 inert）。
//
// 两者走的是手机协议本来的那三个端点（/roots、/tree、/preview —— 见 desktop/remote_tree.go），
// 不新造接口；渲染复用本地那几套类名与组件（FileBody / CodeView / FindBar / ImageViewer），所以
// 同一种文件在两边看起来是同一件事。差别只有「路径在另一台机器上」带来的：没有打开 / 在访达里
// 显示、没有改动对比与「文件已更新」提示（协议没有 git 状态与按路径 stat）。

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ArrowLeft, FoldVertical, RefreshCw, X } from 'lucide-react'
import { AgentService, type DirListingVO, type FileNodeVO, type FilePreviewVO, type RemoteFilePreviewVO, type SessionRootsVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Caret } from './components'
import { CodeView } from './codeview'
import { FileBody } from './filepreview'
import { FindBar, FindButton, useFind } from './find'
import { FileKindIcon, Icon, ICON_SM, ICON_XS } from './icons'
import { clampPanelWidth as clampSharedWidth, copyText, fmtBytes, PANEL_RESIZE_STEP, panelRoom as panelRoomFor, stepPanelWidth } from './lib'
import { ImageViewer } from './viewer'

export const REMOTE_FILE_TREE_DEFAULT_WIDTH = 300
export const REMOTE_FILE_TREE_MIN_WIDTH = 220
const REMOTE_FILE_TREE_MAX_WIDTH = 520

/** One ⌘[ / ⌘] step for the remote tree's column (see lib.ts's stepPanelWidth). */
export function stepRemoteFileTreeWidth(width: number, delta: number): number {
  return stepPanelWidth(width, delta, panelRoomFor(REMOTE_FILE_TREE_MIN_WIDTH, REMOTE_FILE_TREE_MAX_WIDTH), REMOTE_FILE_TREE_MIN_WIDTH)
}

// useRightPanelResize is the drag/keyboard resize handling the right column's panels share — the
// same split the local tree and preview use: the reader's width is clamped to the room the window
// has, and the in-flight drag writes the element's width directly instead of re-rendering per
// pointermove.
function useRightPanelResize(min: number, max: number, width: number, onResizeCommit: (px: number) => void) {
  const [room, setRoom] = useState(() => panelRoomFor(min, max))
  useEffect(() => {
    const measure = () => setRoom(panelRoomFor(min, max))
    window.addEventListener('resize', measure)
    const sidebar = document.querySelector('.sidebar')
    const ro = sidebar && typeof ResizeObserver !== 'undefined' ? new ResizeObserver(measure) : null
    if (sidebar && ro) ro.observe(sidebar)
    return () => { window.removeEventListener('resize', measure); ro?.disconnect() }
  }, [min, max])
  const [dragging, setDragging] = useState(false)
  const panelRef = useRef<HTMLElement | null>(null)
  const dragPxRef = useRef<number | null>(null)
  useLayoutEffect(() => {
    if (dragPxRef.current !== null && panelRef.current) {
      panelRef.current.style.width = `${dragPxRef.current}px`
    }
  })
  const shownWidth = clampSharedWidth(width, room, min)
  const clamp = (px: number) => clampSharedWidth(px, room, min)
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
      return d ? clamp(d.w + (d.x - clientX)) : null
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
  const onHandleKey = (e: React.KeyboardEvent<HTMLDivElement>, keyStep: number) => {
    const step = e.key === 'ArrowLeft' ? keyStep : e.key === 'ArrowRight' ? -keyStep : 0
    if (!step) return
    e.preventDefault()
    onResizeCommit(clamp(shownWidth + step))
  }
  return { dragging, panelRef, shownWidth, startDrag, onHandleKey }
}

// TreeRow is one line of the tree, flattened exactly like the local tree's row (roots first, then
// the entries of expanded directories); `note` rows are the list talking about itself.
type TreeRow = {
  key: string
  path: string
  name: string
  isDir: boolean
  size: number
  kind: string
  ignored: string
  depth: number
  label: string
  note?: string
  missing?: boolean
}

export function RemoteFileTree({ hostID, sessionID, width, selectedPath, onResizeCommit, onOpenFile, onClose }: {
  hostID: string
  sessionID: string
  width: number
  /** The file open in the content column, highlighted like the local tree's selection. */
  selectedPath?: string
  onResizeCommit: (px: number) => void
  onOpenFile: (path: string, name: string) => void
  onClose: () => void
}) {
  const [roots, setRoots] = useState<SessionRootsVO | null>(null)
  const [listings, setListings] = useState<Record<string, DirListingVO>>({})
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [notice, setNotice] = useState('')
  const panel = useRightPanelResize(REMOTE_FILE_TREE_MIN_WIDTH, REMOTE_FILE_TREE_MAX_WIDTH, width, onResizeCommit)

  // The session this panel was mounted for: an answer that lands after the reader switched
  // sessions must not be written into the next session's tree.
  const keyRef = useRef(`${hostID}\n${sessionID}`)
  keyRef.current = `${hostID}\n${sessionID}`

  const fetchDir = useCallback(async (path: string) => {
    const key = `${hostID}\n${sessionID}`
    const [vo, why] = await AgentService.RemoteListDir(hostID, sessionID, path)
      .catch(() => [null, '连不上这台机器'] as [null, string])
    if (keyRef.current !== key) return
    if (why || !vo) {
      setListings((prev) => ({
        ...prev,
        [path]: { path, root: '', entries: [], total: 0, error: why || '读不到' },
      }))
      return
    }
    setListings((prev) => ({ ...prev, [path]: vo }))
  }, [hostID, sessionID])

  // Entering a session: read its roots, and open the primary root the way the local tree does by
  // default. Additional roots stay folded until the reader opens them.
  useEffect(() => {
    let alive = true
    setRoots(null)
    setListings({})
    setExpanded(new Set())
    setNotice('')
    void AgentService.RemoteRoots(hostID, sessionID)
      .catch(() => [null, '连不上这台机器'] as [null, string])
      .then(([vo, why]) => {
        if (!alive) return
        if (why || !vo) { setNotice(why || '读不到工作目录'); return }
        setRoots(vo)
        if (vo.primary) {
          setExpanded(new Set([vo.primary]))
          void fetchDir(vo.primary)
        }
      })
    return () => { alive = false }
  }, [hostID, sessionID, fetchDir])

  const toggle = useCallback((path: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(path)) next.delete(path)
      else next.add(path)
      return next
    })
    if (!expanded.has(path) && !listings[path]) void fetchDir(path)
  }, [expanded, listings, fetchDir])

  const refresh = useCallback(() => {
    const keep = Array.from(expanded)
    setListings({})
    void AgentService.RemoteRoots(hostID, sessionID)
      .catch(() => [null, '连不上这台机器'] as [null, string])
      .then(([vo, why]) => {
        if (keyRef.current !== `${hostID}\n${sessionID}`) return
        if (why || !vo) { setNotice(why || '读不到工作目录'); return }
        setNotice('')
        setRoots(vo)
        for (const dir of keep) void fetchDir(dir)
      })
  }, [expanded, fetchDir, hostID, sessionID])

  const collapseAll = useCallback(() => {
    setExpanded(new Set(roots?.primary ? [roots.primary] : []))
  }, [roots])

  const rows = useMemo<TreeRow[]>(() => {
    const out: TreeRow[] = []
    if (!roots?.primary) return out
    const walk = (entries: FileNodeVO[], depth: number, label: string) => {
      for (const node of entries || []) {
        out.push({
          key: node.path, path: node.path, name: node.name, isDir: !!node.isDir, size: node.size || 0,
          kind: node.kind || 'unknown', ignored: node.ignored || '', depth, label,
        })
        if (!node.isDir || !expanded.has(node.path)) continue
        const sub = listings[node.path]
        if (sub?.error) {
          out.push({
            key: 'err:' + node.path, path: node.path, name: sub.error, isDir: false, size: 0,
            kind: 'none', ignored: '', depth: depth + 1, label, note: sub.error,
          })
          continue
        }
        walk(sub?.entries || [], depth + 1, label)
        if (sub && !sub.error && (sub.entries || []).length === 0) {
          out.push({
            key: 'empty:' + node.path, path: node.path, name: '（空目录）', isDir: false, size: 0,
            kind: 'none', ignored: '', depth: depth + 1, label, note: 'note',
          })
        }
        if (sub?.truncated) {
          const hidden = Math.max(0, (sub.total || 0) - (sub.entries?.length || 0))
          out.push({
            key: 'tail:' + node.path, path: node.path, name: `另有 ${hidden} 项未显示`, isDir: false, size: 0,
            kind: 'none', ignored: '', depth: depth + 1, label, note: 'note',
          })
        }
      }
    }
    const rootRow = (path: string, label: string, exists?: boolean) => {
      const vo = listings[path]
      out.push({
        key: 'root:' + path, path, name: path.split('/').filter(Boolean).pop() || path,
        isDir: true, size: 0, kind: 'dir', ignored: '', depth: 0, label,
        missing: exists === false,
        note: vo?.error || (vo?.truncated ? `另有 ${Math.max(0, (vo.total || 0) - (vo.entries?.length || 0))} 项未显示` : undefined),
      })
      if (!expanded.has(path) || exists === false) return
      walk(vo?.entries || [], 1, label)
    }
    rootRow(roots.primary, '')
    for (const extra of roots.additional || []) {
      rootRow(extra.path, extra.label || '', extra.exists)
    }
    return out
  }, [roots, expanded, listings])

  return (
    <aside className="filetree-panel" aria-label="文件树" ref={panel.panelRef} style={{ width: panel.shownWidth }}>
      <div className={`filetree-resizer${panel.dragging ? ' is-dragging' : ''}`} role="separator"
        aria-orientation="vertical" aria-label="调整文件树宽度" tabIndex={0}
        title="拖动调整宽度（← → 也可以）"
        onPointerDown={panel.startDrag} onKeyDown={(e) => panel.onHandleKey(e, PANEL_RESIZE_STEP)} />
      <div className="filetree-head">
        <span className="filetree-title">文件</span>
        <button type="button" className="filetree-icon" title="折叠全部子目录" onClick={collapseAll}>
          <Icon as={FoldVertical} size={ICON_SM} />
        </button>
        <button type="button" className="filetree-icon" title="重新读取已展开的目录" onClick={refresh}>
          <Icon as={RefreshCw} size={ICON_SM} />
        </button>
        <button type="button" className="filetree-icon" title="收起文件树" onClick={onClose}>
          <Icon as={X} size={ICON_SM} />
        </button>
      </div>
      <div className="filetree-body" role="tree" aria-label="那台机器的工作区文件">
        {notice ? <div className="filetree-empty">{notice}</div> : null}
        {!notice && !roots?.primary ? <div className="filetree-empty">正在读取…</div> : null}
        {roots?.primary && rows.length === 0 ? <div className="filetree-empty">（空目录）</div> : null}
        {rows.map((row) => {
          const isNote = !!row.note
          const open = row.isDir && expanded.has(row.path)
          const title = [
            row.path,
            row.ignored ? `被 git 忽略：${row.ignored}` : '',
            row.missing ? '目录不存在（已卸载或被删除）' : '',
          ].filter(Boolean).join('\n')
          return (
            <div
              key={row.key}
              role="treeitem"
              aria-expanded={row.isDir ? open : undefined}
              className={`filetree-row${!row.isDir && selectedPath === row.path ? ' is-selected' : ''}${row.missing ? ' is-missing' : ''}${row.ignored ? ' is-ignored' : ''}${isNote ? ' is-note' : ''}`}
              style={{ paddingLeft: 6 + row.depth * 12 }}
              title={title || undefined}
              onClick={isNote ? undefined : () => {
                if (row.isDir) toggle(row.path)
                else onOpenFile(row.path, row.name)
              }}>
              {row.isDir ? (
                <span className="filetree-caret" onClick={(e) => { e.stopPropagation(); toggle(row.path) }}>
                  <Caret open={open} />
                </span>
              ) : <span className="filetree-caret is-none" />}
              <span className="filetree-ico" aria-hidden="true">{isNote ? '…' : <FileKindIcon kind={row.kind} size={ICON_SM} />}</span>
              <span className="filetree-name">{row.name}</span>
              {row.depth === 0 && row.label && row.label !== row.name ? <span className="filetree-label">{row.label}</span> : null}
              {row.missing ? <span className="filetree-label">不存在</span> : null}
              {row.ignored ? <span className="filetree-ignored" title={`被 git 忽略：${row.ignored}`}>忽略</span> : null}
              {!row.isDir && row.size > 0 ? <span className="filetree-size">{fmtBytes(row.size)}</span> : null}
            </div>
          )
        })}
      </div>
    </aside>
  )
}

// RemoteFileView is what opens when the reader clicks a file in the tree: the same content-column
// view the local FileView is (it covers the conversation, which stays mounted underneath and goes
// inert) — reading a document wants the width the conversation had. No diff mode, no stale-file
// offer: the protocol exposes neither on another machine.
export function RemoteFileView({ hostID, sessionID, path, name, onBack }: {
  hostID: string
  sessionID: string
  path: string
  name: string
  onBack: () => void
}) {
  const [vo, setVo] = useState<RemoteFilePreviewVO | null>(null)
  const [why, setWhy] = useState('')
  const [showSource, setShowSource] = useState(false)
  const [zoom, setZoom] = useState(false)
  const bodyRef = useRef<HTMLDivElement>(null)
  const find = useFind(bodyRef)
  const title = name || path.split('/').pop() || path

  useEffect(() => { setShowSource(false); setZoom(false) }, [path])

  useEffect(() => {
    let alive = true
    setVo(null)
    setWhy('')
    void AgentService.RemotePreviewFile(hostID, sessionID, path)
      .catch(() => [null, '读取失败'] as [null, string])
      .then(([next, err]) => {
        if (!alive) return
        if (err) { setWhy(err); return }
        setVo(next)
      })
    return () => { alive = false }
  }, [hostID, sessionID, path])

  const meta: FilePreviewVO | null = vo ? {
    path: vo.path, name: vo.name, kind: vo.kind, size: vo.size, language: vo.language,
    previewable: vo.previewable, text: vo.text, rows: vo.rows, truncated: vo.truncated, error: vo.error,
  } : null

  const note = !vo ? ''
    : vo.error ? `无法读取：${vo.error}`
      : vo.kind === 'pdf' ? 'PDF 只在那台机器的桌面窗口里能看'
        : !vo.previewable ? '该类型不支持预览' : ''
  const sourceOn = showSource && vo?.kind === 'markdown'

  return (
    <section className="file-view" aria-label="文件">
      <header className="fileview-head">
        <button type="button" className="fileview-back" onClick={onBack} title="返回会话（Esc）">
          <Icon as={ArrowLeft} size={ICON_XS} />
          <span>返回会话</span>
        </button>
        <span className="fileview-name" title={path}>{title}</span>
        {vo && vo.size > 0 ? <span className="fileview-size">{fmtBytes(vo.size)}</span> : null}
        <span className="fileview-actions">
          {vo?.kind === 'markdown' ? (
            <button type="button" className="file-btn" aria-pressed={showSource}
              title={showSource ? '切换回 Markdown 渲染视图' : '查看 Markdown 源码与行号'}
              onClick={() => setShowSource((v) => !v)}>{showSource ? '渲染' : '源码'}</button>
          ) : null}
          <FindButton find={find} />
          <button type="button" className="file-btn" title="复制那台机器上的绝对路径"
            onClick={() => copyText(path)}>复制路径</button>
        </span>
      </header>
      <div className="fileview-path" title={path}>{path}</div>
      <div className="fileview-body" ref={bodyRef}>
        {find.open ? <FindBar find={find} className="is-view" /> : null}
        {!vo && !why ? <div className="fileview-empty">读取中…</div> : null}
        {!vo && why ? <div className="fileview-empty">{why}</div> : null}
        {vo && note ? <div className="fileview-empty">{note}</div> : null}
        {vo && !note && sourceOn ? <CodeView text={vo.text || ''} language="markdown" path={path} /> : null}
        {vo && !note && !sourceOn && vo.kind === 'image' && vo.dataUrl ? (
          <img className="fileview-img" src={vo.dataUrl} alt={title} title="点击全屏查看"
            onClick={() => setZoom(true)} />
        ) : null}
        {vo && !note && !sourceOn && vo.kind === 'html' ? (
          <iframe className="fileview-frame" srcDoc={vo.text || ''} title={title} sandbox="allow-scripts" />
        ) : null}
        {vo && !note && !sourceOn && meta && vo.kind !== 'image' && vo.kind !== 'html' ? (
          <FileBody meta={meta} path={path} name={title} />
        ) : null}
      </div>
      {zoom && vo?.dataUrl ? <ImageViewer src={vo.dataUrl} alt={title} onClose={() => setZoom(false)} /> : null}
    </section>
  )
}
