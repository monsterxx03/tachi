// Right-side 「电脑画面」 panel: live view of the virtual desktop the AI operates on.
//
// Frames are JPEG over the loopback websocket from ComputerService.ViewStreamURL() and get
// painted on a canvas. Nothing is sent back over the socket — the AI's actions are tools, and
// pause / resume / stop are the existing ComputerService bindings (same state machine the
// floating bar drives).

import { useCallback, useEffect, useRef, useState } from 'react'
import { X } from 'lucide-react'
import { Events } from '@wailsio/runtime'
import { ComputerService, type ComputerBarStateVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Icon, ICON_SM } from './icons'
import { clampPanelWidth as clampSharedWidth, imeActive, stepWidePanelWidth, widePanelRoom, WIDE_PANEL_MIN_WIDTH } from './lib'

const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, WIDE_PANEL_MIN_WIDTH)
const panelRoom = () => widePanelRoom()
const RECONNECT_MS = 1200
const RECONNECT_MAX_MS = 30000

type Phase = 'connecting' | 'open' | 'reconnecting'
type Level = 'standard' | 'hd'

type Props = {
  width: number
  onResizeCommit: (px: number) => void
  onClose: () => void
}

export function ComputerViewPanel({ width, onResizeCommit, onClose }: Props) {
  const panelRef = useRef<HTMLElement | null>(null)
  const composingRef = useRef(false)
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const [room, setRoom] = useState(() => panelRoom())
  const [dragging, setDragging] = useState(false)
  const [bar, setBar] = useState<ComputerBarStateVO | null>(null)
  const [phase, setPhase] = useState<Phase>('connecting')
  const [error, setError] = useState('')
  // 采集档位：标清 960×540@10 / 高清 1920×1080@15（服务端按档位重启采集）。
  const [level, setLevel] = useState<Level>('standard')
  const [busy, setBusy] = useState('')
  const [editing, setEditing] = useState(false)
  const [note, setNote] = useState('')
  const inputRef = useRef<HTMLInputElement | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const levelRef = useRef<Level>(level)
  useEffect(() => { levelRef.current = level }, [level])

  const shownWidth = clampPanelWidth(width, room)
  useEffect(() => { setRoom(panelRoom()) }, [width])
  useEffect(() => {
    const onResize = () => setRoom(panelRoom())
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [])

  // The floating bar's state is this panel's state too: read it once, then follow computer:bar.
  useEffect(() => {
    ComputerService.State().then((st) => setBar(st)).catch(() => { /* a missing state just means idle */ })
    const off = Events.On('computer:bar', (ev: { data?: ComputerBarStateVO }) => {
      if (ev?.data) setBar(ev.data)
    })
    return () => { off?.() }
  }, [])

  // Painting is serialized: a frame that arrives while the previous one is still decoding
  // replaces the pending slot instead of queuing up.
  const paintingRef = useRef(false)
  const pendingRef = useRef<ArrayBuffer | null>(null)
  const paint = useCallback(async (buf: ArrayBuffer) => {
    if (paintingRef.current) {
      pendingRef.current = buf
      return
    }
    paintingRef.current = true
    let current: ArrayBuffer | null = buf
    while (current) {
      try {
        const bmp = await createImageBitmap(new Blob([current], { type: 'image/jpeg' }))
        const cv = canvasRef.current
        if (cv) {
          if (cv.width !== bmp.width || cv.height !== bmp.height) {
            cv.width = bmp.width
            cv.height = bmp.height
          }
          cv.getContext('2d')?.drawImage(bmp, 0, 0)
        }
        bmp.close?.()
      } catch {
        /* a corrupt frame is skipped; the next one arrives shortly */
      }
      current = pendingRef.current
      pendingRef.current = null
    }
    paintingRef.current = false
  }, [])

  // 切换档位时把新档位发给服务端（连接还没好就等 onopen 那一下，见下面的 connect）。
  const chooseLevel = useCallback((next: Level) => {
    setLevel(next)
    const ws = wsRef.current
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: 'quality', level: next }))
    }
  }, [])

  useEffect(() => {
    let disposed = false
    let ws: WebSocket | null = null
    let retry: number | undefined
    // ViewStreamURL 被拒（没有屏幕录制权限、系统不支持…）多半是永久性的：指数退避，免得
    // 面板一直重试、服务端跟着一遍遍建/拆虚拟屏。连接断开的 onclose 仍按固定间隔重连。
    let rejectBackoff = RECONNECT_MS
    const connect = async () => {
      if (disposed) return
      try {
        const url = await ComputerService.ViewStreamURL()
        if (disposed) return
        const sock = new WebSocket(url)
        ws = sock
        wsRef.current = sock
        sock.binaryType = 'arraybuffer'
        sock.onopen = () => {
          if (disposed) return
          rejectBackoff = RECONNECT_MS
          setError('')
          setPhase('open')
          // 重连后把当前档位再说一遍（服务端也可能已经切过了，profile 消息会纠正）。
          sock.send(JSON.stringify({ type: 'quality', level: levelRef.current }))
        }
        sock.onmessage = (ev) => {
          if (typeof ev.data === 'string') {
            try {
              const msg = JSON.parse(ev.data) as { type?: string; message?: string; level?: string }
              if (msg?.type === 'error' && msg.message) setError(msg.message)
              if (msg?.type === 'profile' && (msg.level === 'standard' || msg.level === 'hd')) setLevel(msg.level)
            } catch {
              /* not every text frame is JSON — ignore */
            }
            return
          }
          void paint(ev.data as ArrayBuffer)
        }
        sock.onclose = () => {
          if (disposed) return
          setPhase('reconnecting')
          retry = window.setTimeout(() => { void connect() }, RECONNECT_MS)
        }
        sock.onerror = () => { /* onclose follows and drives the reconnect */ }
      } catch (err) {
        if (disposed) return
        // Wails 可能把一个普通字符串当错误拒绝——两种形状都认
        const msg = typeof err === 'string' ? err : err instanceof Error ? err.message : ''
        setError(msg || '电脑画面不可用')
        setPhase('reconnecting')
        retry = window.setTimeout(() => { void connect() }, rejectBackoff)
        rejectBackoff = Math.min(rejectBackoff * 2, RECONNECT_MAX_MS)
      }
    }
    void connect()
    return () => {
      disposed = true
      if (retry !== undefined) window.clearTimeout(retry)
      wsRef.current = null
      ws?.close()
    }
  }, [paint])

  const onDragStart = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    const panel = panelRef.current
    if (!panel) return
    const startX = e.clientX
    const startW = panel.getBoundingClientRect().width
    const maxW = panelRoom()
    let latest = clampPanelWidth(startW, maxW)
    setDragging(true)
    document.body.classList.add('is-resizing')
    const onMove = (ev: PointerEvent) => {
      latest = clampPanelWidth(startW + (startX - ev.clientX), maxW)
      panel.style.width = `${latest}px`
    }
    const detach = () => {
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', onUp)
      window.removeEventListener('pointercancel', onUp)
      document.body.classList.remove('is-resizing')
      setDragging(false)
    }
    const onUp = () => {
      detach()
      onResizeCommit(Math.round(latest))
    }
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', onUp)
    window.addEventListener('pointercancel', onUp)
  }, [onResizeCommit])

  const onResizerKey = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    e.preventDefault()
    onResizeCommit(stepWidePanelWidth(width, e.key === 'ArrowLeft' ? 1 : -1))
  }, [width, onResizeCommit])

  const paused = !!bar?.paused
  const idle = !bar?.active && !bar?.lingering
  useEffect(() => {
    if (!paused) {
      setEditing(false)
      setNote('')
    }
  }, [paused])
  useEffect(() => {
    if (editing) inputRef.current?.focus()
  }, [editing])

  const act = useCallback(async (what: 'Pause' | 'Resume' | 'Stop') => {
    setBusy(what)
    try {
      await ComputerService[what]()
    } finally {
      setBusy('')
    }
  }, [])

  const switchToForeground = useCallback(async () => {
    setBusy('Foreground')
    setError('')
    try {
      await ComputerService.SwitchToForeground()
    } catch (err) {
      const msg = typeof err === 'string' ? err : err instanceof Error ? err.message : ''
      setError(msg || '切回前台失败')
    } finally {
      setBusy('')
    }
  }, [])

  const exitMode = useCallback(async () => {
    setBusy('Exit')
    try {
      await ComputerService.ExitMode()
    } finally {
      setBusy('')
    }
  }, [])

  const sendCorrection = useCallback(async () => {
    const text = note.trim()
    if (!text) return
    setBusy('Correct')
    try {
      await ComputerService.Correct(text)
      setEditing(false)
      setNote('')
    } finally {
      setBusy('')
    }
  }, [note])

  const status = bar?.paused
    ? `${bar.handoff ? '需要你处理：' : '已暂停：'}${bar.reason || '等待你决定'}`
    : bar?.active
      ? `正在操作${bar.app ? `：${bar.app}` : ''}${bar.action ? ` · ${bar.action}` : ''}`
      : '空闲'

  return (
    <aside ref={panelRef} className={`terminal-panel computer-view-panel${dragging ? ' is-dragging' : ''}`}
      style={{ width: `${shownWidth}px` }} aria-label="电脑画面">
      <div
        className={`terminal-resizer ${dragging ? 'is-dragging' : ''}`}
        role="separator"
        aria-orientation="vertical"
        aria-label="调整电脑画面面板宽度"
        tabIndex={0}
        onPointerDown={onDragStart}
        onKeyDown={onResizerKey}
      />
      <div className="terminal-panel-head">
        <div className="terminal-panel-title">
          <span>电脑画面</span>
          <span className="computer-view-status">{status}</span>
        </div>
        <div className="terminal-panel-actions">
          {bar?.backgroundMode || bar?.onVirtualDisplay ? (
            <button
              className="btn"
              disabled={!!busy}
              title="切回前台模式，把虚拟屏幕上的窗口搬回主屏并关闭此面板"
              onClick={() => { void switchToForeground() }}
            >
              {busy === 'Foreground' ? '切换中…' : '切前台'}
            </button>
          ) : null}
          {bar?.mode ? (
            <button
              className="btn"
              disabled={!!busy}
              title="退出电脑模式，恢复常规对话工具"
              onClick={() => { void exitMode() }}
            >
              退出模式
            </button>
          ) : null}
          <button
            className="btn"
            title={level === 'hd' ? '当前高清（1920×1080），点击切回标清（960×540）' : '当前标清（960×540），点击切到高清（1920×1080）看清细节'}
            onClick={() => chooseLevel(level === 'hd' ? 'standard' : 'hd')}
          >
            {level === 'hd' ? '高清' : '标清'}
          </button>
          {paused ? (
            <>
              <button className="btn" title="插一句话纠正它" onClick={() => setEditing(true)}>纠正</button>
              <button
                className="btn"
                disabled={!!busy}
                title={bar?.pauseHotkey ? `继续（${bar.pauseHotkey}）` : '继续'}
                onClick={() => { void act('Resume') }}
              >
                继续
              </button>
            </>
          ) : (
            <button
              className="btn"
              disabled={!!busy || idle}
              title={bar?.pauseHotkey ? `暂停（${bar.pauseHotkey}）` : '暂停'}
              onClick={() => { void act('Pause') }}
            >
              暂停
            </button>
          )}
          <button
            className="btn"
            disabled={!!busy || idle}
            title={bar?.stopHotkey ? `急停（${bar.stopHotkey}）` : '急停'}
            onClick={() => { void act('Stop') }}
          >
            停止
          </button>
          <button className="terminal-icon-btn" title="关闭电脑画面" aria-label="关闭电脑画面" onClick={onClose}>
            <Icon as={X} size={ICON_SM} />
          </button>
        </div>
      </div>
      {paused && editing ? (
        <div className="computer-view-correct">
          <input
            ref={inputRef}
            className="computer-view-correct-input"
            value={note}
            placeholder="告诉它哪里不对、该怎么改…"
            disabled={!!busy}
            onChange={(e) => setNote(e.target.value)}
            onCompositionStart={() => { composingRef.current = true }}
            onCompositionEnd={() => { window.setTimeout(() => { composingRef.current = false }, 0) }}
            onKeyDown={(e) => {
              if (composingRef.current || imeActive(e)) return
              if (e.key === 'Enter') { e.preventDefault(); void sendCorrection() }
              if (e.key === 'Escape') { e.preventDefault(); setEditing(false) }
            }}
          />
          <button className="btn" disabled={!!busy || !note.trim()} onClick={() => void sendCorrection()}>发送</button>
          <button className="btn" disabled={!!busy} onClick={() => setEditing(false)}>取消</button>
        </div>
      ) : null}
      {error ? <div className="computer-view-error">{error}</div> : null}
      <div className="computer-view-body">
        <canvas ref={canvasRef} />
        {phase !== 'open' && !error ? <div className="computer-view-note">正在连接虚拟桌面…</div> : null}
      </div>
    </aside>
  )
}
