// Right-side browser panel (PoC): live view of the managed headless Chrome.
//
// The backend streams JPEG frames over a loopback websocket
// (AgentService.BrowserStreamURL) and paints them on a canvas. Mouse, wheel
// and keyboard input are sent back as JSON messages, plus resize so Chrome lays
// the page out at the panel's CSS size. State messages carry url/title/tabs.

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { ArrowLeft, ArrowRight, Download, ExternalLink, FolderOpen, Hand, Link2, RotateCw, SquareDashedMousePointer, Volume2, VolumeX, X, Plus } from 'lucide-react'
import { AgentService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { clampPanelWidth as clampSharedWidth, copyText, imeActive } from './lib'
import { IS_MAC, isMod } from './platform'

// Width bounds for the right-side browser panel. Unlike narrow reader panels
// (file tree / preview), real web pages often need more than half the window,
// so the browser panel only reserves a compact minimum width for the chat
// column instead of locking to 50% / 560px (which leaves zero drag room at the
// default 1200px window size).
const BROWSER_PANEL_DEFAULT_WIDTH = 560
const BROWSER_PANEL_MIN_WIDTH = 320
const BROWSER_PANEL_MAX_WIDTH = 1600
const BROWSER_CHAT_MIN_WIDTH = 320
const BROWSER_PANEL_KEY_STEP = 24
const BROWSER_WIDTH_STORAGE_KEY = 'tachi.browserPanelWidth'
const RESIZE_DEBOUNCE_MS = 100
const INSPECT_HOVER_THROTTLE_MS = 60
const INSPECT_PICK_TIMEOUT_MS = 10000
const RAF_STALL_MS = 250
const HEARTBEAT_INTERVAL_MS = 10000
const HEARTBEAT_TIMEOUT_MS = 5000
const CHROME_REMOTE_DEBUG_URL = 'chrome://inspect/#remote-debugging'

const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, BROWSER_PANEL_MIN_WIDTH)
function panelRoom(): number {
  if (typeof window === 'undefined') return BROWSER_PANEL_MAX_WIDTH
  const sidebar = document.querySelector('.sidebar')
  const used = sidebar ? sidebar.getBoundingClientRect().width : 0
  const content = window.innerWidth - used
  return Math.max(BROWSER_PANEL_MIN_WIDTH, Math.min(BROWSER_PANEL_MAX_WIDTH, Math.floor(content - BROWSER_CHAT_MIN_WIDTH)))
}

function loadStoredWidth(): number {
  try {
    const raw = Number(localStorage.getItem(BROWSER_WIDTH_STORAGE_KEY))
    if (Number.isFinite(raw) && raw >= BROWSER_PANEL_MIN_WIDTH && raw <= BROWSER_PANEL_MAX_WIDTH) return raw
  } catch { /* an unreadable preference just means the default */ }
  return BROWSER_PANEL_DEFAULT_WIDTH
}

function storeWidth(px: number) {
  try { localStorage.setItem(BROWSER_WIDTH_STORAGE_KEY, String(px)) } catch { /* best effort */ }
}

type TabInfo = { id: string; title: string; url: string; active: boolean; owner?: string; claimed?: boolean }
type BrowserMode = 'managed' | 'attach'
type HandoffState = { active: boolean; prompt: string }
type DialogInfo = { type: string; message: string; defaultPrompt?: string; url?: string }
export type BrowserWaitingItem = {
  scope: string
  sessionId?: string
  sessionTitle?: string
  kind: string
  prompt: string
}
type DownloadInfo = {
  id: string
  filename: string
  url: string
  path?: string
  state: string
  receivedBytes: number
  totalBytes: number
}
type BrowserState = {
  running: boolean
  mode?: BrowserMode
  muted?: boolean
  userTakeover?: boolean
  scope?: string
  url: string
  title: string
  active: string
  pageWidth?: number
  pageHeight?: number
  tabs: TabInfo[] | null
  handoff?: HandoffState | null
  dialog?: DialogInfo | null
  downloads?: DownloadInfo[] | null
}
type ActionCue = {
  scope?: string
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
type PickedElement = {
  ref?: string
  label: string
  source: string
  summary: string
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

function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0 B'
  if (n < 1024) return `${Math.round(n)} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(1)} MB`
}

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

export function BrowserPanel({
  sessionId,
  otherWaiting,
  onSelectSession,
  onPickElement,
  onClose,
}: {
  sessionId: string
  otherWaiting?: BrowserWaitingItem | null
  onSelectSession?: (sessionId: string) => void
  onPickElement?: (source: string, text: string, image?: PickedElementImage) => void
  onClose: () => void
}) {
  const [state, setState] = useState<BrowserState>({ running: false, mode: 'managed', muted: true, url: '', title: '', active: '', tabs: [] })
  const [connected, setConnected] = useState(false)
  const [reconnecting, setReconnecting] = useState(false)
  const [starting, setStarting] = useState(false)
  const [loading, setLoading] = useState(false)
  const [errorMsg, setErrorMsg] = useState('')
  const [attachNotReady, setAttachNotReady] = useState(false)
  const [copiedInspectUrl, setCopiedInspectUrl] = useState(false)
  const [importOpen, setImportOpen] = useState(false)
  const [importLoading, setImportLoading] = useState(false)
  const [externalTabs, setExternalTabs] = useState<TabInfo[]>([])
  const [address, setAddress] = useState('')
  const [dialogInput, setDialogInput] = useState('')
  const [cues, setCues] = useState<RenderedCue[]>([])
  const [pickMode, setPickMode] = useState(false)
  const [picking, setPicking] = useState(false)
  const [hoverBox, setHoverBox] = useState<RenderedHoverBox | null>(null)
  const [width, setWidth] = useState(loadStoredWidth)
  const [room, setRoom] = useState(panelRoom)
  const [dragging, setDragging] = useState(false)
  const shownWidth = clampPanelWidth(width, room)
  const panelRef = useRef<HTMLElement | null>(null)
  const draggingRef = useRef(false)
  const dragPxRef = useRef<number | null>(null)
  const detachDragRef = useRef<(() => void) | null>(null)
  const sessionIdRef = useRef(sessionId)
  sessionIdRef.current = sessionId
  const onPickElementRef = useRef(onPickElement)
  onPickElementRef.current = onPickElement
  const pickModeRef = useRef(false)
  pickModeRef.current = pickMode
  const pickingRef = useRef(false)
  pickingRef.current = picking
  const hoverInsideRef = useRef(false)
  const hoverThrottleRef = useRef(0)
  const pendingHoverRef = useRef<{ x: number; y: number } | null>(null)
  const hoverTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const pickTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const modeRef = useRef<BrowserMode>('managed')
  const runningRef = useRef(false)
  const pageSizeRef = useRef({ w: 0, h: 0 })
  modeRef.current = state.mode === 'attach' ? 'attach' : 'managed'
  runningRef.current = state.running
  pageSizeRef.current = { w: state.pageWidth || 0, h: state.pageHeight || 0 }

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

  const wsRef = useRef<WebSocket | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const viewRef = useRef<HTMLDivElement | null>(null)
  const imeRef = useRef<HTMLTextAreaElement | null>(null)
  const addressRef = useRef<HTMLInputElement | null>(null)
  const viewportRef = useRef({ w: 0, h: 0, dpr: 0 })
  const lastSentViewport = useRef({ w: 0, h: 0, dpr: 0 })
  const resizeTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const pendingFrame = useRef<ArrayBuffer | null>(null)
  const frameSeqRef = useRef(0)
  const rafRef = useRef(0)
  const rafArmedAtRef = useRef(0)
  const pendingMove = useRef<{ x: number; y: number; buttons: number } | null>(null)
  const moveRaf = useRef(0)
  const pendingWheel = useRef<{ x: number; y: number; deltaX: number; deltaY: number } | null>(null)
  const wheelRaf = useRef(0)
  const pressedRef = useRef(false)
  const addressFocused = useRef(false)
  const lastUrlRef = useRef('')
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (rafRef.current) cancelAnimationFrame(rafRef.current)
      if (moveRaf.current) cancelAnimationFrame(moveRaf.current)
      if (wheelRaf.current) cancelAnimationFrame(wheelRaf.current)
      if (resizeTimerRef.current) clearTimeout(resizeTimerRef.current)
      if (hoverTimerRef.current) clearTimeout(hoverTimerRef.current)
      if (pickTimerRef.current) clearTimeout(pickTimerRef.current)
    }
  }, [])

  const send = useCallback((msg: Record<string, unknown>) => {
    const ws = wsRef.current
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg))
  }, [])

  const clearCanvas = useCallback(() => {
    pendingFrame.current = null
    frameSeqRef.current++
    const cv = canvasRef.current
    if (!cv) return
    const ctx = cv.getContext('2d')
    if (ctx) ctx.clearRect(0, 0, cv.width, cv.height)
  }, [])

  const clearPickTimer = useCallback(() => {
    if (pickTimerRef.current) {
      clearTimeout(pickTimerRef.current)
      pickTimerRef.current = undefined
    }
  }, [])

  const exitPickMode = useCallback(() => {
    pickModeRef.current = false
    pickingRef.current = false
    hoverInsideRef.current = false
    pendingHoverRef.current = null
    if (hoverTimerRef.current) {
      clearTimeout(hoverTimerRef.current)
      hoverTimerRef.current = undefined
    }
    clearPickTimer()
    setPickMode(false)
    setPicking(false)
    setHoverBox(null)
  }, [clearPickTimer])

  // Follow the active conversation without reconnecting the websocket: each
  // conversation owns its own tabs, so switching conversations switches the
  // panel's tab strip and live screencast to that conversation's active tab.
  const prevSessionRef = useRef(sessionId)
  useEffect(() => {
    if (prevSessionRef.current === sessionId) return
    prevSessionRef.current = sessionId
    exitPickMode()
    clearCanvas()
    setCues([])
    setErrorMsg('')
    setLoading(false)
    if (!addressFocused.current) setAddress('')
    send({ type: 'scope', scope: sessionId })
  }, [clearCanvas, exitPickMode, send, sessionId])

  const flushViewport = useCallback(() => {
    const vp = viewportRef.current
    if (vp.w <= 0 || vp.h <= 0) return
    const prev = lastSentViewport.current
    if (prev.w === vp.w && prev.h === vp.h && prev.dpr === vp.dpr) return
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) return
    lastSentViewport.current = { ...vp }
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
      const w = Math.round(latest)
      setWidth(w)
      storeWidth(w)
      // Send one resize to Chrome now that the drag has settled.
      requestAnimationFrame(() => flushViewport())
    }
    detachDragRef.current = detach
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', onUp)
    window.addEventListener('pointercancel', onUp)
  }, [flushViewport])

  const onResizerKey = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    const maxW = panelRoom()
    if (e.key === 'ArrowLeft') {
      e.preventDefault()
      const w = clampPanelWidth(shownWidth + BROWSER_PANEL_KEY_STEP, maxW)
      setWidth(w)
      storeWidth(w)
    } else if (e.key === 'ArrowRight') {
      e.preventDefault()
      const w = clampPanelWidth(shownWidth - BROWSER_PANEL_KEY_STEP, maxW)
      setWidth(w)
      storeWidth(w)
    }
  }, [shownWidth])

  const coords = useCallback((e: { clientX: number; clientY: number }) => {
    const cv = canvasRef.current
    if (!cv) return { x: 0, y: 0 }
    const rect = cv.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return { x: 0, y: 0 }
    if (modeRef.current === 'attach' && cv.width > 0 && cv.height > 0) {
      // Attach mode renders the real Chrome tab with object-fit: contain so we
      // never distort the user's real Chrome window; map through the drawn rect
      // onto Chrome's reported CSS viewport size.
      const scale = Math.min(rect.width / cv.width, rect.height / cv.height)
      const drawW = cv.width * scale
      const drawH = cv.height * scale
      const offX = (rect.width - drawW) / 2
      const offY = (rect.height - drawH) / 2
      const nx = Math.max(0, Math.min(1, (e.clientX - rect.left - offX) / drawW))
      const ny = Math.max(0, Math.min(1, (e.clientY - rect.top - offY) / drawH))
      const pw = pageSizeRef.current.w || cv.width
      const ph = pageSizeRef.current.h || cv.height
      return { x: nx * pw, y: ny * ph }
    }
    const vp = viewportRef.current
    const sx = vp.w > 0 ? vp.w / rect.width : 1
    const sy = vp.h > 0 ? vp.h / rect.height : 1
    return { x: (e.clientX - rect.left) * sx, y: (e.clientY - rect.top) * sy }
  }, [])

  // Inverse of coords(): maps CSS page coordinates from an AI ActionCue into
  // pixel offsets inside .browser-view so the highlight ring lands exactly
  // where the AI clicked or dragged.
  const pageToOverlay = useCallback((x: number, y: number, pageW?: number, pageH?: number) => {
    const cv = canvasRef.current
    const view = viewRef.current
    if (!cv || !view) return null
    const rect = cv.getBoundingClientRect()
    const vrect = view.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return null
    const baseLeft = rect.left - vrect.left
    const baseTop = rect.top - vrect.top
    if (modeRef.current === 'attach' && cv.width > 0 && cv.height > 0) {
      const scale = Math.min(rect.width / cv.width, rect.height / cv.height)
      const drawW = cv.width * scale
      const drawH = cv.height * scale
      const offX = (rect.width - drawW) / 2
      const offY = (rect.height - drawH) / 2
      const pw = pageW || pageSizeRef.current.w || cv.width
      const ph = pageH || pageSizeRef.current.h || cv.height
      if (pw <= 0 || ph <= 0) return null
      return {
        px: baseLeft + offX + (x / pw) * drawW,
        py: baseTop + offY + (y / ph) * drawH,
      }
    }
    const pw = pageW || viewportRef.current.w || rect.width
    const ph = pageH || viewportRef.current.h || rect.height
    if (pw <= 0 || ph <= 0) return null
    return {
      px: baseLeft + (x / pw) * rect.width,
      py: baseTop + (y / ph) * rect.height,
    }
  }, [])

  const rectToOverlay = useCallback((rect: ElementRect, pageW?: number, pageH?: number) => {
    const start = pageToOverlay(rect.x, rect.y, pageW, pageH)
    const end = pageToOverlay(rect.x + rect.width, rect.y + rect.height, pageW, pageH)
    if (!start || !end) return null
    const left = Math.min(start.px, end.px)
    const top = Math.min(start.py, end.py)
    const width = Math.max(2, Math.abs(end.px - start.px))
    const height = Math.max(2, Math.abs(end.py - start.py))
    return { left, top, width, height, labelBelow: top < 24 }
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

  // Paint the latest received frame on the canvas (one draw per animation frame).
  // Resizing the canvas backing store right before drawImage avoids the white
  // flash that clearing cv.width/cv.height inside ResizeObserver causes.
  // Every received frame is acknowledged once painted (or skipped) so the server
  // keeps at most a small window of frames in flight.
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
  }, [send])

  // Connect the websocket with a single-socket guard, heartbeat ping/pong to
  // detect half-open stalls, and automatic reconnect while the panel is open.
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
      setReconnecting(true)
      retry = setTimeout(() => {
        retry = undefined
        connect()
      }, 1000)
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
            setConnected(true)
            setReconnecting(false)
            setErrorMsg('')
            lastSentViewport.current = { w: 0, h: 0, dpr: 0 }
            // The first ResizeObserver callback usually runs before the socket is
            // open and `send` drops messages then — resend the current viewport or
            // Chrome stays at its launch size and clicks land at wrong coordinates.
            flushViewport()
            // Periodic ping catches a silently dead/half-open loopback socket
            // before WebKit fires onclose.
            heartbeat = setInterval(() => {
              if (ws.readyState !== WebSocket.OPEN) return
              try { ws.send(JSON.stringify({ type: 'ping' })) } catch { return }
              if (pongTimeout) clearTimeout(pongTimeout)
              pongTimeout = setTimeout(() => {
                pongTimeout = undefined
                if (wsRef.current !== ws) return
                clearHeartbeat()
                closeSocket(ws)
                wsRef.current = null
                setConnected(false)
                setLoading(false)
                scheduleReconnect()
              }, HEARTBEAT_TIMEOUT_MS)
            }, HEARTBEAT_INTERVAL_MS)
          }
          ws.onclose = () => {
            clearHeartbeat()
            setConnected(false)
            setLoading(false)
            if (wsRef.current === ws) wsRef.current = null
            scheduleReconnect()
          }
          ws.onmessage = (ev) => {
            if (pongTimeout) {
              clearTimeout(pongTimeout)
              pongTimeout = undefined
            }
            if (typeof ev.data === 'string') {
              try {
                const msg = JSON.parse(ev.data) as {
                  type?: string
                  state?: BrowserState
                  cue?: ActionCue
                  preview?: ElementPreview | null
                  element?: PickedElement
                  starting?: boolean
                  loading?: boolean
                  message?: string
                  code?: string
                  text?: string
                  tabs?: TabInfo[]
                }
                if (msg.type === 'state' && msg.state) {
                  const st = msg.state
                  const nextTabs = st.tabs || []
                  setState({ ...st, tabs: nextTabs })
                  if (st.running) {
                    setStarting(false)
                    setAttachNotReady(false)
                  }
                  if (!st.running || nextTabs.length === 0) {
                    exitPickMode()
                  }
                  if (nextTabs.length === 0) clearCanvas()
                  lastUrlRef.current = st.url || ''
                  if (!addressFocused.current) setAddress(st.url || '')
                } else if (msg.type === 'cue' && msg.cue) {
                  pushCue(msg.cue)
                } else if (msg.type === 'inspect_hover') {
                  if (!pickModeRef.current || !hoverInsideRef.current) return
                  const pv = msg.preview
                  if (!pv || !pv.rect || pv.rect.width <= 0 || pv.rect.height <= 0) {
                    setHoverBox(null)
                    return
                  }
                  const box = rectToOverlay(pv.rect, pv.pageW, pv.pageH)
                  if (!box) {
                    setHoverBox(null)
                    return
                  }
                  setHoverBox({ ...box, label: pv.label || pv.tag })
                } else if (msg.type === 'inspect_pick' && msg.element) {
                  const el = msg.element
                  exitPickMode()
                  if (el.summary && onPickElementRef.current) {
                    const img = el.imageBase64
                      ? { mediaType: el.imageMediaType || 'image/jpeg', base64: el.imageBase64 }
                      : undefined
                    onPickElementRef.current(el.source || '网页元素', el.summary, img)
                  }
                } else if (msg.type === 'status') {
                  setStarting(!!msg.starting)
                  if (msg.starting) {
                    setErrorMsg('')
                    setAttachNotReady(false)
                  }
                } else if (msg.type === 'loading') {
                  setLoading(!!msg.loading)
                  if (msg.loading) setErrorMsg('')
                } else if (msg.type === 'error' && msg.message) {
                  if (pickingRef.current) {
                    clearPickTimer()
                    pickingRef.current = false
                    setPicking(false)
                  }
                  setErrorMsg(msg.message)
                  if (msg.code === 'attach_not_ready') setAttachNotReady(true)
                } else if (msg.type === 'external_tabs') {
                  setImportLoading(false)
                  setExternalTabs(Array.isArray(msg.tabs) ? msg.tabs : [])
                } else if (msg.type === 'clipboard' && msg.text) {
                  copyText(msg.text)
                }
              } catch { /* ignore malformed message */ }
              return
            }
            // If an unpainted frame is being superseded, ack it so the server's
            // in-flight credit stays balanced.
            if (pendingFrame.current) send({ type: 'ack' })
            pendingFrame.current = ev.data as ArrayBuffer
            if (rafRef.current) {
              // Guard against WKWebView dropping/stalling a queued rAF across
              // macOS sleep or space switches, which would otherwise lock out
              // all future paints indefinitely.
              if (rafArmedAtRef.current > 0 && Date.now() - rafArmedAtRef.current > RAF_STALL_MS) {
                cancelAnimationFrame(rafRef.current)
                rafRef.current = 0
                rafArmedAtRef.current = 0
                paint()
              }
            } else {
              rafArmedAtRef.current = Date.now()
              rafRef.current = requestAnimationFrame(paint)
            }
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
  }, [clearCanvas, clearPickTimer, exitPickMode, flushViewport, paint, pushCue, rectToOverlay, send])

  // Recover the screencast and flush any buffered frame when the window returns
  // from background/sleep (WKWebView may have paused rAF or Chrome may have gone
  // idle while occluded).
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState !== 'visible') return
      if (pendingFrame.current) {
        if (rafRef.current) {
          cancelAnimationFrame(rafRef.current)
          rafRef.current = 0
          rafArmedAtRef.current = 0
        }
        paint()
      }
      if (runningRef.current) {
        send({ type: 'refresh_stream' })
      }
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [paint, send])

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
      viewportRef.current = { w, h, dpr }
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
      if (pickModeRef.current) setHoverBox(null)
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
  }, [coords, send])

  const focusIme = useCallback(() => {
    imeRef.current?.focus({ preventScroll: true })
  }, [])

  // Esc closes the panel when nothing inside claimed it (mirroring TerminalPanel:
  // when the canvas has focus, Escape goes to the webpage; when the address bar
  // has focus, Escape reverts the URL and blurs it).
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || imeActive(e)) return
      if (panelRef.current?.closest('[inert]')) return
      e.preventDefault()
      if (pickModeRef.current) {
        exitPickMode()
        return
      }
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [exitPickMode, onClose])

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
    const now = Date.now()
    const elapsed = now - hoverThrottleRef.current
    const flush = () => {
      hoverTimerRef.current = undefined
      if (!pickModeRef.current || !hoverInsideRef.current) return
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
  }, [coords, send])

  const onMouseMove = useCallback((e: React.MouseEvent<HTMLCanvasElement>) => {
    if (pickModeRef.current) {
      hoverInsideRef.current = true
      queueInspectHover(e.clientX, e.clientY)
      return
    }
    if (pressedRef.current) return // window mousemove tracks active drags even past the canvas edge
    queueMouseMove(e.clientX, e.clientY, e.buttons)
  }, [queueInspectHover, queueMouseMove])

  const onMouseLeave = useCallback(() => {
    if (!pickModeRef.current) return
    hoverInsideRef.current = false
    pendingHoverRef.current = null
    if (hoverTimerRef.current) {
      clearTimeout(hoverTimerRef.current)
      hoverTimerRef.current = undefined
    }
    setHoverBox(null)
  }, [])

  const onMouseDown = useCallback((e: React.MouseEvent<HTMLCanvasElement>) => {
    if (pickModeRef.current) {
      e.preventDefault()
      e.stopPropagation()
      if (e.button === 2) {
        exitPickMode()
        return
      }
      if (e.button !== 0 || pickingRef.current) return
      const { x, y } = coords(e)
      pickingRef.current = true
      setPicking(true)
      setErrorMsg('')
      clearPickTimer()
      pickTimerRef.current = setTimeout(() => {
        pickTimerRef.current = undefined
        if (!mountedRef.current || !pickingRef.current) return
        pickingRef.current = false
        setPicking(false)
        setErrorMsg('提取元素信息超时，请重试')
      }, INSPECT_PICK_TIMEOUT_MS)
      send({ type: 'inspect_pick', x, y })
      return
    }
    e.preventDefault()
    // Move the hidden IME textarea to the click point so the OS CJK candidate
    // popup appears near the clicked field instead of the top-left corner.
    const view = viewRef.current
    const ime = imeRef.current
    if (view && ime) {
      const vr = view.getBoundingClientRect()
      const left = Math.max(0, Math.min(vr.width - 2, e.clientX - vr.left))
      const top = Math.max(0, Math.min(vr.height - 2, e.clientY - vr.top))
      ime.style.left = `${left}px`
      ime.style.top = `${top}px`
    }
    focusIme()
    const { x, y } = coords(e)
    pressedRef.current = true
    send({
      type: 'mouse',
      action: 'down',
      x,
      y,
      button: buttonName(e.button),
      buttons: e.buttons,
      clickCount: e.detail || 1,
    })
  }, [clearPickTimer, coords, exitPickMode, focusIme, send])

  // Track active drags and mouse release on the window, not just the canvas:
  // dragging a scrollbar/slider/selection slightly past the canvas edge must
  // keep updating and still send mouseReleased on pointer up.
  useEffect(() => {
    const onWindowMove = (e: MouseEvent) => {
      if (!pressedRef.current) return
      queueMouseMove(e.clientX, e.clientY, e.buttons || 1)
    }
    const onWindowUp = (e: MouseEvent) => {
      if (!pressedRef.current) return
      pressedRef.current = false
      if (moveRaf.current) {
        cancelAnimationFrame(moveRaf.current)
        moveRaf.current = 0
      }
      const pending = pendingMove.current
      pendingMove.current = null
      if (pending) send({ type: 'mouse', action: 'move', x: pending.x, y: pending.y, buttons: pending.buttons })
      const { x, y } = coords(e)
      send({
        type: 'mouse',
        action: 'up',
        x,
        y,
        button: buttonName(e.button),
        buttons: e.buttons,
        clickCount: e.detail || 1,
      })
    }
    window.addEventListener('mousemove', onWindowMove)
    window.addEventListener('mouseup', onWindowUp)
    return () => {
      window.removeEventListener('mousemove', onWindowMove)
      window.removeEventListener('mouseup', onWindowUp)
    }
  }, [coords, queueMouseMove, send])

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
      if (k === 'c') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'copy' })
        return
      }
      if (k === 'x') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'cut' })
        return
      }
      if (k === 'a') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'key', key: 'a', modifiers: [modKey] })
        return
      }
      if (k === 'z') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'key', key: 'z', modifiers: e.shiftKey ? [modKey, 'shift'] : [modKey] })
        return
      }
      if (k === 'y') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'key', key: 'y', modifiers: [modKey] })
        return
      }
      if (e.key === '[') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'back' })
        return
      }
      if (e.key === ']') {
        e.preventDefault()
        e.stopPropagation()
        send({ type: 'forward' })
        return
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
      setAddress(lastUrlRef.current)
      addressRef.current?.blur()
    }
  }, [])

  const openExternal = useCallback(() => {
    if (!isHttpURL(state.url)) return
    AgentService.OpenURL(state.url).catch(() => {})
  }, [state.url])

  const restartBrowser = useCallback(() => {
    setErrorMsg('')
    setAttachNotReady(false)
    setStarting(true)
    send({ type: 'reconnect' })
  }, [send])

  const switchMode = useCallback((nextMode: BrowserMode) => {
    if (nextMode === modeRef.current && state.running) return
    exitPickMode()
    setImportOpen(false)
    setErrorMsg('')
    setAttachNotReady(false)
    setCues([])
    clearCanvas()
    setState((prev) => ({ ...prev, mode: nextMode, running: false, tabs: [], url: '', title: '' }))
    setStarting(true)
    send({ type: 'mode', mode: nextMode })
  }, [clearCanvas, exitPickMode, send, state.running])

  const copyInspectUrl = useCallback(() => {
    copyText(CHROME_REMOTE_DEBUG_URL)
    setCopiedInspectUrl(true)
    setTimeout(() => {
      if (mountedRef.current) setCopiedInspectUrl(false)
    }, 1800)
  }, [])

  const openImportMenu = useCallback(() => {
    setImportOpen((open) => {
      const next = !open
      if (next) {
        setImportLoading(true)
        send({ type: 'external_tabs' })
      }
      return next
    })
  }, [send])

  const refreshExternalTabs = useCallback(() => {
    setImportLoading(true)
    send({ type: 'external_tabs' })
  }, [send])

  const claimExternalTab = useCallback((tabId: string) => {
    setImportOpen(false)
    send({ type: 'tab', action: 'claim', id: tabId })
  }, [send])

  const dialogKey = state.dialog ? `${state.dialog.type}:${state.dialog.message}:${state.dialog.defaultPrompt || ''}` : ''
  useEffect(() => {
    setDialogInput(state.dialog?.defaultPrompt || '')
  }, [dialogKey])

  const submitDialog = useCallback((accept: boolean) => {
    send({
      type: 'dialog',
      action: accept ? 'accept' : 'dismiss',
      ...(accept && state.dialog?.type === 'prompt' ? { text: dialogInput } : {}),
    })
  }, [dialogInput, send, state.dialog?.type])

  const tabs = state.tabs || []
  const downloads = state.downloads || []
  const canOpenExternal = isHttpURL(state.url)
  const isAttach = state.mode === 'attach'
  const isMuted = state.muted !== false
  const isTakenOver = !!(state.userTakeover || state.handoff?.active)

  return (
    <aside ref={panelRef} className={`terminal-panel browser-panel${dragging ? ' is-dragging' : ''}`}
      style={{ width: `${shownWidth}px` }} aria-label="内置浏览器" onKeyDown={onPanelKeyDown}>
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
            className={`browser-pick-btn${pickMode ? ' is-on' : ''}`}
            title={pickMode ? '点击网页元素发送给 AI（Esc 取消）' : '点选页面元素并发送给 AI'}
            aria-pressed={pickMode}
            onClick={() => {
              if (pickMode) exitPickMode()
              else {
                setErrorMsg('')
                setHoverBox(null)
                setPickMode(true)
              }
            }}
          >
            <Icon as={SquareDashedMousePointer} size={ICON_XS} />
            <span>{pickMode ? '取消选点' : '选元素'}</span>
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
          <button className={`terminal-icon-btn${importOpen ? ' is-active' : ''}`}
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

      {importOpen && isAttach && state.running ? (
        <div className="browser-import-drawer" role="region" aria-label="导入本机 Chrome 标签页">
          <div className="browser-import-header">
            <span>选择日常 Chrome 里已打开的标签页加入当前对话</span>
            <div className="browser-import-header-actions">
              <button type="button" className="terminal-icon-btn" title="刷新列表" aria-label="刷新列表" onClick={refreshExternalTabs}>
                <Icon as={RotateCw} size={ICON_XS} className={importLoading ? 'browser-spin' : undefined} />
              </button>
              <button type="button" className="terminal-icon-btn" title="关闭" aria-label="关闭" onClick={() => setImportOpen(false)}>
                <Icon as={X} size={ICON_XS} />
              </button>
            </div>
          </div>
          {importLoading ? (
            <div className="browser-import-empty">正在读取本机 Chrome 标签页…</div>
          ) : externalTabs.length === 0 ? (
            <div className="browser-import-empty">没有可导入的网页标签（或已全部加入对话）</div>
          ) : (
            <div className="browser-import-list">
              {externalTabs.map((t) => (
                <button key={t.id} type="button" className="browser-import-item"
                  title={t.url} onClick={() => claimExternalTab(t.id)}>
                  <span className="browser-import-title">{t.title || t.url}</span>
                  <span className="browser-import-url">{t.url}</span>
                </button>
              ))}
            </div>
          )}
        </div>
      ) : null}

      {tabs.length > 1 ? (
        <div className="terminal-tabstrip browser-tabstrip" role="tablist" aria-label="浏览器标签">
          {tabs.map((tab) => (
            <div key={tab.id} className={`terminal-tab-wrap ${tab.active ? 'is-active' : ''}`}>
              <button role="tab" aria-selected={tab.active} className="terminal-tab"
                onClick={() => { exitPickMode(); send({ type: 'tab', action: 'select', id: tab.id }) }}
                onMouseDown={(e) => {
                  if (e.button === 1) {
                    e.preventDefault()
                    send({ type: 'tab', action: 'close', id: tab.id })
                  }
                }}
                title={tab.title || tab.url}>
                <span className="terminal-tab-name">{tab.title || tab.url || '未命名'}</span>
              </button>
              <button className="terminal-tab-close"
                title={tab.claimed ? '从当前对话移出（保留原网页）' : '关闭标签'}
                aria-label={tab.claimed ? '从当前对话移出' : '关闭标签'}
                onClick={() => send({ type: 'tab', action: 'close', id: tab.id })}>
                <Icon as={X} size={ICON_XS} />
              </button>
            </div>
          ))}
        </div>
      ) : null}

      {otherWaiting ? (
        <div className="browser-banner browser-other-waiting" role="status">
          <div className="browser-banner-body">
            <span className="browser-banner-tag">其他对话等待</span>
            <span className="browser-banner-text">
              {otherWaiting.sessionTitle ? `「${otherWaiting.sessionTitle}」` : ''}
              {otherWaiting.prompt || '等待浏览器操作'}
            </span>
          </div>
          {otherWaiting.sessionId && onSelectSession ? (
            <div className="browser-banner-actions">
              <button className="btn" onClick={() => onSelectSession(otherWaiting.sessionId!)}>切换处理</button>
            </div>
          ) : null}
        </div>
      ) : null}

      {state.handoff?.active ? (
        <div className="browser-banner browser-handoff" role="status">
          <div className="browser-banner-body">
            <span className="browser-banner-tag">等待你操作</span>
            <span className="browser-banner-text">{state.handoff.prompt}</span>
          </div>
          <div className="browser-banner-actions">
            <button className="btn" onClick={() => send({ type: 'handoff', action: 'done' })}>已完成，继续</button>
            <button className="btn ghost" onClick={() => send({ type: 'handoff', action: 'cancel' })}>取消</button>
          </div>
        </div>
      ) : state.userTakeover ? (
        <div className="browser-banner browser-handoff" role="status">
          <div className="browser-banner-body">
            <span className="browser-banner-tag">你已接管</span>
            <span className="browser-banner-text">AI 已暂停操作浏览器，你可以手动操作，完成后交还继续</span>
          </div>
          <div className="browser-banner-actions">
            <button className="btn" onClick={() => send({ type: 'takeover', active: false })}>交还给 AI</button>
          </div>
        </div>
      ) : null}

      {state.dialog ? (
        <div className="browser-banner browser-dialog" role="alertdialog" aria-label={dialogTypeLabel(state.dialog.type)}>
          <div className="browser-banner-body">
            <span className="browser-banner-tag">{dialogTypeLabel(state.dialog.type)}</span>
            <span className="browser-banner-text">{state.dialog.message || '页面请求确认'}</span>
          </div>
          {state.dialog.type === 'prompt' ? (
            <input
              className="browser-dialog-input"
              value={dialogInput}
              autoFocus
              onChange={(e) => setDialogInput(e.target.value)}
              onKeyDown={(e) => {
                if (imeActive(e.nativeEvent)) return
                if (e.key === 'Enter') { e.preventDefault(); e.stopPropagation(); submitDialog(true) }
                else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); submitDialog(false) }
              }}
            />
          ) : null}
          <div className="browser-banner-actions">
            <button className="btn" onClick={() => submitDialog(true)}>确定</button>
            <button className="btn ghost" onClick={() => submitDialog(false)}>取消</button>
          </div>
        </div>
      ) : null}

      {pickMode ? (
        <div className="browser-banner browser-pick-banner" role="status">
          <div className="browser-banner-body">
            <span className="browser-banner-tag">点选元素</span>
            <span className="browser-banner-text">
              {picking ? '正在提取元素信息…' : '悬停预览区域，点击即可发送给 AI（Esc 或右键取消）'}
            </span>
          </div>
          <div className="browser-banner-actions">
            <button className="btn ghost" onClick={exitPickMode}>取消</button>
          </div>
        </div>
      ) : null}

      <div className={`browser-view${isAttach ? ' is-attach' : ''}${pickMode ? ' is-picking' : ''}`} ref={viewRef}>
        <canvas
          ref={canvasRef}
          className={isAttach ? 'is-attach' : undefined}
          onMouseMove={onMouseMove}
          onMouseLeave={onMouseLeave}
          onMouseDown={onMouseDown}
          onContextMenu={(e) => e.preventDefault()}
        />
        {pickMode && hoverBox ? (
          <div className="browser-pick-layer" aria-hidden="true">
            <div
              className={`browser-pick-box${hoverBox.labelBelow ? ' is-label-below' : ''}`}
              style={{
                left: `${hoverBox.left}px`,
                top: `${hoverBox.top}px`,
                width: `${hoverBox.width}px`,
                height: `${hoverBox.height}px`,
              }}
            >
              {hoverBox.label ? <span className="browser-pick-label">{hoverBox.label}</span> : null}
            </div>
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
        {!connected ? (
          <div className="browser-placeholder">{reconnecting ? '连接已断开，正在重连…' : '正在连接浏览器…'}</div>
        ) : starting ? (
          <div className="browser-placeholder">
            <div>{isAttach ? '正在连接本机 Chrome…' : '正在启动内置浏览器…'}</div>
            {isAttach ? (
              <>
                <div className="browser-placeholder-hint">如果 Chrome 弹出了「允许远程调试」，请点「允许」</div>
                <button className="btn ghost" onClick={() => switchMode('managed')}>切回独立浏览器</button>
              </>
            ) : null}
          </div>
        ) : !state.running ? (
          isAttach ? (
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
                <button className="btn ghost" onClick={copyInspectUrl}>
                  {copiedInspectUrl ? '已复制地址' : '复制设置页地址'}
                </button>
                <button className="btn" onClick={restartBrowser}>重新连接</button>
                <button className="btn ghost" onClick={() => switchMode('managed')}>切回独立浏览器</button>
              </div>
            </div>
          ) : (
            <div className="browser-placeholder">
              {errorMsg ? (
                <div className="browser-placeholder-err">{errorMsg}</div>
              ) : (
                <div>内置浏览器已停止</div>
              )}
              <button className="btn ghost" onClick={restartBrowser}>重新启动</button>
            </div>
          )
        ) : tabs.length === 0 ? (
          <div className="browser-placeholder">
            <div>{isAttach ? '已连接本机 Chrome，当前对话还没有标签页' : '当前对话还没有打开网页'}</div>
            <div className="browser-placeholder-hint">
              {isAttach ? '在上方输入网址、等 AI 打开，或直接导入你已打开的标签页' : '在上方输入网址，或等 AI 打开页面'}
            </div>
            {isAttach ? (
              <button className="btn ghost" onClick={openImportMenu}>导入日常 Chrome 标签页</button>
            ) : null}
          </div>
        ) : null}
      </div>

      {downloads.length > 0 ? (
        <div className="browser-downloads" aria-label="下载列表">
          {downloads.slice(0, 4).map((dl) => {
            const done = dl.state === 'completed'
            const canceled = dl.state === 'canceled'
            const pct = dl.totalBytes > 0 ? Math.min(100, Math.round((dl.receivedBytes / dl.totalBytes) * 100)) : null
            const statusText = done
              ? (dl.totalBytes > 0 ? formatBytes(dl.totalBytes) : '已完成')
              : canceled
                ? '已取消'
                : pct !== null ? `${pct}%` : formatBytes(dl.receivedBytes)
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
                  onClick={() => send({ type: 'download', action: 'dismiss', id: dl.id })}
                >
                  <Icon as={X} size={ICON_XS} />
                </button>
              </div>
            )
          })}
        </div>
      ) : null}
    </aside>
  )
}
