import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Ear, EarOff, ExternalLink, GripVertical, Keyboard, Mic, Send, X } from 'lucide-react'
import { Events } from '@wailsio/runtime'
import { ComputerService, type AskEvent, type ComputerBarStateVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { imeActive } from './lib'
import type { AgentEvent } from './types'

// 电脑操作的状态浮条 —— main.tsx 按查询参数挑中的第三个页面（desktop/computer_bar.go）。
//
// 布局从下往上生长（窗口贴底居中）：
//   1. 顶部动态信息区（有内容时出现）：实时显示 agent 中间输出的文字、待插入的 steer 队列与语音提示；
//   2. 浮条上方可折叠输入框（默认折叠）：点键盘图标展开，支持直接发送或运行中作为 steer 插入；
//   3. 底部主浮条胶囊：动态显示当前工具执行 / 电脑操作步骤、语音输入按钮（支持 ⌘⇧M）、
//      输入框开关、前后台切换、暂停 / 纠正 / 继续 / 停止 / 退出。

type VoiceUiState = 'idle' | 'preparing' | 'recording' | 'transcribing'

// 电脑模式常驻语音监听的状态（后端 voice:listen 事件 + VO 的 voiceListen 字段）。
type VoiceListenState = 'off' | 'starting' | 'listening' | 'speaking'

type ToolRun = {
  id: string
  name: string
  title: string
  done: boolean
  ok: boolean
}

const NOTICE_MS = 3500
const MAX_TOOL_PILLS = 3

function formatToolLabel(name: string, title?: string): string {
  const cleanTitle = (title || '').trim()
  switch (name) {
    case 'ComputerListWindows':
      return '查看窗口列表'
    case 'ComputerSnapshot': {
      const isShot = cleanTitle.includes('screenshot')
      const base = isShot ? '截取窗口画面' : '读取窗口结构'
      const clean = cleanTitle.replace(/\s*\((tree|screenshot)\)\s*$/, '').trim()
      return clean && clean !== 'tree' && clean !== 'screenshot' ? `${base} · ${clean}` : base
    }
    case 'ComputerLaunchApp':
      return cleanTitle ? `启动应用 · ${cleanTitle}` : '启动应用'
    case 'ComputerAct':
      return cleanTitle ? `操作窗口 · ${cleanTitle}` : '操作窗口'
    case 'ComputerHandoff':
      return cleanTitle ? `请求接管 · ${cleanTitle}` : '请求接管'
    case 'Read':
      return cleanTitle ? `读取文件 · ${cleanTitle}` : '读取文件'
    case 'Write':
      return cleanTitle ? `写入文件 · ${cleanTitle}` : '写入文件'
    case 'SendFile':
      return cleanTitle ? `发送文件 · ${cleanTitle}` : '发送文件'
    case 'AskUserQuestion':
      return '向你提问'
    case 'NotifyUser':
      return '发送通知'
    default:
      return cleanTitle ? `${name} · ${cleanTitle}` : name
  }
}

function errorText(err: unknown, fallback: string): string {
  if (typeof err === 'string' && err.trim()) return err
  if (err instanceof Error && err.message.trim()) return err.message
  return fallback
}

export default function ComputerBar() {
  const [st, setSt] = useState<ComputerBarStateVO | null>(null)
  const [busy, setBusy] = useState('')
  const [editing, setEditing] = useState(false)
  const [note, setNote] = useState('')
  const [bgError, setBgError] = useState('')

  // 可折叠的文字输入框（默认折叠）
  const [inputOpen, setInputOpen] = useState(false)
  const [draft, setDraft] = useState('')
  const composerRef = useRef<HTMLTextAreaElement | null>(null)
  const correctInputRef = useRef<HTMLInputElement | null>(null)
  // IME 组字中（中文/日文候选选择）：输入法确认候选那一记 Enter 在 WebKit 里可能已经
  // compositionEnd 且 isComposing=false，靠组字状态 + keyCode 229 一起拦住。
  const composingRef = useRef(false)

  // 实时 agent 执行与中间输出文字
  const [agentRunning, setAgentRunning] = useState(false)
  const [agentStatus, setAgentStatus] = useState('')
  const [agentDetail, setAgentDetail] = useState('')
  const [agentWaiting, setAgentWaiting] = useState('')
  const [tools, setTools] = useState<ToolRun[]>([])
  const [streamText, setStreamText] = useState('')
  const [turnError, setTurnError] = useState('')

  // 浮条内直接展开的提问答题卡（AskUserQuestion）
  const [pendingAsk, setPendingAsk] = useState<AskEvent | null>(null)
  const [askPicked, setAskPicked] = useState<Record<number, string[]>>({})
  const [askText, setAskText] = useState<Record<number, string>>({})
  const [askBusy, setAskBusy] = useState(false)
  const askKeyRef = useRef('')
  const askFocusedRef = useRef(false)

  // 语音输入状态、实时音量与瞬时提示
  const [voiceState, setVoiceState] = useState<VoiceUiState>('idle')
  const [voiceLevel, setVoiceLevel] = useState(0)
  const [notice, setNotice] = useState('')
  // 常驻语音监听（电脑模式自动开；不用按键，一开口就先按住操作）
  const [listenState, setListenState] = useState<VoiceListenState>('off')
  const [listenMuted, setListenMuted] = useState(false)

  const sessionRef = useRef('')
  // 工具开始后标记「下一次文字 delta 开启新一段」——上一句中间输出保留到下一句到来为止，
  // 避免模型输出一句话紧接着调工具时文字一闪而过、用户来不及看。
  const nextTextResetsRef = useRef(false)
  const textBoxRef = useRef<HTMLDivElement | null>(null)
  const stackRef = useRef<HTMLDivElement | null>(null)

  const applyPendingAsk = useCallback((ask: AskEvent | null) => {
    if (!ask || !ask.questions?.length) {
      if (askKeyRef.current !== '') {
        askKeyRef.current = ''
        setPendingAsk(null)
        setAskPicked({})
        setAskText({})
        setAskBusy(false)
      }
      return
    }
    const key = `${ask.sessionId}:${ask.toolId}`
    if (askKeyRef.current !== key) {
      askKeyRef.current = key
      setAskPicked({})
      setAskText({})
      setAskBusy(false)
      setInputOpen(false)
    }
    setPendingAsk(ask)
  }, [])

  const syncFromVO = useCallback((vo: ComputerBarStateVO) => {
    setSt(vo)
    const prevSid = sessionRef.current
    const nextSid = vo.sessionId || ''
    sessionRef.current = nextSid
    if (nextSid !== prevSid) {
      setStreamText('')
      setTools([])
      setTurnError('')
      nextTextResetsRef.current = false
      applyPendingAsk(null)
    }
    setAgentRunning(!!vo.agentRunning)
    setAgentStatus(vo.agentStatus || '')
    setAgentDetail(vo.agentDetail || '')
    setAgentWaiting(vo.agentWaiting || '')
    if (vo.pendingAsk && vo.pendingAsk.questions?.length) {
      applyPendingAsk(vo.pendingAsk)
    } else if (!vo.agentRunning || !vo.agentWaiting) {
      applyPendingAsk(null)
    }
    if (vo.voiceState) {
      setVoiceState(vo.voiceState as VoiceUiState)
      if (vo.voiceState !== 'recording') setVoiceLevel(0)
    }
    if (vo.voiceListen) {
      if (vo.voiceListen === 'off' || vo.voiceListen === 'starting' || vo.voiceListen === 'listening' || vo.voiceListen === 'speaking') {
        setListenState(vo.voiceListen)
      }
    }
    setListenMuted(!!vo.voiceListenMuted)
  }, [applyPendingAsk])

  const load = useCallback(async () => {
    try {
      const vo = await ComputerService.State()
      if (vo) syncFromVO(vo)
    } catch {
      /* 读不到就画上一帧；下一次事件会纠正 */
    }
  }, [syncFromVO])

  useEffect(() => {
    void load()
    const offBar = Events.On('computer:bar', (ev: { data?: ComputerBarStateVO }) => {
      if (ev?.data) {
        syncFromVO(ev.data)
        setBgError('')
      }
    })
    const offVoiceState = Events.On('voice:state', (ev: { data?: { state?: string } }) => {
      const s = ev?.data?.state
      if (s === 'idle' || s === 'preparing' || s === 'recording' || s === 'transcribing') {
        setVoiceState(s)
        if (s !== 'recording') setVoiceLevel(0)
      }
    })
    const offVoiceLevel = Events.On('voice:level', (ev: { data?: { level?: number } }) => {
      const level = ev?.data?.level
      if (typeof level === 'number') setVoiceLevel(Math.max(0, Math.min(1, level)))
    })
    const offVoiceListen = Events.On('voice:listen', (ev: { data?: { state?: string; muted?: boolean } }) => {
      const s = ev?.data?.state
      if (s === 'off' || s === 'starting' || s === 'listening' || s === 'speaking') {
        setListenState(s)
      }
      if (typeof ev?.data?.muted === 'boolean') setListenMuted(ev.data.muted)
    })
    const offVoiceNotice = Events.On('voice:notice', (ev: { data?: { message?: string } }) => {
      const msg = ev?.data?.message?.trim()
      if (msg) setNotice(msg)
    })
    const offAgentState = Events.On('agent:state', (ev: {
      data?: { sessionId?: string; status?: string; detail?: string; waiting?: string }
    }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current) return
      const s = d.status || ''
      setAgentStatus(s)
      setAgentDetail(d.detail || '')
      setAgentWaiting(d.waiting || '')
      setAgentRunning(s === 'thinking' || s === 'tool_running' || s === 'busy')
    })
    const offUserMessage = Events.On('agent:user_message', (ev: {
      data?: { sessionId?: string; steer?: boolean }
    }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current) return
      if (!d.steer) {
        // 新一轮用户指令开始：清掉上一轮残留的文字与工具记录。
        setStreamText('')
        setTools([])
        setTurnError('')
        nextTextResetsRef.current = false
      }
    })
    const offAgentTool = Events.On('agent:tool', (ev: {
      data?: { sessionId?: string; toolCallId?: string; name?: string; title?: string }
    }) => {
      const t = ev?.data
      if (!t?.sessionId || t.sessionId !== sessionRef.current || !t.name) return
      const id = t.toolCallId || ''
      const name = t.name
      const title = t.title || ''
      setTools((prev) => {
        const idx = id
          ? prev.findIndex((x) => x.id === id)
          : prev.findIndex((x) => x.name === name && !x.done)
        if (idx >= 0) {
          return prev.map((x, i) => (i === idx ? { ...x, title } : x))
        }
        return [...prev.slice(-(MAX_TOOL_PILLS - 1)), { id, name, title, done: false, ok: true }]
      })
    })
    const offAgentEvent = Events.On('agent:event', (ev: {
      data?: { sessionId?: string; event?: AgentEvent }
    }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current || !d.event) return
      const e = d.event
      switch (e.Type) {
        case 'text_delta': {
          const delta = e.TextDelta || ''
          if (!delta) return
          setAgentRunning(true)
          setTurnError('')
          if (nextTextResetsRef.current) {
            nextTextResetsRef.current = false
            setStreamText(delta)
          } else {
            setStreamText((prev) => prev + delta)
          }
          break
        }
        case 'thinking_delta':
          setAgentRunning(true)
          break
        case 'tool_call_start': {
          const name = e.ToolName || ''
          if (!name) return
          const id = e.ToolID || ''
          setAgentRunning(true)
          nextTextResetsRef.current = true
          setTools((prev) => {
            if (id && prev.some((x) => x.id === id)) return prev
            return [...prev.slice(-(MAX_TOOL_PILLS - 1)), { id, name, title: '', done: false, ok: true }]
          })
          break
        }
        case 'tool_result': {
          const id = e.ToolID || ''
          const name = e.ToolName || ''
          const ok = !e.ToolIsError
          setTools((prev) => {
            let matched = false
            const next = prev.map((x) => {
              if (!matched && ((id && x.id === id) || (!id && x.name === name && !x.done))) {
                matched = true
                return { ...x, done: true, ok }
              }
              return x
            })
            return next
          })
          break
        }
        case 'turn_complete':
          setAgentRunning(false)
          setTools((prev) => prev.map((x) => (x.done ? x : { ...x, done: true })))
          nextTextResetsRef.current = true
          applyPendingAsk(null)
          break
        case 'error':
          setAgentRunning(false)
          setTools((prev) => prev.map((x) => (x.done ? x : { ...x, done: true, ok: false })))
          nextTextResetsRef.current = true
          applyPendingAsk(null)
          break
        default:
          break
      }
    })
    const offAgentAsk = Events.On('agent:ask', (ev: { data?: AskEvent }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current || !d.questions?.length) return
      applyPendingAsk(d)
    })
    const offAgentAskAnswered = Events.On('agent:ask_answered', (ev: {
      data?: { sessionId?: string; kind?: string }
    }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current) return
      if (d.kind !== 'permission') {
        applyPendingAsk(null)
      }
    })
    const offAgentError = Events.On('agent:error', (ev: {
      data?: { sessionId?: string; error?: string; interrupted?: boolean }
    }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current) return
      setAgentRunning(false)
      applyPendingAsk(null)
      if (!d.interrupted && d.error) {
        setTurnError(d.error)
      }
    })
    const offAgentIdle = Events.On('agent:idle', (ev: { data?: { sessionId?: string } }) => {
      const d = ev?.data
      if (!d?.sessionId || d.sessionId !== sessionRef.current) return
      setAgentRunning(false)
      applyPendingAsk(null)
    })
    const onResetPos = () => {
      void ComputerService.ResetBarPosition().catch(() => {})
    }
    window.addEventListener('tachi:computerbar-reset-pos', onResetPos)
    return () => {
      window.removeEventListener('tachi:computerbar-reset-pos', onResetPos)
      offBar?.()
      offVoiceState?.()
      offVoiceLevel?.()
      offVoiceListen?.()
      offVoiceNotice?.()
      offAgentState?.()
      offUserMessage?.()
      offAgentTool?.()
      offAgentEvent?.()
      offAgentAsk?.()
      offAgentAskAnswered?.()
      offAgentError?.()
      offAgentIdle?.()
    }
  }, [load, syncFromVO, applyPendingAsk])

  const visible = !!(st && (st.mode || st.active || st.lingering))

  // 退出电脑模式且隐藏时，把折叠输入框、提问卡和残留文字收干净。
  useEffect(() => {
    if (!visible) {
      setInputOpen(false)
      setDraft('')
      setStreamText('')
      setTools([])
      setTurnError('')
      setNotice('')
      nextTextResetsRef.current = false
      applyPendingAsk(null)
    }
  }, [visible, applyPendingAsk])

  // 提问卡收起时（包括在主窗口或手机上已回答），若浮条刚为了输入文字拿过焦点，立刻还回去。
  useEffect(() => {
    if (!pendingAsk && askFocusedRef.current) {
      askFocusedRef.current = false
      void ComputerService.BlurBar().catch(() => {})
    }
  }, [pendingAsk])

  // 不再暂停了（继续 / 停止 / 序列已经结束）就收起纠正输入框。
  const paused = !!st?.paused
  useEffect(() => {
    if (!paused) {
      setEditing(false)
      setNote('')
    }
  }, [paused])

  const wasEditingRef = useRef(false)
  useEffect(() => {
    if (editing) {
      wasEditingRef.current = true
      void ComputerService.FocusBar().catch(() => {})
      correctInputRef.current?.focus()
    } else if (wasEditingRef.current) {
      wasEditingRef.current = false
      void ComputerService.BlurBar().catch(() => {})
    }
  }, [editing])

  // 展开输入框时让非激活浮条面板拿键盘焦点（不还原主窗口），并聚焦文本框；
  // 收起输入框（发送、按 Esc 或再次点击）时立刻交还键盘焦点给前台应用。
  const wasInputOpenRef = useRef(false)
  useEffect(() => {
    if (inputOpen) {
      wasInputOpenRef.current = true
      void ComputerService.FocusBar().catch(() => {})
      const raf = window.requestAnimationFrame(() => composerRef.current?.focus())
      return () => window.cancelAnimationFrame(raf)
    }
    if (wasInputOpenRef.current) {
      wasInputOpenRef.current = false
      void ComputerService.BlurBar().catch(() => {})
    }
  }, [inputOpen])

  // 文本框按内容自适应高度（最多 3 行）。
  useEffect(() => {
    const el = composerRef.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, 78)}px`
  }, [draft, inputOpen])

  // 中间输出文字流式增长时自动滚到最新一行。
  useEffect(() => {
    const el = textBoxRef.current
    if (el) el.scrollTop = el.scrollHeight
  }, [streamText])

  // Esc 在浮条上按层级收起：先收起纠正框 / 文字输入框；空闲时干净退出电脑模式并还原主窗口；
  // 执行或暂停中拦截掉，防止 AppKit NSPanel 默认把浮条窗口关掉。
  useEffect(() => {
    if (!visible) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || imeActive(e) || composingRef.current) return
      e.preventDefault()
      if (editing) {
        setEditing(false)
        return
      }
      if (inputOpen) {
        setInputOpen(false)
        return
      }
      if (st?.mode && !st.active && !st.paused && !agentRunning) {
        void ComputerService.ExitMode().catch(() => {})
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [visible, editing, inputOpen, st?.mode, st?.active, st?.paused, agentRunning])

  // 瞬时提示几秒后自动消退。
  useEffect(() => {
    if (!notice) return
    const t = window.setTimeout(() => setNotice(''), NOTICE_MS)
    return () => window.clearTimeout(t)
  }, [notice])

  // 按实际渲染高度动态通知后端调整浮条窗口高度（底部锚定、向上生长）。
  useEffect(() => {
    if (!visible) return
    const el = stackRef.current
    if (!el) return
    let last = 0
    const report = () => {
      const h = Math.max(44, Math.ceil(el.getBoundingClientRect().height))
      if (Math.abs(h - last) < 2) return
      last = h
      void ComputerService.ResizeBar(h).catch(() => {})
    }
    const ro = new ResizeObserver(report)
    ro.observe(el)
    report()
    return () => ro.disconnect()
  }, [visible])

  const act = useCallback(async (what: 'Pause' | 'Resume' | 'Stop' | 'StopTurn') => {
    setBusy(what)
    setBgError('')
    try {
      await ComputerService[what]()
    } finally {
      setBusy('')
    }
  }, [])

  const switchToBackground = useCallback(async () => {
    setBusy('Background')
    setBgError('')
    try {
      await ComputerService.SwitchToBackground()
    } catch (err) {
      setBgError(errorText(err, '切换后台失败'))
    } finally {
      setBusy('')
    }
  }, [])

  const switchToForeground = useCallback(async () => {
    setBusy('Foreground')
    setBgError('')
    try {
      await ComputerService.SwitchToForeground()
    } catch (err) {
      setBgError(errorText(err, '切回前台失败'))
    } finally {
      setBusy('')
    }
  }, [])

  const exitMode = useCallback(async () => {
    setBusy('Exit')
    setBgError('')
    try {
      await ComputerService.ExitMode()
    } finally {
      setBusy('')
    }
  }, [])

  const toggleVoice = useCallback(async () => {
    try {
      await ComputerService.ToggleVoiceInput()
    } catch (err) {
      setNotice(errorText(err, '语音输入不可用'))
    }
  }, [])

  const toggleListen = useCallback(async () => {
    try {
      await ComputerService.ToggleVoiceListen()
    } catch (err) {
      setNotice(errorText(err, '语音监听不可用'))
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

  const submitDraft = useCallback(async () => {
    const text = draft.trim()
    if (!text) return
    setDraft('')
    setInputOpen(false)
    if (!agentRunning && !paused) {
      setStreamText('')
      setTools([])
      setTurnError('')
      nextTextResetsRef.current = false
    }
    try {
      const res = await ComputerService.Send(text)
      if (res === 'queued') {
        setNotice(`已排队，将在下一步插入：${text}`)
      } else if (res === 'steered') {
        setNotice(`已插入：${text}`)
      } else if (res === 'corrected') {
        setNotice(`已纠正：${text}`)
      } else if (res && res !== 'sent') {
        setNotice(res)
      }
    } catch (err) {
      setNotice(errorText(err, '发送失败'))
    }
  }, [draft, agentRunning, paused])

  const clearQueuedSteers = useCallback(async () => {
    await ComputerService.ClearQueuedSteers().catch(() => {})
  }, [])

  const toggleAskOption = useCallback((qi: number, label: string, multi: boolean) => {
    setAskPicked((prev) => {
      const cur = prev[qi] || []
      if (!multi) {
        return { ...prev, [qi]: cur[0] === label ? [] : [label] }
      }
      return {
        ...prev,
        [qi]: cur.includes(label) ? cur.filter((x) => x !== label) : [...cur, label],
      }
    })
  }, [])

  const submitAsk = useCallback(async (decline: boolean) => {
    if (!pendingAsk || askBusy) return
    const questions = pendingAsk.questions || []
    let answers: Record<string, string> | null = null
    if (!decline) {
      const out: Record<string, string> = {}
      questions.forEach((q, qi) => {
        const parts = [...(askPicked[qi] || [])]
        const extra = (askText[qi] || '').trim()
        if (extra) parts.push(extra)
        if (parts.length > 0) {
          out[q.question] = parts.join(', ')
        }
      })
      answers = out
    }
    setAskBusy(true)
    askFocusedRef.current = false
    try {
      const res = await ComputerService.AnswerQuestion(pendingAsk.sessionId, answers)
      if (res && res !== 'ok') {
        setNotice(res)
        setAskBusy(false)
        return
      }
      applyPendingAsk(null)
    } catch (err) {
      setNotice(errorText(err, '提交回答失败'))
      setAskBusy(false)
    }
  }, [pendingAsk, askBusy, askPicked, askText, applyPendingAsk])

  // 提问卡打开时支持 ⌘↩ / Ctrl+↩ 快捷提交。
  useEffect(() => {
    if (!visible || !pendingAsk) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && !imeActive(e) && !composingRef.current) {
        e.preventDefault()
        void submitAsk(false)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [visible, pendingAsk, submitAsk])

  const runningTool = useMemo(() => {
    for (let i = tools.length - 1; i >= 0; i--) {
      if (!tools[i].done) return tools[i]
    }
    return null
  }, [tools])

  if (!visible || !st) {
    return <div className="computer-bar is-idle" />
  }

  const queuedSteers = st.queuedSteers || []
  const trimmedText = streamText.trim()
  const voiceKey = st.voiceHotkey || '⌘⇧M'
  const voiceTitle = voiceState === 'recording'
    ? `点击或按 ${voiceKey} 结束录音并发送`
    : voiceState === 'preparing'
      ? '正在连接麦克风…就绪后会响一声提示音'
      : voiceState === 'transcribing'
        ? '正在识别语音…'
        : `语音输入（${voiceKey}，操作期间不中断、作为插话插入）`

  const inBackground = !!(st.backgroundMode || st.onVirtualDisplay)
  const modeBtn = inBackground ? (
    <button
      className="computer-bar-btn"
      disabled={!!busy}
      onClick={() => void switchToForeground()}
      title="切回前台模式，把窗口从虚拟桌面搬回主屏"
    >
      {busy === 'Foreground' ? '切换中…' : '切前台'}
    </button>
  ) : st.canBackground ? (
    <button
      className="computer-bar-btn"
      disabled={!!busy}
      onClick={() => void switchToBackground()}
      title="切到后台模式，把当前窗口放到虚拟桌面并打开右侧电脑画面面板"
    >
      {busy === 'Background' ? '切换中…' : '切后台'}
    </button>
  ) : null

  const exitBtn = st.mode ? (
    <button
      className="computer-bar-btn"
      disabled={!!busy}
      onClick={() => void exitMode()}
      title="退出电脑模式，恢复常规对话并还原主窗口"
    >
      退出
    </button>
  ) : null

  const voiceBtn = st.voiceAvailable ? (
    <button
      className={`computer-bar-icon-btn${voiceState === 'recording' ? ' is-recording' : ''}${voiceState === 'preparing' || voiceState === 'transcribing' ? ' is-busy' : ''}`}
      disabled={voiceState === 'preparing' || voiceState === 'transcribing'}
      onClick={() => void toggleVoice()}
      title={voiceTitle}
      aria-label={voiceTitle}
    >
      <Icon as={Mic} size={ICON_SM} />
    </button>
  ) : null

  // 常驻监听按钮（那只耳朵）：开着一只耳朵 = 在听；变灰 = 静音。
  const listenTitle = listenMuted
    ? '语音监听已关闭：点击重新打开（直接说话即可，不用按键）'
    : listenState === 'speaking'
      ? '正在听你说话…说完自动执行（点击关闭）'
      : listenState === 'starting'
        ? '正在准备语音监听…'
        : listenState === 'listening'
          ? '语音监听开着：直接说话就行，一开口会先把它按住（点击关闭）'
          : '语音监听没开起来：点击重试'
  const listenOff = listenMuted || listenState === 'off'
  const listenBtn = st.voiceAvailable ? (
    <button
      className={`computer-bar-icon-btn${listenState === 'listening' ? ' is-listening' : ''}${listenState === 'speaking' ? ' is-listening is-speaking' : ''}${listenOff ? ' is-off' : ''}${listenState === 'starting' ? ' is-busy' : ''}`}
      onClick={() => void toggleListen()}
      title={listenTitle}
      aria-label={listenTitle}
    >
      <Icon as={listenOff ? EarOff : Ear} size={ICON_SM} />
    </button>
  ) : null

  const inputToggleBtn = st.mode ? (
    <button
      className={`computer-bar-icon-btn${inputOpen ? ' is-active' : ''}`}
      onClick={() => setInputOpen((v) => !v)}
      title={inputOpen ? '折叠文字输入框' : '展开文字输入框'}
      aria-label={inputOpen ? '折叠文字输入框' : '展开文字输入框'}
      aria-expanded={inputOpen}
    >
      <Icon as={Keyboard} size={ICON_SM} />
    </button>
  ) : null

  // 顶部信息区：中间输出文字、待插入 steer、语音状态条或错误提示。
  const showVoiceStrip = voiceState === 'recording' || voiceState === 'preparing' || voiceState === 'transcribing'
  // 常驻监听「正在听你说」那一行：单次录音的状态优先（两者不会同时出现）。
  const showListenStrip = listenState === 'speaking' && !showVoiceStrip
  const showFeed = !!(trimmedText || turnError || queuedSteers.length > 0 || showVoiceStrip || showListenStrip || notice)

  // 主浮条的实时状态文字
  let mainContent: JSX.Element
  if (bgError) {
    mainContent = <span className="computer-bar-main">{bgError}</span>
  } else if (paused) {
    mainContent = (
      <span className="computer-bar-main">
        {st.handoff ? '需要你处理：' : '已暂停：'}
        {st.reason || '等待你决定'}
      </span>
    )
  } else if (st.active) {
    mainContent = (
      <span className="computer-bar-main">
        正在操作：<strong>{st.app}</strong>
        {st.action ? <span className="computer-bar-step"> · {st.action}</span> : null}
      </span>
    )
  } else if (agentRunning) {
    if (agentWaiting) {
      mainContent = (
        <span className="computer-bar-main">
          <strong>{agentWaiting}</strong>
        </span>
      )
    } else if (runningTool) {
      mainContent = (
        <span className="computer-bar-main">
          正在执行：<strong>{formatToolLabel(runningTool.name, runningTool.title)}</strong>
        </span>
      )
    } else if (agentStatus === 'tool_running' && agentDetail) {
      mainContent = <span className="computer-bar-main">{agentDetail}</span>
    } else if (trimmedText && !nextTextResetsRef.current) {
      mainContent = <span className="computer-bar-main">正在输出…</span>
    } else {
      mainContent = <span className="computer-bar-main">{agentDetail || '思考中…'}</span>
    }
  } else {
    const label = st.lingering && st.app ? `电脑模式 · ${st.app}` : '电脑模式 · 待命'
    mainContent = <span className="computer-bar-main">{label}</span>
  }

  const barClass = [
    'computer-bar',
    paused ? 'is-paused' : '',
    !st.active && !agentRunning && st.mode ? 'is-standby' : '',
    !st.active && !agentRunning && !st.mode && st.lingering ? 'is-lingering' : '',
    !paused && (st.active || agentRunning) ? 'is-working' : '',
    voiceState === 'recording' ? 'is-recording' : '',
  ].filter(Boolean).join(' ')

  const stackClass = [
    'computer-bar-stack',
    paused ? 'is-paused' : '',
    pendingAsk ? 'is-asking' : '',
    voiceState === 'recording' ? 'is-recording' : '',
    !st.active && !agentRunning && !st.mode && st.lingering ? 'is-lingering' : '',
  ].filter(Boolean).join(' ')

  const askQuestions = pendingAsk?.questions || []

  return (
    <div className={stackClass} ref={stackRef}>
      {showFeed && (
        <div className="computer-bar-feed">
          {(showVoiceStrip || showListenStrip || notice) && (
            <div className={`computer-bar-banner${voiceState === 'recording' ? ' is-recording' : ''}${showListenStrip ? ' is-listening' : ''}`}>
              {voiceState === 'recording' ? (
                <>
                  <span className="computer-bar-rec-dot" aria-hidden="true" />
                  <span>正在录音… 再按 {voiceKey} 或点麦克风{agentRunning ? '作为插话插入' : '发送'}</span>
                  <span className="computer-bar-level" aria-hidden="true">
                    <span className="computer-bar-level-fill" style={{ width: `${Math.round(voiceLevel * 100)}%` }} />
                  </span>
                </>
              ) : voiceState === 'preparing' ? (
                <span>正在连接麦克风…就绪后会响一声提示音</span>
              ) : voiceState === 'transcribing' ? (
                <span>正在识别语音…</span>
              ) : showListenStrip ? (
                <>
                  <span className="computer-bar-listen-dot" aria-hidden="true" />
                  <span>正在听你说… 说完自动执行</span>
                </>
              ) : (
                <span>{notice}</span>
              )}
            </div>
          )}

          {queuedSteers.length > 0 && (
            <div className="computer-bar-steers">
              <span className="computer-bar-steer-tag">待插入</span>
              <span className="computer-bar-steer-text" title={queuedSteers.join(' / ')}>
                {queuedSteers.join(' / ')}
              </span>
              <button
                className="computer-bar-mini-close"
                onClick={() => void clearQueuedSteers()}
                title="取消待插入的插话"
                aria-label="取消待插入的插话"
              >
                <Icon as={X} size={ICON_XS} />
              </button>
            </div>
          )}

          {turnError && (
            <div className="computer-bar-error">
              <span>{turnError}</span>
              <button
                className="computer-bar-mini-close"
                onClick={() => setTurnError('')}
                title="关闭错误提示"
                aria-label="关闭错误提示"
              >
                <Icon as={X} size={ICON_XS} />
              </button>
            </div>
          )}

          {trimmedText && (
            <div className="computer-bar-output-wrap">
              <div className="computer-bar-output" ref={textBoxRef}>
                {trimmedText}
              </div>
              {!agentRunning && (
                <button
                  className="computer-bar-mini-close"
                  onClick={() => setStreamText('')}
                  title="收起输出文字"
                  aria-label="收起输出文字"
                >
                  <Icon as={X} size={ICON_XS} />
                </button>
              )}
            </div>
          )}
        </div>
      )}

      {pendingAsk && askQuestions.length > 0 && (
        <div className="computer-bar-ask" aria-label="Tachi 提问">
          <div className="computer-bar-ask-head">
            <span className="computer-bar-ask-title">
              Tachi 想确认{askQuestions.length > 1 ? ` ${askQuestions.length} 个问题` : '一件事'}
            </span>
            <button
              type="button"
              className="computer-bar-ask-link"
              onClick={() => void ComputerService.RevealMainWindow()}
              title="切回主窗口查看完整上下文并回答"
            >
              <span>去主窗口</span>
              <Icon as={ExternalLink} size={ICON_XS} />
            </button>
          </div>
          <div className="computer-bar-ask-body">
            {askQuestions.map((q, qi) => {
              const options = q.options || []
              const multi = !!q.multi_select
              const chosen = askPicked[qi] || []
              return (
                <div className="computer-bar-ask-q" key={qi}>
                  <div className="computer-bar-ask-qhead">
                    {q.header ? <span className="computer-bar-ask-chip">{q.header}</span> : null}
                    <span className="computer-bar-ask-question">{q.question}</span>
                    {multi ? <span className="computer-bar-ask-tag">可多选</span> : null}
                  </div>
                  {options.length > 0 && (
                    <div className="computer-bar-ask-options">
                      {options.map((o) => {
                        const on = chosen.includes(o.label)
                        return (
                          <button
                            type="button"
                            key={o.label}
                            className={`computer-bar-ask-option${on ? ' is-on' : ''}`}
                            disabled={askBusy}
                            title={o.description || ''}
                            onClick={() => toggleAskOption(qi, o.label, multi)}
                          >
                            <span className={`computer-bar-ask-mark ${multi ? 'is-box' : 'is-radio'}`}>
                              {on ? (multi ? '✓' : '●') : ''}
                            </span>
                            <span className="computer-bar-ask-option-text">
                              <span className="computer-bar-ask-label">{o.label}</span>
                              {o.description ? <span className="computer-bar-ask-desc">{o.description}</span> : null}
                            </span>
                          </button>
                        )
                      })}
                    </div>
                  )}
                  <input
                    className="computer-bar-ask-input"
                    value={askText[qi] || ''}
                    disabled={askBusy}
                    placeholder={options.length > 0 ? '补充说明或其他回答（可留空）' : '在此输入回答…'}
                    onFocus={() => {
                      askFocusedRef.current = true
                      void ComputerService.FocusBar().catch(() => {})
                    }}
                    onChange={(e) => setAskText((p) => ({ ...p, [qi]: e.target.value }))}
                    onCompositionStart={() => { composingRef.current = true }}
                    onCompositionEnd={() => { window.setTimeout(() => { composingRef.current = false }, 0) }}
                    onKeyDown={(e) => {
                      if (composingRef.current || imeActive(e)) return
                      if (e.key === 'Escape') {
                        e.preventDefault()
                        e.currentTarget.blur()
                        askFocusedRef.current = false
                        void ComputerService.BlurBar().catch(() => {})
                        return
                      }
                      if (e.key === 'Enter' && !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey) {
                        e.preventDefault()
                        void submitAsk(false)
                      }
                    }}
                  />
                </div>
              )
            })}
          </div>
          <div className="computer-bar-ask-actions">
            <span className="computer-bar-ask-hint">⌘↩ 提交</span>
            <button
              type="button"
              className="computer-bar-btn"
              disabled={askBusy}
              onClick={() => void submitAsk(true)}
            >
              跳过
            </button>
            <button
              type="button"
              className="computer-bar-btn primary"
              disabled={askBusy}
              onClick={() => void submitAsk(false)}
            >
              {askBusy ? '提交中…' : '提交'}
            </button>
          </div>
        </div>
      )}

      {inputOpen && (
        <div className="computer-bar-composer">
          <textarea
            ref={composerRef}
            className="computer-bar-textarea"
            rows={1}
            value={draft}
            placeholder={paused
              ? '输入纠正指令…（Enter 发送，Esc 折叠）'
              : agentRunning
                ? '输入插话内容，将在下一步插入…（Enter 插入，Esc 折叠）'
                : '告诉 Tachi 要做什么…（Enter 发送，Shift+Enter 换行，Esc 折叠）'}
            onChange={(e) => setDraft(e.target.value)}
            onCompositionStart={() => { composingRef.current = true }}
            onCompositionEnd={() => { window.setTimeout(() => { composingRef.current = false }, 0) }}
            onKeyDown={(e) => {
              if (composingRef.current || imeActive(e)) return
              if (e.key === 'Escape') {
                e.preventDefault()
                setInputOpen(false)
                return
              }
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                void submitDraft()
              }
            }}
          />
          <button
            className="computer-bar-btn primary computer-bar-send"
            disabled={!draft.trim()}
            onClick={() => void submitDraft()}
            title={paused ? '发送纠正' : agentRunning ? '作为插话插入' : '发送指令'}
          >
            <Icon as={Send} size={ICON_XS} />
            <span>{paused ? '纠正' : agentRunning ? '插话' : '发送'}</span>
          </button>
        </div>
      )}

      {paused && editing ? (
        <div className="computer-bar is-paused is-editing">
          <span
            className="computer-bar-grip"
            title="拖动移动浮条位置（双击还原默认位置）"
            aria-hidden="true"
          >
            <Icon as={GripVertical} size={ICON_XS} />
          </span>
          <span className="computer-bar-dot" aria-hidden="true" />
          <input
            ref={correctInputRef}
            className="computer-bar-input"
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
          <div className="computer-bar-actions">
            <button className="computer-bar-btn primary" disabled={!!busy || !note.trim()} onClick={() => void sendCorrection()}>发送</button>
            <button className="computer-bar-btn" disabled={!!busy} onClick={() => setEditing(false)}>取消</button>
          </div>
        </div>
      ) : (
        <div className={barClass}>
          <span
            className="computer-bar-grip"
            title="拖动移动浮条位置（双击还原默认位置）"
            aria-hidden="true"
          >
            <Icon as={GripVertical} size={ICON_XS} />
          </span>
          <span className="computer-bar-dot" aria-hidden="true" />
          <div className="computer-bar-text">{mainContent}</div>
          <div className="computer-bar-actions">
            {listenBtn}
            {voiceBtn}
            {inputToggleBtn}
            {agentWaiting && !pendingAsk && (
              <button
                className="computer-bar-btn primary"
                onClick={() => void ComputerService.RevealMainWindow()}
                title="还原主窗口处理审批或提问"
              >
                打开窗口
              </button>
            )}
            {modeBtn}
            {st.active ? (
              <>
                {paused ? (
                  <>
                    <button className="computer-bar-btn" disabled={!!busy} onClick={() => setEditing(true)} title="插一句话纠正它">纠正</button>
                    <button
                      className="computer-bar-btn primary"
                      disabled={!!busy}
                      onClick={() => void act('Resume')}
                      title={st.pauseHotkey ? `继续（${st.pauseHotkey}）` : '继续'}
                    >
                      继续
                    </button>
                  </>
                ) : (
                  <button
                    className="computer-bar-btn"
                    disabled={!!busy}
                    onClick={() => void act('Pause')}
                    title={st.pauseHotkey ? `暂停（${st.pauseHotkey}）` : '暂停'}
                  >
                    暂停
                  </button>
                )}
                <button
                  className="computer-bar-btn danger"
                  disabled={!!busy}
                  onClick={() => void act('Stop')}
                  title={st.stopHotkey ? `急停（${st.stopHotkey}）` : '急停'}
                >
                  停止
                </button>
              </>
            ) : agentRunning ? (
              <button className="computer-bar-btn danger" disabled={!!busy} onClick={() => void act('StopTurn')}>停止</button>
            ) : null}
            {exitBtn}
          </div>
          {(st.active || st.lingering) && st.stopHotkey ? (
            <span className="computer-bar-key" title="全局急停快捷键">{st.stopHotkey}</span>
          ) : null}
        </div>
      )}
    </div>
  )
}
