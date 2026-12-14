// The plan panel: the footer chip's popover — the plan this session is working from, the
// other plans it has, the plan's own prose, and the file behind it.
//
// It hangs off its trigger like the MCP and working-directory panels instead of covering
// the conversation: a plan is something you consult WHILE the agent works ("which step is
// it on now?"), and a modal would hide the very transcript you are following.
//
// Data comes from the plan files (AgentService.GetPlan), not from the transcript: SavePlan
// writes one file per plan, so the files are the documents — which is what makes the panel
// survive a restart, show plans saved by another frontend, and list a session's earlier
// plans at all.

import { memo, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Check, ChevronDown, ChevronRight, Circle, FileText, ListChecks, Play, X, type LucideIcon } from 'lucide-react'
import type { PopoverPosition } from './popover'
import { AgentService, type PlanEntryVO, type PlanStepVO, type PlanVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { planAllDone, type InlinePlanData } from './lib'
import { FilePreviewOverlay } from './filepreview'
import { Icon, ICON_XS } from './icons'
import { MarkdownBlock } from './markdown'
import { CloseButton, ViewerOverlay } from './viewer'

// STEP_META is the three statuses SavePlan accepts, in the order they take over a step's
// life. The icon carries the meaning; the colour only reinforces it.
const STEP_META: Record<string, { icon: LucideIcon; label: string }> = {
  completed: { icon: Check, label: '已完成' },
  in_progress: { icon: Play, label: '进行中' },
  pending: { icon: Circle, label: '待办' },
}

// planProgress counts a plan's steps, for the chip's "3/7" and the panel's header.
function planProgress(steps: PlanStepVO[] | null | undefined): { done: number; total: number } {
  const list = steps || []
  return { done: list.filter((s) => s.status === 'completed').length, total: list.length }
}

function PlanStepList({ steps }: { steps: PlanStepVO[] }) {
  if (steps.length === 0) return null
  return (
    <ol className="plan-steps">
      {steps.map((s, i) => {
        const meta = STEP_META[s.status] || STEP_META.pending
        return (
          <li key={i} className={`plan-step is-${s.status}`} title={meta.label}>
            <span className="plan-step-ico"><Icon as={meta.icon} size={13} /></span>
            <span className="plan-step-text">{s.content}</span>
          </li>
        )
      })}
    </ol>
  )
}

/**
 * Renders a SavePlan snapshot inline in the transcript. When a newer turn
 * updates the same plan (`superseded`), earlier snapshots fold into a one-line
 * summary row while the latest turn keeps the full checklist open. A plan whose
 * steps are all completed renders nothing at all — see the early return below.
 */
export const PlanInlineCard = memo(function PlanInlineCard({ plan, workDir, superseded = false, onOpenPanel, onFoldToggle }: {
  plan: InlinePlanData
  workDir: string
  superseded?: boolean
  onOpenPanel?: () => void
  onFoldToggle?: () => void
}) {
  const [open, setOpen] = useState(!superseded)
  const [showDoc, setShowDoc] = useState(false)
  const settled = useRef(false)

  useEffect(() => {
    setOpen(!superseded)
  }, [superseded])

  useLayoutEffect(() => {
    if (!settled.current) {
      settled.current = true
      return
    }
    onFoldToggle?.()
  }, [open, showDoc])

  // A finished plan leaves the transcript instead of sitting above every later answer with
  // nothing left to say. Nothing is lost by hiding it: the footer's 计划 chip opens the same
  // plan (with its prose, its file and its earlier plans) whenever the reader wants it back.
  // This sits after the hooks above, and the transcript additionally drops a finished plan's
  // EARLIER snapshots, which are not all-done themselves (see Transcript's finishedPlans).
  const allDone = planAllDone(plan.steps)
  const leftFlow = useRef(false)
  useLayoutEffect(() => {
    // Losing the card's height is a layout change like a fold toggle: a reader following the
    // bottom has to be pinned again, or they land above the answer still being written.
    if (!allDone || leftFlow.current) return
    leftFlow.current = true
    onFoldToggle?.()
  }, [allDone])

  if (allDone) return null

  const { done, total } = planProgress(plan.steps)
  const activeStep = plan.steps.find((s) => s.status === 'in_progress')

  return (
    <div className={`plan-inline${superseded ? ' is-superseded' : ''}`}>
      <div className="plan-inline-bar">
        <button type="button" className="plan-inline-toggle" aria-expanded={open}
          onClick={() => setOpen((v) => !v)}>
          <span className="plan-inline-ico">
            <Icon as={superseded ? Check : ListChecks} size={superseded ? 13 : 15} />
          </span>
          <span className="plan-inline-title">
            {superseded ? `已更新计划 · ${plan.title}` : plan.title}
          </span>
          {/* The current step in one line is for the FOLDED card: open, the list below says it
              itself, and saying it twice reads as two current steps. */}
          {!superseded && activeStep && !open ? (
            <span className="plan-inline-active" title={activeStep.content}>· {activeStep.content}</span>
          ) : null}
          <span className="plan-inline-count">{done}/{total}</span>
          <span className="plan-inline-caret">
            <Icon as={open ? ChevronDown : ChevronRight} size={13} />
          </span>
        </button>
        {onOpenPanel && !superseded ? (
          <button type="button" className="plan-inline-more" title="查看全部计划与文件详情"
            onClick={onOpenPanel}>详情</button>
        ) : null}
      </div>
      {/* How far along, at a glance: the count's other half, and the separator between the bar and
          the list. A superseded snapshot is history and wears neither. */}
      {!superseded ? (
        <div className="plan-inline-progress"
          {...(total > 0 ? { role: 'progressbar', 'aria-label': '计划进度', 'aria-valuenow': done, 'aria-valuemin': 0, 'aria-valuemax': total } : {})}>
          <span style={{ width: `${total > 0 ? (done / total) * 100 : 0}%` }} />
        </div>
      ) : null}
      {open ? (
        <div className="plan-inline-body">
          <PlanStepList steps={plan.steps} />
          {plan.content ? (
            <div className="plan-doc-wrap">
              <button type="button" className="plan-doc-toggle" onClick={() => setShowDoc((v) => !v)}>
                <Icon as={FileText} size={13} />
                {showDoc ? '收起说明' : '查看说明'}
              </button>
              {showDoc ? <div className="plan-doc"><MarkdownBlock text={plan.content} workDir={workDir} /></div> : null}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  )
})

// planWhen renders a plan's mtime the way a list needs it: short, and unambiguous between
// today and an older day.
function planWhen(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const sameDay = d.toDateString() === new Date().toDateString()
  return d.toLocaleString('zh-CN', sameDay
    ? { hour12: false, hour: '2-digit', minute: '2-digit' }
    : { hour12: false, month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' })
}

// PlanChip is the footer trigger. It only exists when the session has a plan, and it
// carries the progress so the usual question ("how far along?") needs no click.
export const PlanChip = memo(function PlanChip({ plan, open, onToggle }: {
  plan: PlanVO | null
  open: boolean
  onToggle: () => void
}) {
  const { done, total } = planProgress(plan?.steps)
  return (
    <button type="button" className="plan-chip" aria-expanded={open}
      title={`本会话的计划：${plan?.title || ''}（点击查看）`} onClick={onToggle}>
      <span className="plan-ico"><Icon as={ListChecks} size={ICON_XS} /></span>
      <span className="plan-chip-label">计划</span>
      {total > 0 ? <span className="plan-chip-count">{done}/{total}</span> : null}
    </button>
  )
})

export const PlanPanel = memo(function PlanPanel({ plan, workDir, onSelect, onDelete, onClose, floating }: {
  plan: PlanVO | null
  workDir: string
  // Switch which plan is shown. The list is already in the payload; App re-reads the
  // chosen file so the panel never renders a plan it has not loaded.
  onSelect?: (path: string) => void
  onDelete?: (path: string) => void
  onClose: () => void
  /** Where it sits relative to its trigger (see popover.ts). */
  floating: PopoverPosition
}) {
  const [peek, setPeek] = useState(false)
  const [showDoc, setShowDoc] = useState(false)
  const [confirm, setConfirm] = useState<PlanEntryVO | null>(null)

  // Same dismissal contract as the MCP / roots panels: click outside, or Esc. The chip
  // that owns open/close is excluded, or closing here would fight its own click. The
  // delete confirmation is part of the panel, so Esc closes it first.
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (peek) return
      const t = e.target as HTMLElement | null
      if (!t || floating.isInside(t) || t.closest('.plan-chip')) return
      onClose()
    }
    const onKey = (e: KeyboardEvent) => {
      if (peek) return
      if (e.key !== 'Escape') return
      if (confirm) { setConfirm(null); return }
      onClose()
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [onClose, confirm, peek, floating.isInside])

  const steps = plan?.steps || []
  const { done, total } = planProgress(plan?.steps)
  const plans = plan?.plans || []
  // Captured outside the JSX so the callbacks below see a narrowed string (a `?.` in a
  // render branch does not narrow inside a closure).
  const path = plan?.path || ''

  return (
    <div className="popover-panel plan-panel" ref={floating.panelRef} style={floating.style}>
      <div className="plan-head">
        <span className="plan-ico"><Icon as={ListChecks} size={ICON_XS} /></span>
        <span className="plan-title" title={plan?.title}>{plan?.title || '计划'}</span>
        {total > 0 ? <span className="plan-count">{done}/{total}</span> : null}
      </div>
      {/* The list only appears when there is something to choose: a session accumulates
          plans (one file each), and before this they were invisible — the panel showed the
          newest and mentioned the rest only as a number. */}
      {plans.length > 1 ? (
        <div className="plan-list">
          {plans.map((p) => (
            <div key={p.path} className={`plan-item${p.path === path ? ' is-current' : ''}`}>
              <button type="button" className="plan-item-main" onClick={() => onSelect?.(p.path)}
                title={p.path}>
                <span className="plan-item-title">{p.title}</span>
                <span className="plan-item-meta">{p.done}/{p.total}{planWhen(p.updatedAt) ? ' · ' + planWhen(p.updatedAt) : ''}</span>
              </button>
              {onDelete ? (
                <button type="button" className="plan-item-del" title="删除这份计划" aria-label="删除这份计划"
                  onClick={() => setConfirm(p)}><Icon as={X} size={11} /></button>
              ) : null}
            </div>
          ))}
        </div>
      ) : null}
      {plan?.note ? <div className="plan-note">{plan.note}</div> : null}
      <PlanStepList steps={steps} />
      {/* The prose is a click away: the steps are what you check while working, and the
          plan document is what you read when you come back to it. */}
      {plan?.content ? (
        <div className="plan-doc-wrap">
          <button type="button" className="plan-doc-toggle" onClick={() => setShowDoc((v) => !v)}>
            <Icon as={FileText} size={13} />
            {showDoc ? '收起正文' : '查看正文'}
          </button>
          {showDoc ? <div className="plan-doc"><MarkdownBlock text={plan.content} workDir={workDir} /></div> : null}
        </div>
      ) : null}
      {path ? (
        <div className="plan-foot">
          <span className="plan-path" title={path}><bdi>{path}</bdi></span>
          <button type="button" className="plan-btn" onClick={() => setPeek(true)}>预览</button>
          <button type="button" className="plan-btn"
            onClick={() => { AgentService.OpenPath(path).catch(() => {}) }}>打开</button>
        </div>
      ) : null}
      {peek && plan?.content ? (
        <ViewerOverlay label={plan.title || '计划'} onClose={() => setPeek(false)} stageClass="is-doc" findable
          selectionSource={path || plan.title || '计划'} controls={<>
            {path ? (
              <button className="viewer-btn" title="用系统默认应用打开"
                onClick={() => { AgentService.OpenPath(path).catch(() => {}) }}>打开</button>
            ) : null}
            <CloseButton onClose={() => setPeek(false)} />
          </>}>
          <div className="viewer-doc"><MarkdownBlock text={plan.content} workDir={workDir} /></div>
        </ViewerOverlay>
      ) : peek && path ? (
        <FilePreviewOverlay path={path} name={path.split('/').pop()} onClose={() => setPeek(false)} />
      ) : null}
      {confirm ? (
        <div className="confirm-overlay" onClick={() => setConfirm(null)}>
          <div className="confirm-box" onClick={(e) => e.stopPropagation()}>
            <div className="confirm-msg">删除计划「{confirm.title}」？</div>
            <div className="confirm-sub">文件会被删除，不可恢复：{confirm.path.split('/').pop()}</div>
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setConfirm(null)}>取消</button>
              <button className="btn danger"
                onClick={() => { const p = confirm.path; setConfirm(null); onDelete?.(p) }}>删除</button>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
})
