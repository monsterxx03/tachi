import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import type { Question } from '../bindings/github.com/monsterxx03/tachi/agent/tools'
import { AgentService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { DiffBlock } from './diff'
import { actOnKey, copyText, fmtDur, fmtShare, humanize, imeActive, listNav, refNamespace, providerMatches, useFilterInput, type ProviderChoice } from './lib'
import { isMod, MOD_KEY } from './platform'
import { usePopoverPosition, type PopoverPosition } from './popover'
import type { MCPAuthState } from './agentEvents'
import type { Theme } from './theme'
import { processStepLabel, processSummaryLine, type ProcessSummary } from './transcript'
import type { AtMatch, Part, PermissionDecision, PermissionKind, PermissionRequest, SessionItem } from './types'
import type { CommandVO, ContextInfoVO, FileChangeVO, MCPToolSchemaVO, PeerBoardVO, SessionRootsVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Check, Copy, Ellipsis, Eye, EyeOff, GitBranch, Moon, MoreHorizontal, Network, Pin, Plug, SlidersHorizontal, Sun, Wrench, X } from 'lucide-react'
import { Icon, ICON_SM, ICON_XS } from './icons'

// MoreRows is the tail of a group's row WINDOW in the sidebar (App.tsx owns the window itself): the
// line that says how many of that group's conversations are not rendered yet, and the thing that
// renders the next slice of them. The sidebar grows without bound — this machine has a hundred
// project-less sessions — and the reader is looking at the newest handful, so the rest is scroll
// nobody asked to paint.
//
// Two ways in, ONE action. Reaching the line by scrolling grows the window: the sidebar is a
// scroller, and arriving at the end of what is on screen IS the request for more. A click does the
// same for a reader who would rather not scroll, and it is the only thing to do there, so a real
// <button> (Enter/Space included) rather than a div with a role. The margin pre-loads a little
// before the line is actually visible, so the list does not visibly stop and then start again.
//
// It is a NOTE when it does nothing, and that is not a state: the caller renders it only while rows
// are hidden (App.tsx), so the two readings can never disagree with the list above it.
function MoreRows({ hidden, onGrow }: { hidden: number; onGrow: () => void }) {
  const ref = useRef<HTMLButtonElement>(null)
  // The action lives in a ref, and the observer is created ONCE per mounted line. `onGrow` is a
  // fresh closure on every render of its parent (App maps the groups inline), so a dependency on it
  // would tear the observer down and build a new one on each of them — during a turn, once per
  // streamed frame. That is not merely wasteful: a brand-new observer reports the CURRENT
  // intersection immediately, so a line already on screen would grow the window again and again.
  const grow = useRef(onGrow)
  useEffect(() => { grow.current = onGrow })
  useEffect(() => {
    const el = ref.current
    // No IntersectionObserver (an old runtime, or a test harness): the click still works, and the
    // line stops being an affordance that promises nothing.
    if (!el || typeof IntersectionObserver === 'undefined') return
    const obs = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) grow.current()
    }, { rootMargin: '160px 0px' })
    obs.observe(el)
    return () => obs.disconnect()
  }, [])
  return (
    <button type="button" className="session-more" ref={ref} onClick={() => grow.current()}
      title="展开更早的会话（滚到这里也会自动展开）">
      还有 {hidden} 条 ▾
    </button>
  )
}

// ContextRing is the meter itself: used fraction of the context window as a
// ring. Purely decorative — ContextMeter (below) owns the button semantics and
// the popover, so the SVG carries no title/role of its own.
function ContextRing({ estimate, window: w }: { estimate: number; window: number }) {
  const pct = w > 0 ? Math.min(100, (estimate / w) * 100) : 0
  const r = 8, c = 2 * Math.PI * r
  const off = c - (pct / 100) * c
  return (
    <svg className="ctx-ring" width="22" height="22" viewBox="0 0 22 22" aria-hidden="true">
      <circle cx="11" cy="11" r={r} fill="none" stroke="var(--border)" strokeWidth="2.5" />
      <circle cx="11" cy="11" r={r} fill="none" stroke={pct > 80 ? 'var(--amber)' : 'var(--accent)'} strokeWidth="2.5" strokeDasharray={c} strokeDashoffset={off} strokeLinecap="round" transform="rotate(-90 11 11)" />
    </svg>
  )
}

// ContextMeter is the composer's context ring plus the popover behind it: the
// ring answers "how full is the window", the popover answers "full of WHAT" —
// the same buckets /usage prints (system prompt, tool schemas, the
// conversation, tool output), from the agent's own estimate (see
// desktop/contextinfo.go). Fetched on open rather than polled: the numbers only
// move when a turn runs.
function ContextMeter({ sessionId, estimate, window: w }: { sessionId: string; estimate: number; window: number }) {
  const [open, setOpen] = useState(false)
  const [info, setInfo] = useState<ContextInfoVO | null>(null)
  const [loading, setLoading] = useState(false)
  // Placed against the ring by floating-ui (popover.ts): the breakdown is tall enough to be cut
  // off by a short window when it only ever grew upward.
  const pos = usePopoverPosition(open)

  const pct = w > 0 ? Math.min(100, (estimate / w) * 100) : 0
  const label = w > 0 ? `上下文 ${pct.toFixed(1)}%（${humanize(estimate)} / ${humanize(w)}）` : '上下文 —'

  const load = useCallback(async () => {
    setLoading(true)
    try {
      setInfo((await AgentService.GetContextInfo(sessionId)) || null)
    } catch {
      setInfo(null) // no agent yet (simulated mode) — the panel says so
    } finally {
      setLoading(false)
    }
  }, [sessionId])

  // Fetch on open, and again when the session or the estimate moves while it
  // stays open — otherwise a popover left open during a turn would keep showing
  // the numbers from the moment it was opened. estimate only changes per API
  // call, so this is one cheap IPC per turn iteration, not a poll.
  useEffect(() => {
    if (open) void load()
  }, [open, load, estimate])

  // Same dismissal contract as the MCP panel: click outside, or Esc.
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || pos.isInside(t) || t.closest('.ctx-btn')) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false) }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, pos.isInside])

  const toggle = () => setOpen((v) => !v)

  // Nothing measured yet (a conversation nobody has sent a message in): there is no ring to draw,
  // and an empty circle in the titlebar does not read as "0%" — it reads as a control that failed
  // to load. It appears with the first API call, which is also the first moment the popover behind
  // it could say anything. The button is the ONLY way into that popover, so this hides an entry
  // point as well; that is the trade, and "还没有可用的估算" behind a circle that means nothing is
  // the worse half of it.
  if (pct <= 0) return null

  return (
    // The wrapper is the popover's containing block: the panel cannot live
    // inside the <button> (a button may not contain a block element, and clicks
    // would land on it), so the ring's box is what the panel hangs off.
    <span className="popover-anchor" ref={pos.anchorRef}>
      {open ? (
        <div className="popover-panel ctx-panel" ref={pos.panelRef} style={pos.style}>
          <ContextPanel info={info} loading={loading} />
        </div>
      ) : null}
      <button type="button" className="ctx-btn" aria-label={`${label}，点击查看明细`} aria-expanded={open} onClick={toggle}>
        <ContextRing estimate={estimate} window={w} />
      </button>
    </span>
  )
}

// ContextPanel is the popover body: one stacked bar on top, one row per bucket
// below it. Buckets come from Go already labelled and already filtered.
function ContextPanel({ info, loading }: { info: ContextInfoVO | null; loading: boolean }) {
  const est = info?.estimate || 0
  const win = info?.contextWindow || 0
  const parts = info?.parts || []

  return (
    <>
      <div className="ctx-head">
        <span className="ctx-title">上下文占用</span>
        <span className="ctx-total">{info === null && loading ? '读取中…' : win > 0 ? `${humanize(est)} / ${humanize(win)}` : humanize(est)}</span>
      </div>
      {est > 0 && win > 0 ? <div className="ctx-sub">{pctOf(est, win)} 的上下文窗口</div> : null}
      {est <= 0 ? (
        <div className="ctx-empty">还没有可用的估算<br />下一轮对话后可见</div>
      ) : parts.length === 0 ? (
        <div className="ctx-empty">分项明细需下一轮对话后可见<br />（当前总量来自历史会话）</div>
      ) : (
        <>
          {/* flex-grow carries the proportion, so the bar needs no rounding math
              and can never fall short of 100% because of it. */}
          <div className="ctx-bar">
            {parts.map((p) => (
              <span key={p.key} className={`ctx-seg ctx-c-${p.key}`} style={{ flexGrow: p.tokens }} />
            ))}
          </div>
          <div className="ctx-rows">
            {parts.map((p) => (
              <div className="ctx-row" key={p.key}>
                <span className={`ctx-dot ctx-c-${p.key}`} />
                <span className="ctx-name">{p.label}</span>
                <span className="ctx-tokens">{humanize(p.tokens)}</span>
                <span className="ctx-pct">{fmtShare(p.tokens / est)}</span>
              </div>
            ))}
          </div>
        </>
      )}
      {/* The total is anchored on what the provider billed (see the Go side,
          convState.contextEstimate) while the split is the local character
          estimate — so the caveat names both instead of disowning the number
          as "not API usage", which stopped being true once it was anchored.
          Total first: it is the line above the parts. */}
      <div className="ctx-foot">总量以最近一次 API 用量为准，分项为本地 chars/4 估算</div>
    </>
  )
}

// ProviderPicker is the conversation toolbar's 模型 picker: a menu with a filter box.
//
// Why not a <select> any more: the providers are a config LIST and this machine already holds
// seventy of them, while a native dropdown has no filter box and no way to add one — the popup is
// the platform's, and a page cannot put anything inside it. Scrolling a system menu to find one
// model is the whole problem. So it is built here, with the interaction every other candidate list
// in the app already has (⌘K, ⌘P, the @-file picker): type to filter, ↑↓/Ctrl+N·P to move, Enter to
// take the highlighted row, Esc to leave without choosing.
//
// The filter matches the NAME and the MODEL, because the two answer different questions: the name
// is what the toolbar shows (`goat-claude-sonnet-5-5`) while the model is what goes to the API
// (`anthropic/claude-sonnet-5-5`) — so "anthropic" or "stealth/" is only findable through the
// second one.
function ProviderPicker({ providers, value, model, onPick, open: openProp, onOpenChange }: {
  providers: ProviderChoice[] | undefined
  /** The active provider's config name — the row that is marked 当前. */
  value: string
  /** Its model string, for the button's tooltip (the old <select>'s title). */
  model?: string
  onPick: (name: string) => void
  /** Controlled mode, for a caller that opens the menu itself (the remote page's typed /model);
   *  omitted means the button toggles it. */
  open?: boolean
  onOpenChange?: (open: boolean) => void
}) {
  const [innerOpen, setInnerOpen] = useState(false)
  const open = openProp ?? innerOpen
  const setOpen = (next: boolean) => {
    if (openProp === undefined) setInnerOpen(next)
    onOpenChange?.(next)
  }
  const pos = usePopoverPosition(open)

  // Same dismissal contract as the context meter and the MCP panel: click outside, or Esc. It is
  // attached only while the menu is open, so a closed picker holds no document listeners.
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || pos.isInside(t)) return
      setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open, pos.isInside])

  const list = providers ?? []
  return (
    <span className="popover-anchor" ref={pos.anchorRef}>
      {open ? (
        <ProviderMenu list={list} value={value} onPick={(name) => { setOpen(false); onPick(name) }}
          onClose={() => setOpen(false)} floating={pos} />
      ) : null}
      <button type="button" className="provider-select" aria-haspopup="listbox" aria-expanded={open}
        title={model ? `模型：${model}` : undefined}
        onClick={() => setOpen(!open)}>
        {value || '模型'}
      </button>
    </span>
  )
}

// ProviderMenu is the picker's popover body, and it MOUNTS on open rather than being hidden and
// shown — which is what resets it: a filter box that kept last time's query would open onto a list
// that is already filtered by something the reader cannot see, and the highlight would be wherever
// they left it. Mounting gets every piece of that state fresh for free.
function ProviderMenu({ list, value, onPick, onClose, floating }: {
  list: ProviderChoice[]
  value: string
  onPick: (name: string) => void
  onClose: () => void
  /** Where it sits relative to its trigger (see popover.ts). */
  floating: PopoverPosition
}) {
  const filter = useFilterInput()
  const listRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)

  const shown = useMemo(
    () => list.filter((p) => providerMatches(p, filter.committed)),
    [list, filter.committed],
  )

  // The highlight: which row is lit, as a PURE FUNCTION of the query and one remembered index.
  //
  // Two rules, and they pull in opposite directions on purpose:
  //   - on open, the highlight sits on the ACTIVE provider, so the menu shows where you are rather
  //     than jumping to the head of a list of seventy;
  //   - once a query is typed, it goes back to the head of the list (the palettes' rule): the row it
  //     was on is a row of the list the reader is no longer looking at.
  //
  // The remembered index carries the query it was remembered FOR, which is what makes the second
  // rule work without an effect: "the query changed" is a comparison made while rendering, not a
  // correction applied one commit later. That distinction is the bug this shape exists to avoid —
  // an effect that resets the index is a commit BEHIND, and the frame in between is one where the
  // highlight is not where the code believes it is.
  //
  // (`idx` is also the value arrow keys move from and Enter reads, so "the lit row" and "the row
  // Enter takes" cannot disagree: there is one index, computed once.)
  const [remembered, setRemembered] = useState(() => ({
    query: filter.committed,
    idx: Math.max(0, shown.findIndex((p) => p.name === value)),
  }))
  // Clamped even when the query is unchanged: a provider deleted while this menu was open shrinks
  // the list under a remembered index, and `shown[idx]` would then be undefined — an Enter that
  // does nothing, silently.
  const idx = remembered.query === filter.committed
    ? Math.min(remembered.idx, Math.max(0, shown.length - 1))
    : 0

  // Keep the highlighted row in view inside the menu's own scroll box only — calling
  // el.scrollIntoView() in WKWebView can scroll outer layout ancestors when the popover mounts.
  useEffect(() => {
    const box = listRef.current
    const el = box?.children[idx] as HTMLElement | undefined
    if (!box || !el) return
    const boxRect = box.getBoundingClientRect()
    const elRect = el.getBoundingClientRect()
    if (elRect.top < boxRect.top) {
      box.scrollTop -= boxRect.top - elRect.top
    } else if (elRect.bottom > boxRect.bottom) {
      box.scrollTop += elRect.bottom - boxRect.bottom
    }
  }, [idx, shown])

  // Focus without scrolling outer layout ancestors in WKWebView.
  useEffect(() => {
    inputRef.current?.focus({ preventScroll: true })
  }, [])

  const onKeyDown = (e: ReactKeyboardEvent<HTMLInputElement>) => {
    // A composition owns the keyboard while it is live: its Enter commits a candidate and its
    // Escape cancels one, and acting on either would pick or dismiss on the IME's behalf.
    if (filter.composing() || imeActive(e)) return
    const step = listNav(e)
    if (step !== 0) {
      e.preventDefault()
      // From the CLAMPED index, so the first ↑ at the foot of a freshly filtered list wraps from the
      // row that is actually lit rather than from a remembered one that is not on screen — and it is
      // recorded as belonging to the CURRENT query, which is what keeps the next render from sending
      // the highlight back to the head.
      setRemembered({
        query: filter.committed,
        idx: shown.length === 0 ? 0 : (idx + step + shown.length) % shown.length,
      })
      return
    }
    if (e.key === 'Enter') {
      e.preventDefault()
      const pick = shown[idx]
      if (pick) onPick(pick.name || '')
      return
    }
    if (e.key === 'Escape') {
      e.preventDefault()
      // Claimed, and stopped, for the listeners above this menu on the document (the conversation's
      // own Escape). Note what it does NOT reach: the settings page installs its Escape in the
      // CAPTURE phase — it means "leave this page" there — so it answers first and stops the event
      // before this handler is ever called. That combination is unreachable for a reader (the page
      // covers the toolbar, so the picker cannot be opened from it), which is why it is not defended
      // against here; see the settings smoke driver, which closes the menu the reader's way.
      e.stopPropagation()
      onClose()
    }
  }

  return (
    <div className="popover-panel provider-menu" role="listbox" aria-label="模型"
      ref={floating.panelRef} style={floating.style}>
      <input ref={inputRef} className="provider-menu-input" {...filter.inputProps}
        placeholder="输入过滤（名字或 model）" aria-label="过滤模型" onKeyDown={onKeyDown} />
      {shown.length === 0 ? (
        <div className="provider-menu-empty">没有匹配的模型</div>
      ) : (
        <div className="provider-menu-list" ref={listRef}>
          {shown.map((p, i) => (
            <div key={p.name} role="option" aria-selected={i === idx}
              className={`provider-menu-row${i === idx ? ' is-selected' : ''}${p.name === value ? ' is-current' : ''}`}
              title={p.model || p.name}
              onMouseEnter={() => setRemembered({ query: filter.committed, idx: i })}
              // onMouseDown with preventDefault: the filter box must keep focus, or the click would
              // blur it mid-gesture (the @-file picker's own reason, minus the caret).
              onMouseDown={(e) => { e.preventDefault(); onPick(p.name || '') }}>
              <span className="provider-menu-name">{p.name || ''}</span>
              {/* The model is what actually goes to the API, and the filter box above offers to
                  search by it — so a row that shows only the name leaves the reader picking
                  something they cannot see (the two differ for every aggregator provider). It is
                  drawn only when it says something the name does not. */}
              {p.model && p.model !== p.name ? <span className="provider-menu-model">{p.model}</span> : null}
              {p.name === value ? <span className="provider-menu-tag">当前</span> : null}
            </div>
          ))}
        </div>
      )}
      <div className="provider-menu-foot">↑↓ 选择 · Enter 切换 · Esc 关闭</div>
    </div>
  )
}

function pctOf(part: number, whole: number): string {
  return `${((part / whole) * 100).toFixed(1)}%`
}

// CacheRing renders the cache-hit rate as a ring (like ContextRing for
// context usage). Color tiers: low red / mid amber / high green.
function CacheRing({ rate }: { rate: number }) {
  const pct = Math.min(100, rate * 100)
  const r = 8, c = 2 * Math.PI * r
  const off = c - (pct / 100) * c
  const color = pct >= 60 ? 'var(--green)' : pct >= 30 ? 'var(--amber)' : 'var(--red)'
  const title = `缓存命中率 ${pct.toFixed(2)}%`
  return (
    <svg className="ctx-ring" width="22" height="22" viewBox="0 0 22 22" role="img" aria-label={title}>
      <title>{title}</title>
      <circle cx="11" cy="11" r={r} fill="none" stroke="var(--border)" strokeWidth="2.5" />
      <circle cx="11" cy="11" r={r} fill="none" stroke={color} strokeWidth="2.5" strokeDasharray={c} strokeDashoffset={off} strokeLinecap="round" transform="rotate(-90 11 11)" />
    </svg>
  )
}

function ThinkingPart({ text }: { text: string }) {
  const [c, setC] = useState(true)
  return <ThinkingBlock thinking={text} collapsed={c} onToggle={() => setC(!c)} />
}

function ThinkingBlock({ thinking, collapsed, onToggle }: { thinking: string; collapsed: boolean; onToggle: () => void }) {
  const bodyRef = useRef<HTMLDivElement>(null)
  useEffect(() => { if (!collapsed && bodyRef.current) bodyRef.current.scrollTop = bodyRef.current.scrollHeight }, [thinking, collapsed])
  const lines = thinking.split('\n')
  return (
    <div className="thinking-block">
      <div className={`thinking-head${collapsed ? '' : ' open'}`} onClick={onToggle} onKeyDown={actOnKey(onToggle)} tabIndex={0} title={collapsed ? '点击展开思考过程' : '点击收起思考过程'} role="button" aria-expanded={!collapsed}>
        <span className="thinking-ico"><Caret open={!collapsed} /></span><span className="thinking-label">思考</span>
      </div>
      {!collapsed && <div className="thinking-body" ref={bodyRef}>{lines.map((l, i) => <div key={i} className="thinking-line">{l}</div>)}</div>}
    </div>
  )
}

// NoticePart renders a transcript notice: a one-line event that is not part of
// the conversation (auto-compaction, so far). Its body — the generated history
// summary — stays folded, because the point of the notice is that something
// happened to the context, not to re-read what it produced.
// NOTICE_ACTION_LABEL is the trailing word a notice's action shows. The mapping lives here
// rather than on the part: the part carries what the click MEANS ('oneoff' = the side-channel
// panel), and how to say that is the renderer's business.
const NOTICE_ACTION_LABEL: Record<string, string> = { oneoff: '查看过程' }

function NoticePart({ part, onAction }: { part: Part; onAction?: () => void }) {
  const [open, setOpen] = useState(false)
  const body = part.summary || ''
  const act = part.action && onAction ? onAction : undefined
  const actionLabel = part.action ? NOTICE_ACTION_LABEL[part.action] : undefined
  return (
    <div className="notice-block">
      <div
        className={`notice-head${part.done === false ? ' running' : ''}${open ? ' open' : ''}${body || act ? '' : ' static'}`}
        role={body || act ? 'button' : undefined}
        tabIndex={body || act ? 0 : undefined}
        aria-expanded={body ? open : undefined}
        title={act ? (actionLabel || '打开') : body ? (open ? '点击收起摘要' : '点击查看压缩摘要') : undefined}
        onClick={act || (body ? () => setOpen((v) => !v) : undefined)}
        onKeyDown={body || act ? actOnKey(act || (() => setOpen((v) => !v))) : undefined}
      >
        <span className="notice-ico">⟳</span>
        <span className="notice-label">{part.label || ''}</span>
        {act ? <span className="notice-toggle">{actionLabel}</span> : body ? <span className="notice-toggle">{open ? '收起' : '摘要'}</span> : null}
      </div>
      {open && body ? <div className="notice-body">{body}</div> : null}
    </div>
  )
}

// RollingLine renders one line of text that ROLLS when it changes — the outgoing line slides up
// out of view while the new one comes up from below — instead of swapping instantly. An instant
// swap is what makes a fast turn look like a flicker: the model goes 思考 → 工具 → 思考 faster
// than a reader can register a word, and what lands on screen is unrelated labels flashing.
//
// Two rules keep the animation from fighting its own input:
//
//   - a MINIMUM DWELL before the next change is drawn (rollDwellMs). A change that arrives while
//     the current line is still young is HELD, and the held value is always the LATEST one — so a
//     burst shows a few readable states and ends on the true current one, instead of restarting
//     the animation every 50ms (an animation that never plays out is a stutter, not motion);
//   - a React `key` on the animated box, so each accepted change starts a fresh roll from the top
//     rather than continuing a stale transform.
//
// Reduced motion: base.css's ONE explicit list decides, and it does not freeze this — it swaps the
// slide for a fade (widgets.css's roll-in), because a swap that becomes an instant cut is the thing
// the roll exists to fix. Nothing to do here; the two rules above are about pacing, not decoration.
const rollDwellMs = 260

function RollingLine({ text, className }: { text: string; className?: string }) {
  const [pair, setPair] = useState<{ from: string | null; to: string; seq: number }>({ from: null, to: text, seq: 0 })
  const latest = useRef(text)
  const shownAt = useRef(Date.now())
  const timer = useRef<number | null>(null)

  useEffect(() => {
    latest.current = text
    if (text === pair.to) return
    const apply = () => {
      timer.current = null
      const next = latest.current
      // The last one wins: a burst that lands inside the dwell collapses into one roll onto the
      // newest state, which is the one the reader has to end up seeing.
      setPair((p) => (next === p.to ? p : { from: p.to, to: next, seq: p.seq + 1 }))
      shownAt.current = Date.now()
    }
    const wait = Math.max(0, rollDwellMs - (Date.now() - shownAt.current))
    if (wait === 0) {
      apply()
      return
    }
    if (timer.current === null) timer.current = window.setTimeout(apply, wait)
  }, [text, pair.to])

  useEffect(() => () => { if (timer.current !== null) window.clearTimeout(timer.current) }, [])

  // The leaving line is dropped when its animation ends, and that is not tidiness: it is clipped
  // but still TEXT (it would show up in a text extraction, and a reader of the DOM — including a
  // smoke driver sampling the row — would see two states where the screen shows one). Dropping it
  // also drops the `rolling` class, which takes the animation away; with the line gone the remaining
  // one sits where the animation had just left it (top of the box, both for the slide and for the
  // reduced-motion fade — see base.css's .roll rule, which hides the leaving line entirely).
  // One handler serves both: animationend bubbles from whichever element carries the animation.
  const rolling = pair.from !== null
  return (
    <span className={`roll${rolling ? ' rolling' : ''}${className ? ' ' + className : ''}`}>
      <span className="roll-inner" key={pair.seq}
        onAnimationEnd={() => setPair((p) => (p.from === null ? p : { ...p, from: null }))}>
        {rolling ? <span className="roll-line">{pair.from}</span> : null}
        <span className="roll-line">{pair.to}</span>
      </span>
    </span>
  )
}

// ProcessStrip is one turn's process, folded into a single row: it stands in for every
// thinking block, tool card and intermediate message of that turn, which stay behind the
// "展开时序" toggle. The row is the summary — steps, what the tools touched, and whether
// anything failed — so the turn's answer is what the reader lands on.
//
// While the turn RUNS the same row reports the CURRENT state instead (a tool in flight, or what
// the model is doing — see transcript.ts's processLiveText): one turn, one status line. The
// transcript used to carry a second one under the prose being written, which is where this
// turn's reader is looking, and the two said the same thing in different words whenever a tool
// ran.
//
// It renders ONLY the row; the timeline belongs to the caller, which owns the open state
// (per turn, presentational) and the part renderer. Failures are summarized on the row
// count and shown inside the expanded timeline (see turnView).
function ElapsedClock({ ts, running }: { ts?: string; running: boolean }) {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!running) return
    setNow(Date.now())
    const id = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(id)
  }, [running])
  if (!running || !ts) return null
  const start = Date.parse(ts)
  const elapsedMs = Number.isNaN(start) ? 0 : Math.max(0, now - start)
  return elapsedMs > 0 ? <span className="process-elapsed">· {fmtDur(elapsedMs)}</span> : null
}

function ProcessStrip({ summary, open, onToggle, foldable, running, status, startedAt }: {
  summary: ProcessSummary
  open: boolean
  onToggle: () => void
  // foldable: whether there is anything behind the toggle. A running turn can have nothing
  // folded yet (its only part is the call that is running), so the row is then a status line
  // rather than a button — a toggle that opens nothing is worse than none.
  foldable?: boolean
  // running: the turn is in flight, so the row reports `status` (and the elapsed clock) instead
  // of the finished counts. The counts are the same fact told afterwards.
  running?: boolean
  // status: the live line — what the turn is doing right now (transcript.ts's processLiveText).
  status?: string
  startedAt?: string
}) {
  const steps = processStepLabel(summary)
  const line = processSummaryLine(summary)
  const failed = summary.failed > 0
  return (
    <div
      className={`process-head${open ? ' open' : ''}${failed ? ' failed' : ''}${running ? ' live' : ''}${foldable ? '' : ' static'}`}
      role={foldable ? 'button' : undefined}
      tabIndex={foldable ? 0 : undefined}
      aria-expanded={foldable ? open : undefined}
      title={foldable ? (open ? '收起这一轮的过程' : '展开这一轮的过程：思考、工具调用与中间说明') : undefined}
      onClick={foldable ? onToggle : undefined}
      onKeyDown={foldable ? actOnKey(onToggle) : undefined}
    >
      {running ? <span className="process-dot" aria-hidden="true" /> : <span className="process-caret"><Caret open={open} /></span>}
      {running ? (
        <>
          <RollingLine className="process-now" text={status || ''} />
          <ElapsedClock ts={startedAt} running={true} />
          {failed ? <span className="process-failed">⚠ {summary.failed} 步失败</span> : null}
        </>
      ) : (
        <>
          {steps ? <span className="process-steps">{steps}</span> : null}
          {line ? <span className="process-line">{line}</span> : null}
          {failed ? <span className="process-failed">⚠ {summary.failed} 步失败</span> : null}
        </>
      )}
      {foldable ? <span className="process-toggle">{open ? '收起' : '展开时序'}</span> : null}
    </div>
  )
}

export interface TurnMenuItem {
  key: string
  label: string
  // note: the entry's own state (评审中… / 已评审), painted dim AFTER the label — so the entry keeps
  // naming its scope whichever state it is in, instead of the state replacing the scope.
  note?: string
  title: string
  disabled?: boolean
  // stat: a row that reports and does nothing (the turn's own numbers). Never a button.
  stat?: boolean
  onClick?: () => void
}

// TurnMenu is a turn footer's ⋯ trigger and the entries behind it: the things about the turn's
// WORK — the full diff, the two review scopes — plus the turn's own numbers, which are read once
// and therefore must not buy a second line under every answer. Those entries used to be a row of
// chips on every turn, two of them whole sentences about review scope, sitting under every reply
// in the transcript.
//
// Two rules the chips had, kept here:
//
//   - the STATE stays on screen. A review started from this footer is reported by the footer that
//     started it, and behind a menu the entry saying 评审中… is not on screen — so the TRIGGER
//     carries it (label), and the item carries it too for a reader who has the menu open.
//   - a disabled entry explains itself. The reason lives in the button's own title, the way the
//     sidebar's context menu does it.
//
// Dismissal follows the sidebar's context menus: a press outside the menu (never on it), or Escape.
function TurnMenu({ items, label, title }: {
  items: TurnMenuItem[]
  label?: string
  title: string
}) {
  const [open, setOpen] = useState(false)
  const pos = usePopoverPosition(open)
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node | null
      if (t && pos.isInside(t)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false) }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, pos.isInside])
  return (
    <span className="popover-anchor" ref={pos.anchorRef}>
      <button type="button" className="footer-btn turn-menu-btn"
        aria-haspopup="menu" aria-expanded={open} aria-label={label || '更多'}
        title={title} onClick={() => setOpen((v) => !v)}>
        {label || <Icon as={MoreHorizontal} size={ICON_XS} />}
      </button>
      {open ? (
        <div className="turn-menu" role="menu" ref={pos.panelRef} style={pos.style}>
          {items.map((it) => it.stat
            ? <div key={it.key} className="ctx-item is-detail" role="none" title={it.title}>{it.label}</div>
            : (
              <button key={it.key} type="button" className="ctx-item" role="menuitem" disabled={it.disabled}
                title={it.title} onClick={() => { setOpen(false); it.onClick?.() }}>
                {it.label}
                {it.note ? <span className="ctx-note">{it.note}</span> : null}
              </button>
            ))}
        </div>
      ) : null}
    </span>
  )
}

// UserBubble is the user's own message. It carries no avatar: the bubble is
// already unmistakable — right-aligned, tinted, opposite the agent's — so an
// avatar next to it would only add a chip repeating "this one is you" (and the
// row would lose 42px of room for what you actually wrote).
function UserBubble({ children, onContextMenu }: { children: ReactNode; onContextMenu?: (e: React.MouseEvent) => void }) {
  return (
    <div className="msg msg-user" onContextMenu={onContextMenu}>
      <div className="msg-content">{children}</div>
    </div>
  )
}

function CopyIcon() {
  return <Icon as={Copy} />
}

// Small stroke icons for the sidebar footer and the MCP button. They replace the ad-hoc glyphs
// (⚙ ¤ M) whose shape depends on whichever system font happens to supply them — see icons.tsx for
// why the set is shared and why nothing here sets a stroke width.
// Caret is the disclosure arrow every foldable surface uses: a sidebar group, a compaction chain,
// the thinking block, a turn's process row, a diff file, a directory in the @-picker.
//
// It is an ICON, not the ▸/▾ characters. Those are text glyphs: their size follows the font, and at
// the sizes a sidebar can afford (9–12px) they draw a DOT — which is the report "the arrow is too
// small to make out". A viewBox plus a stroke is the size the reader sees, whatever the font does.
//
// `open` rotates it a quarter turn (right → down) with the transition in .caret, so one component
// covers every site. Its box is --caret-size (see base.css): one number for all of them.
function Caret({ open }: { open?: boolean }) {
  return (
    <svg className="caret" viewBox="0 0 8 12" aria-hidden="true"
      style={open === undefined ? undefined : { transform: open ? 'rotate(90deg)' : undefined }}>
      <path d="M1.6 1.6 L6.4 6 L1.6 10.4" fill="none" stroke="currentColor" strokeWidth="1.5"
        strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

function SettingsIcon({ size = ICON_SM }: { size?: number }) {
  return <Icon as={SlidersHorizontal} size={size} />
}

function MCPIcon() {
  return <Icon as={Plug} size={ICON_XS} />
}

// PinIcon marks a pinned session row. It is drawn rather than written as 📌: the emoji's shape and
// colour come from the system font (and it lands in whatever colours the OS picked), while this is
// the same accent ink as the rest of the sidebar's marks at any size the sidebar can afford.
function PinIcon() {
  return <Icon as={Pin} size={ICON_XS} />
}

// EyeIcon is the reveal control on a credential field, and it says the STATE the box is in — a
// struck-through eye while the value is masked, an open one while it is in the clear — because that
// is what a reader glancing at a row of inputs needs to know about it. The two readings ("currently
// hidden" / "click to hide") are the same picture, so the button's title spells out the ACTION.
//
// Drawn, like the other icons here, rather than written as 👁: the emoji is whatever the system font
// draws, in whatever colours it picked, and this one has to sit at the input's own size in
// currentColor beside a monospace key.
function EyeIcon({ open }: { open: boolean }) {
  return <Icon as={open ? Eye : EyeOff} />
}

// ThemeToggle is the titlebar light/dark switch: a compact single-icon button matching the other
// titlebar controls (showing the icon for the mode a click will enter).
function ThemeToggle({ theme, onToggle }: { theme: Theme; onToggle: () => void }) {
  const dark = theme === 'dark'
  const label = dark ? '切换到浅色模式' : '切换到深色模式'
  return (
    <button
      type="button"
      className="theme-toggle no-drag"
      data-state={theme}
      role="switch"
      aria-checked={dark}
      aria-label={label}
      title={label}
      onClick={onToggle}
    >
      <span className="theme-ico" aria-hidden="true">
        {dark ? <Icon as={Sun} size={15} /> : <Icon as={Moon} size={15} />}
      </span>
    </button>
  )
}

// ToolArgs is the parameters block: a labelled, monospace, scrollable copy of what the call was
// given. It has two hosts (an ordinary card's body, and the disclosure a FAILED card keeps its
// args behind) and one definition, because the label, the copy gesture and the box are the same
// thing in both — a second copy is how one of them drifts.
function ToolArgs({ args, pretty }: { args: string; pretty: string }) {
  return (
    <div className="tool-args-wrap">
      <div className="tool-args-bar">
        <span className="tool-args-label">参数</span>
        <button className="tool-copy" title="复制参数" onClick={(e) => { e.stopPropagation(); copyText(args) }}><CopyIcon /></button>
      </div>
      <pre className="tool-args">{pretty}</pre>
    </div>
  )
}

// defaultExpanded opens the card with its output already showing: set for tool
// calls the user requested directly (/sh), where the output IS the answer. Only
// the initial state — the header still folds it away like any other card.
//
// A card that carries a change is CONTROLLED: its open state is Part.diffOpen, owned
// by App, because the turn footer's chip opens/closes every diff of the turn at once.
// Cards without a change keep the local state they always had.
function ToolCard({ name, title, args, summary, ok, done, change, diffOpen, durationMs, defaultExpanded, onToggleDiff }: {
  name: string
  title?: string
  args?: string
  summary: string
  ok: boolean
  // done gates the diff: a call that is still running (or failed) changed nothing,
  // so drawing its diff would claim something that has not happened.
  done?: boolean
  change?: FileChangeVO | null
  diffOpen?: boolean
  durationMs?: number
  defaultExpanded?: boolean
  onToggleDiff?: () => void
}) {
  const [expanded, setExpanded] = useState(!!defaultExpanded)
  // A failed call's arguments are CONTEXT, not the news: the reader opened the card for the
  // reason it failed, so that comes first and the args stay behind their own one-line
  // disclosure. `expanded` still folds the whole card — this is only about what the card
  // shows once it is open, and only for a failure (a successful call's args are the only
  // trace of what it was asked, so they stay where they were).
  const [argsOpen, setArgsOpen] = useState(false)
  // A failed call's error IS the news, and the toggle used to appear only for LONG output — so a
  // short `exit status 1` had no way to read its own reason at all: the card showed a red ✗ and
  // nothing else, not even a hover. So a failure always offers 查看错误, and a short one opens
  // itself (one line, on a card the reader is already looking at). A long failure stays folded: it
  // would push the rest of the turn off the screen. Once only — a reader who folds it keeps it folded.
  const failed = !!done && !ok
  const autoOpened = useRef(false)
  useEffect(() => {
    if (!failed || autoOpened.current) return
    autoOpened.current = true
    if (summary.length <= 200) setExpanded(true)
  }, [failed, summary])
  // The diff is what the card is FOR once a call has changed a file: it becomes the body,
  // and the tool's own output is NOT repeated below it — for EditFile/WriteFile that
  // output is the same change described as text, so the diff is the better rendering of
  // it, not an addition to it. A call that failed has no diff (see hasDiff), so its error
  // text is shown as usual.
  const hasDiff = !!(change && done && ok)
  const open = hasDiff ? !!diffOpen : expanded
  const toggle = hasDiff ? onToggleDiff : () => setExpanded((e) => !e)
  const long = ((args?.length || 0) + summary.length) > 120
  const prettyArgs = (() => { if (!args) return ''; try { return JSON.stringify(JSON.parse(args), null, 2) } catch { return args } })()
  return (
    <div className={`tool-card${failed ? ' is-failed' : ''}`}>
      <div className="tool-head" role="button" tabIndex={0} aria-expanded={open}
        onClick={toggle} onKeyDown={actOnKey(() => toggle?.())}>
        <span className="tool-ico"><Icon as={Wrench} size={12} /></span><span className="tool-name">{name}</span>
        {title ? <span className="tool-title">{title}</span> : null}
        {/* The per-card entry into the diff: the same numbers the footer chip sums,
            so the light touch and the full view agree. */}
        {hasDiff ? (
          <span className="tool-diffstat">
            {change!.added > 0 ? <span className="diff-count is-add">+{change!.added}</span> : null}
            {change!.removed > 0 ? <span className="diff-count is-del">−{change!.removed}</span> : null}
          </span>
        ) : null}
        {/* A call that has not finished is neither ok nor failed — and it used to read as BOTH:
            the start event carries ok=true (nothing has gone wrong yet), so an in-flight card drew
            a green ✓ while the args were still arriving. That is the mark for "this succeeded", and
            a reader who sees it stops waiting for the call. `done` is what the mark is about. */}
        {!done
          ? <span className="tool-status run" title="执行中"><Icon as={Ellipsis} size={ICON_XS} /></span>
          : <span className={`tool-status ${ok ? 'ok' : 'err'}`}><Icon as={ok ? Check : X} size={12} /></span>}
        {durationMs ? <span className="tool-dur" title="耗时">{fmtDur(durationMs)}</span> : null}
        {/* Copying the result only makes sense when the result is on screen: a diff card
            replaced it with the diff. */}
        {summary && !hasDiff ? <button className="tool-copy" title="复制结果" onClick={(e) => { e.stopPropagation(); copyText(summary) }}><CopyIcon /></button> : null}
        {hasDiff ? <span className="tool-toggle">{open ? '收起' : '查看'}</span>
          : failed ? <span className="tool-toggle">{expanded ? '收起' : '查看错误'}</span>
          : long ? <span className="tool-toggle">{expanded ? '收起' : '展开'}</span> : null}
      </div>
      {hasDiff && open ? <DiffBlock change={change!} /> : null}
      {!hasDiff && expanded ? (failed ? (
        <>
          {/* The error first (see setArgsOpen): it is what the card was opened for. */}
          {summary ? <div className="tool-summary">{summary}</div> : null}
          {args ? (
            <>
              <button type="button" className="tool-args-more" title="这次调用收到的参数"
                onClick={(e) => { e.stopPropagation(); setArgsOpen((v) => !v) }}>
                {argsOpen ? '收起参数' : '参数'}
              </button>
              {argsOpen ? <ToolArgs args={args} pretty={prettyArgs} /> : null}
            </>
          ) : null}
        </>
      ) : (
        <>
          {args ? <ToolArgs args={args} pretty={prettyArgs} /> : null}
          {summary ? <div className="tool-summary">{summary}</div> : null}
        </>
      )) : null}
    </div>
  )
}

function MCPPanel({ servers, loading, profile, auth, computerMode, onClose, onToggleServer, onToggleTool, onToggleProfile, onAuthorize, onCompleteAuth, floating }: {
  servers: any[]
  loading: Record<string, boolean>
  profile: { active: string; available: string[] }
  computerMode?: boolean
  onClose: () => void
  onToggleServer: (name: string, enabled: boolean) => void
  onToggleTool: (name: string, enabled: boolean) => void
  onToggleProfile: (name: string) => void
  // The OAuth side. auth holds one entry per server that has been through an
  // authorization (or a refused one) IN THIS PROCESS — a server that needs a token and has
  // never been tried has no entry, and is offered the button purely because the backend
  // marked it NeedsAuth. The panel keeps no state of its own: what it renders is what the
  // backend last said, which is what makes a reloaded window agree with a live one.
  auth: Record<string, MCPAuthState>
  onAuthorize: (name: string) => void
  onCompleteAuth: (name: string, redirectURL: string) => void
  /** Where it sits relative to its trigger (see popover.ts). */
  floating: PopoverPosition
}) {
  // Which servers the reader has opened, by name. EMPTY means "all folded", and the panel
  // opens as a list of servers — name, state, tool count, actions — with the tools appearing
  // on demand.
  //
  // The default is uniform for a reason: tools belong to a connected server, so a rule tied
  // to that (expand when connected) leaves an unconnected server showing nothing at all, and
  // the same control then looks like two different ones. Folded is also the only sane start
  // for a server with dozens of tools.
  //
  // Not remembered across openings, and that is a choice rather than an omission: the state
  // is this component's, the panel unmounts when it closes, and a panel reopened later should
  // start at the top instead of reshuffling what someone left behind. Persisting it belongs
  // in desktop_ui.json beside the other UI state, not here.
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  // One draft redirect URL per server: the panel is a list, and a paste into one row must
  // not appear in another's box.
  const [pasteURL, setPasteURL] = useState<Record<string, string>>({})
  // Per-tool detail: whether the row is open and, once fetched, the tool's contract. Fetched
  // on first open rather than shipped with the list — see GetMCPToolSchema.
  const [toolDetail, setToolDetail] = useState<Record<string, { open: boolean; loading: boolean; schema?: MCPToolSchemaVO }>>({})

  // toggleToolDetail opens a tool's row and fetches its schema the first time. A tool that is
  // already open keeps its schema: the panel re-renders on every refresh (turn end, an
  // authorization), and refetching a hundred rows' worth of nothing on each of those is the
  // kind of churn nobody sees but everybody pays for.
  const toggleToolDetail = useCallback((name: string) => {
    const willOpen = !toolDetail[name]?.open
    setToolDetail((prev) => ({ ...prev, [name]: { open: willOpen, loading: willOpen && !prev[name]?.schema, schema: prev[name]?.schema } }))
    if (!willOpen || toolDetail[name]?.schema) return
    AgentService.GetMCPToolSchema(name)
      .then((vo) => setToolDetail((prev) => ({ ...prev, [name]: { open: true, loading: false, schema: vo } })))
      .catch(() => setToolDetail((prev) => ({ ...prev, [name]: { open: true, loading: false } })))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [toolDetail])
  const profileBusy = !!loading.__profile__
  // The head's totals, summed from the very rows this panel renders — not from a separate
  // backend number, so the two can never disagree. A server that is down contributes 0 to
  // both, which is what its own row says (0 工具).
  const totalTools = (servers || []).reduce((n, s) => n + ((s.tools || []).length), 0)
  const totalLoaded = (servers || []).reduce((n, s) => n + ((s.tools || []).filter((t: any) => t.loaded).length), 0)
  // Click outside closes the popover (its natural behaviour), and so does Escape — that is the
  // contract the whole status row shares (the cron panel and the ring's breakdown both had it; this
  // panel and the Agents one were the two that only answered a press outside, so Esc did nothing
  // at all on them). The toggle button is excluded from the press: it owns open/close, and closing
  // here would fight the reopen from its own click handler.
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || floating.isInside(t) || t.closest('.mcp-btn')) return
      onClose()
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [onClose, floating.isInside])

  return (
    <>
      <div className="popover-panel mcp-panel" ref={floating.panelRef} style={floating.style}>
        <div className="mcp-head">
          {/* The head carries the totals the rows below add up to: how much of everything this
              session actually has. It is a subtitle under the title rather than a fourth item on
              the row — the row already holds the profile select and the close button, and a
              360px panel cannot fit a title, a count and both of them side by side. Hidden when
              there is nothing to sum: a panel of unconnected servers would read 已加载 0/0 工具,
              which says less than not being there. */}
          <span className="mcp-head-text">
            <span className="mcp-title">MCP 服务器</span>
            {totalTools > 0 && (
              <span className="mcp-total" title={`所有 server 合计：已加载 ${totalLoaded} / 共 ${totalTools} 个工具`}>
                已加载 {totalLoaded}/{totalTools} 工具
              </span>
            )}
          </span>
          <div className="mcp-profile">
            <span className="mcp-profile-label">profile</span>
            <select className="mcp-profile-select" value={profile.active || ''} disabled={profileBusy} onChange={(e) => onToggleProfile(e.target.value)}>
              <option value="">default</option>
              {(profile.available || []).map((p) => <option key={p} value={p}>{p}</option>)}
            </select>
          </div>
          <button className="mcp-close" onClick={onClose} title="关闭" aria-label="关闭"><Icon as={X} size={ICON_SM} /></button>
        </div>
        <div className="mcp-body">
          {computerMode && (
            <div className="mcp-computer-note">
              电脑模式下默认关闭全部 MCP；手动开启不改写配置文件，退出后自动恢复。
            </div>
          )}
          {servers.length === 0 && <div className="mcp-empty">未配置 MCP 服务器（~/.tachi/mcp.json）</div>}
          {servers.map((s) => {
            const isOpen = !!expanded[s.name]
            const tools: any[] = s.tools || []
            const toolCount = tools.length
            // Loaded out of total, because the row is folded by default and the total alone
            // does not say how much of this server this session actually HAS. The two
            // numbers are what the greyed tool rows below spell out one by one; a server
            // with no tools (not connected) shows the plain 0 工具 instead of a hollow 0/0.
            const loadedCount = tools.filter((t) => t.loaded).length
            const busy = !!loading[s.name]
            const state = auth[s.name] as MCPAuthState | undefined
            const authPhase = state?.phase || ''
            // The authorization card, shown while a server is being authorized or has just
            // refused: the progress sentence, the URL to open or copy, and the paste box
            // for the way back. It disappears the moment the row connects, because then
            // there is nothing left to do here.
            const authCard = state && !s.connected ? (
              <div className="mcp-auth">
                {state.message && (
                  <div className={`mcp-auth-msg${authPhase === 'error' ? ' err' : ''}`}>{state.message}</div>
                )}
                {state.authUrl && (
                  <div className="mcp-auth-url">
                    <input readOnly value={state.authUrl} onFocus={(e) => e.target.select()} />
                    <button className="mcp-toggle" title="复制授权链接" onClick={() => { copyText(state.authUrl) }}>复制</button>
                  </div>
                )}
                {(authPhase === 'browser' || authPhase === 'waiting' || authPhase === 'manual') && (
                  <div className="mcp-auth-paste">
                    <input
                      className="mcp-auth-paste-input"
                      placeholder="浏览器打不开时：粘贴地址栏里的完整 URL"
                      value={pasteURL[s.name] || ''}
                      onChange={(e) => setPasteURL((p) => ({ ...p, [s.name]: e.target.value }))}
                    />
                    <button className="mcp-toggle" onClick={() => onCompleteAuth(s.name, pasteURL[s.name] || '')}>完成授权</button>
                  </div>
                )}
              </div>
            ) : null
            return (
              <div key={s.name} className="mcp-server">
                <div className="mcp-server-row" role="button" tabIndex={0} aria-expanded={isOpen}
                  onClick={() => setExpanded((p) => ({ ...p, [s.name]: !p[s.name] }))}
                  onKeyDown={actOnKey(() => setExpanded((p) => ({ ...p, [s.name]: !p[s.name] })))}>
                  {/* The fold is the row's own control, so the row has to LOOK like one:
                      with the tools folded by default, a name + state + count reads as a
                      static line unless something says it opens. Same caret as the thinking
                      block, so "this line unfolds" is already a known shape in this UI —
                      and LEADING, the way a tree's disclosure sits before the thing it
                      opens, because a trailing one competes with the row's buttons. */}
                  <span className="mcp-caret" aria-hidden="true"><Caret open={isOpen} /></span>
                  <span className="mcp-server-name">{s.name}</span>
                  <span className={`mcp-server-state ${s.connected ? 'on' : (s.needsAuth ? 'auth' : 'off')}`}>
                    {s.connected ? '已连接' : (s.needsAuth ? '需要授权' : (computerMode ? '已关闭' : '未连接'))}
                  </span>
                  <span className="mcp-toolcount" title={`已加载 ${loadedCount} / 共 ${toolCount} 个工具`}>
                    {toolCount > 0 ? `${loadedCount}/${toolCount} 工具` : '0 工具'}
                  </span>
                  {/* The authorize button belongs beside the toggle, not inside the
                      expanded body: it is what the row's own state is telling the user to
                      do, and the row is where they are looking. */}
                  {!s.connected && s.needsAuth && (
                    <button className="mcp-toggle mcp-auth-btn" disabled={busy} onClick={(e) => { e.stopPropagation(); onAuthorize(s.name) }}>
                      {authPhase === 'starting' ? <><span className="mcp-spinner" /> 启动中…</> : '授权'}
                    </button>
                  )}
                  <button className={`mcp-toggle ${s.connected ? 'on' : ''}`} disabled={busy} onClick={(e) => { e.stopPropagation(); onToggleServer(s.name, !s.connected) }}>
                    {busy ? <><span className="mcp-spinner" /> 连接中…</> : (s.connected ? '禁用' : '启用')}
                  </button>
                </div>
                {authCard}
                {isOpen && (s.tools || []).map((t) => {
                  const tbusy = !!loading[t.name]
                  const open = !!toolDetail[t.name]?.open
                  const schema = toolDetail[t.name]?.schema
                  // Deliberately not called "loading": that is this panel's prop, and shadowing
                  // it here made `loading[t.name]` above read the local one.
                  const schemaLoading = !!toolDetail[t.name]?.loading
                  // A tool that lives in the shared pool but is not loaded into THIS session is
                  // listed all the same, greyed — the panel is the directory of what the server
                  // offers, and hiding the unloaded half would make a 44-tool server look empty
                  // under tool search, which auto-loads none of them. Loaded stays at full
                  // strength (normal name, ✓ in green, the action reading 禁用), so the two are
                  // told apart at a glance rather than by reading a chip.
                  return (
                    <div key={t.name} className={`mcp-tool${t.loaded ? '' : ' unloaded'}`}>
                      <div className="mcp-tool-row" role="button" tabIndex={0} aria-expanded={open}
                        onClick={() => toggleToolDetail(t.name)}
                        onKeyDown={actOnKey(() => toggleToolDetail(t.name))}>
                        <span className="mcp-caret" aria-hidden="true"><Caret open={open} /></span>
                        <span className={`mcp-tool-state ${t.loaded ? 'loaded' : ''}`}>{t.loaded ? '✓ 已加载' : '○ 未加载'}</span>
                        <span className="mcp-tool-name" title={t.description || ''}>{t.toolName}</span>
                        <button className={`mcp-toggle ${t.loaded ? 'on' : ''}`} disabled={tbusy} onClick={(e) => { e.stopPropagation(); onToggleTool(t.name, !t.loaded) }}>
                          {tbusy ? <><span className="mcp-spinner" /> 处理中…</> : (t.loaded ? '禁用' : '启用')}
                        </button>
                      </div>
                      {/* The description and the parameter schema are fetched per tool, when it
                          is opened: the list is up to a hundred rows and is re-read on every
                          panel open, so the schemas cannot ride along with it. */}
                      {open && (
                        <div className="mcp-tool-detail">
                          {schemaLoading && !schema ? (
                            <div className="mcp-param-none">读取中…</div>
                          ) : !schema ? (
                            <div className="mcp-param-none">这个工具已经不在池子里了（server 可能已断开）</div>
                          ) : (
                            <>
                              <div className="mcp-tool-desc">{schema.description || '（这个工具没有描述）'}</div>
                              {(schema.parameters || []).length === 0 ? (
                                <div className="mcp-param-none">无参数</div>
                              ) : (
                                (schema.parameters || []).map((p) => (
                                  <div className="mcp-param" key={p.name}>
                                    <span className="mcp-param-name">
                                      {p.name}
                                      {p.required ? <span className="mcp-param-req" title="必填">*</span> : null}
                                    </span>
                                    <span className="mcp-param-type">
                                      {p.type}{p.itemType ? `[${p.itemType}]` : ''}
                                    </span>
                                    {p.description ? <span className="mcp-param-desc">{p.description}</span> : null}
                                    {(p.enum || []).length > 0 ? (
                                      <span className="mcp-param-meta">可选值：{(p.enum || []).join(' / ')}</span>
                                    ) : null}
                                    {p.default ? <span className="mcp-param-meta">默认：{p.default}</span> : null}
                                  </div>
                                ))
                              )}
                            </>
                          )}
                        </div>
                      )}
                    </div>
                  )
                })}
              </div>
            )
          })}
        </div>
      </div>
    </>
  )
}

// BranchChip is one root's git branch, shown beside its path. Two checkouts of the same repository
// are otherwise indistinguishable in this list — both rows read "tachi" — and the branch is the
// thing a reader checks before sending a turn that edits files.
//
// It draws its own icon rather than using a character: ⎇ and friends depend on the font, which is
// how the disclosure carets ended up as dots (see Caret).
function BranchIcon() {
  return <Icon as={GitBranch} size={11} />
}

function BranchChip({ branch, detached }: { branch?: string; detached?: boolean }) {
  if (!branch) return null
  return (
    <span className="roots-branch"
      title={detached ? `游离 HEAD，不在任何分支上（${branch}）` : `git 分支：${branch}`}>
      <BranchIcon />
      {branch}
    </span>
  )
}

// RootsPanel is the workspace popover behind the composer's directory chip: the session's primary
// directory, its additional roots, and the two things a session can do to its own workspace — pick
// another directory, or move into a git worktree of its own.
//
// Every session is editable here. A project gives a session its STARTING roots when it is created
// and nothing after that (see desktop/projects.go), so there is no 「owned elsewhere」 state to
// render — only a tag saying where the session came from and, when it has moved since, one line
// saying where the project points now.
//
// The primary is not removable (only replaceable): bash's cwd, relative paths and the git probe all
// hang off it, so "no primary" is not a state worth offering. A root whose directory has vanished is
// shown greyed rather than dropped: does an unmounted volume come back? That is the user's call.
function RootsPanel({ roots, error, busy, onPickPrimary, onAdd, onRemove, onRestore, onWorktree, canWorktree, onClose, floating }: {
  roots: SessionRootsVO | null
  error: string
  busy: boolean
  onPickPrimary: () => void
  onAdd: () => void
  onRemove: (path: string) => void
  /** Move the session back onto what its project currently points at. */
  onRestore: () => void
  /** Open the create-worktree form. */
  onWorktree: () => void
  /** False when this session cannot have one (not a repo, already in a worktree). */
  canWorktree: boolean
  onClose: () => void
  /** Where it sits relative to its trigger (see popover.ts). */
  floating: PopoverPosition
}) {
  const primary = roots?.primary || ''
  const additional = roots?.additional || []
  const projectId = roots?.projectId || ''
  // Three states of the one tag: still matching the project, moved since, or the project is gone
  // (deleted, or its directory is unusable). Nothing else in the panel changes between them.
  const gone = !!projectId && !!roots?.projectGone
  const changed = !!projectId && !gone && !!roots?.changed
  // Same dismissal contract as the MCP panel: click outside, or Esc. The chip that owns open/close
  // is excluded, or closing here would fight its own click.
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || floating.isInside(t) || t.closest('.work-dir')) return
      onClose()
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [onClose, floating.isInside])

  return (
    <div className="popover-panel roots-panel" ref={floating.panelRef} style={floating.style}>
      <div className="roots-head">
        <div className="roots-head-row">
          <span className="roots-title">工作区目录</span>
          {gone
            ? <span className="roots-tag is-gone">项目已删除</span>
            : changed
              ? <span className="roots-tag is-changed">已改动</span>
              : projectId
                ? <span className="roots-tag" title="这个会话从这个项目开始，目录已归它自己">继承自 {roots?.projectName || '项目'}</span>
                : null}
        </div>
        {changed && roots?.projectPrimary
          ? <span className="roots-sub">项目现在 <code>{roots.projectPrimary}</code></span>
          : null}
      </div>

      <div className="roots-sec">主目录</div>
      <div className="roots-row">
        <span className="roots-path roots-path-main" title={primary || undefined}><bdi>{primary || '未设置'}</bdi></span>
        <BranchChip branch={roots?.primaryBranch} detached={roots?.primaryDetached} />
        <button className="roots-btn" disabled={busy} onClick={onPickPrimary}>{primary ? '更换…' : '选择…'}</button>
      </div>

      <div className="roots-sec">附加目录{additional.length > 0 ? `（${additional.length}）` : ''}</div>
      {additional.length === 0
        ? <div className="roots-empty">还没有附加目录</div>
        : additional.map((r) => (
          <div key={r.path} className={`roots-row${r.exists ? '' : ' is-stale'}`}>
            <span className="roots-name" title={r.path}>{baseName(r.path)}</span>
            <span className="roots-path" title={r.path}><bdi>{r.path}</bdi></span>
            <BranchChip branch={r.branch} detached={r.detached} />
            {r.exists ? null : (
              <span className="roots-stale" title="目录已不存在：system prompt 不再列出它，@ 搜索也会跳过">已失效</span>
            )}
            <button className="roots-btn" disabled={busy} title="从附加目录中移除" onClick={() => onRemove(r.path)}>移除</button>
          </div>
        ))}
      <button className="roots-add" disabled={busy || !primary}
        title={primary ? '添加附加目录（可多选）' : '请先设置主目录'}
        onClick={onAdd}>＋ 添加目录</button>

      {error ? <div className="roots-error">{error}</div> : null}

      <div className="roots-div" />
      <div className="roots-foot">
        <button className="roots-action" disabled={busy || !canWorktree}
          title={canWorktree ? '把这个会话搬到一个独立的 git worktree' : '主目录不在 git 仓库里，或这个会话已经在 worktree 里'}
          onClick={onWorktree}>
          <BranchIcon />用 worktree 隔离…
        </button>
        {changed
          ? <button className="roots-action is-primary" disabled={busy} onClick={onRestore}>恢复为项目当前工作区</button>
          : null}
      </div>
    </div>
  )
}

// WorktreeForm is the create-worktree dialog: which branch to start from, what to call the new one,
// and where the checkout goes. It is deliberately a form and not a wizard — three fields, defaults
// filled in, one button.
//
// 「新分支名」 empty means 「check out the branch above as-is」, which is why the placeholder says so:
// the same field answers both questions without a mode switch, and the one that costs nothing to get
// wrong (a new branch) is the prefill.
function WorktreeForm({ form, busy, error, onChange, onPickDir, onSubmit, onClose }: {
  form: WorktreeFormState
  busy: boolean
  error: string
  onChange: (patch: Partial<WorktreeFormState>) => void
  onPickDir: () => void
  onSubmit: () => void
  onClose: () => void
}) {
  // Checking out an EXISTING branch is blocked by whoever holds it; using that same branch as the
  // BASE of a new one is not (git allows it — the new branch starts at the same commit). So the
  // occupancy only matters once 新分支名 is empty, which is the one case that means 「签出它」.
  const checkoutExisting = form.branch.trim() === ''
  const taken = checkoutExisting ? (form.checkedOut[form.base] || '') : ''
  return (
    <div className="confirm-overlay" onClick={onClose}>
      <div className="confirm-box worktree-form" role="dialog" aria-label="在 worktree 里工作" onClick={(e) => e.stopPropagation()}>
        <div className="confirm-msg">在单独的 worktree 里工作</div>
        <div className="confirm-sub">改动只在这个新目录里，主目录和其他会话都不受影响。</div>

        <div className="form-row">
          <label className="form-label" htmlFor="wt-base">基于分支</label>
          <select id="wt-base" className="form-input form-select" value={form.base}
            onChange={(e) => onChange({ base: e.target.value })}>
            {form.branches.map((b) => (
              <option key={b} value={b}>{b}{form.checkedOut[b] ? `（已在 ${form.checkedOut[b]}）` : ''}</option>
            ))}
          </select>
          {taken
            ? <div className="form-hint is-warn">{form.base} 已被 {taken} 签出，不能直接签出；填一个新分支名就从它开始</div>
            : <div className="form-hint">当前在 {form.current || '游离 HEAD'}，新分支从选中的分支开始</div>}
        </div>

        <div className="form-row">
          <label className="form-label" htmlFor="wt-branch">新分支名</label>
          <input id="wt-branch" className="form-input mono" value={form.branch} disabled={!!taken}
            placeholder="留空 = 直接签出上面的分支"
            onChange={(e) => onChange({ branch: e.target.value })} />
        </div>

        <div className="form-row">
          <label className="form-label" htmlFor="wt-dir">放在</label>
          <div className="form-path">
            <input id="wt-dir" className="form-input mono" value={form.dir}
              onChange={(e) => onChange({ dir: e.target.value })} />
            <button className="roots-btn" onClick={onPickDir}>选择…</button>
          </div>
        </div>

        {error ? <div className="confirm-error">⚠ {error}</div> : null}
        <div className="confirm-actions">
          <button className="btn ghost" onClick={onClose}>取消</button>
          <button className="btn" disabled={busy || !form.dir || !!taken} onClick={onSubmit}>创建并切换</button>
        </div>
      </div>
    </div>
  )
}

// WorktreeFormState is what the form holds while it is open.
export interface WorktreeFormState {
  sessionId: string
  repo: string
  current: string
  branches: string[]
  /** branch → the worktree that already has it checked out. */
  checkedOut: Record<string, string>
  base: string
  branch: string
  dir: string
}

// baseName is the display name of a root: its last path segment.
function baseName(p: string): string {
  const trimmed = p.replace(/\/+$/, '')
  const i = trimmed.lastIndexOf('/')
  return i >= 0 ? trimmed.slice(i + 1) : trimmed
}

// AtFilePicker is the reference picker. It floats above the composer, listing what the
// backend fuzzy-matched: files under the session's working directory, this machine's nodes
// ("@agent:"), other conversations ("@session:"), browser tabs ("@tab:"), or — for the bare '@'
// or a partial prefix — the namespaces themselves ahead of the file matches. Keyboard
// handling lives in the composer (which owns the caret and the text); this component only renders
// and reports picks. The namespace follows from what was typed after the mark, so the header can
// never disagree with what was searched.
function AtFilePicker({ query, items, selected, loading, refCount, onPick, onHover }: {
  query: string
  items: AtMatch[]
  selected: number
  loading: boolean
  refCount: number
  onPick: (index: number) => void
  onHover: (index: number) => void
}) {
  const listRef = useRef<HTMLDivElement>(null)
  const ns = refNamespace(query).ns
  const title = ns === 'agents' ? '@ 节点' : ns === 'sessions' ? '@ 会话' : ns === 'tabs' ? '@ 浏览器标签'
    : ns === 'candidates' ? '@ 引用' : '@ 文件'
  // The node namespace lists what this machine can NAME, which is not the same as what is
  // configured: a peer that has never been reached outbound has no identity to insert, so an empty
  // list here is not "nothing is configured" — that would be the one thing a list of nodes may not
  // imply (agentref.Search). One sentence that is true of both.
  const empty = ns === 'agents' ? '还没连上过任何节点'
    : ns === 'tabs' ? '当前对话没有开着的浏览器标签'
      : ns === 'sessions' ? '无匹配会话'
        : '无匹配文件'
  // Keep the highlighted row in view while arrowing through a long list.
  useEffect(() => {
    const el = listRef.current?.children[selected] as HTMLElement | undefined
    el?.scrollIntoView({ block: 'nearest' })
  }, [selected, items])

  return (
    <div className="at-picker" role="listbox" aria-label={title}>
      <div className="at-picker-head">
        <span className="at-picker-title">
          {title}{query ? <span className="at-picker-query">{query}</span> : null}
          {refCount > 1 ? <span className="at-picker-count">已引用 {refCount} 个</span> : null}
        </span>
        <span className="at-picker-hint">↑↓/Ctrl+P·N 选择 · Tab/Enter 确认 · Esc 关闭</span>
      </div>
      {items.length === 0 ? (
        <div className="at-picker-empty">{loading ? '搜索中…' : empty}</div>
      ) : (
        <div className="at-picker-list" ref={listRef}>
          {items.map((m, i) => (
            /* onMouseDown (not onClick) with preventDefault: the textarea must
               keep focus, or the caret we splice the reference into is lost. */
            <div key={(m.ref || m.path) + (m.root || '')} role="option" aria-selected={i === selected}
              title={m.kind === 'session' ? `${m.path}${m.workingDir ? ' · ' + m.workingDir : ''}` : (m.ref || m.path)}
              className={`at-picker-item${i === selected ? ' is-selected' : ''}`}
              onMouseDown={(e) => { e.preventDefault(); onPick(i) }}
              onMouseEnter={() => onHover(i)}>
              <span className="at-picker-ico">{m.isDir ? <Caret /> : '·'}</span>
              {/* The root label comes FIRST, as a word rather than a colour: two
                  roots can hold the same relative path, and "which one is this"
                  has to be answerable at a glance (and without colour vision). A
                  session row puts the DATE there — the same question, since a
                  title alone does not say which conversation it was. A node row puts the
                  IDENTITY there: it is the only fact about a peer nobody else can claim, and
                  which machine a row means is exactly the question. */
              }
              {m.root ? <span className="at-picker-root">[{m.root}]</span> : null}
              {m.date ? <span className="at-picker-root">{m.date}</span> : null}
              {m.idLabel ? <span className="at-picker-root">{m.idLabel}</span> : null}
              <span className="at-picker-path">{m.path}</span>
              {m.isDir ? <span className="at-picker-tag">目录</span> : null}
              {m.kind === 'session' ? <span className="at-picker-tag">会话</span> : null}
              {m.kind === 'tab' ? <span className="at-picker-tag">标签</span> : null}
              {m.kind === 'agent' && m.reach ? <span className="at-picker-tag">{m.reach}</span> : null}
              {m.note ? <span className="at-picker-note">{m.note}</span> : null}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

// AskForm renders an AskUserQuestion form INLINE in the transcript (no modal):
// it takes the place of the pending AskUserQuestion tool card, so the questions
// appear exactly where the agent asked them. One block per question, options as
// single-choice rows or checkboxes, plus a free-text field. Answers are keyed by
// the full question text with values joined by ", " — the convention the TUI
// established (see tui/askuserview.go GetAnswers), so the model sees one shape
// whichever frontend asked.

// CommandPicker lists the slash commands (built-ins + session skills) a leading "/" matches. It
// shares the @-file picker's shell (the two never show at once — one is triggered by "@", the
// other by a leading "/"), so the composer has a single floating-picker look.
function CommandPicker({ items, selected, onPick, onHover }: { items: CommandVO[]; selected: number; onPick: (i: number) => void; onHover: (i: number) => void }) {
  const listRef = useRef<HTMLDivElement>(null)
  // Keep the highlighted row in view when walking past the ~8-row window (built-ins + skills).
  useEffect(() => {
    const el = listRef.current?.children[selected] as HTMLElement | undefined
    el?.scrollIntoView({ block: 'nearest' })
  }, [selected, items])

  return (
    <div className="at-picker">
      <div className="at-picker-head">
        <span className="at-picker-title"><span className="at-picker-query">/</span> 命令</span>
        <span className="at-picker-hint">↑↓ 选择 · Tab/Enter 补全</span>
      </div>
      {items.length === 0 ? (
        <div className="at-picker-empty">没有匹配的命令</div>
      ) : (
        <div className="at-picker-list" ref={listRef}>
          {items.map((c, i) => (
            <div
              key={c.name}
              className={`at-picker-item${i === selected ? ' is-selected' : ''}`}
              onMouseDown={(e) => { e.preventDefault(); onPick(i) }}
              onMouseEnter={() => onHover(i)}
              role="option"
              aria-selected={i === selected}
            >
              <span className="at-picker-path">/{c.name}</span>
              <span className="cmd-desc">{c.description}</span>
              {c.kind === 'skill' ? <span className="at-picker-tag">skill</span>
                : c.inputHint ? <span className="at-picker-tag">{c.inputHint}</span> : null}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

// CommitRootItem is one row of the /commit workspace picker. label is what the
// reader calls the root (主目录 or the backend's label), desc its path/branch,
// selected whether the draft already names it (picking toggles it).
export type CommitRootItem = {
  key: string
  label: string
  desc: string
  selected: boolean
}

// CommitRootPicker completes /commit's workspace argument: a multi-root session
// must say which roots to commit, and this list is the completion. It shares
// the @-file / command picker shell. Tab (or a click) toggles a row so several
// roots can be picked before the command is sent; Enter is the composer's send.
function CommitRootPicker({ items, selected, onToggle, onHover }: { items: CommitRootItem[]; selected: number; onToggle: (i: number) => void; onHover: (i: number) => void }) {
  const listRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = listRef.current?.children[selected] as HTMLElement | undefined
    el?.scrollIntoView({ block: 'nearest' })
  }, [selected, items])

  return (
    <div className="at-picker">
      <div className="at-picker-head">
        <span className="at-picker-title"><span className="at-picker-query">/commit</span> 选择要提交的工作区</span>
        <span className="at-picker-hint">↑↓ 选择 · Tab 添加/取消 · Enter 发送</span>
      </div>
      {items.length === 0 ? (
        <div className="at-picker-empty">没有匹配的工作区</div>
      ) : (
        <div className="at-picker-list" ref={listRef}>
          {items.map((c, i) => (
            <div
              key={c.key}
              className={`at-picker-item${i === selected ? ' is-selected' : ''}`}
              onMouseDown={(e) => { e.preventDefault(); onToggle(i) }}
              onMouseEnter={() => onHover(i)}
              role="option"
              aria-selected={i === selected}
            >
              <span className="at-picker-path">{c.selected ? '✓ ' : ''}{c.label}</span>
              <span className="cmd-desc">{c.desc}</span>
              {c.selected ? <span className="at-picker-tag">已选</span> : null}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function AskForm({ questions, onSubmit, onCancel }: {
  questions: Question[]
  onSubmit: (answers: Record<string, string>) => void
  onCancel: () => void
}) {
  const [picked, setPicked] = useState<Record<number, string[]>>({})
  const [text, setText] = useState<Record<number, string>>({})

  const toggle = (qi: number, label: string, multi: boolean) => {
    setPicked((prev) => {
      const cur = prev[qi] || []
      if (!multi) return { ...prev, [qi]: cur[0] === label ? [] : [label] }
      return { ...prev, [qi]: cur.includes(label) ? cur.filter((l) => l !== label) : [...cur, label] }
    })
  }

  const partsFor = (qi: number) => {
    const parts = [...(picked[qi] || [])]
    const t = (text[qi] || '').trim()
    if (t) parts.push(t)
    return parts
  }
  // Submittable as soon as the form is open: unanswered questions are simply
  // left out of the map (the model sees what was answered). A hard "answer every
  // question" gate used to disable the button — with no :disabled styling it
  // looked clickable and did nothing, which is exactly how a silent dead button
  // happens.
  const submit = () => {
    const answers: Record<string, string> = {}
    questions.forEach((q, qi) => {
      const parts = partsFor(qi)
      if (parts.length) answers[q.question] = parts.join(', ')
    })
    onSubmit(answers)
  }

  // Enter IN A FREE-TEXT FIELD submits, and that is the field's own rule rather than the form's:
  // the box is single-line, so Enter has no other job there, and the reader who has just typed
  // their own answer is finished with the form (`⌘↩` remains the shortcut that works with the
  // focus anywhere — including on an option row, where a bare Enter still toggles it).
  //
  // Two keys are deliberately not this: an Enter that belongs to an IME's candidate window
  // (confirming 中文/日本語 input must never answer the question — the codebase's rule for every
  // key handler), and a MODIFIED Enter, which is the window-level shortcut's and must not submit
  // twice.
  const onInputKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== 'Enter' || imeActive(e)) return
    if (e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return
    e.preventDefault()
    submit()
  }

  // Cmd/Ctrl+Enter submits. Esc deliberately does NOT decline: the form lives in
  // the transcript, where Esc is already "dismiss the @-picker / close a modal",
  // and silently dropping a question would be a nasty surprise.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Enter' && isMod(e)) { e.preventDefault(); submit() }
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  })

  return (
    <div className="ask-form" aria-label="Tachi 提问">
      <div className="ask-head">
        <span className="ask-title">Tachi 想确认几个问题</span>
        <span className="ask-sub">回答后本轮继续执行</span>
      </div>
      <div className="ask-body">
        {questions.map((q, qi) => {
          const options = q.options || []
          const multi = !!q.multi_select
          const chosen = picked[qi] || []
          return (
            <div className="ask-q" key={qi}>
              <div className="ask-q-head">
                <span className="ask-chip">{q.header}</span>
                <span className="ask-question">{q.question}</span>
                {multi ? <span className="ask-tag">可多选</span> : null}
              </div>
              {options.length > 0 && (
                <div className="ask-options">
                  {options.map((o) => {
                    const on = chosen.includes(o.label)
                    return (
                      <div key={o.label} role={multi ? 'checkbox' : 'radio'} aria-checked={on} tabIndex={0}
                        className={`ask-option${on ? ' is-on' : ''}`}
                        title={o.description || ''}
                        onClick={() => toggle(qi, o.label, multi)}
                        onKeyDown={actOnKey(() => toggle(qi, o.label, multi))}>
                        <span className={`ask-mark ${multi ? 'is-box' : 'is-radio'}`}>{on ? (multi ? '✓' : '●') : ''}</span>
                        <span className="ask-label">{o.label}</span>
                        {o.description ? <span className="ask-desc">{o.description}</span> : null}
                      </div>
                    )
                  })}
                </div>
              )}
              <input className="ask-input" value={text[qi] || ''} onChange={(e) => setText((p) => ({ ...p, [qi]: e.target.value }))}
                onKeyDown={onInputKeyDown}
                placeholder={options.length > 0 ? '其他回答（自由输入，可留空）' : '在此输入回答'} />
            </div>
          )
        })}
      </div>
      <div className="ask-actions">
        <span className="ask-hint">Enter / {MOD_KEY}↩ 提交</span>
        <button className="btn ghost" onClick={onCancel}>跳过</button>
        <button className="btn" onClick={submit}>提交</button>
      </div>
    </div>
  )
}

// PermissionForm renders a parked bash permission decision INLINE in the transcript,
// in place of the tool card that is waiting — the same placement convention AskForm
// uses, for the same reason: the decision belongs where the call is, not in a modal
// that hides the conversation it is about.
//
// It shows the agent's own preview verbatim (`$ command` + the matched rule). The
// three buttons mirror the TUI's y/a/n: allow once, stop asking for the rest of this
// session, deny. The middle one is deliberately about the SESSION, not about this
// command: an agent's shell commands almost never repeat verbatim, so 「始终允许这一条」
// would be a button that cannot deliver — and the TUI's prompt has always labelled the
// same choice `[a]lways(session)`. Deny rules stay in force either way (the agent
// decides them before asking at all), which is what the hint says.
//
// No Esc and no default-on-Enter: Esc already means "dismiss the picker / close a
// viewer" everywhere else in this UI, and the decision here can be a destructive
// command — it should not be one habitual keypress away.
// The chrome per kind of ask. The title is the same on every card — it is one
// thing, a permission decision — and only the line beside it says what kind of
// thing is being confirmed; the preview below carries the case itself. The three
// buttons, their wire values and the preview stay shared: the preview is the
// agent's own text and is shown verbatim on every kind.
//
// `sub` carries the one consequence the buttons cannot show: for bash a deny ends
// the turn, a file ask's deny refuses only that call, and MCP search is a SPEND.
// `sessionHint` is the hover on 「本会话都允许」 — the session-wide answer never
// widens into a deny rule, which matters to whoever wrote those rules but not
// enough to sit in the card's head line.
const permCopy: Record<PermissionKind, { title: string; sub: string; sessionHint: string; sessionLabel?: string }> = {
  bash: {
    title: '权限确认',
    sub: '拒绝会结束这一轮',
    sessionHint: '本会话不再问 ask；deny 规则仍然生效',
  },
  mcp_search: {
    title: '权限确认',
    sub: '会花掉一笔钱，并重读一次 prompt',
    sessionHint: '本会话不再问加载花费',
  },
  files: {
    // The preview names the tool and the path, so this sub carries the difference:
    // 「拒绝」 here refuses THIS call only — the turn carries on.
    title: '权限确认',
    sub: '拒绝只拒这一次调用',
    sessionHint: '本会话不再问文件 ask；deny 规则仍然生效',
  },
  computer: {
    // Same shape as files — but 「本会话允许」 is scoped to THIS application, not to
    // the whole session: the other apps still ask.
    title: '权限确认',
    sub: '拒绝只拒这一次调用',
    sessionHint: '本会话不再问这个软件；别的软件照旧要问',
    sessionLabel: '本会话都允许这个软件',
  },
}

function PermissionForm({ perm, onAnswer, hotkey = true }: {
  perm: { req: PermissionRequest; busy?: boolean; err?: string }
  onAnswer: (decision: PermissionDecision) => void
  hotkey?: boolean
}) {
  const busy = !!perm.busy
  const copy = permCopy[perm.req.kind] ?? permCopy.bash
  const sessionLabel = copy.sessionLabel ?? '本会话都允许'

  // Keyboard shortcuts (Y / A / N) when no input or modal owns focus. Only the primary
  // permission card enables this so parallel prompts never get answered simultaneously.
  useEffect(() => {
    if (!hotkey || busy) return
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || imeActive(e) || e.metaKey || e.ctrlKey || e.altKey) return
      const t = e.target as HTMLElement | null
      if (t) {
        const tag = t.tagName
        if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || t.isContentEditable) return
        if (t.closest('[role="dialog"], .cmdk-overlay, .confirm-overlay, .find-bar')) return
      }
      const k = e.key.toLowerCase()
      if (k === 'y') { e.preventDefault(); onAnswer('allow_once') }
      else if (k === 'a') { e.preventDefault(); onAnswer('allow_session') }
      else if (k === 'n') { e.preventDefault(); onAnswer('deny') }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [hotkey, busy, onAnswer])

  // The (Y) / (A) / (N) on the buttons is only printed while those keys can actually answer — the
  // card almost always arrives right after a send, with the caret still in the composer, where Y
  // is just a letter typed into the draft (and a stray `y` plus Enter sends it). Printing a
  // shortcut that does nothing reads as a broken card; the reader finds the real way (the pointer)
  // by themselves once the buttons stop lying.
  const [keysLive, setKeysLive] = useState(false)
  useEffect(() => {
    if (!hotkey) return
    const ownsFocus = (t: EventTarget | null) => {
      const el = t as HTMLElement | null
      if (!el || !el.tagName) return false
      const tag = el.tagName
      return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || !!el.isContentEditable
        || !!el.closest('[role="dialog"], .cmdk-overlay, .confirm-overlay, .find-bar')
    }
    const sync = () => setKeysLive(!ownsFocus(document.activeElement))
    sync()
    document.addEventListener('focusin', sync)
    document.addEventListener('focusout', sync)
    return () => {
      document.removeEventListener('focusin', sync)
      document.removeEventListener('focusout', sync)
    }
  }, [hotkey])
  const hint = hotkey && keysLive

  return (
    <div className="perm-form" aria-label="等待授权">
      <div className="perm-head">
        <span className="perm-title">{copy.title}</span>
        {/* Not 「命中 ask 规则」: that was hard-coded and FALSE for the other way an ask is
            raised — a command the policy could not parse, where no rule was consulted at all (and
            the card then sent the reader looking for a rule they never wrote). What the preview
            below says is the reason; this line only states the consequence. */}
        <span className="perm-sub">{copy.sub}</span>
      </div>
      <pre className="perm-preview">{perm.req.preview}</pre>
      {perm.err ? <div className="perm-err">{perm.err}</div> : null}
      <div className="perm-actions">
        <button className="btn ghost" disabled={busy} title={hint ? '拒绝本次调用（快捷键 N）' : '拒绝本次调用'}
          onClick={() => onAnswer('deny')}>{hint ? '拒绝 (N)' : '拒绝'}</button>
        <button className="btn ghost" disabled={busy} title={hint ? `${copy.sessionHint}（快捷键 A）` : copy.sessionHint}
          onClick={() => onAnswer('allow_session')}>{hint ? `${sessionLabel} (A)` : sessionLabel}</button>
        <button className="btn" disabled={busy} title={hint ? '允许这一次调用（快捷键 Y）' : '允许这一次调用'}
          onClick={() => onAnswer('allow_once')}>{busy ? '已发送…' : (hint ? '允许一次 (Y)' : '允许一次')}</button>
      </div>
    </div>
  )
}

// AgentsIcon marks the node board's trigger: the machines this one may delegate to, and the links
// between them.
function AgentsIcon() {
  return <Icon as={Network} size={ICON_XS} />
}

// AgentsPanel is the node board: the machines this one may delegate to, and what each of them says
// about itself.
//
// Three rows of information per node, and they are deliberately NOT merged, because apart each one
// means something different: the name and the address are what THIS machine chose to call it and
// where it was told to look (config), the identity is what the handshake proved (the one thing a peer
// cannot claim), and the card's name and description are what the node says about ITSELF (which any
// key can claim). The panel labels the last one 自称 so a reader is not left to guess which of the
// three is evidence. Which of the three an ADDRESS is, when the peer has also said one about itself,
// is the backend's call (node/peerdir.go): the row shows where this machine will dial FIRST.
//
// A fourth mark rides on the folded row: HOW this machine came to know the node (配置 / mDNS /
// gossip). It is not a fourth kind of evidence — it is a property of the ROW rather than of the
// machine, which is why it sits on the folded row instead of inside the detail: it is the answer to
// "why is this row here at all", and for a machine nobody configured that question is the first one a
// reader has. Which neighbour named it is deliberately not shown (that is a log's business, and the
// identity that vouched rotates as the rounds go by).
//
// It keeps no state of its own beyond which rows are open: what it draws is what the backend last
// said, so a panel reopened after a refresh agrees with a live one.
function AgentsPanel({ board, busy, onClose, onRefresh, floating }: {
  board: PeerBoardVO | null
  busy: boolean
  onClose: () => void
  onRefresh: () => void
  /** Where it sits relative to its trigger (see popover.ts). */
  floating: PopoverPosition
}) {
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})

  // Click outside closes the popover, with its own trigger excluded: that button owns open/close,
  // and closing here would fight the reopen from its own click handler. Escape closes it too — the
  // same contract the MCP panel beside it and the cron panel have (see MCPPanel's note).
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || floating.isInside(t) || t.closest('.agents-btn')) return
      onClose()
    }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [onClose, floating.isInside])

  const peers = board?.peers || []
  const up = peers.filter((p) => p.reachable).length

  return (
    <div className="popover-panel mcp-panel agents-panel" ref={floating.panelRef} style={floating.style}>
      <div className="mcp-head">
        <span className="mcp-head-text">
          <span className="mcp-title">Agents</span>
          <span className="mcp-total">
            {board?.anyChecked ? `${up}/${peers.length} 可达 · 上次检查 ${board.checkedAt}` : '还没检查过'}
          </span>
        </span>
        <button className="agents-refresh" onClick={onRefresh} disabled={busy}>
          {busy ? '检查中…' : '刷新'}
        </button>
        <button className="mcp-close" onClick={onClose} title="关闭" aria-label="关闭"><Icon as={X} size={ICON_SM} /></button>
      </div>
      <div className="mcp-body">
        {peers.length === 0 && <div className="mcp-empty">还没有可委派的节点</div>}
        {peers.map((p) => {
          // Rows are keyed and remembered by identity, not by name: a name is what the node is
          // CALLED (two machines may call themselves the same thing), and it may change while the
          // panel is open — the key must not. A row with no identity yet falls back to its name,
          // which is the only handle it has.
          const rowKey = p.nodeId || p.name
          const isOpen = !!expanded[rowKey]
          const card = p.card
          const skills = card?.skills || []
          return (
            <div className="mcp-server" key={rowKey}>
              <div className="mcp-server-row" onClick={() => setExpanded((prev) => ({ ...prev, [rowKey]: !isOpen }))}>
                <span className={`mcp-server-state ${p.reachable ? 'on' : p.checked ? 'off' : ''}`}>
                  {p.reachable ? '●' : p.checked ? '○' : '·'}
                </span>
                <span className="mcp-server-name">{p.name}</span>
                {/* The identity, right beside the name: it is what makes "which machine is this"
                    answerable, and it is never the name the node reports about itself. */}
                <span className="agents-id" title={p.nodeId || '本机还没跟它连过，身份在第一次出站接触时才记下'}>
                  {p.nodeIdLabel}
                </span>
                {/* HOW this machine came to know it: 配置 / mDNS / gossip, several joined. It sits
                    beside the identity because together they answer the question the row raises —
                    "which machine is this, and why is it in my list at all" — while the identity
                    alone cannot: a machine nobody configured has no other explanation for being
                    here. The visible words are the protocol's (that is what the backend states);
                    the tooltip is what they mean to a person. Not rendered at all when there is
                    nothing to state, rather than an empty chip. */}
                {p.source ? (
                  <span className="agents-src" title="来源：配置 / 局域网 / 邻居">
                    {p.source}
                  </span>
                ) : null}
                <span className="mcp-toolcount">{p.reach}</span>
                <span className="mcp-caret"><Caret /></span>
              </div>
              {isOpen && (
                <div className="agents-detail">
                  <div className="agents-line"><span className="agents-k">地址</span><span className="agents-v agents-mono">{p.url}</span></div>
                  {p.note ? <div className="agents-line"><span className="agents-k">备注</span><span className="agents-v">{p.note}</span></div> : null}
                  {card ? (
                    <>
                      <div className="agents-line">
                        <span className="agents-k">自称</span>
                        <span className="agents-v">{card.name}{card.version ? ` · v${card.version}` : ''}</span>
                      </div>
                      {card.description ? <div className="agents-line"><span className="agents-k"></span><span className="agents-v">{card.description}</span></div> : null}
                      {card.capabilities?.length ? (
                        <div className="agents-line"><span className="agents-k">能力</span><span className="agents-v">{card.capabilities.join(' · ')}</span></div>
                      ) : null}
                      {(card.interfaces || []).map((i) => (
                        <div className="agents-line" key={i.url}>
                          <span className="agents-k">入口</span>
                          <span className="agents-v agents-mono">{i.url}（{i.protocolBinding} {i.protocolVersion}）</span>
                        </div>
                      ))}
                      {/* The skills are entries of ONE list, so the label is written once and every
                          entry hangs under it (the same hanging indent every other field gets) —
                          repeating 技能 per line spent a column of a narrow panel saying nothing new.
                          The name carries the brighter ink and its description follows, which is
                          also what makes the list scannable: five skills are five NAMES to read. */}
                      {skills.length ? (
                        <div className="agents-line">
                          <span className="agents-k">技能</span>
                          <span className="agents-v">
                            {skills.map((s) => (
                              <span className="agents-skill" key={s.name}>
                                <span className="agents-skill-name">{s.name}</span>
                                {s.description ? ` — ${s.description}` : ''}
                              </span>
                            ))}
                          </span>
                        </div>
                      ) : null}
                    </>
                  ) : (
                    <div className="agents-line">
                      <span className="agents-k">卡片</span>
                      <span className="agents-v">{p.checked ? (p.err || '它没有回答') : '还没检查（点刷新）'}</span>
                    </div>
                  )}
                  {/* The reference is offered only when the backend has one to offer: a node this
                      machine holds no identity for has none (the identity line above says why), and
                      rendering an empty `@agent:` would hand the reader something to insert that the
                      expansion cannot resolve. */}
                  {p.ref ? (
                    <div className="agents-line">
                      <span className="agents-k">引用</span>
                      <span className="agents-v agents-mono">{p.ref}</span>
                    </div>
                  ) : null}
                </div>
              )}
            </div>
          )
        })}
      </div>
    </div>
  )
}

// OptionPicker is a compact frosted popover selector used by status-bar switches
// (ThinkingSelect, ApprovalSelect) so they match ProviderPicker's glass surface
// instead of opening raw OS <select> popups.
interface PickerOption {
  value: string
  label: string
  desc?: string
}

function OptionPicker({
  options,
  value,
  display,
  prefix,
  ariaLabel,
  title,
  className,
  disabled,
  onPick,
}: {
  options: PickerOption[]
  value: string
  display?: string
  prefix?: string
  ariaLabel: string
  title?: string
  className?: string
  disabled?: boolean
  onPick: (value: string) => void
}) {
  const [open, setOpen] = useState(false)
  const [idx, setIdx] = useState(0)
  const pos = usePopoverPosition(open)

  useEffect(() => {
    if (!open) return
    const cur = options.findIndex((o) => o.value === value)
    setIdx(cur >= 0 ? cur : 0)
  }, [open, options, value])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || pos.isInside(t)) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setOpen(false)
        return
      }
      const step = listNav(e)
      if (step !== 0 && options.length > 0) {
        e.preventDefault()
        setIdx((i) => (i + step + options.length) % options.length)
        return
      }
      if (e.key === 'Enter' && options.length > 0) {
        e.preventDefault()
        const opt = options[Math.min(idx, options.length - 1)]
        if (opt) {
          setOpen(false)
          onPick(opt.value)
        }
      }
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, pos.isInside, options, idx, onPick])

  const active = options.find((o) => o.value === value)
  const text = display ?? active?.label ?? value

  return (
    <span className="popover-anchor" ref={pos.anchorRef}>
      {open ? (
        <div className="popover-panel option-menu" role="listbox" aria-label={ariaLabel}
          ref={pos.panelRef} style={pos.style}>
          {options.map((opt, i) => {
            const isActive = opt.value === value
            const isHover = i === idx
            return (
              <button
                key={opt.value}
                type="button"
                role="option"
                aria-selected={isActive}
                data-value={opt.value}
                className={`option-menu-row${isHover ? ' is-selected' : ''}${isActive ? ' is-active' : ''}`}
                onMouseEnter={() => setIdx(i)}
                onClick={() => { setOpen(false); onPick(opt.value) }}
              >
                <span className="option-menu-main">
                  <span className="option-menu-label">{opt.label}</span>
                  {opt.desc ? <span className="option-menu-desc">{opt.desc}</span> : null}
                </span>
                {isActive ? <span className="option-menu-check"><Icon as={Check} size={ICON_XS} /></span> : null}
              </button>
            )
          })}
        </div>
      ) : null}
      <button
        type="button"
        className={`provider-select${className ? ' ' + className : ''}`}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-label={ariaLabel}
        data-value={value}
        disabled={disabled}
        title={title}
        onClick={() => setOpen((v) => !v)}
      >
        {prefix ? <span className="status-select-prefix">{prefix}</span> : null}
        <span className="status-select-val">{text}</span>
      </button>
    </span>
  )
}

// ThinkingSelect lets the reader adjust reasoning effort from a frosted popover menu.
function ThinkingSelect({
  levels,
  labels,
  value,
  onChange,
}: {
  levels: readonly string[]
  labels: Record<string, string>
  value: string
  onChange: (level: string) => void
}) {
  const list = useMemo(() => {
    const raw = levels.includes(value) ? [...levels] : [value, ...levels]
    return raw.map((l) => ({ value: l, label: labels[l] || l }))
  }, [levels, labels, value])

  return (
    <OptionPicker
      options={list}
      value={value}
      prefix="思考"
      ariaLabel="思考级别"
      title="思考级别（推理强度）"
      className="thinking-select"
      onPick={onChange}
    />
  )
}

const APPROVAL_OPTIONS: PickerOption[] = [
  { value: 'ask', label: '需要审批', desc: '敏感操作执行前先确认' },
  { value: 'skip', label: '无需审批', desc: '本会话自动放行询问规则' },
]

// ApprovalSelect is 「命中 ask 规则时要不要先问你」— one switch, two readers (the agent's
// session-level allow and the card). It is its own component because the remote view shows the
// SAME switch for a conversation on another machine: one control, one wording, in both footers.
function ApprovalSelect({ skip, disabled, title, onChange }: {
  skip: boolean
  disabled?: boolean
  title?: string
  onChange: (skip: boolean) => void
}) {
  return (
    <OptionPicker
      options={APPROVAL_OPTIONS}
      value={skip ? 'skip' : 'ask'}
      ariaLabel="权限审批"
      title={title || '命中 ask 规则时是否先问你'}
      className={`approval-select${skip ? ' is-skip' : ''}`}
      disabled={disabled}
      onPick={(v) => onChange(v === 'skip')}
    />
  )
}

// AttentionItem represents one background session surfaced in the titlebar's
// multi-task attention pill and popover.
export interface AttentionItem {
  session: SessionItem
  groupName: string
  kind: 'waiting' | 'unseen' | 'running'
  detail: string
}

function AttentionDot({ kind }: { kind: AttentionItem['kind'] }) {
  if (kind === 'waiting') return <span className="wait-dot" aria-hidden="true" />
  if (kind === 'running') return <span className="spin-dot" aria-hidden="true" />
  return <span className="attention-dot" aria-hidden="true" />
}

function AttentionSection({ title, items, onPick }: {
  title: string
  items: AttentionItem[]
  onPick: (s: SessionItem) => void
}) {
  if (items.length === 0) return null
  return (
    <div className="attention-section">
      <div className="attention-sec-title">{title}（{items.length}）</div>
      {items.map((item) => (
        <button key={item.session.id} type="button" className="attention-row"
          onClick={() => onPick(item.session)}>
          <AttentionDot kind={item.kind} />
          <span className="attention-row-main">
            <span className="attention-row-title">{item.session.title || '未命名会话'}</span>
            <span className="attention-row-meta">
              {item.groupName}{item.detail ? ` · ${item.detail}` : ''}
            </span>
          </span>
        </button>
      ))}
    </div>
  )
}

/**
 * Titlebar pill for background sessions needing user attention (waiting for
 * approval/input, or finished unread). Stays hidden when nothing needs
 * attention; 1 click jumps directly when a single item needs attention, or
 * opens a picker list across all projects when multiple are pending.
 */
function AttentionPill({ waiting, unseen, running, currentId, onPick, onJumpNext }: {
  waiting: AttentionItem[]
  unseen: AttentionItem[]
  running: AttentionItem[]
  currentId: string
  onPick: (s: SessionItem) => void
  onJumpNext: () => void
}) {
  const [open, setOpen] = useState(false)
  const pos = usePopoverPosition(open)
  const totalActionable = waiting.length + unseen.length

  useEffect(() => {
    setOpen(false)
  }, [currentId])

  useEffect(() => {
    if (totalActionable === 0) setOpen(false)
  }, [totalActionable])

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || pos.isInside(t) || t.closest('.attention-btn')) return
      setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        setOpen(false)
      }
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, pos.isInside])

  if (totalActionable === 0) return null

  const primary = waiting[0] || unseen[0]
  const hasWaiting = waiting.length > 0
  const label = hasWaiting ? `${waiting.length} 待确认` : `${unseen.length} 未读`
  const tooltip = totalActionable === 1
    ? `「${primary.session.title || '未命名会话'}」${primary.detail ? `（${primary.detail}）` : ''} — 点击直接切过去（${MOD_KEY}⇧J）`
    : `点击查看所有待处理会话（${MOD_KEY}⇧J 依次跳转）`

  const handleClick = () => {
    if (totalActionable === 1) {
      setOpen(false)
      onPick(primary.session)
      return
    }
    setOpen((v) => !v)
  }

  return (
    <span className="popover-anchor attention-anchor" ref={pos.anchorRef}>
      {open ? (
        <div className="popover-panel attention-panel" ref={pos.panelRef} style={pos.style}>
          <div className="attention-head">
            <span className="attention-title">并行会话提醒</span>
            <span className="attention-head-actions">
              <button type="button" className="attention-next"
                title={`跳到下一个需要处理的会话（${MOD_KEY}⇧J）`}
                onClick={() => { setOpen(false); onJumpNext() }}>
                下一个 ({MOD_KEY}⇧J)
              </button>
              <button type="button" className="mcp-close" aria-label="关闭" onClick={() => setOpen(false)}>
                <Icon as={X} size={ICON_XS} />
              </button>
            </span>
          </div>
          <div className="attention-body">
            <AttentionSection title="等你确认" items={waiting} onPick={(s) => { setOpen(false); onPick(s) }} />
            <AttentionSection title="刚完成未看" items={unseen} onPick={(s) => { setOpen(false); onPick(s) }} />
            <AttentionSection title="还在运行" items={running} onPick={(s) => { setOpen(false); onPick(s) }} />
          </div>
        </div>
      ) : null}
      <button type="button"
        className={`attention-btn no-drag ${hasWaiting ? 'is-waiting' : 'is-unseen'}`}
        aria-haspopup={totalActionable > 1 ? 'dialog' : undefined}
        aria-expanded={totalActionable > 1 ? open : undefined}
        title={tooltip}
        onClick={handleClick}>
        <AttentionDot kind={hasWaiting ? 'waiting' : 'unseen'} />
        <span>{label}</span>
      </button>
    </span>
  )
}

export { AttentionPill, ContextMeter, ContextRing, CacheRing, ProcessStrip, RollingLine, ThinkingPart, ThinkingBlock, NoticePart, UserBubble, TurnMenu, CommandPicker, CommitRootPicker, CopyIcon, ToolCard, MCPPanel, AgentsPanel, RootsPanel, WorktreeForm, BranchIcon, AtFilePicker, AskForm, PermissionForm, SettingsIcon, MCPIcon, AgentsIcon, PinIcon, ThemeToggle, Caret, EyeIcon, MoreRows, ProviderPicker, ThinkingSelect, ApprovalSelect }
