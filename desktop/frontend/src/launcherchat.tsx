import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ArrowUpRight, ChevronRight, Pencil, ShieldAlert, Sparkles } from 'lucide-react'
import { Events } from '@wailsio/runtime'
import {
  AgentService,
  LauncherService,
  type QuickChatVO,
  type SessionMessage,
} from '../bindings/github.com/monsterxx03/tachi/desktop'
import type { AskEvent } from '../bindings/github.com/monsterxx03/tachi/desktop/models'
import { Icon, ICON_XS } from './icons'
import { buildTurns, imeActive, listNav } from './lib'
import { appendPartDelta, finishToolPart, pushPart, reconcileParts, updateToolPart } from './transcript'
import { MarkdownBlock } from './markdown'
import type { AgentEvent, Message, Part } from './types'

// The launcher's quick conversation — the panel's Tab.
//
// It is a real Tachi conversation wearing a small window: the same events, the same cards, the
// same words. What it deliberately does NOT do is the workspace's reading job (diffs, trees,
// plans) — those are one ⌘J away, and the design doc says why.
//
// Event filtering is by session id, not by "the last thing that happened": the main window and
// the phone are listening to the same stream, and a panel that applied whatever arrived would
// show another conversation's answer as its own.

const IDLE_MIN = 300

// The permission payload is a plain event body (desktop.PermissionEvent) — declared here rather
// than imported because the bindings only carry types a METHOD uses.
type PermissionEvent = {
  sessionId: string
  toolId: string
  toolName: string
  kind: string
  preview: string
}

export default function QuickChat({
  seed,
  seedNonce,
  active,
  onBack,
  onSize,
  onHide,
}: {
  /** The app list's text, carried over on the first Tab. */
  seed: string
  seedNonce: number
  /** True while this surface is the one on screen. */
  active: boolean
  onBack: () => void
  /** Asks the shell for a window height; the shell owns the width (it knows the mode). */
  onSize: (height: number) => void
  onHide: () => void
}) {
  const [chat, setChat] = useState<QuickChatVO | null>(null)
  const [turns, setTurns] = useState<Message[]>([])
  const [draft, setDraft] = useState('')
  const [running, setRunning] = useState(false)
  const [status, setStatus] = useState('')
  const [error, setError] = useState('')
  const [queued, setQueued] = useState('')
  const [perm, setPerm] = useState<PermissionEvent | null>(null)
  const [ask, setAsk] = useState<AskEvent | null>(null)
  const [copied, setCopied] = useState(false)
  const inputRef = useRef<HTMLTextAreaElement>(null)
  useEffect(() => {
    if (!copied) return
    const t = window.setTimeout(() => setCopied(false), 1200)
    return () => window.clearTimeout(t)
  }, [copied])
  useEffect(() => {
    const el = inputRef.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, 120)}px`
  }, [draft])
  const bodyRef = useRef<HTMLDivElement>(null)
  // The height is measured HERE, on the content, not on the scrolling box that holds it: the box
  // is the window minus its two fixed rows, so feeding that number back into the window height
  // shrinks it by the frame's own thickness on every pass — the panel ratcheted upwards a couple
  // of pixels at a time. Content height is a fact about the conversation, not about the frame.
  const contentRef = useRef<HTMLDivElement>(null)
  const sessionRef = useRef('')
  const appliedSeed = useRef(0)
  const queuedRef = useRef('')

  // ── Start: resume or create, then read the transcript back ─────────────────
  // One path for every way a conversation comes on screen: opening the panel, ⌘N, ⌘[/⌘], and
  // (later) any other jump. Two paths would drift on what a fresh view resets.
  // resetDraft is false for the panel's OWN open: the text the reader pressed Tab with is already
  // in the box by then, and clearing it here would wipe it a frame later (the load is async, so
  // this used to run AFTER the seed had landed).
  const loadChat = useCallback(async (vo: QuickChatVO, resetDraft = true) => {
    setChat(vo)
    setError(vo?.error || '')
    setPerm(null)
    setAsk(null)
    setRunning(!!vo?.running)
    if (resetDraft) setDraft('')
    setQueued('')
    queuedRef.current = ''
    sessionRef.current = vo?.sessionId || ''
    // A turn in flight (or a card waiting) may have happened while the panel was closed: no event
    // will repeat it, so the first frame comes from the conversation's own state.
    if (vo?.pending) {
      const p = vo.pending
      if (p.kind === 'permission') {
        setPerm({
          sessionId: vo.sessionId, toolId: p.toolId || '', toolName: p.toolName || '',
          kind: 'permission', preview: p.preview || '',
        })
      } else if (p.kind === 'ask') {
        setAsk({ sessionId: vo.sessionId, toolId: p.toolId || '', questions: p.questions || [] })
      }
    }
    if (!vo?.sessionId) {
      setTurns([])
      return
    }
    const page = await LauncherService.QuickPage(60).catch(() => null)
    setTurns(page ? buildTurns((page.messages || []) as SessionMessage[]) : [])
  }, [])

  useEffect(() => {
    let alive = true
    LauncherService.QuickChat()
      .then((vo) => { if (alive) void loadChat(vo, false) })
      .catch((err: unknown) => {
        if (alive) setError(messageOf(err) || '快捷对话没能打开')
      })
    return () => { alive = false }
  }, [loadChat])

  // Every Tab from the app list REPLACES the draft with what is in that box: the reader just typed
  // it, and keeping an older chat draft instead would silently answer a different question. An
  // empty app query replaces nothing.
  useEffect(() => {
    if (appliedSeed.current === seedNonce) return
    appliedSeed.current = seedNonce
    if (seed) setDraft(seed)
  }, [seedNonce, seed])

  useEffect(() => {
    if (active) inputRef.current?.focus()
  }, [active])

  // ── Live events ────────────────────────────────────────────────────────────
  useEffect(() => {
    const offEvent = Events.On('agent:event', (event) => {
      const d = event.data as { sessionId: string; event: AgentEvent }
      if (!d?.sessionId || d.sessionId !== sessionRef.current) return
      const ev = d.event
      switch (ev.Type) {
        case 'text_delta':
          setTurns((list) => patchLastAssistant(list, (m) => appendPartDelta(m, 'text', ev.TextDelta || '')))
          setRunning(true)
          break
        case 'thinking_delta':
          setRunning(true)
          break
        case 'tool_call_start':
          setTurns((list) => patchLastAssistant(list, (m) => pushPart(m, {
            type: 'tool', name: ev.ToolName, toolCallId: ev.ToolID, title: '', args: '',
            summary: '执行中…', ok: true, done: false,
          })))
          break
        case 'tool_result':
          setTurns((list) => patchLastAssistant(list, (m) => finishToolPart(
            m, ev.ToolID || '', ev.ToolName, ev.ToolResult,
            !ev.ToolIsError, ev.ToolDuration ? Math.round(ev.ToolDuration / 1e6) : undefined,
          )))
          break
        case 'turn_complete':
          setRunning(false)
          // The card has to learn it stopped too: the changes bar only shows on a finished turn
          // (`!m.running`), so a live turn used to show it only after a reload.
          setTurns((list) => patchLastAssistant(list, (m) => ({ ...m, running: false })))
          setStatus('')
          setPerm(null)
          setAsk(null)
          break
        case 'error': {
          setRunning(false)
          setStatus('')
          setPerm(null)
          setAsk(null)
          const interrupted = ev.Result?.ExitReason === 'interrupted' || ev.Result?.ExitReason === 'cancelled'
          if (!interrupted) {
            setTurns((list) => patchLastAssistant(list, (m) => ({ ...m, running: false })))
          }
          break
        }
        default:
          break
      }
    })

    const offTool = Events.On('agent:tool', (event) => {
      const t = event.data as {
        sessionId?: string; toolCallId?: string; name: string; title: string
        args: string
      }
      if (!t?.sessionId || t.sessionId !== sessionRef.current) return
      setTurns((list) => patchLastAssistant(list, (m) =>
        updateToolPart(m, t.toolCallId || '', t.name, t.title, t.args)))
    })

    // The turn's records, pushed when it ends (desktop/agent_turn.go emitTurnRecords): the card
    // is rebuilt from what the record says the turn was, because a dropped live event would
    // otherwise leave it 「执行中」 for good — and the panel is the screen most likely to miss one.
    const offRecorded = Events.On('agent:recorded', (event) => {
      const d = event.data as { sessionId?: string; messages?: SessionMessage[] }
      if (!d?.sessionId || d.sessionId !== sessionRef.current || !d.messages || d.messages.length === 0) return
      const fresh = [...buildTurns(d.messages)].reverse().find((m) => m.role === 'assistant')
      if (!fresh) return
      // Replace the panel's own card — never open one. patchLastAssistant would open an empty
      // assistant bubble when there is none, and a phantom bubble is worse than a stale card.
      setTurns((list) => {
        for (let i = list.length - 1; i >= 0; i--) {
          if (list[i].role !== 'assistant') continue
          // A running card is the next turn's placeholder: leave it alone (see agentEvents.ts).
          if (list[i].running) return list
          const next = [...list]
          next[i] = reconcileParts(list[i], fresh)
          return next
        }
        return list
      })
    })

    const offState = Events.On('agent:state', (event) => {
      const st = event.data as { sessionId?: string; status?: string; detail?: string; waiting?: string }
      if (!st?.sessionId || st.sessionId !== sessionRef.current) return
      const busy = st.status === 'thinking' || st.status === 'tool_running' || st.status === 'busy'
      setRunning(busy)
      setStatus(st.detail || '')
    })

    // The words for a failed turn come from agent:error (the raw event carries only the exit
    // reason). A stop is not an error: nothing to say, the transcript already shows where it ended.
    const offError = Events.On('agent:error', (event) => {
      const d = event.data as { sessionId?: string; error?: string; interrupted?: boolean } | undefined
      if (!d?.sessionId || d.sessionId !== sessionRef.current || d.interrupted) return
      setError(d.error || '这一轮出错了')
    })

    const offPerm = Events.On('agent:permission', (event) => {
      const p = event.data as PermissionEvent | undefined
      if (!p?.sessionId || p.sessionId !== sessionRef.current) return
      setPerm(p)
    })

    const offAsk = Events.On('agent:ask', (event) => {
      const a = event.data as AskEvent | undefined
      if (!a?.sessionId || a.sessionId !== sessionRef.current) return
      setAsk(a)
    })

    const offAnswered = Events.On('agent:ask_answered', (event) => {
      const a = event.data as { sessionId?: string; kind?: string } | undefined
      if (!a?.sessionId || a.sessionId !== sessionRef.current) return
      if (a.kind === 'permission') setPerm(null)
      else setAsk(null)
    })

    return () => { offEvent?.(); offTool?.(); offRecorded?.(); offState?.(); offError?.(); offPerm?.(); offAsk?.(); offAnswered?.() }
  }, [])

  // The window hugs the conversation: a short answer is a short panel, and a long one stops at
  // the ceiling and scrolls.
  useEffect(() => {
    const el = contentRef.current
    if (!el) return
    let last = 0
    const ask = () => {
      // + the two fixed rows and the panel's own 2px frame.
      const h = el.getBoundingClientRect().height + 58 + 34 + 2
      const next = Math.max(IDLE_MIN, Math.min(600, Math.ceil(h)))
      // A pixel of jitter is not worth a window resize: a resize reflows the text, which can
      // change the measured height again, and that loop is visible as a shimmer.
      if (Math.abs(next - last) < 2) return
      last = next
      onSize(next)
    }
    const ro = new ResizeObserver(ask)
    ro.observe(el)
    ask()
    return () => ro.disconnect()
  }, [onSize])

  useEffect(() => {
    bodyRef.current?.scrollTo({ top: bodyRef.current.scrollHeight })
  }, [turns, status])

  // A card takes the keyboard while it is up; when it is answered the box gets it back, so the
  // next thing typed is the follow-up rather than nothing.
  useEffect(() => {
    if (!perm && !ask && active) inputRef.current?.focus()
  }, [perm, ask, active])

  // ── Sending ────────────────────────────────────────────────────────────────
  const sendText = useCallback((text: string, opts?: { steer?: boolean }) => {
    const id = sessionRef.current
    if (!id || !text.trim()) return
    setError('')
    if (opts?.steer) {
      AgentService.Steer(id, text, '').then((res) => {
        if (res && res !== 'ok') setError(res)
      }).catch((e: unknown) => setError(messageOf(e)))
      return
    }
    setTurns((list) => [
      ...list,
      { id: `u-${Date.now()}`, role: 'user', text },
      { id: `a-${Date.now()}`, role: 'assistant', parts: [], running: true },
    ])
    setRunning(true)
    AgentService.SendMessage(id, text, '').then((res) => {
      if (res && res !== 'ok') {
        setRunning(false)
        setError(res)
        setTurns((list) => patchLastAssistant(list, (m) => ({ ...m, running: false })))
      }
    }).catch((e: unknown) => {
      setRunning(false)
      setError(messageOf(e))
      setTurns((list) => patchLastAssistant(list, (m) => ({ ...m, running: false })))
    })
  }, [])

  const submit = useCallback(() => {
    const text = draft.trim()
    if (!text) return
    setDraft('')
    if (running) {
      queuedRef.current = text
      setQueued(text)
      return
    }
    sendText(text)
  }, [draft, running, sendText])

  // A queued message is the one thing a completed turn owes the reader.
  useEffect(() => {
    if (running || !queuedRef.current) return
    const next = queuedRef.current
    queuedRef.current = ''
    setQueued('')
    sendText(next)
  }, [running, sendText])

  // Three answers, the same three the window's card offers: once, for this conversation, never.
  // 「本会话都允许」 is the AGENT's own session grant (AllowAllAsksForSession) plus the session
  // record's SkipApproval — the same 「无需审批」 mode the status bar shows, kept across a restart —
  // not a rule written to a file: a 760px panel must never edit the policy it is being judged by.
  const answerPerm = (decision: 'allow_once' | 'allow_session' | 'deny') => {
    if (!perm) return
    AgentService.AnswerPermission(perm.sessionId, perm.toolId, decision)
      .then(() => setPerm(null))
      .catch(() => setPerm(null))
  }

  const answerAsk = (answers: Record<string, string>) => {
    if (!ask) return
    setAsk(null)
    AgentService.AnswerQuestion(ask.sessionId, answers, {}).catch(() => {})
  }

  // ⌘R re-asks the last question: truncate the conversation back to before that turn (files are
  // NOT restored — the answer is being rewritten, not undone) and send the same words again. The
  // rewind is the window's own machinery, so a quick conversation cannot drift from it.
  const regenerate = async () => {
    const id = sessionRef.current
    if (!id) return
    if (running) {
      setError('这一轮还在跑，先按 ⌘. 停下再重答')
      return
    }
    const turnsList = await AgentService.RewindTurns(id).catch(() => null)
    const last = [...(turnsList || [])].reverse().find((t) => (t.userText || '').trim() !== '')
    if (!last) {
      setError('这一段没有可以重答的提问')
      return
    }
    const res = await AgentService.ApplyRewind(id, last.turn, true).catch((e: unknown) => String(e))
    if (res !== 'ok') {
      setError(res || '重答失败')
      return
    }
    const page = await LauncherService.QuickPage(60).catch(() => null)
    if (page) setTurns(buildTurns((page.messages || []) as SessionMessage[]))
    sendText(last.userText || '')
  }

  const newChat = () => {
    LauncherService.QuickNew()
      .then((vo) => { void loadChat(vo); inputRef.current?.focus() })
      .catch((e: unknown) => setError(messageOf(e)))
  }

  // Walking the recent conversations. The backend answers with the one already on screen when
  // there is nothing further, and an id that did not change must not be reloaded: a no-op is the
  // whole signal at the ends, and re-reading would flash the transcript for nothing.
  const step = (older: boolean) => {
    const call = older ? LauncherService.QuickOlder() : LauncherService.QuickNewer()
    call.then((vo) => {
      if (!vo?.sessionId || vo.sessionId === sessionRef.current) return
      void loadChat(vo)
    }).catch(() => {})
  }

  const promote = () => {
    LauncherService.QuickPromote().then((res) => {
      if (res && res !== 'ok') setError(res)
    }).catch((e: unknown) => setError(messageOf(e)))
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (imeActive(e)) {
      if (e.key === 'Tab') e.preventDefault()
      return
    }
    // A card inside already acted on this key (and prevented the default): the panel must not
    // act on it a second time — Esc that denies a permission must not also close the panel.
    if (e.defaultPrevented) return
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter' && perm) {
      e.preventDefault()
      answerPerm('allow_session')
      return
    }
    if (e.metaKey || e.ctrlKey) {
      switch (e.key.toLowerCase()) {
        case 'j':
          e.preventDefault()
          promote()
          return
        case 'n':
          e.preventDefault()
          newChat()
          return
        case 'r':
          e.preventDefault()
          void regenerate()
          return
        case '[':
          e.preventDefault()
          step(true)
          return
        case ']':
          e.preventDefault()
          step(false)
          return
        case '.':
          e.preventDefault()
          LauncherService.QuickStop().catch(() => {})
          return
        default:
          break
      }
    }
    if (e.key === 'Escape') {
      e.preventDefault()
      if (perm) {
        answerPerm('deny')
        return
      }
      if (ask) {
        setAsk(null)
        AgentService.AnswerQuestion(ask.sessionId, {}, {}).catch(() => {})
        return
      }
      onHide()
      return
    }
    if (e.key === 'Tab') {
      e.preventDefault()
      onBack()
    }
  }

  const placeholder = perm
    ? '等你授权（⌘⏎ 允许 · esc 拒绝）'
    : ask
      ? '等你回答下面的问题'
      : running
        ? '继续追问会排队到这一轮之后；⌘⏎ 立刻插话'
        : '问点什么，会用这里工作目录里的文件'

  return (
    <div className="launcher-panel launcher-chat" onKeyDown={onKeyDown}>
      <div className="launcher-input-row">
        <span className="launcher-glyph launcher-glyph-chat" aria-hidden>
          <Icon as={Sparkles} size={16} />
        </span>
        <textarea
          ref={inputRef}
          rows={1}
          className="launcher-input launcher-chat-input"
          style={{ resize: 'none', overflowY: 'auto', maxHeight: 120, lineHeight: 1.45 }}
          placeholder={placeholder}
          autoComplete="off"
          autoCorrect="off"
          autoCapitalize="off"
          value={draft}
          readOnly={!!perm || !!ask}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (imeActive(e)) return
            if (e.key === 'Enter' && perm) {
              e.preventDefault()
              answerPerm(e.metaKey || e.ctrlKey ? 'allow_session' : 'allow_once')
              return
            }
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              if ((e.metaKey || e.ctrlKey) && running) {
                const text = draft.trim()
                if (!text) return
                setDraft('')
                sendText(text, { steer: true })
                return
              }
              submit()
            }
          }}
        />
        <span className="launcher-mode-chip">{chat?.resumed ? '接着上次' : '新对话'}</span>
      </div>

      <div className="launcher-chat-body" ref={bodyRef}>
        <div className="launcher-chat-content" ref={contentRef}>
        {turns.length === 0 && !error ? (
          <div className="launcher-chat-empty">
            <div className="launcher-chat-hi">问吧，我在。</div>
            <div className="launcher-chat-sub">
              可以读 <b>{chat?.workspace || '工作目录'}</b> 里的文件、跑命令、查网页；要动手的事我会先问你。
            </div>
          </div>
        ) : null}

        {turns.map((m, i) => (
          <ChatTurn
            key={m.id}
            m={m}
            workDir={chat?.workspace || ''}
            last={i === turns.length - 1}
            onOpenMain={promote}
          />
        ))}

        {error ? <div className="launcher-chat-error" role="status">{error}</div> : null}
        {running && !error ? (
          <div className="launcher-chat-status">
            <span className="launcher-spin" aria-hidden />
            {status || '正在想…'}
          </div>
        ) : null}

        {perm ? (
          <PermissionCard perm={perm} onAnswer={answerPerm} />
        ) : null}
        {ask ? (
          <QuestionCard ask={ask} onSubmit={answerAsk} onSkip={() => {
            setAsk(null)
            AgentService.AnswerQuestion(ask.sessionId, {}, {}).catch(() => {})
          }} />
        ) : null}

        {!running && !error && turns.length > 0 ? (
          <div className="launcher-chat-actions">
            <button type="button" onClick={() => { if (copyAnswer(turns)) setCopied(true) }}>
              {copied ? '已复制' : '复制回答'}
            </button>
            <button type="button" onClick={promote}>
              <span>在主窗口继续</span>
              <Icon as={ArrowUpRight} size={12} />
            </button>
            <button type="button" onClick={newChat}>新对话</button>
          </div>
        ) : null}
        </div>
      </div>

      <div className="launcher-hint">
        {queued ? (
          <span className="launcher-chat-queued">排队中：{queued}</span>
        ) : perm ? (
          <span className="launcher-chat-wait">等你授权</span>
        ) : ask ? (
          <span className="launcher-chat-wait">等你回答</span>
        ) : (
          <span>
            <kbd>⏎</kbd> 发送
            {running ? <> <kbd>⌘.</kbd> 停止</> : <> <kbd>⌘R</kbd> 重答</>}
            {' '}<kbd>⌘[</kbd> 上一段 <kbd>⇥</kbd> 返回应用 <kbd>esc</kbd> 关闭
          </span>
        )}
        <span className="launcher-chat-meta">
          {chat?.workspace || ''} <span className="launcher-dot">·</span> <kbd>⌘J</kbd> 在主窗口继续
        </span>
      </div>
    </div>
  )
}

// ── One turn ────────────────────────────────────────────────────────────────

function ChatTurn({ m, workDir, last, onOpenMain }: {
  m: Message
  workDir: string
  /** Only the newest turn carries the changes bar: an older one's summary is history, and a
      column of them would be a diff log nobody asked for. */
  last: boolean
  onOpenMain: () => void
}) {
  if (m.role === 'user') return <UserBubble text={m.text || ''} />
  const changes = last && !m.running ? collectChanges(m.parts) : null
  return (
    <div className="launcher-msg-assistant">
      {blocksOf(m.parts || []).map((b, i) => (
        b.tool
          ? <ToolGroup key={i} parts={b.tool} />
          : <PartView key={i} part={b.part} workDir={workDir} />
      ))}
      {changes ? <ChangesBar sum={changes} onOpenMain={onOpenMain} /> : null}
    </div>
  )
}

// turnChanges sums what this turn's tool calls changed, one entry per FILE (a file edited twice
// is one row with the LAST counts — the same rule the window's footer follows).
function collectChanges(parts?: Part[]): { added: number; removed: number; paths: string[] } | null {
  const byPath = new Map<string, { added: number; removed: number }>()
  for (const p of parts || []) {
    if (p.type !== 'tool' || !p.change?.path) continue
    byPath.set(p.change.path, { added: p.change.added, removed: p.change.removed })
  }
  if (byPath.size === 0) return null
  let added = 0
  let removed = 0
  for (const c of byPath.values()) {
    added += c.added
    removed += c.removed
  }
  return { added, removed, paths: [...byPath.keys()].sort() }
}

// ChangesBar is the whole of what the panel says about edits: how many files, how much, and a way
// to go look. The diff itself is never rendered here — a 760px column cannot show a patch and a
// conversation at once, and half a diff is worse than a link.
function ChangesBar({ sum, onOpenMain }: {
  sum: { added: number; removed: number; paths: string[] }
  onOpenMain: () => void
}) {
  const names = sum.paths.slice(0, 3).map((p) => p.split('/').pop()).join(' · ')
  const more = sum.paths.length > 3 ? ` 等 ${sum.paths.length} 个` : ''
  return (
    <div className="launcher-diffbar">
      <span className="launcher-diff-pencil" aria-hidden><Icon as={Pencil} size={12} /></span>
      <span>{sum.paths.length} 个文件</span>
      <span className="launcher-diff-add">+{sum.added}</span>
      <span className="launcher-diff-del">−{sum.removed}</span>
      <span className="launcher-diff-files" title={sum.paths.join('\n')}>{names}{more}</span>
      <button type="button" className="launcher-diff-open" onClick={onOpenMain}>
        <span>在主窗口看改动</span>
        <Icon as={ChevronRight} size={12} />
      </button>
    </div>
  )
}

// UserBubble folds a long paste. Ten lines is the same threshold the design doc picked: pasting a
// stack trace is normal here, and a bubble that swallows the whole panel is not.
function UserBubble({ text }: { text: string }) {
  const [open, setOpen] = useState(false)
  const long = text.split('\n').length > 10
  return (
    <div className="launcher-msg-user">
      <div className="launcher-bubble" data-clamped={long && !open}>
        {text}
        {long ? (
          <button type="button" className="launcher-expand" onClick={() => setOpen((v) => !v)}>
            {open ? '收起' : '展开'}
          </button>
        ) : null}
      </div>
    </div>
  )
}

function PartView({ part, workDir }: { part: Part; workDir: string }) {
  if (part.type === 'text') {
    if (!part.text) return null
    return <MarkdownBlock text={part.text} workDir={workDir} />
  }
  if (part.type === 'notice') {
    return <div className="launcher-tool-note">{part.label}</div>
  }
  return null
}

// A block is a run of calls, or one non-call part. Consecutive calls become ONE row with a count:
// a turn that reads six files must not draw six boxes in a 760px column — the reader is following
// the answer, not the audit trail, and the main window is where the audit trail lives.
type Block = { tool: Part[]; part?: undefined } | { part: Part; tool?: undefined }

function blocksOf(parts: Part[]): Block[] {
  const out: Block[] = []
  for (const p of parts) {
    if (p.type !== 'tool') {
      out.push({ part: p })
      continue
    }
    const last = out[out.length - 1]
    if (last && last.tool) last.tool.push(p)
    else out.push({ tool: [p] })
  }
  return out
}

// TOOL_ROWS_IN_PANEL is how many calls of one round are worth drawing here. Past it the row says
// how many are left: the panel's job is "what is it doing", and eight names is already more than
// that. A FAILED call is always drawn, wherever it falls — hiding a failure behind a count is the
// one thing this fold must never do.
const TOOL_ROWS_IN_PANEL = 8

function ToolGroup({ parts }: { parts: Part[] }) {
  if (parts.length === 1) return <ToolRow part={parts[0]} />
  const total = parts.reduce((n, p) => n + (p.durationMs || 0), 0)
  const rows: Part[] = []
  let rest = 0
  for (const p of parts) {
    const failed = p.done && p.ok === false
    if (rows.length < TOOL_ROWS_IN_PANEL || failed) rows.push(p)
    else rest++
  }
  return (
    <div className="launcher-tools">
      <div className="launcher-tools-head">
        <span>{parts.length} 个调用</span>
        {total > 0 ? <span className="launcher-tools-time">· {(total / 1000).toFixed(1)}s</span> : null}
      </div>
      {rows.map((p, i) => <ToolRow key={i} part={p} />)}
      {rest > 0 ? <div className="launcher-tools-more">还有 {rest} 个，去主窗口看</div> : null}
    </div>
  )
}

function ToolRow({ part }: { part: Part }) {
  return (
    <div className="launcher-tool" data-running={!part.done} data-failed={part.done && !part.ok}>
      <span className="launcher-tool-dot" aria-hidden />
      <span className="launcher-tool-name">{part.name}</span>
      <span className="launcher-tool-arg">{part.title || toolLine(part)}</span>
    </div>
  )
}

// toolLine is the last resort when the backend's summary is missing: the name alone is still more
// useful than an empty row.
function toolLine(part: Part): string {
  if (part.done && part.ok === false) return '失败了'
  return part.done ? '' : '执行中…'
}

// PermissionCard is the parked-decision card. Three keys, and none of them is "always allow":
// the rules live in a file, and a button that quietly edits it from a 760px panel is how a
// permission model stops being explainable.
function PermissionCard({ perm, onAnswer }: {
  perm: PermissionEvent
  onAnswer: (decision: 'allow_once' | 'allow_session' | 'deny') => void
}) {
  const [lines, ...rest] = (perm.preview || '').split('\n')
  const rule = rest.join(' ').trim()
  return (
    <div className="launcher-card launcher-card-perm">
      <div className="launcher-card-head">
        <Icon as={ShieldAlert} size={ICON_XS} />
        <span>等你授权 · {perm.toolName}</span>
      </div>
      {lines ? <div className="launcher-cmd">{lines}</div> : null}
      {rule ? <div className="launcher-card-note">{rule}</div> : null}
      <div className="launcher-card-actions">
        <button type="button" className="launcher-btn primary" onClick={() => onAnswer('allow_once')}>允许一次</button>
        <button type="button" className="launcher-btn ghost" onClick={() => onAnswer('allow_session')}
          title="这一段对话里不再问 ask；deny 规则仍然生效">本会话都允许</button>
        <button type="button" className="launcher-btn ghost" onClick={() => onAnswer('deny')}>拒绝</button>
        <span className="launcher-card-keys"><kbd>⏎</kbd> 一次 <kbd>⌘⏎</kbd> 本会话 <kbd>esc</kbd> 拒绝</span>
      </div>
    </div>
  )
}

// QuestionCard is the model asking. Options toggle, free text rides along, and submit stays
// disabled until every question has an answer — a half-answered set reads to the model as a
// half-finished sentence.
function QuestionCard({ ask, onSubmit, onSkip }: {
  ask: AskEvent
  onSubmit: (answers: Record<string, string>) => void
  onSkip: () => void
}) {
  const questions = ask.questions || []
  const [picked, setPicked] = useState<Record<string, string[]>>({})
  const [free, setFree] = useState<Record<string, string>>({})
  const [cursor, setCursor] = useState(0)
  // The card owns its keys (arrows, ⏎, ⌘⏎), and a card that is not focused hears none of them:
  // the composer is read-only by then, so without this the reader would have to click an option
  // with the mouse — the one thing this panel must never require.
  const boxRef = useRef<HTMLDivElement>(null)
  useEffect(() => { boxRef.current?.focus() }, [])

  const flat = useMemo(
    () => questions.flatMap((q) => (q.options || []).map((o) => ({ q: q.question, o: o.label, multi: !!q.multi_select }))),
    [questions],
  )
  const complete = questions.length > 0 && questions.every((q) => (picked[q.question] || []).length > 0 || (free[q.question] || '').trim() !== '')

  const toggle = (question: string, option: string, multi: boolean) => {
    setPicked((p) => {
      const cur = p[question] || []
      if (cur.includes(option)) return { ...p, [question]: cur.filter((x) => x !== option) }
      return { ...p, [question]: multi ? [...cur, option] : [option] }
    })
  }

  const submit = () => {
    const answers: Record<string, string> = {}
    for (const q of questions) {
      const parts = [...(picked[q.question] || [])]
      const extra = (free[q.question] || '').trim()
      if (extra) parts.push(extra)
      if (parts.length) answers[q.question] = parts.join(', ')
    }
    onSubmit(answers)
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape') { e.preventDefault(); onSkip(); return }
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); if (complete) submit(); return }
    const step = listNav(e)
    if (step !== 0 && flat.length) {
      e.preventDefault()
      setCursor((c) => (c + step + flat.length) % flat.length)
      return
    }
    if (e.key === 'Enter') {
      e.preventDefault()
      const at = flat[cursor]
      if (at) toggle(at.q, at.o, at.multi)
    }
  }

  return (
    <div className="launcher-card launcher-card-ask" onKeyDown={onKeyDown} ref={boxRef} tabIndex={-1}>
      <div className="launcher-card-head">
        <Icon as={Sparkles} size={ICON_XS} />
        <span>它想确认{questions.length > 1 ? `${questions.length} 件事` : '一件事'}</span>
      </div>
      {questions.map((q) => (
        <div className="launcher-q" key={q.question}>
          <div className="launcher-q-text">{q.question}</div>
          <div className="launcher-opts" role="listbox" aria-multiselectable={!!q.multi_select}>
            {(q.options || []).map((o) => {
              const at = flat.findIndex((f) => f.q === q.question && f.o === o.label)
              const on = (picked[q.question] || []).includes(o.label)
              return (
                <button
                  type="button"
                  key={o.label}
                  role="option"
                  aria-selected={on}
                  title={o.description || undefined}
                  className="launcher-opt"
                  data-on={on}
                  data-cursor={at === cursor}
                  onClick={() => toggle(q.question, o.label, !!q.multi_select)}
                  onMouseEnter={() => { if (at >= 0) setCursor(at) }}
                >
                  <span className="launcher-opt-mark" aria-hidden />
                  {o.label}
                </button>
              )
            })}
          </div>
          <input
            className="launcher-q-free"
            placeholder="或补充一句…"
            value={free[q.question] || ''}
            onChange={(e) => setFree((f) => ({ ...f, [q.question]: e.target.value }))}
            onKeyDown={(e) => { if (e.key === 'Enter' && !imeActive(e)) { e.preventDefault(); if (complete) submit() } }}
          />
        </div>
      ))}
      <div className="launcher-card-actions">
        <button type="button" className="launcher-btn primary" disabled={!complete} onClick={submit}>提交</button>
        <button type="button" className="launcher-btn ghost" onClick={onSkip}>跳过</button>
        <span className="launcher-card-keys"><kbd>↑↓</kbd> 选择 <kbd>⌘⏎</kbd> 提交 <kbd>esc</kbd> 跳过</span>
      </div>
    </div>
  )
}

// ── Helpers ─────────────────────────────────────────────────────────────────

// patchLastAssistant applies a change to the newest assistant bubble, inserting one when the
// event arrives before the placeholder (a turn can start from another screen).
function patchLastAssistant(list: Message[], fn: (m: Message) => Message): Message[] {
  for (let i = list.length - 1; i >= 0; i--) {
    if (list[i].role === 'assistant') {
      const next = [...list]
      next[i] = fn(list[i])
      return next
    }
  }
  return [...list, fn({ id: `a-${Date.now()}`, role: 'assistant', parts: [], running: true })]
}

// copyAnswer copies the LATEST assistant turn's prose (never tool arguments or outputs),
// matching the main window's per-turn 复制回答 behaviour.
function copyAnswer(turns: Message[]): boolean {
  for (let i = turns.length - 1; i >= 0; i--) {
    const m = turns[i]
    if (m.role !== 'assistant') continue
    const texts: string[] = []
    for (const p of m.parts || []) {
      if (p.type === 'text' && p.text) texts.push(p.text)
    }
    const text = texts.join('\n\n').trim()
    if (text) {
      navigator.clipboard?.writeText(text).catch(() => {})
      return true
    }
  }
  return false
}

function messageOf(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err ?? '')
  return raw.replace(/^Error:\s*/, '')
}
