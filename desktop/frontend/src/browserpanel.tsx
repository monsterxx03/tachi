// Right-side browser panel (PoC): live view of the managed headless Chrome.
//
// The backend streams JPEG frames over a loopback websocket
// (AgentService.BrowserStreamURL) and paints them on a canvas. Mouse, wheel
// and keyboard input are sent back as JSON messages, plus resize so Chrome lays
// the page out at the panel's CSS size. State messages carry url/title/tabs.

import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { ArrowLeft, ArrowRight, Download, ExternalLink, FolderOpen, Hand, Link2, RotateCw, SquareDashedMousePointer, Volume2, VolumeX, X, Plus } from 'lucide-react'
import type {
  DownloadInfo,
  State as GeneratedBrowserState,
  Tab as TabInfo,
} from '../bindings/github.com/monsterxx03/tachi/browser/models'
import { AgentService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { clampPanelWidth as clampSharedWidth, copyText, fmtBytes, imeActive, stepWidePanelWidth, widePanelRoom, WIDE_PANEL_MIN_WIDTH } from './lib'
import { IS_MAC, isMod } from './platform'

const RESIZE_DEBOUNCE_MS = 100
const INSPECT_HOVER_THROTTLE_MS = 60
const INSPECT_PICK_TIMEOUT_MS = 10000
const RAF_STALL_MS = 250
const HEARTBEAT_INTERVAL_MS = 10000
const HEARTBEAT_TIMEOUT_MS = 5000
const CHROME_REMOTE_DEBUG_URL = 'chrome://inspect/#remote-debugging'
// A pick-mode press that moves at least this far (CSS px) is a marquee drag, not a click.
const MARQUEE_MIN_CLIENT_PX = 6
// The panel's own dropdown for a native <select> (its native popup is browser UI: invisible in a
// headless screencast and a window-raising menu in the user's own Chrome).
const SELECT_MENU_WIDTH = 240
const SELECT_MENU_MAX_HEIGHT = 240
// The panel's own right-click menu (a native context menu is browser UI: invisible headless and a
// window-raising menu in the user's own Chrome — and forwarding the right press + moves into the
// page makes Blink drag-select text). Clamped inside the view on open, so the size is declared once.
const CTX_MENU_WIDTH = 190
const CTX_MENU_HEIGHT = 230

const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, WIDE_PANEL_MIN_WIDTH)
const panelRoom = () => widePanelRoom()

type BrowserMode = 'managed' | 'attach'
type ConnPhase = 'connecting' | 'open' | 'reconnecting'
export type BrowserWaitingItem = {
  scope: string
  sessionId?: string
  sessionTitle?: string
  kind: string
  prompt: string
}
type BrowserState = Omit<GeneratedBrowserState, 'mode' | 'muted'> & {
  mode?: BrowserMode
  muted?: boolean
}
type ActionCue = {
  kind: string
  x: number
  y: number
  toX?: number
  toY?: number
  pageW?: number
  pageH?: number
  label?: string
  seq: number
}
type RenderedCue = {
  id: number
  cue: ActionCue
  px: number
  py: number
  toPx?: number
  toPy?: number
}
type ElementRect = {
  x: number
  y: number
  width: number
  height: number
}
type ElementPreview = {
  tag: string
  label: string
  rect: ElementRect
  pageW?: number
  pageH?: number
}
// SelectOption mirrors browser.SelectOption: one row of the panel's dropdown for a native <select>.
type SelectOption = {
  index: number
  label: string
  selected?: boolean
  disabled?: boolean
}
type SelectMenuState = {
  // The page point the press landed on: sent back with the pick, so the backend re-locates the
  // same <select> and sets it.
  x: number
  y: number
  // Where the menu draws (overlay pixels inside .browser-view).
  left: number
  top: number
  options: SelectOption[]
}
type PickedElement = {
  ref?: string
  source: string
  summary: string
  tag?: string
  label?: string
  // Top-level CSS viewport pixels, same shape as ElementPreview's rect (used to mark the
  // element on the overlay once it is picked).
  rect?: ElementRect
  imageBase64?: string
  imageMediaType?: string
}
type PickedElementImage = {
  mediaType: string
  base64: string
}
type RenderedHoverBox = {
  left: number
  top: number
  width: number
  height: number
  label: string
  labelBelow: boolean
}
type PickState = {
  on: boolean
  picking: boolean
  // The element under the pointer right now (hover preview).
  box: RenderedHoverBox | null
  // Elements already taken in this pick session, marked on the overlay with their order number;
  // the session stays open so the reader can gather several before ending it.
  picked: (RenderedHoverBox & { index: number })[]
}
type MarqueeBox = {
  left: number
  top: number
  width: number
  height: number
}
// A press in pick mode that may become a marquee drag; `moved` flips once the pointer travels far
// enough, and then the release sends the rectangle instead of a single pick at the press point.
type PickDrag = {
  startPageX: number
  startPageY: number
  startClientX: number
  startClientY: number
  moved: boolean
  detach: () => void
}
type ImportDrawerState = {
  open: boolean
  loading: boolean
  tabs: TabInfo[]
}
type ServerMessage = {
  type?: string
  state?: BrowserState
  cue?: ActionCue
  preview?: ElementPreview | null
  element?: PickedElement
  elements?: PickedElement[]
  x?: number
  y?: number
  options?: SelectOption[]
  starting?: boolean
  loading?: boolean
  message?: string
  code?: string
  text?: string
  tabs?: TabInfo[]
}

const INITIAL_BROWSER_STATE: BrowserState = {
  running: false,
  mode: 'managed',
  muted: true,
  url: '',
  title: '',
  active: '',
  tabs: [],
}
const IDLE_PICK: PickState = { on: false, picking: false, box: null, picked: [] }
const CLOSED_IMPORT: ImportDrawerState = { open: false, loading: false, tabs: [] }

function dialogTypeLabel(typ: string): string {
  if (typ === 'prompt') return '网页输入'
  if (typ === 'beforeunload') return '离开确认'
  return '网页确认'
}

const SPECIAL_KEYS = new Set([
  'Enter', 'Tab', 'Escape', 'Backspace', 'Delete',
  'ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight',
  'Home', 'End', 'PageUp', 'PageDown',
])

function buttonName(button: number): string {
  if (button === 1) return 'middle'
  if (button === 2) return 'right'
  return 'left'
}

function collectModifiers(e: { altKey: boolean; ctrlKey: boolean; metaKey: boolean; shiftKey: boolean }): string[] {
  const mods: string[] = []
  if (e.altKey) mods.push('alt')
  if (e.ctrlKey) mods.push('ctrl')
  if (e.metaKey) mods.push('cmd')
  if (e.shiftKey) mods.push('shift')
  return mods
}

function isHttpURL(u: string): boolean {
  return /^https?:\/\//i.test(u)
}

// Compute the letterboxed drawing rect for object-fit: contain inside a canvas box.
function containRect(boxW: number, boxH: number, srcW: number, srcH: number) {
  const scale = Math.min(boxW / srcW, boxH / srcH)
  const drawW = srcW * scale
  const drawH = srcH * scale
  return { drawW, drawH, offX: (boxW - drawW) / 2, offY: (boxH - drawH) / 2 }
}

function useLatest<T>(value: T) {
  const ref = useRef(value)
  ref.current = value
  return ref
}

// Manages JPEG frame decoding, canvas painting, ack-once accounting, and rAF
// stall recovery (WKWebView can drop queued rAF callbacks across sleep/spaces).
function useFramePainter(
  canvasRef: React.RefObject<HTMLCanvasElement | null>,
  mountedRef: React.RefObject<boolean>,
  send: (msg: Record<string, unknown>) => void,
) {
  const pendingFrame = useRef<ArrayBuffer | null>(null)
  const frameSeqRef = useRef(0)
  const rafRef = useRef(0)
  const rafArmedAtRef = useRef(0)

  const cancelRaf = useCallback(() => {
    if (rafRef.current) {
      cancelAnimationFrame(rafRef.current)
      rafRef.current = 0
      rafArmedAtRef.current = 0
    }
  }, [])

  const clearCanvas = useCallback(() => {
    pendingFrame.current = null
    frameSeqRef.current++
    const cv = canvasRef.current
    if (!cv) return
    const ctx = cv.getContext('2d')
    if (ctx) ctx.clearRect(0, 0, cv.width, cv.height)
  }, [canvasRef])

  const paint = useCallback(() => {
    rafRef.current = 0
    rafArmedAtRef.current = 0
    const buf = pendingFrame.current
    pendingFrame.current = null
    if (!buf) return
    const cv = canvasRef.current
    if (!cv) {
      send({ type: 'ack' })
      return
    }
    const seq = ++frameSeqRef.current
    createImageBitmap(new Blob([buf], { type: 'image/jpeg' }))
      .then((bmp) => {
        if (!mountedRef.current || seq !== frameSeqRef.current) {
          bmp.close()
          return
        }
        const target = canvasRef.current
        if (!target) {
          bmp.close()
          return
        }
        if (target.width !== bmp.width) target.width = bmp.width
        if (target.height !== bmp.height) target.height = bmp.height
        const ctx = target.getContext('2d')
        if (ctx) ctx.drawImage(bmp, 0, 0)
        bmp.close()
      })
      .catch(() => { /* a broken frame is skipped; the next one repaints */ })
      .finally(() => { send({ type: 'ack' }) })
  }, [canvasRef, mountedRef, send])

  const enqueueFrame = useCallback((buf: ArrayBuffer) => {
    // If an unpainted frame is being superseded, ack it so the server's
    // in-flight credit stays balanced.
    if (pendingFrame.current) send({ type: 'ack' })
    pendingFrame.current = buf
    if (rafRef.current) {
      if (rafArmedAtRef.current > 0 && Date.now() - rafArmedAtRef.current > RAF_STALL_MS) {
        cancelRaf()
        paint()
      }
    } else {
      rafArmedAtRef.current = Date.now()
      rafRef.current = requestAnimationFrame(paint)
    }
  }, [cancelRaf, paint, send])

  const flushPending = useCallback(() => {
    if (!pendingFrame.current) return
    cancelRaf()
    paint()
  }, [cancelRaf, paint])

  useEffect(() => () => cancelRaf(), [cancelRaf])

  return { clearCanvas, enqueueFrame, flushPending }
}

// Single-socket loopback WebSocket with heartbeat ping/pong and auto-reconnect.
// Handlers are read through a ref so changing UI callbacks never forces a reconnect.
function useBrowserSocket(
  wsRef: React.MutableRefObject<WebSocket | null>,
  sessionIdRef: React.RefObject<string>,
  handlers: {
    onOpen: () => void
    onDisconnect: () => void
    onReconnectScheduled: () => void
    onMessage: (msg: ServerMessage) => void
    onFrame: (buf: ArrayBuffer) => void
  },
) {
  const handlersRef = useLatest(handlers)

  useEffect(() => {
    let closed = false
    let connectSeq = 0
    let retry: ReturnType<typeof setTimeout> | undefined
    let heartbeat: ReturnType<typeof setInterval> | undefined
    let pongTimeout: ReturnType<typeof setTimeout> | undefined

    const clearHeartbeat = () => {
      if (heartbeat) { clearInterval(heartbeat); heartbeat = undefined }
      if (pongTimeout) { clearTimeout(pongTimeout); pongTimeout = undefined }
    }

    const noteActivity = () => {
      if (pongTimeout) { clearTimeout(pongTimeout); pongTimeout = undefined }
    }

    const closeSocket = (sock: WebSocket | null) => {
      if (!sock) return
      sock.onopen = null
      sock.onclose = null
      sock.onmessage = null
      sock.onerror = null
      try { sock.close() } catch { /* ignore */ }
    }

    const scheduleReconnect = () => {
      if (closed || retry) return
      handlersRef.current.onReconnectScheduled()
      retry = setTimeout(() => {
        retry = undefined
        connect()
      }, 1000)
    }

    const dropSocket = (ws: WebSocket) => {
      clearHeartbeat()
      if (wsRef.current === ws) {
        closeSocket(ws)
        wsRef.current = null
      }
      handlersRef.current.onDisconnect()
      scheduleReconnect()
    }

    const connect = () => {
      if (closed) return
      const seq = ++connectSeq
      AgentService.BrowserStreamURL()
        .then((url) => {
          if (closed || seq !== connectSeq) return
          // Guarantee at most one live socket per panel instance.
          if (wsRef.current) {
            closeSocket(wsRef.current)
            wsRef.current = null
          }
          clearHeartbeat()
          const scopedURL = sessionIdRef.current
            ? `${url}&scope=${encodeURIComponent(sessionIdRef.current)}`
            : url
          const ws = new WebSocket(scopedURL)
          ws.binaryType = 'arraybuffer'
          wsRef.current = ws
          ws.onopen = () => {
            if (closed || wsRef.current !== ws) {
              closeSocket(ws)
              return
            }
            handlersRef.current.onOpen()
            // Periodic ping catches a silently dead/half-open loopback socket
            // before WebKit fires onclose.
            heartbeat = setInterval(() => {
              if (ws.readyState !== WebSocket.OPEN) return
              try { ws.send(JSON.stringify({ type: 'ping' })) } catch { return }
              noteActivity()
              pongTimeout = setTimeout(() => {
                pongTimeout = undefined
                if (wsRef.current === ws) dropSocket(ws)
              }, HEARTBEAT_TIMEOUT_MS)
            }, HEARTBEAT_INTERVAL_MS)
          }
          ws.onclose = () => {
            if (wsRef.current === ws) dropSocket(ws)
          }
          ws.onmessage = (ev) => {
            noteActivity()
            if (typeof ev.data === 'string') {
              try {
                handlersRef.current.onMessage(JSON.parse(ev.data) as ServerMessage)
              } catch { /* ignore malformed message */ }
              return
            }
            handlersRef.current.onFrame(ev.data as ArrayBuffer)
          }
        })
        .catch(() => {
          scheduleReconnect()
        })
    }
    connect()

    return () => {
      closed = true
      connectSeq++
      clearHeartbeat()
      if (retry) clearTimeout(retry)
      closeSocket(wsRef.current)
      wsRef.current = null
    }
  }, [handlersRef, sessionIdRef, wsRef])
}

function BrowserBanner({
  className,
  role = 'status',
  ariaLabel,
  tag,
  text,
  extra,
  actions,
}: {
  className?: string
  role?: 'status' | 'alertdialog'
  ariaLabel?: string
  tag: string
  text: string
  extra?: ReactNode
  actions?: ReactNode
}) {
  return (
    <div className={`browser-banner${className ? ` ${className}` : ''}`} role={role} aria-label={ariaLabel}>
      <div className="browser-banner-body">
        <span className="browser-banner-tag">{tag}</span>
        <span className="browser-banner-text">{text}</span>
      </div>
      {extra}
      {actions ? <div className="browser-banner-actions">{actions}</div> : null}
    </div>
  )
}

function BrowserImportDrawer({
  drawer,
  onRefresh,
  onClose,
  onClaim,
}: {
  drawer: ImportDrawerState
  onRefresh: () => void
  onClose: () => void
  onClaim: (tabId: string) => void
}) {
  return (
    <div className="browser-import-drawer" role="region" aria-label="导入本机 Chrome 标签页">
      <div className="browser-import-header">
        <span>选择日常 Chrome 里已打开的标签页加入当前对话</span>
        <div className="browser-import-header-actions">
          <button type="button" className="terminal-icon-btn" title="刷新列表" aria-label="刷新列表" onClick={onRefresh}>
            <Icon as={RotateCw} size={ICON_XS} className={drawer.loading ? 'browser-spin' : undefined} />
          </button>
          <button type="button" className="terminal-icon-btn" title="关闭" aria-label="关闭" onClick={onClose}>
            <Icon as={X} size={ICON_XS} />
          </button>
        </div>
      </div>
      {drawer.loading ? (
        <div className="browser-import-empty">正在读取本机 Chrome 标签页…</div>
      ) : drawer.tabs.length === 0 ? (
        <div className="browser-import-empty">没有可导入的网页标签（或已全部加入对话）</div>
      ) : (
        <div className="browser-import-list">
          {drawer.tabs.map((t) => (
            <button key={t.id} type="button" className="browser-import-item"
              title={t.url} onClick={() => onClaim(t.id)}>
              <span className="browser-import-title">{t.title || t.url}</span>
              <span className="browser-import-url">{t.url}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

function BrowserTabStrip({
  tabs,
  onSelect,
  onCloseTab,
}: {
  tabs: TabInfo[]
  onSelect: (id: string) => void
  onCloseTab: (id: string) => void
}) {
  return (
    <div className="terminal-tabstrip browser-tabstrip" role="tablist" aria-label="浏览器标签">
      {tabs.map((tab) => (
        <div key={tab.id} className={`terminal-tab-wrap ${tab.active ? 'is-active' : ''}`}>
          <button role="tab" aria-selected={tab.active} className="terminal-tab"
            onClick={() => onSelect(tab.id)}
            onMouseDown={(e) => {
              if (e.button === 1) {
                e.preventDefault()
                onCloseTab(tab.id)
              }
            }}
            title={tab.title || tab.url}>
            <span className="terminal-tab-name">{tab.title || tab.url || '未命名'}</span>
          </button>
          <button className="terminal-tab-close"
            title={tab.claimed ? '从当前对话移出（保留原网页）' : '关闭标签'}
            aria-label={tab.claimed ? '从当前对话移出' : '关闭标签'}
            onClick={() => onCloseTab(tab.id)}>
            <Icon as={X} size={ICON_XS} />
          </button>
        </div>
      ))}
    </div>
  )
}

function BrowserPlaceholder({
  conn,
  starting,
  running,
  tabCount,
  isAttach,
  attachNotReady,
  errorMsg,
  copiedInspectUrl,
  onCopyInspectUrl,
  onRestart,
  onSwitchManaged,
  onOpenImport,
}: {
  conn: ConnPhase
  starting: boolean
  running: boolean
  tabCount: number
  isAttach: boolean
  attachNotReady: boolean
  errorMsg: string
  copiedInspectUrl: boolean
  onCopyInspectUrl: () => void
  onRestart: () => void
  onSwitchManaged: () => void
  onOpenImport: () => void
}) {
  if (conn !== 'open') {
    return (
      <div className="browser-placeholder">
        {conn === 'reconnecting' ? '连接已断开，正在重连…' : '正在连接浏览器…'}
      </div>
    )
  }
  if (starting) {
    return (
      <div className="browser-placeholder">
        <div>{isAttach ? '正在连接本机 Chrome…' : '正在启动内置浏览器…'}</div>
        {isAttach ? (
          <>
            <div className="browser-placeholder-hint">如果 Chrome 弹出了「允许远程调试」，请点「允许」</div>
            <button className="btn ghost" onClick={onSwitchManaged}>切回独立浏览器</button>
          </>
        ) : null}
      </div>
    )
  }
  if (!running) {
    if (isAttach) {
      return (
        <div className="browser-placeholder browser-attach-guide">
          <div className="browser-attach-title">未连接到本机 Chrome</div>
          <ol className="browser-attach-steps">
            <li>在你日常 Chrome 地址栏打开 <code>{CHROME_REMOTE_DEBUG_URL}</code>，勾选「允许远程调试」</li>
            <li>点击下方「重新连接」，Chrome 弹出确认框时点「允许」</li>
          </ol>
          {errorMsg && !attachNotReady ? (
            <div className="browser-placeholder-err">{errorMsg}</div>
          ) : null}
          <div className="browser-attach-actions">
            <button className="btn ghost" onClick={onCopyInspectUrl}>
              {copiedInspectUrl ? '已复制地址' : '复制设置页地址'}
            </button>
            <button className="btn" onClick={onRestart}>重新连接</button>
            <button className="btn ghost" onClick={onSwitchManaged}>切回独立浏览器</button>
          </div>
        </div>
      )
    }
    return (
      <div className="browser-placeholder">
        {errorMsg ? (
          <div className="browser-placeholder-err">{errorMsg}</div>
        ) : (
          <div>内置浏览器已停止</div>
        )}
        <button className="btn ghost" onClick={onRestart}>重新启动</button>
      </div>
    )
  }
  if (tabCount === 0) {
    return (
      <div className="browser-placeholder">
        <div>{isAttach ? '已连接本机 Chrome，当前对话还没有标签页' : '当前对话还没有打开网页'}</div>
        <div className="browser-placeholder-hint">
          {isAttach ? '在上方输入网址、等 AI 打开，或直接导入你已打开的标签页' : '在上方输入网址，或等 AI 打开页面'}
        </div>
        {isAttach ? (
          <button className="btn ghost" onClick={onOpenImport}>导入日常 Chrome 标签页</button>
        ) : null}
      </div>
    )
  }
  return null
}

function BrowserDownloadsBar({
  downloads,
  onDismiss,
}: {
  downloads: DownloadInfo[]
  onDismiss: (id: string) => void
}) {
  return (
    <div className="browser-downloads" aria-label="下载列表">
      {downloads.slice(0, 4).map((dl) => {
        const done = dl.state === 'completed'
        const canceled = dl.state === 'canceled'
        const pct = dl.totalBytes > 0 ? Math.min(100, Math.round((dl.receivedBytes / dl.totalBytes) * 100)) : null
        const statusText = done
          ? (dl.totalBytes > 0 ? fmtBytes(dl.totalBytes) : '已完成')
          : canceled
            ? '已取消'
            : pct !== null ? `${pct}%` : fmtBytes(dl.receivedBytes)
        return (
          <div key={dl.id} className={`browser-dl-item${done ? ' is-done' : ''}${canceled ? ' is-canceled' : ''}`}>
            <Icon as={Download} size={ICON_XS} />
            <button
              className="browser-dl-name"
              disabled={!done || !dl.path}
              title={dl.path || dl.filename}
              onClick={() => { if (dl.path) AgentService.OpenPath(dl.path).catch(() => {}) }}
            >
              {dl.filename}
            </button>
            <span className="browser-dl-meta">{statusText}</span>
            {done && dl.path ? (
              <button
                className="terminal-icon-btn"
                title="在文件夹中显示"
                aria-label="在文件夹中显示"
                onClick={() => AgentService.RevealPath(dl.path!).catch(() => {})}
              >
                <Icon as={FolderOpen} size={ICON_XS} />
              </button>
            ) : null}
            <button
              className="terminal-icon-btn"
              title="隐藏此条"
              aria-label="隐藏此条"
              onClick={() => onDismiss(dl.id)}
            >
              <Icon as={X} size={ICON_XS} />
            </button>
          </div>
        )
      })}
    </div>
  )
}

export function BrowserPanel({
  sessionId,
  otherWaiting,
  width,
  onResizeCommit,
  onSelectSession,
  onPickElement,
  onClose,
}: {
  sessionId: string
  otherWaiting?: BrowserWaitingItem | null
  /** The shared wide-panel width (App persists it; the browser and the terminal keep the same one). */
  width: number
  onResizeCommit: (px: number) => void
  onSelectSession?: (sessionId: string) => void
  onPickElement?: (source: string, text: string, image?: PickedElementImage) => void
  onClose: () => void
}) {
  const [state, setState] = useState<BrowserState>(INITIAL_BROWSER_STATE)
  const [conn, setConn] = useState<ConnPhase>('connecting')
  const [starting, setStarting] = useState(false)
  const [loading, setLoading] = useState(false)
  const [errorMsg, setErrorMsg] = useState('')
  const [attachNotReady, setAttachNotReady] = useState(false)
  const [copiedInspectUrl, setCopiedInspectUrl] = useState(false)
  const [importDrawer, setImportDrawer] = useState<ImportDrawerState>(CLOSED_IMPORT)
  const [address, setAddress] = useState('')
  const [cues, setCues] = useState<RenderedCue[]>([])
  const [pick, setPick] = useState<PickState>(IDLE_PICK)
  const [marquee, setMarquee] = useState<MarqueeBox | null>(null)
  const [selectMenu, setSelectMenu] = useState<SelectMenuState | null>(null)
  const [ctxMenu, setCtxMenu] = useState<{ left: number; top: number } | null>(null)
  const pickDragRef = useRef<PickDrag | null>(null)
  const [room, setRoom] = useState(panelRoom)
  const [dragging, setDragging] = useState(false)
  const shownWidth = clampPanelWidth(width, room)

  const panelRef = useRef<HTMLElement | null>(null)
  const draggingRef = useRef(false)
  const dragPxRef = useRef<number | null>(null)
  const detachDragRef = useRef<(() => void) | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const viewRef = useRef<HTMLDivElement | null>(null)
  const imeRef = useRef<HTMLTextAreaElement | null>(null)
  const addressRef = useRef<HTMLInputElement | null>(null)
  const dialogInputRef = useRef<HTMLInputElement | null>(null)
  const viewportRef = useRef({ w: 0, h: 0, dpr: 0, dirty: false })
  const resizeTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const pendingMove = useRef<{ x: number; y: number; buttons: number } | null>(null)
  const moveRaf = useRef(0)
  const pendingWheel = useRef<{ x: number; y: number; deltaX: number; deltaY: number } | null>(null)
  const wheelRaf = useRef(0)
  const pressedRef = useRef(false)
  // The button that started the press in flight, and where the pointer was — used when the
  // mouseup has to be synthesised (the release happened where we could not see it; see
  // releasePointer).
  const pressedButtonRef = useRef('left')
  const lastPointRef = useRef({ clientX: 0, clientY: 0 })
  const addressFocused = useRef(false)
  const mountedRef = useRef(true)
  const hoverInsideRef = useRef(false)
  const hoverThrottleRef = useRef(0)
  const pendingHoverRef = useRef<{ x: number; y: number } | null>(null)
  const hoverTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const pickTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  const stateRef = useLatest(state)
  const sessionIdRef = useLatest(sessionId)
  const onPickElementRef = useLatest(onPickElement)
  const pickRef = useLatest(pick)
  const selectMenuRef = useLatest(selectMenu)
  const ctxMenuRef = useLatest(ctxMenu)
  const importDrawerRef = useLatest(importDrawer)

  useLayoutEffect(() => {
    if (dragPxRef.current !== null && panelRef.current) {
      panelRef.current.style.width = `${dragPxRef.current}px`
    }
  })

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

  useEffect(() => () => detachDragRef.current?.(), [])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (moveRaf.current) cancelAnimationFrame(moveRaf.current)
      if (wheelRaf.current) cancelAnimationFrame(wheelRaf.current)
      if (resizeTimerRef.current) clearTimeout(resizeTimerRef.current)
      if (hoverTimerRef.current) clearTimeout(hoverTimerRef.current)
      if (pickTimerRef.current) clearTimeout(pickTimerRef.current)
      pickDragRef.current?.detach()
    }
  }, [])

  const send = useCallback((msg: Record<string, unknown>) => {
    const ws = wsRef.current
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg))
  }, [])

  const { clearCanvas, enqueueFrame, flushPending } = useFramePainter(canvasRef, mountedRef, send)

  const clearPickTimer = useCallback(() => {
    if (pickTimerRef.current) {
      clearTimeout(pickTimerRef.current)
      pickTimerRef.current = undefined
    }
  }, [])

  const exitPickMode = useCallback(() => {
    pickDragRef.current?.detach()
    setMarquee(null)
    hoverInsideRef.current = false
    pendingHoverRef.current = null
    if (hoverTimerRef.current) {
      clearTimeout(hoverTimerRef.current)
      hoverTimerRef.current = undefined
    }
    clearPickTimer()
    pickRef.current = IDLE_PICK
    setPick(IDLE_PICK)
  }, [clearPickTimer, pickRef])

  // Follow the active conversation without reconnecting the websocket: each
  // conversation owns its own tabs, so switching conversations switches the
  // panel's tab strip and live screencast to that conversation's active tab.
  const prevSessionRef = useRef(sessionId)
  useEffect(() => {
    if (prevSessionRef.current === sessionId) return
    prevSessionRef.current = sessionId
    exitPickMode()
    setSelectMenu(null)
    setCtxMenu(null)
    clearCanvas()
    setCues([])
    setErrorMsg('')
    setLoading(false)
    if (!addressFocused.current) setAddress('')
    send({ type: 'scope', scope: sessionId })
  }, [clearCanvas, exitPickMode, send, sessionId])

  const flushViewport = useCallback(() => {
    const vp = viewportRef.current
    if (!vp.dirty || vp.w <= 0 || vp.h <= 0) return
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) return
    vp.dirty = false
    ws.send(JSON.stringify({ type: 'resize', width: vp.w, height: vp.h, dpr: vp.dpr || 1 }))
  }, [])

  const onDragStart = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    const panel = panelRef.current
    if (!panel) return
    detachDragRef.current?.()
    const startX = e.clientX
    const startW = panel.getBoundingClientRect().width
    const maxW = panelRoom()
    let latest = clampPanelWidth(startW, maxW)
    draggingRef.current = true
    dragPxRef.current = latest
    setRoom(maxW)
    setDragging(true)
    document.body.classList.add('is-resizing')
    const onMove = (ev: PointerEvent) => {
      latest = clampPanelWidth(startW + (startX - ev.clientX), maxW)
      dragPxRef.current = latest
      panel.style.width = `${latest}px`
    }
    const detach = () => {
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', onUp)
      window.removeEventListener('pointercancel', onUp)
      document.body.classList.remove('is-resizing')
      draggingRef.current = false
      dragPxRef.current = null
      detachDragRef.current = null
    }
    const onUp = () => {
      detach()
      setDragging(false)
      onResizeCommit(Math.round(latest))
      // Send one resize to Chrome now that the drag has settled.
      requestAnimationFrame(() => flushViewport())
    }
    detachDragRef.current = detach
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', onUp)
    window.addEventListener('pointercancel', onUp)
  }, [flushViewport, onResizeCommit])

  const onResizerKey = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    e.preventDefault()
    onResizeCommit(stepWidePanelWidth(width, e.key === 'ArrowLeft' ? 1 : -1))
  }, [width, onResizeCommit])

  const coords = useCallback((e: { clientX: number; clientY: number }) => {
    const cv = canvasRef.current
    if (!cv) return { x: 0, y: 0 }
    const rect = cv.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return { x: 0, y: 0 }
    const st = stateRef.current
    if (st.mode === 'attach' && cv.width > 0 && cv.height > 0) {
      const { drawW, drawH, offX, offY } = containRect(rect.width, rect.height, cv.width, cv.height)
      const nx = Math.max(0, Math.min(1, (e.clientX - rect.left - offX) / drawW))
      const ny = Math.max(0, Math.min(1, (e.clientY - rect.top - offY) / drawH))
      return { x: nx * (st.pageWidth || cv.width), y: ny * (st.pageHeight || cv.height) }
    }
    const vp = viewportRef.current
    const sx = vp.w > 0 ? vp.w / rect.width : 1
    const sy = vp.h > 0 ? vp.h / rect.height : 1
    return { x: (e.clientX - rect.left) * sx, y: (e.clientY - rect.top) * sy }
  }, [stateRef])

  // Inverse of coords(): maps CSS page coordinates from an AI ActionCue into
  // pixel offsets inside .browser-view so overlays land exactly on the target.
  const pageToOverlay = useCallback((x: number, y: number, pageW?: number, pageH?: number) => {
    const cv = canvasRef.current
    const view = viewRef.current
    if (!cv || !view) return null
    const rect = cv.getBoundingClientRect()
    const vrect = view.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return null
    const baseLeft = rect.left - vrect.left
    const baseTop = rect.top - vrect.top
    const st = stateRef.current
    if (st.mode === 'attach' && cv.width > 0 && cv.height > 0) {
      const { drawW, drawH, offX, offY } = containRect(rect.width, rect.height, cv.width, cv.height)
      const pw = pageW || st.pageWidth || cv.width
      const ph = pageH || st.pageHeight || cv.height
      if (pw <= 0 || ph <= 0) return null
      return { px: baseLeft + offX + (x / pw) * drawW, py: baseTop + offY + (y / ph) * drawH }
    }
    const pw = pageW || viewportRef.current.w || rect.width
    const ph = pageH || viewportRef.current.h || rect.height
    if (pw <= 0 || ph <= 0) return null
    return { px: baseLeft + (x / pw) * rect.width, py: baseTop + (y / ph) * rect.height }
  }, [stateRef])

  const rectToOverlay = useCallback((rect: ElementRect, pageW?: number, pageH?: number) => {
    const start = pageToOverlay(rect.x, rect.y, pageW, pageH)
    const end = pageToOverlay(rect.x + rect.width, rect.y + rect.height, pageW, pageH)
    if (!start || !end) return null
    const left = Math.min(start.px, end.px)
    const top = Math.min(start.py, end.py)
    return {
      left,
      top,
      width: Math.max(2, Math.abs(end.px - start.px)),
      height: Math.max(2, Math.abs(end.py - start.py)),
      labelBelow: top < 24,
    }
  }, [pageToOverlay])

  const pushCue = useCallback((cue: ActionCue) => {
    const start = pageToOverlay(cue.x, cue.y, cue.pageW, cue.pageH)
    if (!start) return
    let toPx: number | undefined
    let toPy: number | undefined
    if (cue.kind === 'drag' && typeof cue.toX === 'number' && typeof cue.toY === 'number') {
      const end = pageToOverlay(cue.toX, cue.toY, cue.pageW, cue.pageH)
      if (end) {
        toPx = end.px
        toPy = end.py
      }
    }
    const id = cue.seq || Date.now()
    const item: RenderedCue = { id, cue, px: start.px, py: start.py, toPx, toPy }
    setCues((prev) => [...prev.slice(-3), item])
    const ttl = cue.kind === 'drag' ? 1400 : 1000
    setTimeout(() => {
      if (!mountedRef.current) return
      setCues((prev) => prev.filter((c) => c.id !== id))
    }, ttl)
  }, [pageToOverlay])

  const handleServerMessage = useCallback((msg: ServerMessage) => {
    switch (msg.type) {
      case 'state': {
        if (!msg.state) return
        const st = msg.state
        const nextTabs = st.tabs || []
        setState({ ...st, tabs: nextTabs })
        if (st.running) {
          setStarting(false)
          setAttachNotReady(false)
        }
        if (!st.running || nextTabs.length === 0) exitPickMode()
        if (nextTabs.length === 0) clearCanvas()
        if (!addressFocused.current) setAddress(st.url || '')
        return
      }
      case 'cue':
        if (msg.cue) pushCue(msg.cue)
        return
      case 'inspect_hover': {
        if (pickDragRef.current || !pickRef.current.on || !hoverInsideRef.current) return
        const pv = msg.preview
        if (!pv || !pv.rect || pv.rect.width <= 0 || pv.rect.height <= 0) {
          setPick((prev) => (prev.box ? { ...prev, box: null } : prev))
          return
        }
        const box = rectToOverlay(pv.rect, pv.pageW, pv.pageH)
        setPick((prev) => (prev.on ? { ...prev, box: box ? { ...box, label: pv.label || pv.tag } : null } : prev))
        return
      }
      case 'inspect_pick': {
        const el = msg.element
        if (!el) return
        // Picking stays ON after an element is taken: a reader can gather several elements
        // (numbered marks on the overlay) and end with Esc / right-click / 完成. Each one still
        // lands in the composer right away (a quote + its screenshot) — multi is N of those,
        // not a second payload. The backend keeps every pick as its own pN ref (up to 32/page).
        const box = el.rect ? rectToOverlay(el.rect) : null
        setPick((prev) => {
          if (!prev.on) return prev
          const picked = box
            ? [...prev.picked, { ...box, label: el.label || el.tag || '', index: prev.picked.length + 1 }]
            : prev.picked
          return { ...prev, picking: false, box: null, picked }
        })
        pickRef.current = { ...pickRef.current, picking: false, box: null }
        if (el.summary && onPickElementRef.current) {
          const img = el.imageBase64
            ? { mediaType: el.imageMediaType || 'image/jpeg', base64: el.imageBase64 }
            : undefined
          onPickElementRef.current(el.source || '网页元素', el.summary, img)
        }
        return
      }
      case 'inspect_marquee': {
        const els = Array.isArray(msg.elements) ? msg.elements : []
        pickRef.current = { ...pickRef.current, picking: false }
        setPick((prev) => {
          if (!prev.on) return prev
          let picked = prev.picked
          for (const el of els) {
            const box = el.rect ? rectToOverlay(el.rect) : null
            if (box) picked = [...picked, { ...box, label: el.label || el.tag || '', index: picked.length + 1 }]
          }
          return { ...prev, picking: false, box: null, picked }
        })
        if (els.length === 0) {
          setErrorMsg('框里没有完整的元素；拖框要把元素整个框住')
          return
        }
        for (const el of els) {
          if (!el.summary || !onPickElementRef.current) continue
          const img = el.imageBase64
            ? { mediaType: el.imageMediaType || 'image/jpeg', base64: el.imageBase64 }
            : undefined
          onPickElementRef.current(el.source || '网页元素', el.summary, img)
        }
        return
      }
      case 'select_open': {
        const options = Array.isArray(msg.options) ? msg.options : []
        // The backend swallowed the press (no mousePressed reached the page), so drop the
        // frontend's pressed state: the coming release must not send a phantom mouseup.
        pressedRef.current = false
        if (moveRaf.current) {
          cancelAnimationFrame(moveRaf.current)
          moveRaf.current = 0
        }
        pendingMove.current = null
        if (options.length === 0) return
        const at = pageToOverlay(typeof msg.x === 'number' ? msg.x : 0, typeof msg.y === 'number' ? msg.y : 0)
        if (!at) return
        const vr = viewRef.current?.getBoundingClientRect()
        const viewW = vr?.width ?? SELECT_MENU_WIDTH + 8
        const viewH = vr?.height ?? SELECT_MENU_MAX_HEIGHT + 8
        setSelectMenu({
          x: typeof msg.x === 'number' ? msg.x : 0,
          y: typeof msg.y === 'number' ? msg.y : 0,
          left: Math.max(4, Math.min(at.px, viewW - SELECT_MENU_WIDTH - 4)),
          top: Math.max(4, Math.min(at.py + 2, viewH - SELECT_MENU_MAX_HEIGHT - 4)),
          options,
        })
        return
      }
      case 'status':
        setStarting(!!msg.starting)
        if (msg.starting) {
          setErrorMsg('')
          setAttachNotReady(false)
        }
        return
      case 'loading':
        setLoading(!!msg.loading)
        if (msg.loading) setErrorMsg('')
        return
      case 'error':
        if (!msg.message) return
        if (pickRef.current.picking) {
          clearPickTimer()
          pickRef.current = { ...pickRef.current, picking: false }
          setPick((prev) => (prev.picking ? { ...prev, picking: false } : prev))
        }
        // Always clear external_tabs loading on error so the drawer never spins forever.
        setImportDrawer((prev) => (prev.loading ? { ...prev, loading: false } : prev))
        setErrorMsg(msg.message)
        if (msg.code === 'attach_not_ready') setAttachNotReady(true)
        return
      case 'external_tabs':
        setImportDrawer((prev) => ({ ...prev, loading: false, tabs: Array.isArray(msg.tabs) ? msg.tabs : [] }))
        return
      case 'clipboard':
        if (msg.text) copyText(msg.text)
        return
    }
  }, [clearCanvas, clearPickTimer, exitPickMode, onPickElementRef, pageToOverlay, pickRef, pushCue, rectToOverlay])

  useBrowserSocket(wsRef, sessionIdRef, {
    onOpen: () => {
      setConn('open')
      setErrorMsg('')
      viewportRef.current.dirty = true
      // Resend the current viewport on (re)connect or Chrome stays at its launch size.
      flushViewport()
    },
    onDisconnect: () => {
      setConn('reconnecting')
      setLoading(false)
      setSelectMenu(null)
      setCtxMenu(null)
      setImportDrawer((prev) => (prev.loading ? { ...prev, loading: false } : prev))
    },
    onReconnectScheduled: () => setConn('reconnecting'),
    onMessage: handleServerMessage,
    onFrame: enqueueFrame,
  })

  // Recover the screencast and flush any buffered frame when the window returns
  // from background/sleep (WKWebView may have paused rAF or Chrome may have gone
  // idle while occluded).
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState !== 'visible') return
      flushPending()
      if (stateRef.current.running) send({ type: 'refresh_stream' })
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [flushPending, send, stateRef])

  // Keep Chrome's viewport in step with the panel size (debounced during resize
  // so dragging the panel does not flood CDP with setDeviceMetricsOverride calls).
  useEffect(() => {
    const view = viewRef.current
    if (!view) return
    const ro = new ResizeObserver(() => {
      const rect = view.getBoundingClientRect()
      const w = Math.max(100, Math.floor(rect.width))
      const h = Math.max(100, Math.floor(rect.height))
      const dpr = window.devicePixelRatio || 1
      const prev = viewportRef.current
      if (prev.w === w && prev.h === h && prev.dpr === dpr) return
      viewportRef.current = { w, h, dpr, dirty: true }
      if (draggingRef.current) return
      if (resizeTimerRef.current) clearTimeout(resizeTimerRef.current)
      resizeTimerRef.current = setTimeout(() => {
        resizeTimerRef.current = undefined
        flushViewport()
      }, RESIZE_DEBOUNCE_MS)
    })
    ro.observe(view)
    return () => ro.disconnect()
  }, [flushViewport])

  // Native wheel listener: React's onWheel is passive, and we need preventDefault
  // so the page scroll does not also scroll the panel or trigger WebKit back/forward swipe.
  useEffect(() => {
    const cv = canvasRef.current
    if (!cv) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      const { x, y } = coords(e)
      const shiftHorizontal = e.shiftKey && e.deltaX === 0 && e.deltaY !== 0
      const deltaX = shiftHorizontal ? e.deltaY : e.deltaX
      const deltaY = shiftHorizontal ? 0 : e.deltaY
      if (pickRef.current.on) setPick((prev) => (prev.box ? { ...prev, box: null } : prev))
      const prev = pendingWheel.current
      if (prev) {
        prev.x = x
        prev.y = y
        prev.deltaX += deltaX
        prev.deltaY += deltaY
      } else {
        pendingWheel.current = { x, y, deltaX, deltaY }
      }
      if (!wheelRaf.current) {
        wheelRaf.current = requestAnimationFrame(() => {
          wheelRaf.current = 0
          const w = pendingWheel.current
          pendingWheel.current = null
          if (w && (w.deltaX !== 0 || w.deltaY !== 0)) {
            send({ type: 'mouse', action: 'wheel', x: w.x, y: w.y, deltaX: w.deltaX, deltaY: w.deltaY })
          }
        })
      }
    }
    cv.addEventListener('wheel', onWheel, { passive: false })
    return () => cv.removeEventListener('wheel', onWheel)
  }, [coords, pickRef, send])

  const focusIme = useCallback(() => {
    imeRef.current?.focus({ preventScroll: true })
  }, [])

  // Esc closes the panel when nothing inside claimed it (mirroring TerminalPanel).
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || imeActive(e)) return
      if (panelRef.current?.closest('[inert]')) return
      e.preventDefault()
      if (selectMenu) {
        setSelectMenu(null)
        return
      }
      if (ctxMenu) {
        setCtxMenu(null)
        return
      }
      if (pickRef.current.on) {
        exitPickMode()
        return
      }
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [ctxMenu, exitPickMode, onClose, pickRef, selectMenu])

  const queueMouseMove = useCallback((clientX: number, clientY: number, buttons: number) => {
    const { x, y } = coords({ clientX, clientY })
    pendingMove.current = { x, y, buttons }
    if (moveRaf.current) return
    moveRaf.current = requestAnimationFrame(() => {
      moveRaf.current = 0
      const m = pendingMove.current
      pendingMove.current = null
      if (m) send({ type: 'mouse', action: 'move', x: m.x, y: m.y, buttons: m.buttons })
    })
  }, [coords, send])

  const queueInspectHover = useCallback((clientX: number, clientY: number) => {
    const { x, y } = coords({ clientX, clientY })
    pendingHoverRef.current = { x, y }
    const elapsed = Date.now() - hoverThrottleRef.current
    const flush = () => {
      hoverTimerRef.current = undefined
      if (!pickRef.current.on || !hoverInsideRef.current) return
      const pt = pendingHoverRef.current
      pendingHoverRef.current = null
      if (!pt) return
      hoverThrottleRef.current = Date.now()
      send({ type: 'inspect_hover', x: pt.x, y: pt.y })
    }
    if (elapsed >= INSPECT_HOVER_THROTTLE_MS) {
      if (hoverTimerRef.current) {
        clearTimeout(hoverTimerRef.current)
        hoverTimerRef.current = undefined
      }
      flush()
    } else if (!hoverTimerRef.current) {
      hoverTimerRef.current = setTimeout(flush, INSPECT_HOVER_THROTTLE_MS - elapsed)
    }
  }, [coords, pickRef, send])

  const onMouseMove = useCallback((e: React.MouseEvent<HTMLCanvasElement>) => {
    if (pickRef.current.on) {
      if (pickDragRef.current) return // a marquee drag owns the pointer; no hover probes under it
      hoverInsideRef.current = true
      queueInspectHover(e.clientX, e.clientY)
      return
    }
    if (pressedRef.current) return // window mousemove tracks active drags even past the canvas edge
    queueMouseMove(e.clientX, e.clientY, e.buttons)
  }, [pickRef, queueInspectHover, queueMouseMove])

  const onMouseLeave = useCallback(() => {
    if (!pickRef.current.on) return
    hoverInsideRef.current = false
    pendingHoverRef.current = null
    if (hoverTimerRef.current) {
      clearTimeout(hoverTimerRef.current)
      hoverTimerRef.current = undefined
    }
    setPick((prev) => (prev.box ? { ...prev, box: null } : prev))
  }, [pickRef])

  const sendPointerButton = useCallback((action: 'down' | 'up', e: { clientX: number; clientY: number; button: number; buttons: number; detail: number }) => {
    const { x, y } = coords(e)
    send({
      type: 'mouse',
      action,
      x,
      y,
      button: buttonName(e.button),
      buttons: e.buttons,
      clickCount: e.detail || 1,
    })
  }, [coords, send])

  const beginPickRequest = useCallback(() => {
    pickRef.current = { ...pickRef.current, picking: true }
    setPick((prev) => ({ ...prev, picking: true }))
    setErrorMsg('')
    clearPickTimer()
    pickTimerRef.current = setTimeout(() => {
      pickTimerRef.current = undefined
      if (!mountedRef.current || !pickRef.current.picking) return
      pickRef.current = { ...pickRef.current, picking: false }
      setPick((prev) => ({ ...prev, picking: false }))
      setErrorMsg('提取元素信息超时，请重试')
    }, INSPECT_PICK_TIMEOUT_MS)
  }, [clearPickTimer, pickRef])

  // openCtxMenu puts the panel's own right-click menu at the pointer, clamped inside the view.
  const openCtxMenu = useCallback((clientX: number, clientY: number) => {
    const vr = viewRef.current?.getBoundingClientRect()
    if (!vr) return
    setCtxMenu({
      left: Math.max(4, Math.min(clientX - vr.left, vr.width - CTX_MENU_WIDTH - 4)),
      top: Math.max(4, Math.min(clientY - vr.top, vr.height - CTX_MENU_HEIGHT - 4)),
    })
  }, [])

  const onMouseDown = useCallback((e: React.MouseEvent<HTMLCanvasElement>) => {
    if (selectMenuRef.current) {
      // The panel's own dropdown is open: a press on the page only dismisses it (like a native
      // menu) and does not also become a click.
      e.preventDefault()
      e.stopPropagation()
      setSelectMenu(null)
      return
    }
    if (pickRef.current.on) {
      e.preventDefault()
      e.stopPropagation()
      if (e.button === 2) {
        exitPickMode()
        return
      }
      if (e.button !== 0 || pickRef.current.picking) return
      // A press starts a possible marquee drag: nothing is sent on mousedown — the release decides.
      // Moved far enough → send the rectangle (框选多个); otherwise it was a click → pick the
      // element under the press point. Sending on mousedown (the old behaviour) meant a drag got
      // mistaken for a click at its very start.
      const start = coords(e)
      const startClientX = e.clientX
      const startClientY = e.clientY
      const move = (ev: MouseEvent) => {
        const drag = pickDragRef.current
        if (!drag) return
        if (!drag.moved) {
          if (Math.max(Math.abs(ev.clientX - drag.startClientX), Math.abs(ev.clientY - drag.startClientY)) < MARQUEE_MIN_CLIENT_PX) return
          drag.moved = true
          hoverInsideRef.current = false
          pendingHoverRef.current = null
          if (hoverTimerRef.current) {
            clearTimeout(hoverTimerRef.current)
            hoverTimerRef.current = undefined
          }
          setPick((prev) => (prev.box ? { ...prev, box: null } : prev))
        }
        const cur = coords(ev)
        const a = pageToOverlay(drag.startPageX, drag.startPageY)
        const b = pageToOverlay(cur.x, cur.y)
        if (!a || !b) return
        setMarquee({
          left: Math.min(a.px, b.px),
          top: Math.min(a.py, b.py),
          width: Math.max(2, Math.abs(b.px - a.px)),
          height: Math.max(2, Math.abs(b.py - a.py)),
        })
      }
      const up = (ev: MouseEvent) => {
        const drag = pickDragRef.current
        detach()
        if (!drag) return
        setMarquee(null)
        if (drag.moved) {
          const cur = coords(ev)
          const x = Math.round(Math.min(drag.startPageX, cur.x))
          const y = Math.round(Math.min(drag.startPageY, cur.y))
          const w = Math.round(Math.abs(cur.x - drag.startPageX))
          const h = Math.round(Math.abs(cur.y - drag.startPageY))
          if (w >= 4 && h >= 4) {
            beginPickRequest()
            send({ type: 'inspect_marquee', x, y, width: w, height: h })
            return
          }
        }
        beginPickRequest()
        send({ type: 'inspect_pick', x: drag.startPageX, y: drag.startPageY })
      }
      const detach = () => {
        window.removeEventListener('mousemove', move)
        window.removeEventListener('mouseup', up)
        pickDragRef.current = null
      }
      pickDragRef.current = { startPageX: start.x, startPageY: start.y, startClientX, startClientY, moved: false, detach }
      window.addEventListener('mousemove', move)
      window.addEventListener('mouseup', up)
      return
    }
    e.preventDefault()
    // Right-click opens the panel's own menu, in BOTH modes — the press is never forwarded to the
    // page. A native context menu is browser UI: invisible in a headless screencast, and a menu
    // drawn in the user's daily Chrome (attach) that raises that window and steals focus. And a
    // forwarded right press followed by any pointer move makes Blink drag-select text — the whole
    // page could end up selected. (Pick mode handled right-click above: it cancels the pick.)
    if (e.button === 2) {
      e.stopPropagation()
      openCtxMenu(e.clientX, e.clientY)
      return
    }
    if (ctxMenuRef.current) {
      // The menu is open: a left press on the page only dismisses it, like any popup.
      e.stopPropagation()
      setCtxMenu(null)
      return
    }
    // Move the hidden IME textarea to the click point so the OS CJK candidate
    // popup appears near the clicked field instead of the top-left corner.
    const view = viewRef.current
    const ime = imeRef.current
    if (view && ime) {
      const vr = view.getBoundingClientRect()
      ime.style.left = `${Math.max(0, Math.min(vr.width - 2, e.clientX - vr.left))}px`
      ime.style.top = `${Math.max(0, Math.min(vr.height - 2, e.clientY - vr.top))}px`
    }
    focusIme()
    pressedRef.current = true
    pressedButtonRef.current = buttonName(e.button)
    lastPointRef.current = { clientX: e.clientX, clientY: e.clientY }
    sendPointerButton('down', e)
  }, [beginPickRequest, coords, ctxMenuRef, exitPickMode, focusIme, openCtxMenu, pageToOverlay, pickRef, selectMenuRef, send, sendPointerButton, stateRef])

  // releasePointer ends the press that started on the canvas: flush the last coalesced move, then
  // send the mouseup for the button that started it. Used by the window's own mouseup AND by the
  // two ways a mouseup goes missing — a move arriving with no button held (the release landed in
  // another window) and a window blur (something else took focus mid-press). Without the release
  // the page keeps the button down, and every later move is a drag: a plain pointer move over
  // Tachi used to send buttons:1 and drag-select the whole page in the panel.
  const releasePointer = useCallback((clientX: number, clientY: number, button?: number, clickCount?: number) => {
    if (!pressedRef.current) return
    pressedRef.current = false
    if (moveRaf.current) {
      cancelAnimationFrame(moveRaf.current)
      moveRaf.current = 0
    }
    const pending = pendingMove.current
    pendingMove.current = null
    if (pending) send({ type: 'mouse', action: 'move', x: pending.x, y: pending.y, buttons: pending.buttons })
    const { x, y } = coords({ clientX, clientY })
    send({
      type: 'mouse',
      action: 'up',
      x,
      y,
      button: button === undefined || button < 0 ? pressedButtonRef.current : buttonName(button),
      buttons: 0,
      clickCount: clickCount || 1,
    })
  }, [coords, send])

  // Track active drags and mouse release on the window, not just the canvas:
  // dragging a scrollbar/slider/selection slightly past the canvas edge must
  // keep updating and still send mouseReleased on pointer up.
  useEffect(() => {
    const onWindowMove = (e: MouseEvent) => {
      if (!pressedRef.current) return
      lastPointRef.current = { clientX: e.clientX, clientY: e.clientY }
      if (e.buttons === 0) {
        // The button was released somewhere we never saw the mouseup: this move IS the release.
        // Never fall back to buttons:1 here — a "held" move with no button down is a drag to
        // the page, and it selects text.
        releasePointer(e.clientX, e.clientY, -1, 1)
        return
      }
      queueMouseMove(e.clientX, e.clientY, e.buttons)
    }
    const onWindowUp = (e: MouseEvent) => {
      if (!pressedRef.current) return
      lastPointRef.current = { clientX: e.clientX, clientY: e.clientY }
      releasePointer(e.clientX, e.clientY, e.button, e.detail)
    }
    const onWindowBlur = () => {
      if (!pressedRef.current) return
      const p = lastPointRef.current
      releasePointer(p.clientX, p.clientY, -1, 1)
    }
    window.addEventListener('mousemove', onWindowMove)
    window.addEventListener('mouseup', onWindowUp)
    window.addEventListener('blur', onWindowBlur)
    return () => {
      window.removeEventListener('mousemove', onWindowMove)
      window.removeEventListener('mouseup', onWindowUp)
      window.removeEventListener('blur', onWindowBlur)
    }
  }, [queueMouseMove, releasePointer])

  const onPanelKeyDown = useCallback((e: React.KeyboardEvent<HTMLElement>) => {
    if (imeActive(e.nativeEvent) || !isMod(e)) return
    const k = e.key.toLowerCase()
    if (k === 'l') {
      e.preventDefault()
      e.stopPropagation()
      addressRef.current?.focus()
      addressRef.current?.select()
    } else if (k === 'r') {
      e.preventDefault()
      e.stopPropagation()
      send({ type: 'reload' })
    }
  }, [send])

  const onKeyDown = useCallback((e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (imeActive(e.nativeEvent)) return
    const modKey = IS_MAC ? 'cmd' : 'ctrl'
    if (isMod(e)) {
      const k = e.key.toLowerCase()
      const modActions: Record<string, Record<string, unknown>> = {
        c: { type: 'copy' },
        x: { type: 'cut' },
        a: { type: 'key', key: 'a', modifiers: [modKey] },
        z: { type: 'key', key: 'z', modifiers: e.shiftKey ? [modKey, 'shift'] : [modKey] },
        y: { type: 'key', key: 'y', modifiers: [modKey] },
        // ⌘[ / ⌘] are deliberately NOT here: that pair belongs to App (resizing the current
        // right-hand panel, the same in every panel). Back/forward stay on the toolbar buttons.
      }
      const action = modActions[k]
      if (action) {
        e.preventDefault()
        e.stopPropagation()
        send(action)
      }
      // Let Cmd/Ctrl+V fall through to native onPaste, and app shortcuts (Cmd+K, Cmd+B, …) bubble.
      return
    }
    if (SPECIAL_KEYS.has(e.key)) {
      e.preventDefault()
      const modifiers = collectModifiers(e)
      send(modifiers.length > 0 ? { type: 'key', key: e.key, modifiers } : { type: 'key', key: e.key })
      return
    }
    if (e.key.length === 1 && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault()
      send({ type: 'text', text: e.key })
    }
  }, [send])

  const onPaste = useCallback((e: React.ClipboardEvent<HTMLTextAreaElement>) => {
    const text = e.clipboardData?.getData('text/plain')
    if (text) {
      e.preventDefault()
      send({ type: 'text', text })
    }
  }, [send])

  const submitAddress = useCallback((e: React.FormEvent) => {
    e.preventDefault()
    const url = address.trim()
    if (!url) return
    setErrorMsg('')
    send({ type: 'nav', url })
    addressRef.current?.blur()
    focusIme()
  }, [address, focusIme, send])

  const onAddressKeyDown = useCallback((e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Escape' && !imeActive(e.nativeEvent)) {
      e.preventDefault()
      setAddress(stateRef.current.url || '')
      addressRef.current?.blur()
    }
  }, [stateRef])

  const canOpenExternal = isHttpURL(state.url)
  const openExternal = useCallback(() => {
    if (!canOpenExternal) return
    AgentService.OpenURL(state.url).catch(() => {})
  }, [canOpenExternal, state.url])

  const restartBrowser = useCallback(() => {
    setErrorMsg('')
    setAttachNotReady(false)
    setStarting(true)
    send({ type: 'reconnect' })
  }, [send])

  const switchMode = useCallback((nextMode: BrowserMode) => {
    const curMode = stateRef.current.mode === 'attach' ? 'attach' : 'managed'
    if (nextMode === curMode && stateRef.current.running) return
    exitPickMode()
    setImportDrawer((prev) => (prev.open ? { ...prev, open: false, loading: false } : prev))
    setErrorMsg('')
    setAttachNotReady(false)
    setCues([])
    clearCanvas()
    setState((prev) => ({ ...prev, mode: nextMode, running: false, tabs: [], url: '', title: '' }))
    setStarting(true)
    send({ type: 'mode', mode: nextMode })
  }, [clearCanvas, exitPickMode, send, stateRef])

  const copyInspectUrl = useCallback(() => {
    copyText(CHROME_REMOTE_DEBUG_URL)
    setCopiedInspectUrl(true)
    setTimeout(() => {
      if (mountedRef.current) setCopiedInspectUrl(false)
    }, 1800)
  }, [])

  const refreshExternalTabs = useCallback(() => {
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) return
    setImportDrawer((prev) => ({ ...prev, loading: true }))
    send({ type: 'external_tabs' })
  }, [send])

  const openImportMenu = useCallback(() => {
    const nextOpen = !importDrawerRef.current.open
    if (!nextOpen) {
      setImportDrawer((prev) => ({ ...prev, open: false, loading: false }))
      return
    }
    const wsOpen = wsRef.current?.readyState === WebSocket.OPEN
    setImportDrawer((prev) => ({ ...prev, open: true, loading: wsOpen }))
    if (wsOpen) send({ type: 'external_tabs' })
  }, [importDrawerRef, send])

  const closeImportMenu = useCallback(() => {
    setImportDrawer((prev) => ({ ...prev, open: false, loading: false }))
  }, [])

  const claimExternalTab = useCallback((tabId: string) => {
    setImportDrawer((prev) => ({ ...prev, open: false, loading: false }))
    send({ type: 'tab', action: 'claim', id: tabId })
  }, [send])

  const dialogKey = state.dialog
    ? `${state.dialog.type}:${state.dialog.message}:${state.dialog.defaultPrompt || ''}`
    : ''

  const submitDialog = useCallback((accept: boolean) => {
    send({
      type: 'dialog',
      action: accept ? 'accept' : 'dismiss',
      ...(accept && state.dialog?.type === 'prompt' ? { text: dialogInputRef.current?.value ?? '' } : {}),
    })
  }, [send, state.dialog?.type])

  const selectTab = useCallback((id: string) => {
    exitPickMode()
    send({ type: 'tab', action: 'select', id })
  }, [exitPickMode, send])

  const closeTab = useCallback((id: string) => {
    send({ type: 'tab', action: 'close', id })
  }, [send])

  const tabs = state.tabs || []
  const downloads = state.downloads || []
  const isAttach = state.mode === 'attach'
  const isMuted = state.muted !== false
  const isTakenOver = !!(state.userTakeover || state.handoff?.active)

  return (
    <aside ref={panelRef} className={`terminal-panel browser-panel${dragging ? ' is-dragging' : ''}`}
      style={{ width: `${shownWidth}px` }} aria-label="内置浏览器" onKeyDown={onPanelKeyDown}
      onMouseDown={(e) => {
        const t = e.target as HTMLElement
        if (!t.closest?.('.browser-select-menu')) setSelectMenu(null)
        if (!t.closest?.('.browser-context-menu')) setCtxMenu(null)
      }}>
      <div
        className={`terminal-resizer ${dragging ? 'is-dragging' : ''}`}
        role="separator"
        aria-orientation="vertical"
        aria-label="调整浏览器面板宽度"
        title="拖动调整浏览器宽度（← → 也可以）"
        tabIndex={0}
        onPointerDown={onDragStart}
        onKeyDown={onResizerKey}
      />
      {/* One toolbar row: back / forward / reload / address / mode switch / import / open external / new tab / close.
          The tab strip only appears when there is more than one tab, so a single-tab session stays one row. */}
      <div className="browser-bar">
        <button className="terminal-icon-btn" title="后退" aria-label="后退"
          onClick={() => send({ type: 'back' })}>
          <Icon as={ArrowLeft} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="前进" aria-label="前进"
          onClick={() => send({ type: 'forward' })}>
          <Icon as={ArrowRight} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="刷新" aria-label="刷新"
          onClick={() => send({ type: 'reload' })}>
          <Icon as={RotateCw} size={ICON_SM} className={loading ? 'browser-spin' : undefined} />
        </button>
        <form className="browser-address-form" onSubmit={submitAddress}>
          <input
            ref={addressRef}
            className="browser-address"
            value={address}
            title={state.title || state.url || undefined}
            placeholder="输入网址，回车打开"
            spellCheck={false}
            onFocus={(e) => { addressFocused.current = true; e.currentTarget.select() }}
            onBlur={() => { addressFocused.current = false }}
            onKeyDown={onAddressKeyDown}
            onChange={(e) => setAddress(e.target.value)}
          />
        </form>
        {onPickElement && state.running && tabs.length > 0 ? (
          <button
            type="button"
            className={`browser-pick-btn${pick.on ? ' is-on' : ''}`}
            title={pick.on ? '点击网页元素发送给 AI（Esc 取消）' : '点选页面元素并发送给 AI'}
            aria-pressed={pick.on}
            onClick={() => {
              if (pick.on) exitPickMode()
              else {
                setErrorMsg('')
                setSelectMenu(null)
                setCtxMenu(null)
                setPick({ on: true, picking: false, box: null, picked: [] })
              }
            }}
          >
            <Icon as={SquareDashedMousePointer} size={ICON_XS} />
            <span>{pick.on ? '取消选点' : '选元素'}</span>
          </button>
        ) : null}
        {state.running ? (
          <button
            type="button"
            className={`browser-takeover-btn${isTakenOver ? ' is-on' : ''}`}
            title={isTakenOver ? '你正在接管浏览器，点击交还给 AI 继续' : '随时暂停 AI 并由你手动操作浏览器'}
            aria-pressed={isTakenOver}
            onClick={() => send({ type: 'takeover', active: !isTakenOver })}
          >
            <Icon as={Hand} size={ICON_XS} />
            <span>{isTakenOver ? '交还 AI' : '接管'}</span>
          </button>
        ) : null}
        <button
          type="button"
          role="switch"
          aria-checked={isAttach}
          className={`browser-mode-toggle${isAttach ? ' is-on' : ''}`}
          title={isAttach
            ? '当前：本机日常 Chrome（点击切回独立内置浏览器）'
            : '当前：独立内置浏览器（点击连接本机日常 Chrome）'}
          onClick={() => switchMode(isAttach ? 'managed' : 'attach')}
        >
          <span className="browser-mode-track" aria-hidden="true">
            <span className="browser-mode-thumb" />
          </span>
          <span className="browser-mode-label">本机</span>
        </button>
        {isAttach && state.running ? (
          <button className={`terminal-icon-btn${importDrawer.open ? ' is-active' : ''}`}
            title="导入日常 Chrome 中已打开的标签页" aria-label="导入已有标签页"
            onClick={openImportMenu}>
            <Icon as={Link2} size={ICON_SM} />
          </button>
        ) : null}
        <button className={`terminal-icon-btn${!isMuted ? ' is-active' : ''}`}
          title={isMuted ? '当前已静音，点击开启网页声音' : '声音已开启，点击静音'}
          aria-label={isMuted ? '开启网页声音' : '静音'}
          onClick={() => send({ type: 'mute', muted: !isMuted })}>
          <Icon as={isMuted ? VolumeX : Volume2} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="在系统浏览器中打开" aria-label="在系统浏览器中打开"
          disabled={!canOpenExternal} onClick={openExternal}>
          <Icon as={ExternalLink} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="新建标签" aria-label="新建标签"
          onClick={() => send({ type: 'tab', action: 'new' })}>
          <Icon as={Plus} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="关闭浏览器面板" aria-label="关闭浏览器面板"
          onClick={onClose}>
          <Icon as={X} size={ICON_SM} />
        </button>
      </div>

      {importDrawer.open && isAttach && state.running ? (
        <BrowserImportDrawer
          drawer={importDrawer}
          onRefresh={refreshExternalTabs}
          onClose={closeImportMenu}
          onClaim={claimExternalTab}
        />
      ) : null}

      {tabs.length > 1 ? (
        <BrowserTabStrip tabs={tabs} onSelect={selectTab} onCloseTab={closeTab} />
      ) : null}

      {otherWaiting ? (
        <BrowserBanner
          tag="其他对话等待"
          text={`${otherWaiting.sessionTitle ? `「${otherWaiting.sessionTitle}」` : ''}${otherWaiting.prompt || '等待浏览器操作'}`}
          actions={otherWaiting.sessionId && onSelectSession ? (
            <button className="btn" onClick={() => onSelectSession(otherWaiting.sessionId!)}>切换处理</button>
          ) : undefined}
        />
      ) : null}

      {state.handoff?.active ? (
        <BrowserBanner
          className="browser-handoff"
          tag="等待你操作"
          text={state.handoff.prompt}
          actions={(
            <>
              <button className="btn" onClick={() => send({ type: 'handoff', action: 'done' })}>已完成，继续</button>
              <button className="btn ghost" onClick={() => send({ type: 'handoff', action: 'cancel' })}>取消</button>
            </>
          )}
        />
      ) : state.userTakeover ? (
        <BrowserBanner
          className="browser-handoff"
          tag="你已接管"
          text="AI 已暂停操作浏览器，你可以手动操作，完成后交还继续"
          actions={<button className="btn" onClick={() => send({ type: 'takeover', active: false })}>交还给 AI</button>}
        />
      ) : null}

      {state.dialog ? (
        <BrowserBanner
          className="browser-dialog"
          role="alertdialog"
          ariaLabel={dialogTypeLabel(state.dialog.type)}
          tag={dialogTypeLabel(state.dialog.type)}
          text={state.dialog.message || '页面请求确认'}
          extra={state.dialog.type === 'prompt' ? (
            <input
              key={dialogKey}
              ref={dialogInputRef}
              className="browser-dialog-input"
              defaultValue={state.dialog.defaultPrompt || ''}
              autoFocus
              onKeyDown={(e) => {
                if (imeActive(e.nativeEvent)) return
                if (e.key === 'Enter') { e.preventDefault(); e.stopPropagation(); submitDialog(true) }
                else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); submitDialog(false) }
              }}
            />
          ) : undefined}
          actions={(
            <>
              <button className="btn" onClick={() => submitDialog(true)}>确定</button>
              <button className="btn ghost" onClick={() => submitDialog(false)}>取消</button>
            </>
          )}
        />
      ) : null}

      {pick.on ? (
        <BrowserBanner
          className="browser-pick-banner"
          tag={pick.picked.length > 0 ? `已选 ${pick.picked.length} 个` : '点选元素'}
          text={pick.picking
            ? '正在提取元素信息…'
            : pick.picked.length > 0
              ? '继续点击或拖框添加；Esc 或右键结束'
              : '点击选中元素，或按住拖动框选多个（Esc 或右键结束）'}
          actions={<button className="btn ghost" onClick={exitPickMode}>{pick.picked.length > 0 ? '完成' : '取消'}</button>}
        />
      ) : null}

      <div className={`browser-view${isAttach ? ' is-attach' : ''}${pick.on ? ' is-picking' : ''}`} ref={viewRef}>
        <canvas
          ref={canvasRef}
          className={isAttach ? 'is-attach' : undefined}
          onMouseMove={onMouseMove}
          onMouseLeave={onMouseLeave}
          onMouseDown={onMouseDown}
          onContextMenu={(e) => { e.preventDefault(); setSelectMenu(null) }}
        />
        {selectMenu ? (
          <div
            className="browser-select-menu"
            role="listbox"
            aria-label="选择选项"
            style={{ left: `${selectMenu.left}px`, top: `${selectMenu.top}px` }}
            onMouseDown={(e) => e.stopPropagation()}
          >
            {selectMenu.options.map((opt) => (
              <button
                key={opt.index}
                type="button"
                role="option"
                aria-selected={!!opt.selected}
                disabled={!!opt.disabled}
                className={`browser-select-option${opt.selected ? ' is-selected' : ''}`}
                title={opt.label}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => {
                  send({ type: 'select_choose', x: selectMenu.x, y: selectMenu.y, index: opt.index })
                  setSelectMenu(null)
                  focusIme()
                }}
              >
                {opt.label || ' '}
              </button>
            ))}
          </div>
        ) : null}
        {ctxMenu ? (
          <div
            className="browser-context-menu"
            role="menu"
            aria-label="网页右键菜单"
            style={{ left: `${ctxMenu.left}px`, top: `${ctxMenu.top}px` }}
            onMouseDown={(e) => e.stopPropagation()}
            onContextMenu={(e) => e.preventDefault()}
          >
            <button type="button" role="menuitem" className="browser-context-item"
              onClick={() => { setCtxMenu(null); send({ type: 'back' }) }}>后退</button>
            <button type="button" role="menuitem" className="browser-context-item"
              onClick={() => { setCtxMenu(null); send({ type: 'forward' }) }}>前进</button>
            <button type="button" role="menuitem" className="browser-context-item"
              onClick={() => { setCtxMenu(null); send({ type: 'reload' }) }}>刷新</button>
            <div className="browser-context-sep" role="separator" />
            <button type="button" role="menuitem" className="browser-context-item"
              onClick={() => { setCtxMenu(null); send({ type: 'key', key: 'a', modifiers: [IS_MAC ? 'cmd' : 'ctrl'] }) }}>全选页面内容</button>
            <button type="button" role="menuitem" className="browser-context-item"
              onClick={() => { setCtxMenu(null); send({ type: 'copy' }) }}>复制选中文字</button>
            <button type="button" role="menuitem" className="browser-context-item"
              disabled={!state.url}
              onClick={() => { setCtxMenu(null); copyText(state.url) }}>复制页面地址</button>
            <div className="browser-context-sep" role="separator" />
            <button type="button" role="menuitem" className="browser-context-item"
              disabled={!canOpenExternal}
              onClick={() => { setCtxMenu(null); openExternal() }}>在系统浏览器中打开</button>
          </div>
        ) : null}
        {pick.on && (pick.box || pick.picked.length > 0 || marquee) ? (
          <div className="browser-pick-layer" aria-hidden="true">
            {pick.picked.map((p) => (
              <div
                key={p.index}
                className="browser-pick-box is-picked"
                style={{ left: `${p.left}px`, top: `${p.top}px`, width: `${p.width}px`, height: `${p.height}px` }}
              >
                <span className="browser-pick-index">{p.index}</span>
              </div>
            ))}
            {marquee ? (
              <div
                className="browser-pick-marquee"
                style={{ left: `${marquee.left}px`, top: `${marquee.top}px`, width: `${marquee.width}px`, height: `${marquee.height}px` }}
              />
            ) : null}
            {pick.box ? (
              <div
                className={`browser-pick-box${pick.box.labelBelow ? ' is-label-below' : ''}`}
                style={{
                  left: `${pick.box.left}px`,
                  top: `${pick.box.top}px`,
                  width: `${pick.box.width}px`,
                  height: `${pick.box.height}px`,
                }}
              >
                {pick.box.label ? <span className="browser-pick-label">{pick.box.label}</span> : null}
              </div>
            ) : null}
          </div>
        ) : null}
        {cues.length > 0 ? (
          <div className="browser-cue-layer" aria-hidden="true">
            {cues.map((item) => (
              item.cue.kind === 'drag' && item.toPx !== undefined && item.toPy !== undefined ? (
                <div key={item.id} className="browser-cue-drag">
                  <svg className="browser-cue-drag-svg">
                    <line
                      x1={item.px}
                      y1={item.py}
                      x2={item.toPx}
                      y2={item.toPy}
                      className="browser-cue-drag-line"
                    />
                    <circle cx={item.px} cy={item.py} r={4} className="browser-cue-drag-start" />
                    <circle cx={item.toPx} cy={item.toPy} r={5} className="browser-cue-drag-end" />
                  </svg>
                  <div className="browser-cue-point is-drag-end" style={{ left: `${item.toPx}px`, top: `${item.toPy}px` }}>
                    <span className="browser-cue-ring" />
                    {item.cue.label ? <span className="browser-cue-tag">{item.cue.label}</span> : null}
                  </div>
                </div>
              ) : (
                <div
                  key={item.id}
                  className={`browser-cue-point is-${item.cue.kind}`}
                  style={{ left: `${item.px}px`, top: `${item.py}px` }}
                >
                  <span className="browser-cue-ring" />
                  {item.cue.kind === 'dblclick' ? <span className="browser-cue-ring is-second" /> : null}
                  <span className="browser-cue-dot" />
                  {item.cue.label ? <span className="browser-cue-tag">{item.cue.label}</span> : null}
                </div>
              )
            ))}
          </div>
        ) : null}
        <textarea
          ref={imeRef}
          className="browser-ime"
          aria-label="浏览器键盘输入"
          onKeyDown={onKeyDown}
          onPaste={onPaste}
          onCompositionEnd={(e) => {
            if (e.data) send({ type: 'text', text: e.data })
            e.currentTarget.value = ''
          }}
          onInput={(e) => {
            if (imeActive(e.nativeEvent as KeyboardEvent)) return
            const val = e.currentTarget.value
            if (val) {
              send({ type: 'text', text: val })
              e.currentTarget.value = ''
            }
          }}
        />
        {errorMsg && state.running ? (
          <div className="browser-error-bar" role="alert">
            <span className="browser-error-text" title={errorMsg}>{errorMsg}</span>
            <button className="terminal-icon-btn" title="关闭提示" aria-label="关闭提示"
              onClick={() => setErrorMsg('')}>
              <Icon as={X} size={ICON_XS} />
            </button>
          </div>
        ) : null}
        <BrowserPlaceholder
          conn={conn}
          starting={starting}
          running={state.running}
          tabCount={tabs.length}
          isAttach={isAttach}
          attachNotReady={attachNotReady}
          errorMsg={errorMsg}
          copiedInspectUrl={copiedInspectUrl}
          onCopyInspectUrl={copyInspectUrl}
          onRestart={restartBrowser}
          onSwitchManaged={() => switchMode('managed')}
          onOpenImport={openImportMenu}
        />
      </div>

      {downloads.length > 0 ? (
        <BrowserDownloadsBar
          downloads={downloads}
          onDismiss={(id) => send({ type: 'download', action: 'dismiss', id })}
        />
      ) : null}
    </aside>
  )
}
