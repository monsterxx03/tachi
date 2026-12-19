// Background tasks popover: what the current conversation is still running in
// the background (commands and async sub-agents), and the controls to stop one
// or all of them.
//
// The backend owns the truth (ProcessManager + BackgroundSubagentLister in
// desktop/agent_tasks.go). This panel never polls Go: the list refreshes on
// open, session switch, and `agent:tasks_changed`. Only the displayed uptime
// ticks locally once per second while the panel is open and non-empty.

import { useEffect, useState } from 'react'
import { X } from 'lucide-react'
import { Icon, ICON_SM } from './icons'
import type { PopoverPosition } from './popover'
import type { BackgroundTaskVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

function formatLiveUptime(startedAt: string, fallback: string | undefined, nowMs: number): string {
  const startMs = Date.parse(startedAt)
  if (!Number.isFinite(startMs)) return fallback || ''
  const sec = Math.max(0, Math.floor((nowMs - startMs) / 1000))
  if (sec < 60) return `${sec} 秒`
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min} 分`
  return `${Math.floor(min / 60)} 小时 ${min % 60} 分`
}

export function taskKey(t: Pick<BackgroundTaskVO, 'kind' | 'name'>): string {
  return `${t.kind}:${t.name}`
}

export function TasksPanel({
  tasks,
  stopping,
  stoppingAll,
  notice,
  onOpenTerminal,
  onStop,
  onStopAll,
  onClose,
  floating,
}: {
  tasks: BackgroundTaskVO[]
  stopping: Record<string, boolean>
  stoppingAll: boolean
  notice?: string
  onOpenTerminal?: (name: string) => void
  onStop: (task: BackgroundTaskVO) => void
  onStopAll: () => void
  onClose: () => void
  floating: PopoverPosition
}) {
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    if (tasks.length === 0) return
    setNow(Date.now())
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [tasks.length])

  // Same dismissal contract as MCPPanel / AgentsPanel / CronPanel: press outside
  // (excluding our own trigger button) or Escape closes the popover.
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || floating.isInside(t) || t.closest('.tasks-btn')) return
      onClose()
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [onClose, floating.isInside])

  return (
    <div className="popover-panel mcp-panel tasks-panel" ref={floating.panelRef} style={floating.style}>
      <div className="mcp-head">
        <span className="mcp-head-text">
          <span className="mcp-title">后台任务</span>
          <span className="mcp-total">
            {tasks.length > 0 ? `${tasks.length} 个运行中` : '当前会话没有在跑的任务'}
          </span>
        </span>
        {tasks.length > 0 && (
          <button
            className="tasks-stop-all"
            onClick={onStopAll}
            disabled={stoppingAll}
            title="停止本会话所有后台命令与子代理，并暂停自动唤醒"
          >
            {stoppingAll ? '停止中…' : '全部停止'}
          </button>
        )}
        <button className="mcp-close" onClick={onClose} title="关闭" aria-label="关闭">
          <Icon as={X} size={ICON_SM} />
        </button>
      </div>
      {notice ? <div className="tasks-notice">{notice}</div> : null}
      <div className="mcp-body">
        {tasks.length === 0 ? (
          <div className="tasks-empty">
            <div className="tasks-empty-title">当前没有在跑的后台任务</div>
            <div className="tasks-empty-sub">后台命令与异步子代理运行期间会列在这里，可随时单独停止。</div>
          </div>
        ) : (
          tasks.map((t) => {
            const key = taskKey(t)
            const busy = !!stopping[key] || stoppingAll
            const isSub = t.kind === 'subagent'
            return (
              <div className="tasks-row" key={key}>
                <div className="tasks-row-top">
                  <span className={`tasks-kind ${isSub ? 'is-subagent' : 'is-process'}`}>
                    {isSub ? '子代理' : '命令'}
                  </span>
                  <span className="tasks-name" title={t.name}>{t.name}</span>
                  <span className="tasks-uptime">{formatLiveUptime(t.startedAt, t.uptime, now)}</span>
                  {!isSub && onOpenTerminal ? (
                    <button
                      className="tasks-open-term"
                      onClick={() => onOpenTerminal(t.name)}
                      aria-label={`查看 ${t.name} 终端`}
                    >
                      终端
                    </button>
                  ) : null}
                  <button
                    className="tasks-stop"
                    onClick={() => onStop(t)}
                    disabled={busy}
                    aria-label={`停止 ${t.name}`}
                  >
                    {busy ? '停止中…' : '停止'}
                  </button>
                </div>
                {t.title ? (
                  <div className={`tasks-title ${isSub ? '' : 'is-mono'}`} title={t.title}>
                    {t.title}
                  </div>
                ) : null}
              </div>
            )
          })
        )}
      </div>
    </div>
  )
}
