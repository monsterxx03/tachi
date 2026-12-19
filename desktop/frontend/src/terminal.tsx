// Right-side terminal panel: displays live colored output (rendered by
// libghostty-vt on the backend) for running background commands and recently
// finished terminal snapshots of the active session.
//
// Phase 1 is read-only observation + stop + copy/quote selection. It shares the
// right column with FileTreePanel and OneOffPanel (mutually exclusive).

import { memo, useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Check, Copy, Square, Terminal, X } from 'lucide-react'
import {
  AgentService,
  type TerminalEntryVO,
  type TerminalSnapshotVO,
} from '../bindings/github.com/monsterxx03/tachi/desktop'
import { useTasksChanged, useTerminalUpdated } from './agentEvents'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { clampPanelWidth as clampSharedWidth, copyText, panelRoom as panelRoomFor } from './lib'
import { SelectionAsk } from './selask'
import { CloseButton } from './viewer'

// Width bounds mirrored by desktop/agent_terminal.go (terminalPanelMinWidth / MaxWidth).
export const TERMINAL_PANEL_DEFAULT_WIDTH = 440
export const TERMINAL_PANEL_MIN_WIDTH = 320
const TERMINAL_PANEL_MAX_WIDTH = 1000
const TERMINAL_PANEL_KEY_STEP = 24

const panelRoom = () => panelRoomFor(TERMINAL_PANEL_MIN_WIDTH, TERMINAL_PANEL_MAX_WIDTH)
const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, TERMINAL_PANEL_MIN_WIDTH)

function statusBadge(status: string, running: boolean, exitCode: number): { text: string; tone: string } {
  if (running) return { text: '运行中', tone: 'is-running' }
  if (status === 'killed') return { text: '已停止', tone: 'is-stopped' }
  if (exitCode === 0) return { text: '已完成', tone: 'is-ok' }
  return { text: `退出 ${exitCode}`, tone: 'is-err' }
}

export const TerminalPanel = memo(function TerminalPanel({
  sessionId,
  selectedName,
  onSelectName,
  width,
  onResizeCommit,
  onStopProcess,
  onClose,
}: {
  sessionId: string
  selectedName: string
  onSelectName: (name: string) => void
  width: number
  onResizeCommit: (px: number) => void
  onStopProcess: (name: string) => Promise<void>
  onClose: () => void
}) {
  const [entries, setEntries] = useState<TerminalEntryVO[]>([])
  const [snapshot, setSnapshot] = useState<TerminalSnapshotVO | null>(null)
  const [stopping, setStopping] = useState(false)
  const [copied, setCopied] = useState(false)

  const panelRef = useRef<HTMLElement>(null)
  const screenRef = useRef<HTMLDivElement>(null)
  const stickBottomRef = useRef(true)
  const [dragging, setDragging] = useState(false)
  const [room, setRoom] = useState(panelRoom)

  useEffect(() => {
    const onWinResize = () => setRoom(panelRoom())
    window.addEventListener('resize', onWinResize)
    return () => window.removeEventListener('resize', onWinResize)
  }, [])

  const shownWidth = clampPanelWidth(width, room)

  const loadList = useCallback(async (sid: string) => {
    if (!sid) {
      setEntries([])
      return
    }
    try {
      const list = (await AgentService.ListSessionTerminals(sid)) || []
      setEntries(list)
      if (list.length > 0) {
        const stillThere = selectedName && list.some((e) => e.name === selectedName)
        if (!stillThere) onSelectName(list[0].name)
      } else {
        if (selectedName) onSelectName('')
        setSnapshot(null)
      }
    } catch {
      /* backend unavailable — keep current list */
    }
  }, [selectedName, onSelectName])

  const loadSnapshot = useCallback(async (sid: string, name: string) => {
    if (!sid || !name) {
      setSnapshot(null)
      return
    }
    try {
      const snap = await AgentService.GetTerminalSnapshot(sid, name)
      setSnapshot(snap ?? null)
    } catch {
      /* transient error */
    }
  }, [])

  // Initial load and reload on session switch.
  useEffect(() => {
    stickBottomRef.current = true
    setSnapshot(null)
    void loadList(sessionId)
  }, [sessionId, loadList])

  // Load snapshot whenever the selected terminal changes.
  useEffect(() => {
    stickBottomRef.current = true
    if (!selectedName) {
      setSnapshot(null)
      return
    }
    void loadSnapshot(sessionId, selectedName)
  }, [sessionId, selectedName, loadSnapshot])

  // Live updates pushed from Go (zero polling).
  useTerminalUpdated((sid, name) => {
    if (!sessionId || (sid && sid !== sessionId)) return
    if (!entries.some((e) => e.name === name)) {
      void loadList(sessionId)
    }
    if (!selectedName) {
      onSelectName(name)
      return
    }
    if (name === selectedName) {
      void loadSnapshot(sessionId, name)
    }
  })

  useTasksChanged((sid) => {
    if (!sessionId || (sid && sid !== sessionId)) return
    void loadList(sessionId)
    if (selectedName) void loadSnapshot(sessionId, selectedName)
  })

  // Auto-scroll to bottom when new output arrives unless the user scrolled up.
  useLayoutEffect(() => {
    const el = screenRef.current
    if (!el || !stickBottomRef.current) return
    el.scrollTop = el.scrollHeight
  }, [snapshot?.html, snapshot?.plain])

  const onScreenScroll = useCallback(() => {
    const el = screenRef.current
    if (!el) return
    const distFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
    stickBottomRef.current = distFromBottom <= 24
  }, [])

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

  const handleCopyPlain = useCallback(() => {
    if (!snapshot?.plain) return
    copyText(snapshot.plain)
    setCopied(true)
    window.setTimeout(() => setCopied(false), 1500)
  }, [snapshot?.plain])

  const handleStop = useCallback(async () => {
    if (!snapshot?.name || !snapshot.running || stopping) return
    setStopping(true)
    try {
      await onStopProcess(snapshot.name)
    } finally {
      setStopping(false)
      void loadList(sessionId)
      void loadSnapshot(sessionId, snapshot.name)
    }
  }, [snapshot, stopping, onStopProcess, loadList, loadSnapshot, sessionId])

  const handleDismiss = useCallback(async (name: string) => {
    if (!sessionId || !name) return
    const res = await AgentService.DismissSessionTerminal(sessionId, name)
    if (res !== 'ok') return
    const nextList = entries.filter((e) => e.name !== name)
    setEntries(nextList)
    if (selectedName === name) {
      if (nextList.length > 0) {
        onSelectName(nextList[0].name)
      } else {
        onSelectName('')
        setSnapshot(null)
      }
    }
  }, [sessionId, entries, selectedName, onSelectName])

  const activeBadge = snapshot ? statusBadge(snapshot.status, snapshot.running, snapshot.exitCode) : null

  return (
    <aside
      ref={panelRef}
      className="terminal-panel"
      style={{ width: `${shownWidth}px` }}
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
        <div className="terminal-panel-title">
          <Icon as={Terminal} size={ICON_SM} />
          <span>终端</span>
          {entries.length > 0 ? <span className="terminal-panel-count">{entries.length}</span> : null}
        </div>
        <div className="terminal-panel-actions">
          {snapshot?.plain ? (
            <button
              className="terminal-head-btn"
              onClick={handleCopyPlain}
              title="复制整理后的纯文本输出"
            >
              <Icon as={copied ? Check : Copy} size={ICON_XS} />
              <span>{copied ? '已复制' : '复制'}</span>
            </button>
          ) : null}
          {snapshot?.running ? (
            <button
              className="terminal-head-btn is-danger"
              onClick={() => void handleStop()}
              disabled={stopping}
              title={`停止 ${snapshot.name}`}
            >
              <Icon as={Square} size={ICON_XS} />
              <span>{stopping ? '停止中…' : '停止'}</span>
            </button>
          ) : snapshot ? (
            <button
              className="terminal-head-btn"
              onClick={() => void handleDismiss(snapshot.name)}
              title={`关闭已结束的终端 ${snapshot.name}`}
            >
              <Icon as={X} size={ICON_XS} />
              <span>关闭标签</span>
            </button>
          ) : null}
          <CloseButton onClose={onClose} />
        </div>
      </header>

      {entries.length > 1 ? (
        <div className="terminal-tabs" role="tablist" aria-label="本会话终端列表">
          {entries.map((entry) => {
            const active = entry.name === selectedName
            return (
              <div
                key={entry.name}
                className={`terminal-tab-wrap ${active ? 'is-active' : ''}`}
              >
                <button
                  role="tab"
                  aria-selected={active}
                  className="terminal-tab"
                  onClick={() => onSelectName(entry.name)}
                  title={entry.command}
                >
                  <span className={`terminal-tab-dot ${entry.running ? 'is-running' : entry.exitCode === 0 ? 'is-ok' : 'is-err'}`} />
                  <span className="terminal-tab-name">{entry.name}</span>
                </button>
                {!entry.running ? (
                  <button
                    className="terminal-tab-close"
                    onClick={() => void handleDismiss(entry.name)}
                    title={`关闭 ${entry.name}`}
                    aria-label={`关闭 ${entry.name}`}
                  >
                    <Icon as={X} size={ICON_XS} />
                  </button>
                ) : null}
              </div>
            )
          })}
        </div>
      ) : null}

      {snapshot ? (
        <>
          <div className="terminal-meta">
            <span className="terminal-meta-cmd" title={snapshot.command}>{snapshot.command}</span>
            {activeBadge ? (
              <span className={`terminal-status ${activeBadge.tone}`}>{activeBadge.text}</span>
            ) : null}
          </div>
          <div
            ref={screenRef}
            className="terminal-screen"
            onScroll={onScreenScroll}
          >
            <SelectionAsk hostRef={screenRef} source={`终端 ${snapshot.name}`} />
            {snapshot.html ? (
              <div
                className="terminal-html"
                dangerouslySetInnerHTML={{ __html: snapshot.html }}
              />
            ) : (
              <pre className="terminal-plain">{snapshot.plain || '（暂无输出）'}</pre>
            )}
          </div>
        </>
      ) : (
        <div className="terminal-empty">
          <div className="terminal-empty-title">当前会话还没有终端输出</div>
          <div className="terminal-empty-sub">
            AI 运行后台服务或耗时较长的命令时，实时彩色画面会显示在这里；跑完后也会保留最后画面方便回看。
          </div>
        </div>
      )}
    </aside>
  )
})
