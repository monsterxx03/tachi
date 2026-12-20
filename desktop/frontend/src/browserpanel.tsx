// Right-side browser panel (PoC): live view of the managed headless Chrome.
//
// The backend streams JPEG frames over a loopback websocket
// (AgentService.BrowserStreamURL) and paints them on a canvas. Mouse, wheel
// and keyboard input are sent back as JSON messages, plus resize so Chrome lays
// the page out at the panel's CSS size. State messages carry url/title/tabs.
//
// This is deliberately minimal: no permission UI, no devtools, no annotations.

import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowLeft, RotateCw, X, Plus } from 'lucide-react'
import { AgentService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { clampPanelWidth as clampSharedWidth, imeActive, panelRoom as panelRoomFor } from './lib'

// Width bounds mirror the other right-column panels: the panel's width is a display choice kept in
// localStorage (the remote terminal panel does the same); nothing is written to the session.
const BROWSER_PANEL_DEFAULT_WIDTH = 560
const BROWSER_PANEL_MIN_WIDTH = 360
const BROWSER_PANEL_MAX_WIDTH = 1600
const BROWSER_PANEL_KEY_STEP = 24
const BROWSER_WIDTH_STORAGE_KEY = 'tachi.browserPanelWidth'

const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, BROWSER_PANEL_MIN_WIDTH)
const panelRoom = () => panelRoomFor(BROWSER_PANEL_MIN_WIDTH, BROWSER_PANEL_MAX_WIDTH)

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

type TabInfo = { id: string; title: string; url: string; active: boolean }
type BrowserState = { running: boolean; url: string; title: string; active: string; tabs: TabInfo[] | null }

// Escape is deliberately absent: it bubbles to the window listener below, which closes
// the panel (a page that reacts to Esc loses that one key here).
const SPECIAL_KEYS = new Set([
  'Enter', 'Tab', 'Backspace', 'Delete',
  'ArrowUp', 'ArrowDown', 'ArrowLeft', 'ArrowRight',
  'Home', 'End', 'PageUp', 'PageDown',
])

function buttonName(button: number): string {
  if (button === 1) return 'middle'
  if (button === 2) return 'right'
  return 'left'
}

export function BrowserPanel({ onClose }: { onClose: () => void }) {
  const [state, setState] = useState<BrowserState>({ running: false, url: '', title: '', active: '', tabs: [] })
  const [connected, setConnected] = useState(false)
  const [address, setAddress] = useState('')
  const [width, setWidth] = useState(loadStoredWidth)
  const [room, setRoom] = useState(panelRoom)
  const [dragging, setDragging] = useState(false)
  const shownWidth = clampPanelWidth(width, room)
  const panelRef = useRef<HTMLElement | null>(null)

  useEffect(() => {
    const onWinResize = () => setRoom(panelRoom())
    window.addEventListener('resize', onWinResize)
    return () => window.removeEventListener('resize', onWinResize)
  }, [])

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
      const w = Math.round(latest)
      setWidth(w)
      storeWidth(w)
    }
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', onUp)
    window.addEventListener('pointercancel', onUp)
  }, [])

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


  const wsRef = useRef<WebSocket | null>(null)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const viewRef = useRef<HTMLDivElement | null>(null)
  const imeRef = useRef<HTMLTextAreaElement | null>(null)
  const viewportRef = useRef({ w: 0, h: 0, dpr: 0 })
  const pendingFrame = useRef<ArrayBuffer | null>(null)
  const rafRef = useRef(0)
  const pendingMove = useRef<{ x: number; y: number } | null>(null)
  const moveRaf = useRef(0)
  const pressedRef = useRef(false)
  const addressFocused = useRef(false)

  const send = useCallback((msg: Record<string, unknown>) => {
    const ws = wsRef.current
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg))
  }, [])

  const coords = useCallback((e: { clientX: number; clientY: number }) => {
    const cv = canvasRef.current
    if (!cv) return { x: 0, y: 0 }
    const rect = cv.getBoundingClientRect()
    const vp = viewportRef.current
    const sx = vp.w > 0 ? vp.w / rect.width : 1
    const sy = vp.h > 0 ? vp.h / rect.height : 1
    return { x: (e.clientX - rect.left) * sx, y: (e.clientY - rect.top) * sy }
  }, [])

  // Paint the latest received frame on the canvas (one draw per animation frame).
  const paint = useCallback(() => {
    rafRef.current = 0
    const buf = pendingFrame.current
    pendingFrame.current = null
    const cv = canvasRef.current
    if (!buf || !cv) return
    createImageBitmap(new Blob([buf], { type: 'image/jpeg' }))
      .then((bmp) => {
        const ctx = cv.getContext('2d')
        if (ctx) ctx.drawImage(bmp, 0, 0, cv.width, cv.height)
        bmp.close()
      })
      .catch(() => { /* a broken frame is skipped; the next one repaints */ })
  }, [])

  // Connect the websocket and reconnect once if it drops while the panel is open.
  useEffect(() => {
    let closed = false
    let ws: WebSocket | null = null
    let retry: ReturnType<typeof setTimeout> | undefined

    const connect = () => {
      AgentService.BrowserStreamURL()
        .then((url) => {
          if (closed) return
          ws = new WebSocket(url)
          ws.binaryType = 'arraybuffer'
          wsRef.current = ws
          ws.onopen = () => {
            setConnected(true)
            // The first ResizeObserver callback usually runs before the socket is
            // open and `send` drops messages then — resend the current viewport or
            // Chrome stays at its launch size and clicks land at wrong coordinates.
            const vp = viewportRef.current
            if (vp.w > 0 && vp.h > 0) ws!.send(JSON.stringify({ type: 'resize', width: vp.w, height: vp.h, dpr: vp.dpr || 1 }))
          }
          ws.onclose = () => {
            setConnected(false)
            if (wsRef.current === ws) wsRef.current = null
            if (!closed) retry = setTimeout(connect, 1000)
          }
          ws.onmessage = (ev) => {
            if (typeof ev.data === 'string') {
              try {
                const msg = JSON.parse(ev.data) as { type?: string; state?: BrowserState }
                if (msg.type === 'state' && msg.state) {
                  const st = msg.state
                  setState({ ...st, tabs: st.tabs || [] })
                  if (!addressFocused.current) setAddress(st.url || '')
                }
              } catch { /* ignore malformed state */ }
              return
            }
            pendingFrame.current = ev.data as ArrayBuffer
            if (!rafRef.current) rafRef.current = requestAnimationFrame(paint)
          }
        })
        .catch(() => {
          if (!closed) retry = setTimeout(connect, 1000)
        })
    }
    connect()

    return () => {
      closed = true
      if (retry) clearTimeout(retry)
      if (wsRef.current) {
        wsRef.current.close()
        wsRef.current = null
      }
    }
  }, [paint])

  // Keep the canvas backing store and Chrome's viewport in step with the panel size.
  useEffect(() => {
    const view = viewRef.current
    const cv = canvasRef.current
    if (!view || !cv) return
    const ro = new ResizeObserver(() => {
      const rect = view.getBoundingClientRect()
      const w = Math.max(100, Math.floor(rect.width))
      const h = Math.max(100, Math.floor(rect.height))
      const dpr = window.devicePixelRatio || 1
      const pw = Math.round(w * dpr)
      const ph = Math.round(h * dpr)
      if (cv.width !== pw) cv.width = pw
      if (cv.height !== ph) cv.height = ph
      const prev = viewportRef.current
      if (prev.w === w && prev.h === h && prev.dpr === dpr) return
      viewportRef.current = { w, h, dpr }
      send({ type: 'resize', width: w, height: h, dpr })
    })
    ro.observe(view)
    return () => ro.disconnect()
  }, [send])

  // Native wheel listener: React's onWheel is passive, and we need preventDefault
  // so the page scroll does not also scroll the panel.
  useEffect(() => {
    const cv = canvasRef.current
    if (!cv) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      const { x, y } = coords(e)
      send({ type: 'mouse', action: 'wheel', x, y, deltaX: e.deltaX, deltaY: e.deltaY })
    }
    cv.addEventListener('wheel', onWheel, { passive: false })
    return () => cv.removeEventListener('wheel', onWheel)
  }, [coords, send])

  const focusIme = useCallback(() => {
    imeRef.current?.focus({ preventScroll: true })
  }, [])

  // Esc closes the panel from anywhere inside it, like the terminal panel does. An Escape
  // somebody already claimed (defaultPrevented) stays theirs, and never during IME composition.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || imeActive(e)) return
      e.preventDefault()
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const onMouseMove = useCallback((e: React.MouseEvent<HTMLCanvasElement>) => {
    const { x, y } = coords(e)
    pendingMove.current = { x, y }
    if (moveRaf.current) return
    moveRaf.current = requestAnimationFrame(() => {
      moveRaf.current = 0
      const m = pendingMove.current
      pendingMove.current = null
      if (m) send({ type: 'mouse', action: 'move', x: m.x, y: m.y })
    })
  }, [coords, send])

  const onMouseDown = useCallback((e: React.MouseEvent<HTMLCanvasElement>) => {
    e.preventDefault()
    focusIme()
    const { x, y } = coords(e)
    pressedRef.current = true
    send({ type: 'mouse', action: 'down', x, y, button: buttonName(e.button) })
  }, [coords, focusIme, send])

  // Released on the window, not the canvas: letting go after dragging the mouse
  // outside the canvas must still send mouseReleased, or the page keeps the
  // button pressed.
  useEffect(() => {
    const onWindowUp = (e: MouseEvent) => {
      if (!pressedRef.current) return
      pressedRef.current = false
      const { x, y } = coords(e)
      send({ type: 'mouse', action: 'up', x, y, button: buttonName(e.button) })
    }
    window.addEventListener('mouseup', onWindowUp)
    return () => window.removeEventListener('mouseup', onWindowUp)
  }, [coords, send])

  const onKeyDown = useCallback((e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.nativeEvent.isComposing) return
    if (SPECIAL_KEYS.has(e.key)) {
      e.preventDefault()
      send({ type: 'key', key: e.key })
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
    send({ type: 'nav', url })
    imeRef.current?.blur()
    ;(document.activeElement as HTMLElement | null)?.blur()
  }, [address, send])

  const tabs = state.tabs || []

  return (
    <aside ref={panelRef} className={`terminal-panel browser-panel${dragging ? ' is-dragging' : ''}`}
      style={{ width: `${shownWidth}px` }} aria-label="内置浏览器">
      <div
        className={`terminal-resizer ${dragging ? 'is-dragging' : ''}`}
        role="separator"
        aria-orientation="vertical"
        aria-label="调整浏览器面板宽度"
        tabIndex={0}
        onPointerDown={onDragStart}
        onKeyDown={onResizerKey}
      />
      {/* One toolbar row: back / reload / address / new tab / close. The tab strip only
          appears when there is more than one tab, so a single-tab session stays one row. */}
      <div className="browser-bar">
        <button className="terminal-icon-btn" title="后退" aria-label="后退"
          onClick={() => send({ type: 'back' })}>
          <Icon as={ArrowLeft} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="刷新" aria-label="刷新"
          onClick={() => send({ type: 'reload' })}>
          <Icon as={RotateCw} size={ICON_SM} />
        </button>
        <form className="browser-address-form" onSubmit={submitAddress}>
          <input
            className="browser-address"
            value={address}
            placeholder="输入网址，回车打开"
            spellCheck={false}
            onFocus={() => { addressFocused.current = true }}
            onBlur={() => { addressFocused.current = false }}
            onChange={(e) => setAddress(e.target.value)}
          />
        </form>
        <button className="terminal-icon-btn" title="新建标签" aria-label="新建标签"
          onClick={() => send({ type: 'tab', action: 'new' })}>
          <Icon as={Plus} size={ICON_SM} />
        </button>
        <button className="terminal-icon-btn" title="关闭浏览器面板" aria-label="关闭浏览器面板"
          onClick={onClose}>
          <Icon as={X} size={ICON_SM} />
        </button>
      </div>

      {tabs.length > 1 ? (
        <div className="terminal-tabstrip browser-tabstrip" role="tablist" aria-label="浏览器标签">
          {tabs.map((tab) => (
            <div key={tab.id} className={`terminal-tab-wrap ${tab.active ? 'is-active' : ''}`}>
              <button role="tab" aria-selected={tab.active} className="terminal-tab"
                onClick={() => send({ type: 'tab', action: 'select', id: tab.id })}
                title={tab.title || tab.url}>
                <span className="terminal-tab-name">{tab.title || tab.url || '未命名'}</span>
              </button>
              <button className="terminal-tab-close" title="关闭标签" aria-label="关闭标签"
                onClick={() => send({ type: 'tab', action: 'close', id: tab.id })}>
                <Icon as={X} size={ICON_XS} />
              </button>
            </div>
          ))}
        </div>
      ) : null}

      <div className="browser-view" ref={viewRef}>
        <canvas
          ref={canvasRef}
          onMouseMove={onMouseMove}
          onMouseDown={onMouseDown}
        />
        <textarea
          ref={imeRef}
          className="browser-ime"
          aria-label="浏览器键盘输入"
          onKeyDown={onKeyDown}
          onPaste={onPaste}
          onCompositionEnd={(e) => { if (e.data) send({ type: 'text', text: e.data }) }}
        />
        {!connected ? <div className="browser-placeholder">正在连接浏览器…</div> : null}
      </div>
    </aside>
  )
}
