import { Fragment, memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Dialogs, Events } from '@wailsio/runtime'
import { AgentService, ComputerService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import {
  THINKING_LEVELS,
  THINKING_LEVEL_LABEL,
  PAGE_SIZE,
  type Message,
  type PermissionDecision,
  type PermissionRequest,
  type SessionItem,
} from './types'
import { buildTurns, copyText, cronMarkLabel, fmtCredit, fmtDur, fmtRowWhen, fmtTime, imeActive, parsePlanArgs, planAllDone, planToInlineData, stepWidePanelWidth, tpsTier, actOnKey, sessionGroups, sessionGroupKey, rewindTargetForMessage, latestSessionOf, newestOf, looseMembers, nextSessionAfter, LOOSE_LABEL, LOOSE_GROUP_KEY, BUSY_LABEL, BUSY_GROUP_KEY, managedLabel, managedChip, managedReadOnlyNote, WIDE_PANEL_DEFAULT_WIDTH, type InlinePlanData, type SessionRow, type SessionGroup } from './lib'
import { lastAssistantIndex, savedPlanPart, turnView, answerTextOf, processLiveText, type IndexedPart } from './transcript'
import {
  AttentionPill, ContextMeter, CacheRing, ProcessStrip, UserBubble, TurnMenu, MCPPanel, AgentsPanel, AskForm, PermissionForm,
  ProviderPicker, ThinkingSelect, ApprovalSelect,
  SettingsIcon, MCPIcon, AgentsIcon, PinIcon, ThemeToggle, RootsPanel, Caret, MoreRows, WorktreeForm, BranchIcon,
  type AttentionItem, type TurnMenuItem, type WorktreeFormState,
} from './components'
import { clampMenu, usePopoverPosition } from './popover'
import { Icon, ICON_MD, ICON_SM, ICON_XS } from './icons'
import { Activity, ArrowDown, Check, Clock, Copy, FileDiff, FileText, Folder, GitFork, Globe, Monitor, PanelLeft, PanelRight, PenLine, Plus, Search, Server, Sparkles, Square, Terminal } from 'lucide-react'
import { TurnPart } from './parts'
import { MarkdownBlock, UserImageStrip } from './markdown'
import { TurnDiffOverlay } from './diff'
import { CronPage, CronPanel } from './cron'
import { TasksPanel, taskKey } from './tasks'
import { TerminalPanel } from './terminal'
import { BrowserPanel, type BrowserWaitingItem } from './browserpanel'
import { ComputerViewPanel } from './computerviewpanel'
import { OneOffPanel, useOneOffs, oneOffRunLabel, oneOffRunningLabel, ONE_OFF_PANEL_DEFAULT_WIDTH, stepOneOffWidth, type OneOffFocus } from './oneoff'
import { FileTreePanel, FILE_TREE_DEFAULT_WIDTH, stepFileTreeWidth } from './filetree'
import { PreviewPanel, PREVIEW_PANEL_DEFAULT_WIDTH, stepPreviewWidth } from './filepreviewpanel'
import { onOpenPreview, type PreviewTarget } from './previewopen'
import { FileView } from './fileview'
import { onQuoteSelection, SelectionAsk } from './selask'
import { parseDisplayTokens } from './drafteditor'
import { useFileTree, type OpenFile } from './useFileTree'
import { RewindChainOverlay } from './rewindchain'
import { SearchPalette, ModelPalette, type ProjectChoice, type SearchTab } from './palette'
import type { OneOffRun } from './agentEvents'
import type { BackgroundTaskVO, ComputerBarStateVO, EnterComputerModeResultVO, OneOffVO, PeerBoardVO, ProjectVO, RewindPreviewVO, RewindTurnVO, CronJobVO, CronTargetVO, FileMatchVO, TurnChangesVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { PlanChip, PlanInlineCard, PlanPanel } from './plan'
import { SettingsPage } from './settings'
import { RemotePage } from './remote'
import { FindBar, useFind } from './find'
import { useSidebarWidth } from './sidebar'
import { bumpFocusedFontSize, reconcileFontScale, resetFocusedFontSize } from './fontsize'
import { useTheme, useThemeHostSync } from './theme'
import { isMod, IS_MAC, MOD_KEY } from './platform'
import type { Question } from '../bindings/github.com/monsterxx03/tachi/agent/tools'
import type { PlanVO, SessionRootsVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

import { pushPart, finishNotice, setPartDiffs, togglePartDiff, turnDiffStat } from './transcript'
import { useSessionTranscript } from './useTranscript'

import { useAgentStatus, useSessionUsage, useAgentStream, useOneOffStream, useWorkspaceChanged, useMCPAuth, useMCPReady, usePeersChanged, useTasksChanged, useTerminalUpdated, useUnseenSessions, useCronRunningSessions } from './agentEvents'
import { useComposer, Composer, ComposerStatus } from './composer'
// CHAT_FIND_SCOPE is what ⌘F may find in the CONVERSATION: the reader's own words and the model's
// prose, and nothing else. Most of a session's text is tool arguments and tool output — a search over
// the whole transcript is a search over file dumps (issue #35). Positive rather than a skip list, for
// find.tsx's reason: a card type added later must not join the search by accident.
//
// The two containers are stable because they are the app's "this is prose" markers: a user bubble's
// content, and MarkdownBlock's root (every text part and every turn conclusion). Thinking rows,
// notices, process strips, tool cards, file cards and forms all live outside them.
const CHAT_FIND_SCOPE = '.msg-user .msg-content, .assistant-text'

// How many rows of ONE sidebar group are rendered at first, and how much each arrival at that
// group's tail adds (see the window state in App, and MoreRows in components.tsx). A constant rather
// than a prop or a setting: the point is to paint the newest screenful and nothing beyond it, and a
// number a reader could tune would only be a way to make the sidebar slow again.
const SIDEBAR_WINDOW_ROWS = 30

// groupKey is the sidebar's key for ONE group: the project's own id, or LOOSE_GROUP_KEY for the
// bucket. Module-level because it is pure AND because the row window's grow callback is memoized on
// it: a per-render closure here would re-create that callback, and the reveal effect — which lists
// it as a dependency — would then run on every render.
function groupKey(g: SessionGroup<SessionItem>): string {
  return g.project?.id || LOOSE_GROUP_KEY
}

// trimFreed says what a /trim freed, in the units it was freed in. Text and images are
// reported apart because they are different problems: "释放约 121 字符" after removing a
// screenshot is exactly the sentence that made an oversized request look inexplicable.
function trimFreed(chars: number, imageBytes: number): string {
  const images = imageBytes > 0
    ? (imageBytes >= 1024 * 1024 ? `${(imageBytes / 1024 / 1024).toFixed(1)} MB` : `${Math.round(imageBytes / 1024)} KB`) + ' 图片'
    : ''
  if (images && chars > 0) return `${images} + ${chars} 字符`
  if (images) return images
  return `${chars} 字符`
}

// ── Memoized transcript pieces ──────────────────────────────────────────────
// Streaming replaces only the message being written (its siblings keep the
// same object references), so memoization here means every earlier turn — and
// its already-parsed markdown — is skipped on each animation frame. Without
// this, a long session re-parsed the whole transcript dozens of times per
// second, which is what made output feel jumpy.

// The markdown, the tool cards and the attachment cards are rendered by their own
// modules (markdown.tsx / components.tsx / filepreview.tsx); WHICH piece a part turns
// into is decided in parts.tsx, shared with the side-channel panel so a replayed run
// and a live turn render identically.

// BtwNote is a /btw side question's answer — a note beside the conversation, not a turn in it.
//
// It has no footer of its own (no cost, no rewind, no review, no fork) because none of those
// describe a question that writes nothing; the rail and the label are what keep it from being
// read as just another reply. `running` is the answer still streaming: the header says so,
// rather than showing a spinner where a turn would show its process strip.
const BtwNote = memo(function BtwNote({ m, workDir }: { m: Message; workDir: string }) {
  return (
    <div className="msg msg-btw">
      <div className="btw-head">
        <span className="btw-label">旁注</span>
        <span className="btw-question">{m.btwQuestion}</span>
        {m.running ? <span className="btw-live">回答中…</span> : null}
      </div>
      {(m.btwTools || []).length > 0 ? (
        <div className="btw-tools">
          {(m.btwTools || []).map((line, i) => <div className="btw-tool" key={i}>· {line}</div>)}
        </div>
      ) : null}
      {m.text ? <div className="btw-body"><MarkdownBlock text={m.text} workDir={workDir} /></div> : null}
      {m.btwError ? <div className="btw-error">✗ {m.btwError}</div> : null}
    </div>
  )
})

const AssistantBubble = memo(function AssistantBubble({ m, sessionId, workDir, onFoldToggle, ask, onAnswer, perms, onPermAnswer, onToggleDiff, onToggleAllDiffs, onOpenDiffPanel, onReviewChanges, onReviewAll, onOpenOneOff, onFork, reviewPending, reviewDone, reviewNotice, allReviewPending, allReviewDone, allReviewNotice, allReviewFiles, sessionBusy, supersededPlans, finishedPlans, fallbackPlan, onOpenPlanPanel }: {
  m: Message
  sessionId: string
  workDir: string
  // Diff interaction: one card at a time, or the whole turn from the footer chip.
  onToggleDiff?: (msgId: string, partIndex: number) => void
  onToggleAllDiffs?: (msgId: string, value: boolean) => void
  // Opens the working-tree diff panel for this turn's files (git-backed, real line
  // numbers) — the authoritative view behind the fragment diffs.
  onOpenDiffPanel?: (turn: number, paths: string[]) => void
  // The turn-level review: one click, scoped to exactly this turn's files.
  // The clicked turn's message id travels with the request, so the run's state can be shown
  // on the very footer that started it (and on no other).
  onReviewChanges?: (turn: number, paths: string[], msgId?: string) => void
  // Starts a review of the WHOLE working tree against HEAD. Passed only for the LATEST turn: that
  // subject is the tree as it is now, so it belongs to the turn the reader has just watched rather
  // than to every turn in the transcript (the turn-scoped entry above is the opposite — its
  // subject is frozen in that turn's checkpoints).
  onReviewAll?: (msgId: string) => void
  // The number of uncommitted files in the working tree, and this entry's state. allReviewFiles is
  // BOTH its gate (>0 = there is something to review) and, on a turn that changed nothing of its
  // own, the only thing the row can say — see the footer.
  allReviewFiles?: number
  allReviewPending?: boolean
  allReviewDone?: string
  allReviewNotice?: string
  // Opens the side-channel panel — where a review's process, findings and report live.
  // With a review argument it asks for THAT review's run (the chip on a historical turn must
  // open the run that reviewed that turn, not whichever run happened last).
  onOpenOneOff?: (review?: { reviewedMsg: string; whole: boolean }) => void
  // Forks the conversation right AFTER this reply into a new session (leaves the source untouched).
  onFork?: (recordIndex?: number) => void
  reviewPending?: boolean
  // The finished review's chip text ("已评审 3 条 · 查看"). Passed as a primitive so this
  // memoized bubble keeps a stable props shape; undefined means "no review yet".
  reviewDone?: string
  reviewNotice?: string
  // The session is mid-turn, so a review has to wait its turn.
  sessionBusy?: boolean
  // Called AFTER a fold toggle's layout lands (see the layout effect below and
  // repinAfterFoldToggle): lets the owner keep a bottom-following reader pinned across the
  // layout change the toggle caused.
  onFoldToggle?: () => void
  // Pending AskUserQuestion questions for THIS session: the form replaces the
  // tool card that asked them, so they appear in the transcript where they belong.
  ask?: Question[] | null
  onAnswer?: (answers: Record<string, string> | null) => void
  // Permission requests for THIS session: each confirm card replaces the tool
  // card whose call is waiting (matched by toolId, below).
  perms?: { req: PermissionRequest; busy?: boolean; err?: string }[]
  onPermAnswer?: (toolId: string, decision: PermissionDecision) => void
  supersededPlans?: string
  // The plans whose newest snapshot is all-completed, newline-joined: no card of theirs belongs
  // in the transcript (the footer chip opens them). A primitive, like supersededPlans.
  finishedPlans?: string
  fallbackPlan?: InlinePlanData | null
  onOpenPlanPanel?: () => void
}) {
  // Render the form in place of the pending AskUserQuestion card. Any other
  // unfinished card of the same tool is left alone; the loop only ever asks one
  // question set at a time, so the first match is the one waiting.
  // Whether this turn's process timeline is open. Presentational and per turn: it is not
  // persisted, so a reloaded conversation starts folded (the design's "展开状态是展示态").
  const [processOpen, setProcessOpen] = useState(false)
  // The turn's changes: what the footer chip summarizes and what "expand all" acts on.
  const diffStat = turnDiffStat(m.parts)
  // The turn's own numbers, when the backend has them (they come from the turn's checkpoint
  // trees, so they include what NO tool declared). Falling back is not a failure mode to
  // hide: the chip says which source it used, because the two count different things.
  //
  // A checkpoint answer WITHOUT numbers is not an answer: the turn's end state can be refused
  // (a guard tripped on what the turn itself created, git failed), which arrives as a note and
  // zeroes. Taking it as the chip's data would blank the footer — and with it the two entries
  // that live in it (完整 diff / 评审本轮改动) — for a turn whose changes the tool calls DID
  // declare. So the numbers decide the source, and the note rides along to say why.
  const cp = m.changes && !m.changes.note ? m.changes : null
  const [gitStat, setGitStat] = useState<TurnChangesVO | null>(null)
  const pathsKey = diffStat.paths.join('\n')
  useEffect(() => {
    if (cp || m.running || !sessionId || !pathsKey) {
      setGitStat(null)
      return
    }
    let dead = false
    AgentService.GetTurnGitStat(sessionId, diffStat.paths)
      .then((res) => { if (!dead) setGitStat(res || null) })
      .catch(() => { if (!dead) setGitStat(null) })
    return () => { dead = true }
  }, [cp, m.running, sessionId, pathsKey])

  const chip = cp
    ? { files: cp.files, added: cp.added, removed: cp.removed, source: 'checkpoint' as const, note: '' }
    : gitStat && gitStat.files > 0
      ? { files: gitStat.files, added: gitStat.added, removed: gitStat.removed, source: 'git' as const, note: m.changes?.note || '' }
      : { files: diffStat.files, added: 0, removed: 0, source: 'tools' as const, note: m.changes?.note || '' }
  const diffParts = (m.parts || []).filter((p) => p.type === 'tool' && p.change && p.done && p.ok)
  const allDiffsOpen = diffParts.length > 0 && diffParts.every((p) => p.diffOpen)
  const chipTitle = (chip.source === 'checkpoint'
    ? '与这一轮开始时对比（含 shell 改动）'
    : chip.source === 'git'
      ? `对照 git HEAD 的真实改动行数${chip.note ? `（未生成快照：${chip.note}）` : ''}${diffStat.shell ? '；不含未声明的 shell 改动' : ''}`
      : `${m.running ? '本轮进行中，暂只统计涉及文件数' : chip.note ? `未生成快照（${chip.note}），暂只统计涉及文件数` : '暂无可统计的 git diff，暂只统计涉及文件数'}${diffStat.shell ? '；不含 shell 改动' : ''}`)
    + (diffParts.length === 0 ? '；点击打开完整 diff' : '；点击展开本轮所有片段 diff')

  // Whether this footer carries the 「评审所有改动」 entry. onReviewAll is passed only for the LATEST
  // turn (see the message list), and the count is its gate: 0 uncommitted files is nothing to
  // review, and offering it anyway would be a chip that can only refuse. The two RUN states are
  // added to the gate so a run that has started stays reachable — and visible — even if the tree
  // stops looking dirty under it (a /commit, or a count that came back empty for its own reasons).
  const showAllReview = !!onReviewAll && ((allReviewFiles ?? 0) > 0 || !!allReviewPending || !!allReviewDone)

  // 「复制回答」 confirms itself where it was pressed (the copy button on a code block does the
  // same). One timer, cleared on unmount: a session switch can take this bubble away mid-flash.
  const [copied, setCopied] = useState(false)
  useEffect(() => {
    if (!copied) return
    const t = window.setTimeout(() => setCopied(false), 1200)
    return () => window.clearTimeout(t)
  }, [copied])

  // The menu's entries: what this turn can be ASKED for. Built here rather than inline in the JSX
  // so an entry the turn does not have is simply absent — a disabled control is a control that has
  // to explain itself, and 完整 diff on a turn that changed nothing would be exactly that.
  //
  // The labels keep their scope (本轮改动 vs 所有改动), the note carries the RUN state, and the
  // order runs from "this turn's own work" to "the tree as it is now" — the same order the two
  // review entries had on the footer.
  const menuItems: TurnMenuItem[] = []
  if (chip.files > 0) {
    menuItems.push({
      key: 'diff', label: '完整 diff',
      // The baseline is not this entry's promise: a turn with a checkpoint pair is read from its own
      // two trees, and only a turn without one falls back to the working tree against HEAD. The
      // overlay's own head line says which — a promise made here would be a second, guessing surface.
      title: '本轮的完整改动（带文件行号）',
      onClick: () => onOpenDiffPanel?.(m.turn ?? 0, diffStat.paths),
    })
    menuItems.push({
      key: 'review-turn', label: '评审本轮改动',
      // The note is the WHOLE state the old chip showed, 「已评审 1 条 · 查看」 included: the entry
      // still names its scope, and the state after it says both what happened and what clicking
      // does (it opens the run). 评审中… is clickable too, for the same reason it always was — that
      // is how the reader watches the run work.
      note: reviewPending ? '评审中…' : (reviewDone || ''),
      disabled: !reviewPending && !reviewDone && !!sessionBusy,
      title: reviewPending ? '评审进行中（过程在右侧面板）'
        : reviewDone ? '看这次评审的过程、意见与报告（右侧面板）'
          : sessionBusy ? '等这一轮跑完' : '评审本轮改动的文件',
      onClick: () => (reviewPending || reviewDone ? onOpenOneOff?.({ reviewedMsg: m.id, whole: false }) : onReviewChanges?.(m.turn ?? 0, diffStat.paths, m.id)),
    })
  }
  if (showAllReview) {
    menuItems.push({
      key: 'review-all', label: '评审所有改动',
      note: allReviewPending ? '评审中…' : (allReviewDone || ''),
      disabled: !allReviewPending && !allReviewDone && !!sessionBusy,
      title: allReviewPending ? '评审进行中（过程在右侧面板）'
        : allReviewDone ? '看这次评审的过程、意见与报告（右侧面板）'
          : sessionBusy ? '等这一轮跑完' : '评审未提交的改动（对照 git HEAD）',
      onClick: () => (allReviewPending || allReviewDone ? onOpenOneOff?.({ reviewedMsg: m.id, whole: true }) : onReviewAll?.(m.id)),
    })
  }
  // The turn's own numbers are a STAT row, not an entry: they are read once, in passing — which is
  // why they are in the menu at all instead of buying a second line under every answer.
  if (m.summary) {
    const bits: string[] = []
    if (m.summary.durationMs > 0) bits.push(fmtDur(m.summary.durationMs))
    if (m.summary.iterations > 0) bits.push(`${m.summary.iterations} iters`)
    if (m.summary.cost > 0) bits.push(`¥${m.summary.cost.toFixed(3)}`)
    if (m.summary.credit > 0) bits.push(`${fmtCredit(m.summary.credit)} 积分`)
    if (bits.length) menuItems.push({ key: 'detail', label: `本轮 ${bits.join(' · ')}`, title: '这一轮的耗时、迭代次数与费用', stat: true })
  }
  // What the trigger says: the state of a review, while there is one to report — a run started from
  // this footer must stay visible on the footer that started it, and its entry is behind the menu
  // now. Otherwise empty, which makes TurnMenu render its unified MoreHorizontal icon.
  const menuLabel = (reviewPending || allReviewPending) ? '评审中…'
    : (reviewDone || allReviewDone) ? '已评审' : ''

  const handleTogglePartDiff = useCallback((partIndex: number) => {
    onToggleDiff?.(m.id, partIndex)
  }, [onToggleDiff, m.id])
  const toggleProcessOpen = useCallback(() => setProcessOpen((v) => !v), [])
  let askShown = false
  const shownPermIds = new Set<string>()
  // One part → one piece of the transcript, with the two substitutions that put a blocking
  // form IN the flow: a parked permission replaces the card of the call that is waiting
  // (matched by tool CALL ID, not by name — the model emits a whole batch of calls before
  // any of them runs, so "the newest unfinished Bash card" is usually a different call),
  // and a pending AskUserQuestion replaces the card that asked.
  const renderPart = (it: IndexedPart, key: string) => {
    const p = it.part
    if (perms?.length && onPermAnswer && p.type === 'tool' && !p.done && p.toolCallId) {
      const matched = perms.find((pe) => pe.req.toolId === p.toolCallId && !shownPermIds.has(pe.req.toolId))
      if (matched) {
        const isFirst = shownPermIds.size === 0
        shownPermIds.add(matched.req.toolId)
        return <PermissionForm key={key} perm={matched} hotkey={isFirst} onAnswer={(dec) => onPermAnswer(matched.req.toolId, dec)} />
      }
    }
    if (ask && onAnswer && !askShown && p.type === 'tool' && !p.done && p.name === 'AskUserQuestion') {
      askShown = true
      return <AskForm key={key} questions={ask} onSubmit={onAnswer} onCancel={() => onAnswer(null)} />
    }
    // onToggleDiff carries the part's ORIGINAL index: the footer chip opens every diff of
    // the turn, folded ones included. onOpenOneOff is what a command anchor's action opens
    // (see Part.action) — the same panel the titlebar button and the review chip open.
    return <TurnPart key={key} part={p} workDir={workDir} partIndex={it.index} onOpenOneOff={onOpenOneOff} onToggleDiff={onToggleDiff ? handleTogglePartDiff : undefined} />
  }
  // The turn's process is folded into one strip (see turnView): the row says how much
  // happened and whether anything failed, the conclusion stays visible, and the parts that
  // must never be hidden — failures, the call that is running, a blocking form's call —
  // stay outside the fold whether or not it is open.
  const view = turnView(m.parts, { permissionToolCallIds: perms?.map((pe) => pe.req.toolId), pendingAsk: !!ask })
  // The fold's own layout change, on the frame it lands in. A layout effect (not an effect, not
  // a rAF): the pin then happens before the browser paints the new height, so the view never
  // gets a frame to slide up in — and it does not depend on rAF being delivered, which an
  // occluded app window does not guarantee. The first run is the mount, which has no layout
  // change to compensate for.
  const foldSettled = useRef(false)
  useLayoutEffect(() => {
    if (!foldSettled.current) {
      foldSettled.current = true
      return
    }
    onFoldToggle?.()
  }, [processOpen])
  return (
    <div className={`msg msg-assistant${m.running ? ' is-running' : ''}`}>
      <div className="msg-content">
        <div className="turn-parts">
          {/* The strip renders for the whole turn: while it RUNS it is the turn's one status line
              (a call in flight, or what the model is doing), and once it is over it is the summary
              of what happened. A turn that is still running its first call has nothing FOLDED yet,
              and that is exactly when the status matters most — hiding the row then made a busy
              turn look empty, and it is also why this row now replaces the second status line that
              used to sit under the prose being written (one turn, one status). */}
          {view.folded.length > 0 || m.running ? (
            <div className="process-block">
              <ProcessStrip summary={view.summary} open={processOpen}
                onToggle={toggleProcessOpen}
                foldable={view.folded.length > 0}
                running={!!m.running}
                status={oneOffRunningLabel(m.command) || processLiveText(view.live, view.phase, view.unfinished)}
                startedAt={m.ts} />
              {processOpen && view.folded.length > 0
                ? <div className="process-timeline">{view.folded.map((it) => renderPart(it, `f${it.index}`))}</div>
                : null}
            </div>
          ) : null}
          {/* Exposed parts and the conclusion, in their ORIGINAL order. The strip summarizes
              the whole turn and goes first, but everything visible keeps the sequence the
              parts have: pinning the conclusion last would move a mid-turn preamble BELOW the
              call that follows it (the live window of every text-then-tool turn). */}
          {[...view.exposed, ...(view.conclusion ? [view.conclusion] : [])]
            .sort((a, b) => a.index - b.index)
            .map((it) => renderPart(it, `v${it.index}`))}
          {(() => {
            const finishedSet = finishedPlans ? new Set(finishedPlans.split('\n')) : null
            const items = view.plans
              .map((it) => {
                const parsed = parsePlanArgs(it.part.args)
                return parsed ? { key: `p${it.index}`, plan: parsed } : null
              })
              .filter((x): x is { key: string; plan: InlinePlanData } => !!x && !finishedSet?.has(x.plan.key))
            const supersededSet = supersededPlans ? new Set(supersededPlans.split('\n')) : null
            if (items.length > 0) {
              return (
                <div className="turn-plans">
                  {items.map((it) => (
                    <PlanInlineCard key={it.key} plan={it.plan} workDir={workDir}
                      superseded={!!supersededSet?.has(it.plan.key)}
                      onOpenPanel={onOpenPlanPanel} onFoldToggle={onFoldToggle} />
                  ))}
                </div>
              )
            }
            if (fallbackPlan) {
              return (
                <div className="turn-plans">
                  <PlanInlineCard plan={fallbackPlan} workDir={workDir}
                    onOpenPanel={onOpenPlanPanel} onFoldToggle={onFoldToggle} />
                </div>
              )
            }
            return null
          })()}
          {/* The turn's DELIVERABLES: the files a SendFile call handed over, pinned here rather
              than where they happened. They are not process — folding them put the answer to
              "把 X 发给我" behind a row the reader had to open — so they are grouped at the tail,
              after the conclusion, in the order they were sent. See turnView's rule. */}
          {view.attachments.length > 0 ? (
            <div className="turn-files">
              {view.attachments.map((it) => renderPart(it, `a${it.index}`))}
            </div>
          ) : null}
        </div>
        {/* Fallback: a pending ask with no matching tool card (e.g. the card was
            closed by an interruption) still has to be answerable. */}
        {ask && onAnswer && !askShown && m.running ? (
          <AskForm questions={ask} onSubmit={onAnswer} onCancel={() => onAnswer(null)} />
        ) : null}
        {/* Same fallback for parked permissions: a turn must never be left waiting on a
            card that is not on screen. */}
        {perms && onPermAnswer && m.running ? (
          perms
            .filter((pe) => !shownPermIds.has(pe.req.toolId))
            .map((pe, idx) => <PermissionForm key={pe.req.toolId} perm={pe} hotkey={shownPermIds.size === 0 && idx === 0} onAnswer={(dec) => onPermAnswer(pe.req.toolId, dec)} />)
        ) : null}
        {/* The turn's running state is the strip's (see above) — there is deliberately no second
            status row here. It used to sit exactly here, under the prose being written, saying
            正在思考…/正在执行… while the strip above named the call in flight: two rows, one fact,
            and the reader's eye is on THIS one while the answer streams. */}
        {!m.running && m.stopped ? (
          <span className="stopped-note">
            <span className="stop-square"><Icon as={Square} size={9} /></span>
            <span>已停止</span>
          </span>
        ) : null}
        {chip.files > 0 || showAllReview || !!m.ts ? (
          <div className="msg-footer">
            {/* The answer is the thing a reader takes away from a turn, and copying it used to mean
                selecting across the prose by hand — the tool cards and notices that surround it make
                that a careful drag. It copies the MODEL'S OWN PROSE (transcript.ts's answerTextOf),
                never the arguments or the outputs: "copy this" is about what it said.
                Not offered while the turn runs: there is no finished answer to take yet. */}
            {!m.running ? (
              <button
                type="button"
                className={`footer-btn footer-icon-btn footer-copy-btn ${copied ? 'is-copied' : ''}`}
                title={copied ? '已复制' : '复制回答（只含模型的正文，不含工具参数与工具输出）'}
                aria-label={copied ? '已复制' : '复制回答'}
                data-copied={copied ? '1' : undefined}
                onClick={() => { copyText(answerTextOf(m.parts)); setCopied(true) }}
              >
                <Icon as={copied ? Check : Copy} size={ICON_XS} />
              </button>
            ) : null}
            {/* Fork right AFTER this reply: copies the conversation up through this turn into a new
                session so the reader can continue in another direction without touching this one. */}
            {!m.running && onFork ? (
              <button
                type="button"
                className="footer-btn footer-icon-btn footer-fork-btn"
                disabled={sessionBusy}
                title={sessionBusy ? '对话正在运行，请先停止这一轮再分支' : '从这里分支：复制截至这条回答的对话为新会话'}
                aria-label="从这里分支"
                onClick={() => onFork(m.recordIndex)}
              >
                <Icon as={GitFork} size={ICON_XS} />
              </button>
            ) : null}
            {/* The turn's changes stay a FIRST-CLASS entry rather than moving into the menu: it is
                the one thing here a reader scans the transcript FOR, and its numbers are the reason
                the entry exists. Clicking it is still the light touch — it unfolds this turn's
                fragment diffs (or opens the full diff when there are no fragments to unfold). */}
            {chip.files > 0 ? (
              <button type="button" className="diff-chip"
                title={chipTitle}
                onClick={() => {
                  // Nothing to unfold: the turn's changes came from a shell command (or from a
                  // form the fragments cannot express), so the only place they are readable is the
                  // full diff. Toggling here would open the fold onto an empty list.
                  if (diffParts.length === 0) {
                    onOpenDiffPanel?.(m.turn ?? 0, diffStat.paths)
                    return
                  }
                  // The diffs live inside their tool cards, and those cards sit in the fold:
                  // opening every diff without opening the fold would look like a dead click.
                  if (!allDiffsOpen) setProcessOpen(true)
                  onToggleAllDiffs?.(m.id, !allDiffsOpen)
                }}>
                <Icon as={FileDiff} size={ICON_XS} />
                <span>{chip.files} files</span>
                {chip.added > 0 ? <span className="diff-count is-add">+{chip.added}</span> : null}
                {chip.removed > 0 ? <span className="diff-count is-del">−{chip.removed}</span> : null}
                {chip.source !== 'checkpoint' && diffStat.shell ? <span className="diff-chip-shell">· 含 shell</span> : null}
                {chip.source === 'git' ? <span className="diff-chip-shell">· 对照 git HEAD</span> : null}
              </button>
            ) : null}
            {/* The entries about the turn's work: the full diff, the two review scopes, and the
                turn's own numbers. They were a row of chips — two of them whole sentences about
                review scope — under every answer in the transcript. The trigger carries the review
                STATE, because the entry that says 评审中… is behind the menu and a run started here
                must still be reported here. */}
            {menuItems.length > 0 ? (
              <TurnMenu items={menuItems} label={menuLabel}
                title="更多：本轮的完整 diff、评审，以及这一轮的耗时与费用" />
            ) : null}
            {/* A turn that changed nothing of its OWN still carries the whole-tree review entry,
                because the working tree's changes (from earlier turns) are exactly what it reviews —
                and without this row they would be unreachable from the transcript. The menu item
                then has no 🧾 chip to explain itself, so the count does the explaining: a bare
                「评审所有改动」 under a turn that changed nothing invites the reader to ask
                "review what?". */}
            {showAllReview && chip.files === 0 ? (
              <span className="diff-hint">工作树里还有 {allReviewFiles} 个未提交的改动（来自更早的轮次）</span>
            ) : null}
            {/* A refused review reports itself OUTSIDE the menu: it is the answer to "I clicked
                review and nothing happened", and it must be readable without opening anything. */}
            {reviewNotice ? <span className="diff-notice" title={reviewNotice}>⚠ 没有开始评审</span> : null}
            {allReviewNotice && allReviewNotice !== reviewNotice
              ? <span className="diff-notice" title={allReviewNotice}>⚠ 没有开始评审</span> : null}
            {/* When it happened, on the row that already exists because of it. */}
            {m.ts ? <span className="msg-ts">{fmtTime(m.ts)}</span> : null}
          </div>
        ) : null}
      </div>
    </div>
  )
})

type ReviewSlot = { msgId: string; whole: boolean }

function reviewDoneLabel(slot: ReviewSlot, result: (ReviewSlot & { run: OneOffRun }) | null, runs: OneOffVO[]): string | undefined {
  if (result && result.msgId === slot.msgId && result.whole === slot.whole) return oneOffRunLabel(result.run)
  return runs.some((it) => it.reviewedMsg === slot.msgId && !!it.wholeTree === slot.whole && !it.running)
    ? '已评审 · 查看' : undefined
}

const EMPTY_PERMS: { req: PermissionRequest; busy?: boolean; err?: string }[] = []

const UserMessageRow = memo(function UserMessageRow({ m, sessionId, onRewind, onShowReminder }: {
  m: Message
  sessionId: string
  onRewind: (e: React.MouseEvent, m: Message, sid: string) => Promise<void>
  onShowReminder: (text: string) => void
}) {
  return (
    <UserBubble onContextMenu={(e) => { void onRewind(e, m, sessionId) }}>
      {renderUserMessageText(m.text)}
      <UserImageStrip paths={m.images} />
      <span className="user-meta">
        {m.reminder ? <button className="reminder-head" title="系统提醒" onClick={() => onShowReminder(m.reminder || '')}><span className="reminder-ico">!</span></button> : null}
        {m.ts ? <span className="msg-ts">{fmtTime(m.ts)}</span> : null}
      </span>
    </UserBubble>
  )
})

const TranscriptList = memo(function TranscriptList({
  messages,
  currentId,
  workDir,
  latestTurnMsgId,
  wholeTreeFiles,
  sessionBusy,
  ask,
  onAnswer,
  perms,
  onPermAnswer,
  repinAfterFoldToggle,
  onToggleDiff,
  onToggleAllDiffs,
  onOpenDiffPanel,
  onReviewChanges,
  onReviewAll,
  onOpenOneOff,
  onFork,
  onRewind,
  onShowReminder,
  reviewPending,
  reviewResult,
  reviewNotice,
  oneoffItems,
  fallbackPlan,
  onOpenPlanPanel,
}: {
  messages: Message[]
  currentId: string
  workDir: string
  latestTurnMsgId: string
  wholeTreeFiles: number
  sessionBusy: boolean
  ask: Question[] | null
  onAnswer: (answers: Record<string, string> | null) => void
  perms: { req: PermissionRequest; busy?: boolean; err?: string }[]
  onPermAnswer: (toolId: string, decision: PermissionDecision) => void
  repinAfterFoldToggle: () => void
  onToggleDiff: (msgId: string, partIndex: number) => void
  onToggleAllDiffs: (msgId: string, value: boolean) => void
  onOpenDiffPanel: (turn: number, paths: string[]) => void
  onReviewChanges: (turn: number, paths: string[], msgId?: string) => void
  onReviewAll: (msgId: string) => void
  onOpenOneOff: (review?: { reviewedMsg: string; whole: boolean }) => void
  onFork: (recordIndex?: number) => void
  onRewind: (e: React.MouseEvent, m: Message, sid: string) => Promise<void>
  onShowReminder: (text: string) => void
  reviewPending: ReviewSlot | null
  reviewResult: (ReviewSlot & { run: OneOffRun }) | null
  reviewNotice: (ReviewSlot & { text: string }) | null
  oneoffItems: OneOffVO[]
  fallbackPlan: InlinePlanData | null
  onOpenPlanPanel: () => void
}) {
  // Direction 2 ("follow the latest message"): track the newest message ID per plan key
  // so earlier turns automatically fold into a 1-line update row while only the latest
  // message stays expanded. Passing a primitive string per message keeps React.memo intact.
  //
  // The same pass decides which plans are FINISHED (their newest snapshot is all-completed).
  // A finished plan leaves the transcript entirely — including its earlier snapshots, which
  // are not all-done themselves and would otherwise linger as "已更新计划" rows. The footer's
  // 计划 chip still opens the plan, so the transcript keeps no dead weight.
  const { latestPlanOwner, finishedPlans } = useMemo(() => {
    const owner = new Map<string, string>()
    const newest = new Map<string, InlinePlanData>()
    for (const m of messages) {
      if (m.role !== 'assistant' || !m.parts?.length) continue
      for (const p of m.parts) {
        if (!savedPlanPart(p)) continue
        const parsed = parsePlanArgs(p.args)
        if (!parsed) continue
        owner.set(parsed.key, m.id)
        newest.set(parsed.key, parsed)
      }
    }
    const finished = [...newest.values()].filter((p) => planAllDone(p.steps)).map((p) => p.key)
    return { latestPlanOwner: owner, finishedPlans: finished.join('\n') }
  }, [messages])

  return (
    <>
      {messages.map((m) => {
        if (m.role === 'btw') {
          return <BtwNote key={m.id} m={m} workDir={workDir} />
        }
        if (m.role === 'user') {
          return <UserMessageRow key={m.id} m={m} sessionId={currentId} onRewind={onRewind} onShowReminder={onShowReminder} />
        }
        const isLatest = m.id === latestTurnMsgId
        let supersededPlans: string | undefined
        if (m.parts?.length) {
          const keys: string[] = []
          for (const p of m.parts) {
            if (!savedPlanPart(p)) continue
            const parsed = parsePlanArgs(p.args)
            if (parsed && latestPlanOwner.get(parsed.key) !== m.id && !keys.includes(parsed.key)) {
              keys.push(parsed.key)
            }
          }
          if (keys.length > 0) supersededPlans = keys.join('\n')
        }
        return (
          <AssistantBubble
            key={m.id}
            m={m}
            sessionId={currentId}
            workDir={workDir}
            onFoldToggle={repinAfterFoldToggle}
            ask={m.running ? ask : null}
            onAnswer={m.running ? onAnswer : undefined}
            perms={m.running ? perms : undefined}
            onPermAnswer={m.running ? onPermAnswer : undefined}
            onToggleDiff={onToggleDiff}
            onToggleAllDiffs={onToggleAllDiffs}
            onOpenDiffPanel={onOpenDiffPanel}
            onReviewChanges={onReviewChanges}
            onReviewAll={isLatest ? onReviewAll : undefined}
            allReviewFiles={isLatest ? wholeTreeFiles : undefined}
            onOpenOneOff={onOpenOneOff}
            onFork={(m.recordIndex != null || isLatest) ? onFork : undefined}
            reviewPending={reviewPending?.msgId === m.id && !reviewPending.whole}
            reviewDone={reviewDoneLabel({ msgId: m.id, whole: false }, reviewResult, oneoffItems)}
            reviewNotice={reviewNotice?.msgId === m.id && !reviewNotice.whole ? reviewNotice.text : undefined}
            allReviewPending={isLatest && reviewPending?.msgId === m.id && reviewPending.whole}
            allReviewDone={isLatest ? reviewDoneLabel({ msgId: m.id, whole: true }, reviewResult, oneoffItems) : undefined}
            allReviewNotice={isLatest && reviewNotice?.msgId === m.id && reviewNotice.whole ? reviewNotice.text : undefined}
            sessionBusy={sessionBusy}
            supersededPlans={supersededPlans}
            finishedPlans={finishedPlans}
            fallbackPlan={isLatest && latestPlanOwner.size === 0 ? fallbackPlan : null}
            onOpenPlanPanel={onOpenPlanPanel}
          />
        )
      })}
    </>
  )
})

function App() {
  const [sessions, setSessions] = useState<SessionItem[]>([])
  // The launcher's quick conversations, when the reader asks to see them. A separate list rather
  // than a flag on the main one: the working list stays exactly what it was (every refresh path
  // keeps setting it), and this is an additive view that can be dropped without touching them.
  const [showQuick, setShowQuick] = useState(false)
  const [quickRows, setQuickRows] = useState<SessionItem[]>([])

  // Reading the quick conversations is its own call, not a parameter on ListSessions: the
  // working list has eight refresh paths and none of them should have to know this view exists.
  const refreshQuickRows = useCallback(async (on: boolean) => {
    if (!on) {
      setQuickRows([])
      return
    }
    const rows = (await AgentService.ListQuickSessions().catch(() => null)) || []
    setQuickRows(rows.map((r) => ({ ...r, active: false })))
  }, [])

  useEffect(() => { void refreshQuickRows(showQuick) }, [showQuick, refreshQuickRows])
  const [currentId, setCurrentId] = useState<string>('')
  // currentIdRef mirrors currentId for the list re-reads that land AFTER an await. A row's
  // `active` is derived frontend state, and a read that STARTED before a switch — the
  // agent:sessions_changed a NewSession emits while the click that made it is still in flight —
  // must not mark the row the reader just left as the current one when it lands: two rows would
  // be highlighted, one of them wrong, with nothing on screen saying so. The ref is what the
  // reader is on when the list is SET, not when it was asked for (the same bargain
  // bgTasksSessionRef strikes below, for the same reason).
  const currentIdRef = useRef(currentId)
  currentIdRef.current = currentId
  // The session whose row the sidebar has to bring into view, for the one render that needs it (see
  // the two effects below). '' = nothing pending. It is the session ON SCREEN, set by the effect
  // that watches `currentId` — not by whoever happened to switch it.
  const [revealRow, setRevealRow] = useState('')
  // The scrolling box the rows live in, so the reveal can find them without asking the document
  // (the transcript has rows of its own — see .session-list in layout.css).
  const sessionListRef = useRef<HTMLElement | null>(null)
  // noRename: the menu was opened on the 「进行中」 group's copy of the row, which does not host the
  // title editor (see sessionRow's `overview`). Every other item acts on the session id and works
  // from either copy.
  const [menu, setMenu] = useState<{ sid: string; x: number; y: number; noRename?: boolean } | null>(null)
  // The delete confirmation. `error` holds the backend's refusal (a session with a turn
  // in flight cannot be deleted) so it lands in the box that asked the question, next to
  // the button that was just pressed — a console-only failure would read as a no-op.
  // `cron` is how many scheduled tasks write into this conversation: deleting it takes them
  // with it (the backend's DeleteSession retires jobs whose conversation is gone), so the box
  // has to say that before the button is pressed.
  // alsoWorktree is the 「连带删掉 worktree 目录」 checkbox. It starts UNCHECKED every time: a delete
  // is a frequent action, and throwing a working copy away must never be the remembered default.
  // worktreePath is "" for a session that is not in one — the checkbox is not rendered then.
  const [confirmDel, setConfirmDel] = useState<{
    sid: string; title: string; cron?: number; worktreePath?: string; alsoWorktree?: boolean; error?: string
  } | null>(null)
  // The delete box's element. Focus is TAKEN here explicitly rather than with `autoFocus`: that is an
  // attribute, and WebKit honours it on form controls — on a div it does nothing, which is exactly the
  // trap this box has to avoid (its Enter means 确认; left in the composer, the same key sends a message).
  const confirmBoxRef = useRef<HTMLDivElement | null>(null)
  useEffect(() => {
    if (confirmDel) confirmBoxRef.current?.focus()
  }, [confirmDel])
  // The rewind chain: this session's rewind points, from the checkpoint manifest. It is a
  // second ENTRY to the same card (the bubble's menu is the first), not a second rewind path —
  // hence `turns` here is only what the list renders, and a row's click goes through
  // openRewindCard like the menu item does.
  const [chain, setChain] = useState<{
    sid: string; title: string; turns: RewindTurnVO[]; blocked?: string; position?: number
  } | null>(null)
  // Rewind: the bubble's own menu (with the session's checkpoint boundaries, fetched when
  // it opens) and the confirmation card that shows what would be restored and — more to
  // the point — what would be DELETED, before anything moves.
  const [rewindMenu, setRewindMenu] = useState<{ x: number; y: number; msg: Message; sid: string; turns: RewindTurnVO[] | null } | null>(null)
  const [rewindCard, setRewindCard] = useState<{ sid: string; turn: number; conversationOnly: boolean; preview: RewindPreviewVO; error?: string } | null>(null)
  const [shortcutsOpen, setShortcutsOpen] = useState(false)
  // ⌘K / ⌘P / ⌘O: ONE search box, three doors. They differ only in the tab they land on —
  // ⌘K 全部, ⌘P 项目, ⌘O 文件 — and the panel itself owns its query, its highlight, its tab and
  // its refusal notice (see palette.tsx). null = closed.
  const [searchPalette, setSearchPalette] = useState<SearchTab | null>(null)
  // /model: the model palette — searchable modal for switching the active session's model.
  // Shares the same box/position/keyboard contract as the search box, so opening it closes it.
  const [modelPalette, setModelPalette] = useState<{ initialQuery: string } | null>(null)
  // The search buttons (the sidebar's top row and the collapsed rail's twin) are the on-screen door
  // to the search box: ⌘K has always opened it, and this is the click for a reader who does not
  // know the key. Opening it closes the model palette — one box, same place.
  const openSessionPalette = useCallback(() => {
    setModelPalette(null)
    setSearchPalette('all')
  }, [])
  const [reminderModal, setReminderModal] = useState<string | null>(null)
  const [editingId, setEditingId] = useState('')
  const [editTitle, setEditTitle] = useState('')
  // Which folded compaction chains the reader opened, by the chain head's session id. Closed by
  // default — the chain is one conversation, and its history is a click away, not the thing the
  // sidebar is for. Not persisted, like every other disclosure state.
  const [openChains, setOpenChains] = useState<Record<string, boolean>>({})
  const [, setCurrentTitle] = useState<string>('Tachi')
  // Auto-follow state: true while the view is parked at the bottom. Scrolling up flips it
  // off (and surfaces the "jump to latest" button) so incoming streaming output no longer
  // yanks the transcript back down under the user. Declared up here because the transcript
  // store below scrolls through it (a steered message follows the same rule).
  const chatRef = useRef<HTMLDivElement>(null)
  // The transcript's content box (see the JSX): what the follow-the-bottom observer watches.
  const chatContentRef = useRef<HTMLDivElement>(null)
  const followBottomRef = useRef(true)
  // The scroll position the app last accounted for: the one its own pins wrote, or the one the
  // last scroll event reported. handleScroll reads the reader's movement against it (see there).
  const lastTopRef = useRef(0)
  // The content height the last scroll event saw. A transcript that GREW while the viewport stayed
  // put is how the browser's own scroll anchoring looks: scrollTop moves UP (the anchoring keeps
  // the visible content where it was) and scrollHeight moves with it. handleScroll needs both
  // numbers to tell that from a reader's hand (see there).
  const lastHeightRef = useRef(0)
  const lastClientHRef = useRef(0)
  const [showJump, setShowJump] = useState(false)

  // pinBottom puts the newest message in view — and RECORDS where that landed, so the scroll event
  // the browser fires for this very assignment can never be read as the reader moving the view.
  const pinBottom = useCallback(() => {
    const el = chatRef.current
    if (!el) return
    el.scrollTop = el.scrollHeight
    lastTopRef.current = el.scrollTop
    lastHeightRef.current = el.scrollHeight
    lastClientHRef.current = el.clientHeight
  }, [])

  const scrollToBottom = useCallback((force = false) => {
    // force=true is for actions where following is clearly intended (sending a message,
    // switching sessions). Otherwise the pin only happens while the user is parked at the
    // bottom.
    if (force) {
      followBottomRef.current = true
      setShowJump(false)
    }
    if (followBottomRef.current) pinBottom()
  }, [pinBottom])

  // scrollByHalfPage is THE page-turn: Ctrl+U/Ctrl+D in the conversation, the same pair inside the
  // composer (composer.tsx claims it there, since a keydown born in the input box never reaches the
  // chat area's handler), and the badge's short up/down press (desktop/remote.go turns that gesture
  // into a chat:scroll event) — one function, so "翻页" cannot mean two different things depending
  // on where the finger is.
  const scrollByHalfPage = useCallback((delta: number) => {
    const el = chatRef.current
    if (!el) return
    el.scrollTop += delta * el.clientHeight * 0.5
  }, [])

  // …and this is the device's end of it: the badge reports a gesture, the host (remote.go) says
  // which way, and the scrolling itself is the same half page as above. A scroll the reader did
  // not perform is still a scroll AWAY from the bottom, so handleScroll ends following here too —
  // which is what "翻回去读上文" should do.
  useEffect(() => {
    const off = Events.On('chat:scroll', (event) => {
      const delta = Number((event.data as { delta?: number } | undefined)?.delta ?? 0)
      if (delta !== 0) scrollByHalfPage(Math.sign(delta))
    })
    return () => off?.()
  }, [scrollByHalfPage])

  // Per-session transcript state — messages, running flags, the loaded window, the delta
  // buffer — has exactly one owner (useTranscript.ts), so "belongs to a session" is a
  // property of the type rather than a convention to remember.
  const {
    msgCache, runningSet, hasMore, earliestTs,
    updateSession, patchMessage, applyToSession, sealRunningSegment, injectSteerVisual, retractSteerVisual,
    holdLocal, releaseLocal,
    setSessionPage, prependSessionPage, markHistoryEnd, openSession, rekeySession,
    refreshRunning, markRunning, enqueueDelta, flushDeltas,
  } = useSessionTranscript(currentId, scrollToBottom)
  // The displayed session's own status (useAgentStatus keeps one per conversation), plus this
  // frontend's own running set. `agentStates` is that same per-conversation map: the sidebar
  // marks EVERY session waiting on the reader, not only the one on screen — a background
  // conversation parked on a question is precisely the case the mark exists for.
  const { state, byId: agentStates } = useAgentStatus(currentId)
  // Whether a conversation is waiting on the reader: Go writes that sentence into the park's
  // own state (AgentState.Waiting), so the sidebar neither decides which kind of wait this is
  // nor keeps a second ledger of "who is waiting" — the state is already per conversation, and
  // it arrives for a session nobody is looking at.
  const waitingOf = useCallback((id: string) => agentStates[id]?.waiting || '', [agentStates])
  // 还没看过的会话（`agent:idle` 里 Go 判的 `current`:在它结束的那一刻读者看的不是它）。它由这个
  // hook 拥有，因为它跟状态一样是后端事件推出来的按会话事实，而「看过」的清零点在它自己手里。
  const unseen = useUnseenSessions(currentId)
  // The statusbar's numbers (cost/credit/缓存环/速率/上下文环) belong to the session on
  // screen; they are cleared before the next session's ledger is read (see useSessionUsage).
  const {
    cost, credit, cacheHitRate, hasCacheHit, tps, lastTps, ctxEstimate, ctxWindow,
    refresh: refreshUsage, clear: clearUsage, resetRate: resetTps,
  } = useSessionUsage(currentId)
  const [loading, setLoading] = useState(false)
  const [providers, setProviders] = useState<any[]>([])
  const [providerName, setProviderName] = useState('')
  const [thinkingLevel, setThinkingLevel] = useState('none')
  // 这个会话的审批模式：开启（默认，bash 与文件工具命中 ask 规则就弹卡）还是无需审批。它是会话记录
  // 自己的一半（session.Session.SkipApproval），另一半是 agent 上的会话级放行 —— Go 侧在每次为一个
  // 会话建 agent 时从记录里取回来（desktop/permission.go 的 Get/SetSkipApproval）。
  const [skipApproval, setSkipApproval] = useState(false)
  // The levels the active provider's endpoint accepts: from the backend
  // (GetProviderInfo), falling back to the full list until a session answers.
  const [thinkingLevels, setThinkingLevels] = useState<string[]>(THINKING_LEVELS)
  const [workDir, setWorkDir] = useState('')
  // Workspace roots (primary + additional) and the popover that manages them. The
  // popover is only mounted while open, so its own outside-click/Esc handling is
  // not running behind the scenes.
  const [roots, setRoots] = useState<SessionRootsVO | null>(null)
  // rootsFor names the session the roots above describe. It is separate state because a session switch
  // sets the id a moment BEFORE the roots arrive: the file tree's remembered paths are absolute and can
  // only be attributed to a root once the RIGHT root set is in hand, so "these are the roots of THAT
  // session" has to be stated rather than assumed. Every other reader only looks at the roots while that
  // session is on screen, so the pairing costs nothing there.
  const [rootsFor, setRootsFor] = useState('')
  const [rootsOpen, setRootsOpen] = useState(false)
  // The four status-bar popovers are placed by floating-ui (see popover.ts): each measures the
  // room above its own trigger and flips or shrinks instead of letting the window cut it off.
  const rootsPopover = usePopoverPosition(rootsOpen)
  const [rootsBusy, setRootsBusy] = useState(false)
  const [rootsError, setRootsError] = useState('')
  // The create-worktree form (null = closed). Its fields live in one object so a failed create keeps
  // everything the user typed.
  const [worktreeForm, setWorktreeForm] = useState<WorktreeFormState | null>(null)
  const [worktreeBusy, setWorktreeBusy] = useState(false)
  const [worktreeError, setWorktreeError] = useState('')
  // Projects: the sidebar's groups (design §7.1). Fetched, never derived from the sessions —
  // a project with no members yet still has a header, and its name is joined in at render
  // time so a rename needs no session write.
  const [projects, setProjects] = useState<ProjectVO[]>([])
  const [projectMenu, setProjectMenu] = useState<{ id: string; x: number; y: number } | null>(null)
  // Renaming happens in the header itself, like a session's row.
  const [editingProject, setEditingProject] = useState<{ id: string; name: string } | null>(null)
  // A refused project rename (empty or duplicate name) is shown under the header's own input:
  // the session rows swallow their rename errors because the backend cannot refuse one, and
  // this one can.
  const [projectNotice, setProjectNotice] = useState<{ id: string; msg: string } | null>(null)
  // The project editor: 新建项目 (§7.3) and 编辑项目 (§7.2) are ONE form — the second is the
  // first with the fields filled in — so a project can be created and later corrected without
  // two different dialogs disagreeing about what a valid root is.
  const [projectForm, setProjectForm] = useState<{
    mode: 'create' | 'edit'; id?: string; name: string; primary: string; additional: string[]; error?: string
  } | null>(null)
  // Deleting a project DETACHES its members, so the box says how many sessions that is.
  const [confirmDelProject, setConfirmDelProject] = useState<{ id: string; name: string; count: number; error?: string } | null>(null)
  // Which groups are OPEN, by group key (a project id, or LOOSE_GROUP_KEY for the 无项目 bucket).
  // EMPTY means every group is folded, and that is the startup state: with several projects the
  // sidebar opens as a list of headers, and a project created later starts folded too — because the
  // default IS the empty map, not a seeded one. Memory only, like openChains: a reopened window is
  // folded again.
  //
  // The direction matters: a set of COLLAPSED ids would need every project pre-filled at load
  // time, and the ones that arrive later (a new project, a list still loading) would leak open.
  const [expandedProjects, setExpandedProjects] = useState<Record<string, boolean>>({})
  // focusGroup decides which ONE group is open: the one holding the session on screen. Every way of
  // landing in a session — a click on a row, ⌘K / ⌘P, a creation, the session restored at boot —
  // asks for that group, and the others fold. The list is then a list of that conversation's
  // neighbours: the reader who has just moved elsewhere is not reading the project they left, and a
  // sidebar that keeps the old group open spends the screen on rows nobody is looking at.
  //
  // It REPLACES the map rather than adding a key, which is the whole rule. Two consequences worth
  // stating: a group the reader opened by hand (they may open a second one to look around) survives
  // until their next switch — opening a group is their own doing, and nothing here closes one that
  // no switch touched; and 收起你正坐着的那个组 stays their call, because folding a group is not a
  // switch and this function only runs on one.
  //
  // It takes a KEY, not a project id: the 无项目 bucket is a group on the same terms.
  const focusGroup = useCallback((key?: string) => {
    if (!key) return
    setExpandedProjects((p) => (p[key] && Object.keys(p).length === 1 ? p : { [key]: true }))
  }, [])

  // Whether the 「进行中」 group — the one ABOVE the project groups, gathering what is working,
  // parked on the reader or finished-unseen across every project — is open. Its OWN state, not a key
  // of expandedProjects: focusGroup replaces that whole map on every switch (a switch decides which
  // PROJECT is open), and this group's fold is the reader's own decision, so a switch must not fold
  // it back. Memory only, like every other disclosure here: a reopened window starts with it open.
  const [busyOpen, setBusyOpen] = useState(true)
  // Bringing the row of the session ON SCREEN into view is the sidebar's own job: "the active row"
  // and "a row the reader can see" are two different things, and every way of switching sessions can
  // land on the second one — ⌘K / ⌘P pick a conversation wherever it sits, a creation puts the new
  // row at the HEAD of its group while the 无项目 bucket is at the FOOT of the list, a delete hands
  // the reader to a neighbour, and compaction moves the conversation to a brand-new row. A click on a
  // row never needs it (the pointer is already there) and still gets the same call, because the rule
  // is one rule: the switch is what asks, not the gesture that caused it.
  //
  // It is a REQUEST rather than a scroll at the moment of the switch (the row may not exist yet — the
  // list is fetched a beat later, and a folded group has to open first): `revealRow` holds the id
  // until a render actually HAS that row, then the effect below scrolls and clears it. Clearing on
  // the FOUND row is what keeps this honest — an ordinary re-render (a streamed delta, a title
  // arriving, a list refresh) must never move the list under the reader's hands.
  useEffect(() => {
    if (currentId) setRevealRow(currentId)
  }, [currentId])

  // The sidebar renders a WINDOW of each group rather than the whole group: a conversation list
  // grows without bound (this machine's own is 100+ project-less sessions), and the reader is
  // looking at the newest handful — the rest is scroll nobody asked to paint. `rowWindow` is how
  // many rows of ONE group are shown, keyed the way the groups are (project id, or the bucket's own
  // key), memory only, and it only ever GROWS within a session: folding is expandedProjects'
  // business (see toggleGroup), and a reader who has scrolled to the end of a group did not ask
  // for it to be re-hidden. `MoreRows` (components.tsx) is the line that grows it.
  //
  // The grouping is memoized because the reveal effect below reads it: `sessionGroups` builds a
  // fresh array every call, and a dependency that changes on every render would run that effect (and
  // its DOM query) on every render — during a turn, on every streamed frame.
  // What the sidebar and the palette list: the working conversations, plus the quick ones when
  // the reader switched them on. Sorted together by the same clock the backend uses, so an aside
  // sits where it happened instead of in a separate pile.
  const allSessions = useMemo(() => {
    if (!showQuick || quickRows.length === 0) return sessions
    const known = new Set(sessions.map((s) => s.id))
    const merged = [...sessions, ...quickRows.filter((q) => !known.has(q.id))]
    merged.sort((a, b) => new Date(b.updatedAt).getTime() - new Date(a.updatedAt).getTime())
    return merged
  }, [sessions, quickRows, showQuick])

  const groups = useMemo(() => sessionGroups(allSessions, projects), [allSessions, projects])
  // The 无项目 bucket's own count: a project carries its member count in its record, the bucket has
  // no record of its own to ask, so it counts the sessions the sidebar files under it. That is
  // `looseMembers` — the same membership ⌘P's 无项目 row shows — so the two surfaces cannot report
  // two different sizes for the one group (and it is memoized because this renders during a turn,
  // on every streamed frame, over a list with no upper bound).
  const looseCount = useMemo(() => looseMembers(allSessions, projects).length, [allSessions, projects])
  const [rowWindow, setRowWindow] = useState<Record<string, number>>({})
  // The window is keyed by GROUP KEY rather than by the group itself, because the 「进行中」 group
  // is not a project group (it has no SessionGroup of its own) and still needs the same window:
  // 「跑完没看」 accumulates just as the bucket does.
  const windowOf = (key: string) => rowWindow[key] ?? SIDEBAR_WINDOW_ROWS
  const shownRows = <T,>(key: string, rows: T[]) => (rows.length > windowOf(key) ? rows.slice(0, windowOf(key)) : rows)
  const growRows = useCallback((key: string) => {
    setRowWindow((w) => ({ ...w, [key]: (w[key] ?? SIDEBAR_WINDOW_ROWS) + SIDEBAR_WINDOW_ROWS }))
  }, [])

  // The scroll itself. `groups` and `expandedProjects` are dependencies because between them they
  // are what makes the row EXIST (the list arrives inside `groups`; opening the group is the other
  // half) and `rowWindow` is the third, for the same reason one layer down. Without them a switch
  // into a folded group, or past its window, would find no row — and the pending request would sit
  // there until something unrelated happened to change the list. `growRows` is memoized on nothing,
  // so it never asks for a run of its own.
  useEffect(() => {
    if (!revealRow) return
    // Only a PROJECT group's row answers this — never the 「进行中」 group's copy of the same
    // conversation. A conversation that is busy is listed twice (once here, once in its own
    // project), and the row that belongs to the switch is the one in its own group: picking the
    // overview's copy would scroll the list to the top instead of to where the reader just landed.
    const row = Array.from(sessionListRef.current?.querySelectorAll<HTMLElement>('.proj-rows:not(.is-busy) .session') || [])
      .find((el) => el.dataset.sid === revealRow)
    if (!row) {
      // Not rendered YET, and there are two reasons — both answered here, or the request sits until
      // something unrelated changes the list:
      //   • the group is FOLDED. Growing cannot help (a folded group renders no rows at all), so
      //     nothing happens and the reader has the header's ● marker, which names the session.
      //   • the row is beyond its group's WINDOW. A row that was never rendered is not a row this
      //     effect can scroll to, so the window grows — the same rule as opening the group, one
      //     layer down. Every way of switching lands here: ⌘K / ⌘P pick the OLDEST conversation in
      //     the list, a delete hands over to a neighbour, compaction makes a brand-new row.
      const owner = groups.find((g) => g.rows.some((r) => r.session.id === revealRow))
      if (owner && expandedProjects[groupKey(owner)]) {
        if (windowOf(groupKey(owner)) < owner.rows.length) growRows(groupKey(owner))
      }
      return
    }
    setRevealRow('')
    // 'nearest' and not 'center': a row already on screen must not move the list at all, and the
    // reader's own scroll position is not this feature's to take.
    row.scrollIntoView({ block: 'nearest' })
  }, [revealRow, groups, expandedProjects, rowWindow, growRows])

  // bootOpenedGroup makes the boot's exception a STARTUP fact: loadAll also runs after a delete,
  // and re-applying it there would re-open a group the reader had just collapsed.
  const bootOpenedGroup = useRef(false)
  // The turn whose 「完整 diff」 is open: the files that turn changed, with the session they
  // belong to. Owned here because the chip that opens it lives in the transcript, and closed on
  // every session switch (a diff is about the session it was taken in).
  //
  // The REVIEW's findings and its diff are the side-channel panel's business instead: the panel
  // reads them per RUN (desktop/oneoff.go collects each record's own ReportFinding calls), while
  // this overlay answers a question about a TURN — "what did this turn change, with real line
  // numbers" — which is answerable with no run at all. WHICH baseline answers it (the turn's own
  // two checkpoint trees, or the working tree against HEAD limited to the declared files) is the
  // backend's call, and the overlay's head line is where the reader learns which one came back.
  const [turnDiff, setTurnDiff] = useState<{ sessionId: string; turn: number; paths: string[] } | null>(null)
  useEffect(() => { setTurnDiff(null) }, [currentId])

  // The plan panel (P1): this session's newest plan. Read from disk on demand — the
  // agent:plan event only says "re-read it", so the panel can never drift from the file
  // that IS the document. Same lifetime as the diff panel: closed and re-read when the
  // session changes.
  const [plan, setPlan] = useState<PlanVO | null>(null)
  const [planOpen, setPlanOpen] = useState(false)
  const planPopover = usePopoverPosition(planOpen)
  const refreshPlan = useCallback(async (path = '') => {
    if (!currentId) { setPlan(null); return }
    try {
      setPlan(await AgentService.GetPlan(currentId, path) || null)
    } catch {
      setPlan(null)
    }
  }, [currentId])
  useEffect(() => { setPlanOpen(false); void refreshPlan() }, [currentId, refreshPlan])
  useEffect(() => {
    const off = Events.On('agent:plan', (event) => {
      const d = event.data as { sessionId?: string }
      if (!d?.sessionId || d.sessionId === currentId) void refreshPlan()
    })
    return () => off?.()
  }, [currentId, refreshPlan])
  const fallbackPlan = useMemo(() => planToInlineData(plan), [plan])
  const openPlanPanel = useCallback(() => setPlanOpen(true), [])

  // deletePlan removes one of this session's plans, then re-reads: the list shrinks, and
  // if the plan being shown was the one deleted the newest remaining takes its place
  // (the backend validates the path against this session's files — see DeletePlan).
  const deletePlan = useCallback(async (path: string) => {
    await AgentService.DeletePlan(currentId, path)
    void refreshPlan()
  }, [currentId, refreshPlan])

  // A review run started from a turn's footer. Local to the app (not persisted) and keyed by
  // THE TURN WHOSE BUTTON WAS CLICKED (its message id) — and by WHICH of that turn's two entries
  // it was (ReviewSlot.whole): one footer now carries 「评审本轮改动」 and 「评审所有改动」, and state
  // keyed by the turn alone would have them report each other's runs. Un-scoped, the pending state
  // and its refusal reason also appeared on every other turn's footer — and, because the session's
  // messages are re-rendered on a switch, on every other session's as well. A message id is unique
  // across sessions, so no bubble can show another turn's answer.
  const [reviewPending, setReviewPending] = useState<ReviewSlot | null>(null)
  // The finished review, for the footer chip of the turn that started it. It survives the
  // pending state (which the session going idle clears) so the chip can say 已评审 N 条.
  const [reviewResult, setReviewResult] = useState<(ReviewSlot & { run: OneOffRun }) | null>(null)
  // Which slot the run in flight belongs to, held across the result event (see startReview).
  // Which slot each session's run in flight belongs to, held across the result event (see
  // startReview). Keyed by session: a review in another conversation can finish (and pair
  // with its own chip) while the reader is looking at a different one.
  const reviewForRef = useRef<Record<string, ReviewSlot>>({})
  const [reviewNotice, setReviewNotice] = useState<(ReviewSlot & { text: string }) | null>(null)
  // The chip's "+N" badge: the chip itself shows the primary path, so this is what
  // says the workspace extends beyond it.
  const extraRootCount = (roots?.additional || []).length
  const [sidebarCollapsed, setSidebarCollapsed] = useState(false)
  // The session list's width: the reader drags its edge, and the choice is remembered across
  // restarts (desktop_ui.json). See sidebar.tsx — the number under the pointer during a drag is NOT
  // state, and what is shown is the chosen width clamped to the room the window has.
  const sidebarW = useSidebarWidth(sidebarCollapsed)
  // Which of the three top-level views is on screen. It is App's state, not a route, and the chat view
  // is HIDDEN rather than unmounted while either of the other two is up: a conversation holds more
  // local state than a route could rebuild (collapsed project groups, the composer's draft, the
  // transcript's scroll offset), and coming back must not cost any of it. The file view takes the
  // CONTENT COLUMN (the chat is inert under it); the settings page covers the whole window.
  const [view, setView] = useState<'chat' | 'settings' | 'file' | 'cron' | 'remote'>('chat')
  const viewRef = useRef(view)
  viewRef.current = view
  // ⌘F over the conversation. It is the LOWEST host in find.tsx's stack (the chat mounts first), so
  // any overlay or panel on top keeps the key for itself — the rule that lets a preview, a review's
  // pane or the file view search its own text. While either other view is up the chat is not the
  // surface — it is COVERED, and a bar opening behind one would be a search nobody can see — but it
  // says so with `active`, never by handing over no root: the host has to keep its place in the
  // stack, because re-registering is what puts it above the view that covers it (find.tsx).
  const chatFind = useFind(chatRef, CHAT_FIND_SCOPE, view === 'chat')
  // Theme (light/dark) for the titlebar switch; useThemeHostSync mirrors the
  // active theme to Go, which owns the window colour outside the webview.
  const [theme, toggleTheme] = useTheme()
  useThemeHostSync()
  const [mcpOpen, setMcpOpen] = useState(false)
  // Where the two tall status-bar panels hang (see popover.ts). They are the ones that needed
  // measuring: at 560px they do not fit above the composer in a short window at all, and the old
  // right-aligned CSS simply let the window cut their top off.
  const mcpPopover = usePopoverPosition(mcpOpen)
  // The node board: which machines this one may delegate to, and what each says about itself. The
  // data is read from the backend and NOT cached here — every field the panel shows is a fact about
  // a moment (who answered just now), and a copy kept across turns is exactly what the refresh
  // button exists to rule out.
  const [agentsOpen, setAgentsOpen] = useState(false)
  const agentsPopover = usePopoverPosition(agentsOpen)
  const [agentsBoard, setAgentsBoard] = useState<PeerBoardVO | null>(null)
  const [agentsBusy, setAgentsBusy] = useState(false)
  // Scheduled tasks: the popover's data, the page's selection, and the two lists
  // the editor needs (conversations + projects). Everything here is PULLED on
  // open and re-pulled on agent:cron_changed; the backend owns the truth.
  const [cronOpen, setCronOpen] = useState(false)
  const cronPopover = usePopoverPosition(cronOpen)
  const [cronJobs, setCronJobs] = useState<CronJobVO[]>([])
  const [cronLoading, setCronLoading] = useState(false)
  const [cronScheduled, setCronScheduled] = useState(false)
  const [cronTargets, setCronTargets] = useState<CronTargetVO[]>([])
  const [cronSelected, setCronSelected] = useState<string | null>(null)
  const [cronCreating, setCronCreating] = useState(false)
  const [cronNotice, setCronNotice] = useState('')
  const cronRunningSessions = useCronRunningSessions()
  // Background tasks of the current session (commands + async sub-agents).
  // Pulled on session switch, panel open, and `agent:tasks_changed`; never polled.
  const [tasksOpen, setTasksOpen] = useState(false)
  const tasksPopover = usePopoverPosition(tasksOpen)
  // 「电脑模式」：仅 macOS 桌面端显示，点一下检查权限并开启（底部浮条自动常驻；切会话自动退出）。
  const [computerSupported, setComputerSupported] = useState(false)
  const [computerMode, setComputerMode] = useState(false)
  const [computerPermBlock, setComputerPermBlock] = useState<EnterComputerModeResultVO | null>(null)
  const computerPermPopover = usePopoverPosition(!!computerPermBlock)
  useEffect(() => {
    AgentService.GetComputerStatus().then((st) => setComputerSupported(!!st?.supported)).catch(() => {})
    ComputerService.State().then((st) => setComputerMode(!!st?.mode)).catch(() => {})
    const off = Events.On('computer:bar', (ev: { data?: ComputerBarStateVO }) => {
      if (ev?.data) setComputerMode(!!ev.data.mode)
    })
    return () => { off?.() }
  }, [])
  const toggleComputerMode = useCallback(async () => {
    if (computerMode) {
      setComputerPermBlock(null)
      await ComputerService.ExitMode().catch(() => {})
      setComputerMode(false)
      return
    }
    try {
      const res = await ComputerService.EnterMode()
      if (res?.ok) {
        setComputerMode(true)
        setComputerPermBlock(null)
      } else {
        setComputerPermBlock(res || { ok: false, message: '无法进入电脑模式' })
      }
    } catch (err) {
      const msg = typeof err === 'string' ? err : err instanceof Error ? err.message : ''
      setComputerPermBlock({ ok: false, message: msg || '无法进入电脑模式' })
    }
  }, [computerMode])
  // 缺权限提示卡开着时：点外部/Esc 关闭；从系统设置切回 Tachi 时自动重测权限。
  useEffect(() => {
    if (!computerPermBlock) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node | null
      if (!t || computerPermPopover.isInside(t) || (t as Element).closest?.('.computer-mode-btn')) return
      setComputerPermBlock(null)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setComputerPermBlock(null)
    }
    const onFocus = () => {
      void AgentService.GetComputerStatus().then((st) => {
        if (st?.accessibility && st?.screenCapture) {
          void toggleComputerMode()
        } else if (st) {
          setComputerPermBlock((prev) => prev ? {
            ...prev,
            missingAccessibility: !st.accessibility,
            missingScreenCapture: !st.screenCapture,
          } : null)
        }
      }).catch(() => {})
    }
    window.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    window.addEventListener('focus', onFocus)
    return () => {
      window.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('focus', onFocus)
    }
  }, [computerPermBlock, computerPermPopover, toggleComputerMode])
  const [bgTasks, setBgTasks] = useState<BackgroundTaskVO[]>([])
  const [tasksNotice, setTasksNotice] = useState('')
  const [stoppingTasks, setStoppingTasks] = useState<Record<string, boolean>>({})
  const [stoppingAllTasks, setStoppingAllTasks] = useState(false)
  // The side-channel panel (third column): /review and /commit run as one-off forks, and
  // their process belongs here rather than in the conversation — see
  // docs/2026-09-12-desktop-oneoff-panel-design.md. The panel is a reader over the same
  // records the findings panel reads, so it needs no live stream of its own until P2.
  const [oneoffOpen, setOneoffOpen] = useState(false)
  // ── The file tree (the right column's OTHER occupant) ──────────────────────
  // The two columns are mutually exclusive: both are 300px+ of chrome pinned to the same edge, and the
  // conversation has a floor of its own. Opening one is therefore also CLOSING the other, which is what
  // makes the two titlebar toggles self-explaining (one lights up, the other goes out).
  const [fileTreeOpen, setFileTreeOpen] = useState(false)
  const [fileTreeWidth, setFileTreeWidth] = useState(FILE_TREE_DEFAULT_WIDTH)
  // The right-hand file preview column. It stands in the SAME slot as the tree / terminal / side
  // panel: opening a preview hides whichever of them was there without closing it, and closing
  // the preview hands the slot back to it. `null` = no preview.
  const [preview, setPreview] = useState<PreviewTarget | null>(null)
  const [previewWidth, setPreviewWidth] = useState(PREVIEW_PANEL_DEFAULT_WIDTH)
  // The right-side wide panels (built-in browser and terminal) share ONE width: switching
  // between them must not move the column edge. Persisted in desktop_ui.json (widePanelWidth).
  const [widePanelWidth, setWidePanelWidth] = useState(WIDE_PANEL_DEFAULT_WIDTH)
  // Per-session terminal tab memory: switching to another conversation and back lands on the
  // tab the reader was on instead of the first one. The selected name is derived from the
  // current session, so a session switch repaints with its remembered tab in the same render.
  const [selectedTerminals, setSelectedTerminals] = useState<Record<string, string>>({})
  const selectedTerminal = currentId ? selectedTerminals[currentId] ?? '' : ''
  // Whether the terminal column is open is remembered per SESSION too: a conversation the
  // reader opened a terminal in comes back with it, and a conversation they never opened one
  // in (or closed it in) stays closed when switching to it. Derived from the current session,
  // so the switch repaints straight into the right state.
  const [terminalOpenBySession, setTerminalOpenBySession] = useState<Record<string, boolean>>({})
  const terminalOpen = !!(currentId && terminalOpenBySession[currentId])
  // Managed browser panel (PoC): a single right-column slot, opened manually from the titlebar or
  // automatically when the agent launches/opens a page in the browser.
  const [browserOpen, setBrowserOpen] = useState(false)
  const [browserRunning, setBrowserRunning] = useState(false)
  const [browserWaitingList, setBrowserWaitingList] = useState<BrowserWaitingItem[]>([])
  const browserOpenRef = useRef(false)
  // 电脑画面面板：虚拟桌面的实时画面。不持久化——打开就建虚拟屏、最后一个观看者断开就收。
  const [computerViewOpen, setComputerViewOpen] = useState(false)
  const browserRunningRef = useRef(false)
  const browserCurrentWaitingRef = useRef(false)
  const setSelectedTerminal = useCallback((name: string) => {
    const sid = currentIdRef.current
    if (!sid) return
    setSelectedTerminals((prev) => (prev[sid] === name ? prev : { ...prev, [sid]: name }))
  }, [])
  const [waitingTerminal, setWaitingTerminal] = useState<{ name: string; reason: string } | null>(null)
  const [hasLiveTerminal, setHasLiveTerminal] = useState(false)
  // What the backend reports about the session's side-channel runs: `live` while one is
  // running, `result` once it ended (see agentEvents.ts). The panel needs the first, the
  // conversation's one-line anchor the second.
  const oneoffRun = useOneOffStream(currentId)
  // A request to show the NEWEST run (a command anchor's 查看过程), or a NAMED review (a turn's
  // footer chip: that turn's review, not whatever ran last).
  const [oneOffFocus, setOneOffFocus] = useState<OneOffFocus | null>(null)
  const oneoff = useOneOffs(currentId, oneoffOpen, oneoffRun.live, oneOffFocus)

  // The panel's open/closed state is a desktop preference (desktop_ui.json): "I keep it open"
  // has to survive a restart like every other layout choice. Read once at mount — the render is
  // driven by the state above, the file is only what it is restored FROM.
  const [oneoffWidth, setOneoffWidth] = useState(ONE_OFF_PANEL_DEFAULT_WIDTH)
  useEffect(() => {
    AgentService.GetUIState()
      .then((st) => {
        if (st?.oneOffPanelOpen) setOneoffOpen(true)
        // 0 = never dragged. Anything the layout cannot honour is refused by the backend too.
        if (st?.oneOffPanelWidth) setOneoffWidth(st.oneOffPanelWidth)
        // The file tree's half: same file, same bargain. Both persisted "open" flags are read, and
        // the tree wins the right column when both say yes — the two are exclusive by construction in
        // the UI, so this only settles what a hand-edited file asked for.
        if (st?.fileTreeOpen) { setFileTreeOpen(true); setOneoffOpen(false) }
        if (st?.fileTreeWidth) setFileTreeWidth(st.fileTreeWidth)
        if (st?.widePanelWidth) setWidePanelWidth(st.widePanelWidth)
        if (st?.filePreviewPanelWidth) setPreviewWidth(st.filePreviewPanelWidth)
      })
      .catch(() => { /* an unreadable preference just means the defaults */ })
  }, [])
  const setOneOffOpen = useCallback((open: boolean) => {
    setOneoffOpen(open)
    // The right-hand columns share the edge (see the file-tree state above), so opening this one
    // closes the other. Best effort, like every other uiState write: a failure costs the next launch
    // the panel's position, nothing more.
    if (open) {
      setPreview(null)
      setFileTreeOpen(false)
      setBrowserOpen(false)
      setComputerViewOpen(false)
      const sid = currentIdRef.current
      if (sid) setTerminalOpenBySession((prev) => (prev[sid] ? { ...prev, [sid]: false } : prev))
      AgentService.SetFileTreeOpen(false).catch(() => {})
    }
    AgentService.SetOneOffPanelOpen(open).catch(() => {})
  }, [])
  // The width follows the pointer during a drag (state only) and is written when the drag ends:
  // one small file write per gesture instead of one per frame.
  const commitOneOffWidth = useCallback((px: number) => {
    setOneoffWidth(px)
    AgentService.SetOneOffPanelWidth(px).catch(() => {})
  }, [])

  const setFileTreeVisible = useCallback((open: boolean) => {
    setFileTreeOpen(open)
    if (open) {
      setPreview(null)
      setOneoffOpen(false)
      setBrowserOpen(false)
      setComputerViewOpen(false)
      const sid = currentIdRef.current
      if (sid) setTerminalOpenBySession((prev) => (prev[sid] ? { ...prev, [sid]: false } : prev))
      AgentService.SetOneOffPanelOpen(false).catch(() => {})
    }
    AgentService.SetFileTreeOpen(open).catch(() => {})
  }, [])
  const commitFileTreeWidth = useCallback((px: number) => {
    setFileTreeWidth(px)
    AgentService.SetFileTreeWidth(px).catch(() => {})
  }, [])

  const setTerminalVisible = useCallback((open: boolean, name?: string) => {
    const sid = currentIdRef.current
    if (sid) {
      setTerminalOpenBySession((prev) => (!!prev[sid] === open ? prev : { ...prev, [sid]: open }))
    }
    if (name !== undefined) setSelectedTerminal(name)
    if (open) {
      setPreview(null)
      setFileTreeOpen(false)
      setOneoffOpen(false)
      setBrowserOpen(false)
      setComputerViewOpen(false)
      setSidebarCollapsed(true)
      AgentService.SetFileTreeOpen(false).catch(() => {})
      AgentService.SetOneOffPanelOpen(false).catch(() => {})
    }
  }, [setSelectedTerminal])
  const commitWidePanelWidth = useCallback((px: number) => {
    setWidePanelWidth(px)
    AgentService.SetWidePanelWidth(px).catch(() => {})
  }, [])
  const commitPreviewWidth = useCallback((px: number) => {
    setPreviewWidth(px)
    AgentService.SetFilePreviewPanelWidth(px).catch(() => {})
  }, [])
  // ⌘[ / ⌘] widens / narrows whichever right-hand column is on SCREEN: the same priority the
  // render order gives them (preview stands in front of the others without closing them; the
  // browser and computer view stand in front of the tree; the tree / one-off / terminal are
  // mutually exclusive by construction). Each panel keeps its own bounds and room rule, so the
  // shortcut only picks the one that is showing and asks it for one step (lib.ts's
  // stepPanelWidth), then persists it through that panel's own commit.
  const stepVisibleRightPanel = useCallback((delta: number) => {
    if (preview) { commitPreviewWidth(stepPreviewWidth(previewWidth, delta)); return }
    if (browserOpen || computerViewOpen) { commitWidePanelWidth(stepWidePanelWidth(widePanelWidth, delta)); return }
    if (fileTreeOpen) { commitFileTreeWidth(stepFileTreeWidth(fileTreeWidth, delta)); return }
    if (oneoffOpen) { commitOneOffWidth(stepOneOffWidth(oneoffWidth, delta)); return }
    if (terminalOpen) { commitWidePanelWidth(stepWidePanelWidth(widePanelWidth, delta)) }
  }, [preview, previewWidth, browserOpen, computerViewOpen, widePanelWidth, fileTreeOpen, fileTreeWidth,
    oneoffOpen, oneoffWidth, terminalOpen, commitPreviewWidth, commitWidePanelWidth, commitFileTreeWidth, commitOneOffWidth])
  // Opening a preview from anywhere in the conversation (attachment card, reply link, diff panel,
  // plan panel) lands here — one slot, one column (previewopen.ts). Keeping browserOpen intact
  // lets closing the preview restore the browser panel (same as file tree / terminal), while
  // `!preview && browserOpen` unmounts BrowserPanel during preview so screencasting pauses.
  useEffect(() => onOpenPreview((target) => {
    setPreview(target)
  }), [])
  useEffect(() => { browserOpenRef.current = browserOpen }, [browserOpen])
  const setBrowserVisible = useCallback((open: boolean) => {
    setBrowserOpen(open)
    if (open) {
      setPreview(null)
      setFileTreeOpen(false)
      setOneoffOpen(false)
      setComputerViewOpen(false)
      setSidebarCollapsed(true)
      const sid = currentIdRef.current
      if (sid) setTerminalOpenBySession((prev) => (prev[sid] ? { ...prev, [sid]: false } : prev))
      AgentService.SetFileTreeOpen(false).catch(() => {})
      AgentService.SetOneOffPanelOpen(false).catch(() => {})
    }
  }, [])
  const setComputerViewVisible = useCallback((open: boolean) => {
    setComputerViewOpen(open)
    if (open) {
      setPreview(null)
      setFileTreeOpen(false)
      setOneoffOpen(false)
      setBrowserOpen(false)
      setSidebarCollapsed(true)
      const sid = currentIdRef.current
      if (sid) setTerminalOpenBySession((prev) => (prev[sid] ? { ...prev, [sid]: false } : prev))
      AgentService.SetFileTreeOpen(false).catch(() => {})
      AgentService.SetOneOffPanelOpen(false).catch(() => {})
    }
  }, [])
  // Track managed browser liveness and per-conversation waiting states (human
  // handoff / JS dialogs) for the titlebar indicator. Auto-open when the current
  // conversation calls BrowserOpen or starts waiting — never hijack the panel
  // when a different background conversation opens a tab or waits.
  useEffect(() => {
    const canAutoOpen = () => viewRef.current === 'chat' || viewRef.current === 'file'
    const offState = Events.On('agent:browser_state', (ev: {
      data?: {
        running?: boolean
        handoff?: { active?: boolean; prompt?: string } | null
        dialog?: { type?: string; message?: string } | null
        waitingSessions?: BrowserWaitingItem[] | null
      }
    }) => {
      const data = ev?.data
      const running = !!data?.running
      browserRunningRef.current = running
      setBrowserRunning(running)

      const list: BrowserWaitingItem[] = Array.isArray(data?.waitingSessions)
        ? data.waitingSessions
        : data?.handoff?.active
          ? [{ scope: '', kind: 'handoff', prompt: data.handoff.prompt || '请在浏览器面板完成操作' }]
          : data?.dialog
            ? [{ scope: '', kind: 'dialog', prompt: data.dialog.message || data.dialog.type || '' }]
            : []
      setBrowserWaitingList(list)

      const curId = currentIdRef.current
      const curWait = list.some((w) => !w.sessionId || w.sessionId === curId)
      const wasCurWait = browserCurrentWaitingRef.current
      browserCurrentWaitingRef.current = curWait

      if (curWait && !wasCurWait && !browserOpenRef.current && canAutoOpen()) {
        setBrowserVisible(true)
      }
    })
    const offEvent = Events.On('agent:event', (ev: { data?: { sessionId?: string; event?: { Type?: string; ToolName?: string } } }) => {
      const payload = ev?.data
      if (!payload || payload.sessionId !== currentIdRef.current) return
      if (payload.event?.Type === 'tool_call_start' && payload.event?.ToolName === 'BrowserOpen') {
        if (!browserOpenRef.current && canAutoOpen()) setBrowserVisible(true)
      }
    })
    return () => { offState?.(); offEvent?.() }
  }, [setBrowserVisible])

  const currentBrowserWaiting = browserWaitingList.find((w) => !w.sessionId || w.sessionId === currentId) || null
  const otherBrowserWaiting = browserWaitingList.find((w) => w.sessionId && w.sessionId !== currentId) || null
  const formatBrowserWaiting = (w: BrowserWaitingItem | null): string => {
    if (!w) return ''
    const who = w.sessionId && w.sessionId !== currentId && w.sessionTitle ? `「${w.sessionTitle}」` : ''
    if (w.kind === 'dialog') return `${who}等待处理弹窗：${w.prompt || ''}`
    return `${who}等待你接管：${w.prompt || '请在浏览器面板完成操作'}`
  }
  const browserWaiting = formatBrowserWaiting(currentBrowserWaiting || otherBrowserWaiting)
  useEffect(() => {
    browserCurrentWaitingRef.current = !!currentBrowserWaiting
  }, [currentBrowserWaiting])
  // A preview belongs to the conversation it was opened in (relative links resolve against that
  // session's workspace); switching conversations closes it.
  useEffect(() => { setPreview(null) }, [currentId])
  const [mcpServers, setMcpServers] = useState<any[]>([])
  const [mcpLoading, setMcpLoading] = useState<Record<string, boolean>>({})
  const [mcpProfile, setMcpProfile] = useState<{ active: string; available: string[] }>({ active: '', available: [] })
  // Per-session message pagination (how much of a session's history is loaded, and the
  // "load earlier" cursor) lives in the transcript store with the messages it describes.
  const messages = msgCache[currentId] || []

  // Vim-like keys while the message area has focus: G jumps to the newest
  // message, gg returns to the top, Ctrl+U / Ctrl+D scroll half a page. Keys
  // typed into the composer or a form field are never intercepted here — the
  // composer claims Ctrl+U / Ctrl+D for ITSELF (see composer.tsx: the caret is
  // usually there when you want to look back up), and G/gg stay plain letters
  // that must reach whatever is being typed into.
  const ggPendingRef = useRef(false)
  const onChatKey = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    const target = e.target as HTMLElement | null
    if (target?.closest('input, textarea, [contenteditable="true"]')) return
    const el = chatRef.current
    if (!el || e.metaKey || e.altKey) return

    if (e.ctrlKey && (e.key === 'u' || e.key === 'd')) {
      e.preventDefault()
      scrollByHalfPage(e.key === 'd' ? 1 : -1)
      return
    }
    if (e.ctrlKey) return
    if (e.key === 'G') { e.preventDefault(); scrollToBottom(true); return } // newest message + re-arm following
    if (e.key === 'g') {
      e.preventDefault()
      if (ggPendingRef.current) {
        ggPendingRef.current = false
        el.scrollTop = 0
      } else {
        ggPendingRef.current = true
        window.setTimeout(() => { ggPendingRef.current = false }, 600)
      }
    }
  }, [scrollToBottom, scrollByHalfPage])

  // ── Frame-batched deltas ───────────────────────────────────────────────────
  // (enqueueDelta / flushDeltas live in useTranscript.ts — the batcher buffers the
  // streamed deltas of every session, so it belongs with the transcript it feeds.)

  // Pin to the newest content after every committed update while following —
  // doing it in a layout effect means the scroll happens in the same frame the
  // content grows, so the view glides instead of lurching.
  useLayoutEffect(() => {
    if (followBottomRef.current) pinBottom()
  }, [msgCache, pinBottom])

  // …and pin again when the content changes height WITHOUT a message update.
  //
  // Messages are not the only thing that grows a transcript: a mermaid diagram renders
  // asynchronously (lazy import + debounced render), an image or attachment card gets its
  // height when the file loads, a tool card expands on click. All of that happens after the
  // pin above, and with the scroll anchor being the TOP of the viewport the visible content
  // slides up by exactly the height that appeared — until the next delta pins it back down
  // ("先向上飘，再跳到底"). Watching the content box is what makes following mean "the newest
  // message is in view", whatever moved it.
  useEffect(() => {
    const el = chatContentRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => {
      if (followBottomRef.current) pinBottom()
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [pinBottom])

  // On session switch, jump straight to the newest message BEFORE paint (via
  // useLayoutEffect) so the view never briefly shows the oldest messages and
  // then snaps down. The async-load path still uses scrollToBottom() after the
  // page arrives.
  useLayoutEffect(() => {
    pinBottom()
    // A session switch always lands at the newest message — re-arm following.
    followBottomRef.current = true
    setShowJump(false)
  }, [currentId, pinBottom])

  const loadMoreRef = useRef(false)
  const handleScroll = () => {
    const el = chatRef.current
    if (!el) return
    // Following is a statement about the READER, so only the reader ends it — and the one thing a
    // reader does that leaves the bottom is move the viewport UP (scrollTop decreases).
    //
    // This used to be answered from the distance to the bottom ("more than 48px away = the reader
    // scrolled away"), which cannot tell a reader from a transcript that GREW: content arriving
    // below the viewport leaves scrollTop exactly where it was and pushes the bottom away, so the
    // scroll event the app's own pin had queued was read as a departure. Following then switched
    // OFF and the view rested short of the newest message, with 回到最新消息 showing — and it was
    // intermittent, because it needs that growth to land before the queued event is delivered.
    // pinBottom records where each pin lands, so a scroll event it caused reads as no movement.
    //
    // Two things move scrollTop UP without the reader: a pin's own assignment (recorded above) and
    // the browser's scroll anchoring — when content arrives ABOVE the viewport (a mermaid diagram,
    // an image), the browser lowers scrollTop to keep what is visible in place, and lower is exactly
    // what "the reader moved up" looks like. That one is told apart by scrollHeight: anchoring only
    // happens because the content GREW. Without this, one diagram painting after a session switch
    // switched following OFF for good — the view stayed 1093px short of the newest message with
    // 回到最新消息 showing, and nothing the reader did had caused it.
    const top = el.scrollTop
    const height = el.scrollHeight
    const ch = el.clientHeight
    const grew = height > lastHeightRef.current + 1
    const taller = ch > lastClientHRef.current + 1
    lastHeightRef.current = height
    lastClientHRef.current = ch
    const movedUp = top < lastTopRef.current - 1 && !grew && !taller && !document.body.classList.contains('is-resizing-y')
    lastTopRef.current = top
    if (followBottomRef.current) {
      if (movedUp) {
        followBottomRef.current = false
        setShowJump(true)
      }
    } else if (el.scrollHeight - top - el.clientHeight < 48) {
      // Back at the bottom (by wheel, by 回到最新消息, by G): following re-arms.
      followBottomRef.current = true
      setShowJump(false)
    }
    if (loadMoreRef.current || loading) return
    // Load older messages from the backend when the user scrolls to the top and
    // more history is known to exist.
    if (el.scrollTop <= 40 && hasMore[currentId] && earliestTs[currentId]) {
      loadMoreRef.current = true
      const old = el.scrollHeight
      const before = earliestTs[currentId]
      ;(async () => {
        try {
          const page: any = await (AgentService as any).LoadSessionMore?.(currentId, before, PAGE_SIZE)
          if (!page || !page.messages || page.messages.length === 0) {
            markHistoryEnd(currentId)
            return
          }
          prependSessionPage(currentId, {
            messages: buildTurns(page.messages),
            hasMore: !!page.hasMore,
            earliestTs: page.messages[0].timestamp,
          })
        } catch { /* ignore */ }
        requestAnimationFrame(() => requestAnimationFrame(() => {
          const c = chatRef.current
          if (c) {
            // Put the same content back at the top of the viewport, and record where that landed:
            // this is an app-initiated move, not the reader's (see handleScroll).
            c.scrollTop = c.scrollHeight - old
            lastTopRef.current = c.scrollTop
          }
          loadMoreRef.current = false
        }))
      })()
    }
  }

  // The session on screen is producing output when its own run is in-flight, or its own status
  // is busy — the latter is what covers the simulated-turn fallback, which never marks the run
  // busy. BOTH terms are scoped to currentId: the desktop runs every session's turn in its own
  // goroutine, so the neighbour's spinner must never answer for this one.
  const isCurrentRunning = runningSet.has(currentId) ||
    state.status === 'thinking' || state.status === 'tool_running' || state.status === 'busy'

  // How many scheduled tasks write into the conversation on screen. The count
  // comes from the session list (derived on the backend), so it is right at
  // startup, after a switch, and after the Cron tool changes a task.
  const currentCronCount = sessions.find((s) => s.id === currentId)?.cronCount || 0

  // A turn's fold toggle grows (or shrinks) that turn IN PLACE. A reader who is following the
  // bottom has to stay there — the design's 「展开/收起不该让滚动位置跳」 — and the pin goes through
  // pinBottom so the growth itself cannot end following (that is handleScroll's job to get right,
  // and this keeps the two consistent). Called from the bubble's LAYOUT effect, so the new content
  // is already in the DOM and the pin lands in the same frame — not from a rAF or a timer, which
  // an occluded webview never delivers. A reader who had scrolled away is left where they were.
  const repinAfterFoldToggle = useCallback(() => {
    if (!followBottomRef.current) return
    followBottomRef.current = true
    pinBottom()
  }, [pinBottom])

  // Which turn is "the latest" — the one footer that carries 「评审所有改动」 (see the message list),
  // and the id the run records so its chip can report back after a restart.
  const latestIdx = lastAssistantIndex(messages)
  const latestTurnMsgId = latestIdx >= 0 ? messages[latestIdx].id : ''

  const toggleTurnPartDiff = useCallback((msgId: string, partIndex: number) => {
    patchMessage(msgId, (msg) => togglePartDiff(msg, partIndex))
  }, [patchMessage])
  const toggleTurnAllDiffs = useCallback((msgId: string, value: boolean) => {
    patchMessage(msgId, (msg) => setPartDiffs(msg, value))
  }, [patchMessage])
  // The conversation's entries that open this panel: a review chip names the review its turn
  // ran; a command anchor names nothing and asks for the newest run. The panel keeps its
  // selection across a close and a reopen, so without a request it would show an older run.
  const openOneOffPanel = useCallback((review?: { reviewedMsg: string; whole: boolean }) => {
    setOneOffOpen(true)
    setOneOffFocus({ at: Date.now(), ...(review || {}) })
  }, [setOneOffOpen])

  // The model picker's options, and the active provider's own facts. `providers` is a config LIST, and
  // the picker is its one consumer holding a copy — while the settings page EDITS that list (see
  // onSaved below), so this read has to be callable again, not just run once at launch: a provider
  // added and saved otherwise only shows up after a restart.
  const refreshProviders = useCallback(async () => {
    try {
      const ps = (await (AgentService as any).ListProviders?.()) || []
      setProviders(ps)
    } catch { /* ignore */ }
  }, [])

  const openModelPalette = useCallback((initialQuery = '') => {
    setSearchPalette(null)
    void refreshProviders()
    setModelPalette({ initialQuery })
  }, [refreshProviders])

  // The composer: the input box, the @-picker and "/" palette, the queue of messages typed
  // while a turn runs, and the answer form for a parked question. It routes what the user
  // commits (send now / queue / slash command) into the transcript store.
  const composer = useComposer({
    currentId,
    running: isCurrentRunning,
    transcript: { updateSession, applyToSession, injectSteerVisual, retractSteerVisual, sealRunningSegment, markRunning, refreshRunning, holdLocal, releaseLocal },
    scrollToBottom,
    chatRef,
    onOpenModelPalette: openModelPalette,
    // The session's workspace roots, guarded by rootsFor so a switched session
    // never completes /commit with the previous session's roots. Used by the
    // /commit workspace picker in a multi-root session.
    roots: rootsFor === currentId ? roots : null,
  })

  const closeModelPalette = useCallback(() => {
    setModelPalette(null)
    composer.focusInput()
  }, [composer.focusInput])

  // The file tree's state: expansion, per-directory listings, the file on screen, and what the poll
  // saw. The hook is about ONE session's workspace (see useFileTree.ts) — App owns only the column's
  // open flag, its width and which view is on screen.
  //
  // `treeRoots` is null until the roots of the session ON SCREEN have arrived: the hook applies the
  // remembered expansion against them, and roots from the session the reader just left would attribute
  // every remembered path to nothing (see rootsFor).
  const treeRoots = rootsFor === currentId ? roots : null
  const tree = useFileTree({
    sessionId: currentId, roots: treeRoots,
    // Either surface being on screen is a reason to poll (see the hook): the tree's rows, or the
    // 「文件已更新」 line over a document that is open in the file view.
    open: fileTreeOpen, fileVisible: view === 'file',
  })

  // Opening a row puts the content column on the file view. Selecting WITHOUT that switch (the reveal
  // from a conversation link) goes through the hook directly: the reader already opened that file in
  // the overlay they clicked, and the tree's answer is where it lives — not a second surface for it.
  const openTreeFile = useCallback((file: OpenFile) => {
    tree.openFile({ path: file.path, name: file.name, mode: file.mode }, file.root, file.label)
    setView('file')
  }, [tree])

  // ⌘O hands over a match from the backend's own search, which carries the ABSOLUTE path and the
  // root it belongs to (AbsPath / RootPath / Root). Opening it goes through the same door a click in
  // the tree uses — the selection lives in useFileTree, so the two cannot disagree about what is on
  // screen (and the remembered "file I was reading" follows either way).
  const openSearchedFile = useCallback((f: FileMatchVO, mode: 'preview' | 'diff' = 'preview') => {
    openTreeFile({ path: f.absPath, name: f.path.split('/').pop() || f.absPath, root: f.rootPath, label: f.root, mode })
  }, [openTreeFile])

  // (selection-ask handler lives below once managedSession and flashAction are in scope)

  // 插入 @ 引用: the tree hands over a path, the backend spells the reference (atfile.RefForPath,
  // through the same binding a dropped file uses), and the composer puts it at the caret. Nothing here
  // composes a reference by hand — that spelling lives in one place, on the Go side.
  const insertTreeRef = useCallback(async (path: string) => {
    const root = roots?.primary || ''
    try {
      const files = (await AgentService.ResolveDroppedPaths(currentId, [path])) || []
      const ref = files[0]?.ref || (path.startsWith(root) && root ? '@' + path.slice(root.length).replace(/^\/+/, '') : '@' + path)
      composer.insertRef(ref)
    } catch {
      // A backend that cannot answer still gets the reference in the box: the absolute form is always
      // valid, and an @-reference that fails to expand is a message the reader will see at send time.
      composer.insertRef('@' + path)
    }
  }, [composer, currentId, roots])

  // A reply's file link (or an attachment card) opened a preview: if the tree is up, show WHERE that
  // file lives. The gesture is published by markdown.tsx / filepreview.tsx through filereveal.ts — a
  // module-level slot rather than a context, because the app has exactly one tree and the subscribers
  // are deep inside react-markdown's component map.

  // A turn ended in the session on screen: re-read what is expanded. An agent is the most frequent
  // writer in its own workspace, and the moment it stops is the moment the reader looks (design §8.2) —
  // the two-second poll would get there anyway, and this is what makes it instant rather than "shortly".
  // It is a re-read of DIRECTORY listings only: the file view still waits to be asked (§8.4).
  const lastAgentStatus = useRef(state.status)
  useEffect(() => {
    const was = lastAgentStatus.current
    lastAgentStatus.current = state.status
    if (!fileTreeOpen || was === 'idle' || was === 'error') return
    if (state.status !== 'idle') return
    tree.refresh()
  }, [state.status, fileTreeOpen, tree])

  const refreshProvider = useCallback(async () => {
    try {
      const info = await (AgentService as any).GetProviderInfo?.()
      if (info) setProviderName(info.provider)
      // The provider decides which levels exist (a declared thinking_efforts
      // set); an empty/absent answer keeps the full list.
      const lvs = info?.thinkingLevels
      if (Array.isArray(lvs) && lvs.length > 0) setThinkingLevels(lvs)
      const lv = await (AgentService as any).GetThinkingLevel?.()
      if (lv) setThinkingLevel(lv)
      // This session's approval mode, read HERE because this is the callback that runs
      // whenever the session on screen changes (it is the active session's own facts, of which
      // the provider is only the first) — and read UNCONDITIONALLY, since `false` is a real
      // answer: keeping the previous session's value on a falsy payload is exactly how a
      // control ends up describing a conversation it is not looking at.
      const sk = await (AgentService as any).GetSkipApproval?.()
      setSkipApproval(!!sk)
    } catch { /* ignore */ }
  }, [])

  const switchProvider = useCallback(async (name: string): Promise<string> => {
    try {
      const res = await (AgentService as any).SwitchProvider?.(name)
      if (res && res !== 'ok') return String(res)
    } catch (err) {
      return err instanceof Error ? err.message : '切换模型失败'
    }
    refreshProvider()
    // A different provider is a different context window, so the ring has to
    // re-read (it is no longer a side effect of refreshProvider — see
    // useSessionUsage).
    refreshUsage(currentId)
    return ''
  }, [currentId, refreshProvider, refreshUsage])

  // refreshWorkspace loads a session's workspace context: the primary directory
  // (bash's cwd, relative-path base) and the full root set the picker and the
  // prompt use. Both come from the session meta, so they move together.
  const refreshWorkspace = useCallback(async (id: string) => {
    try {
      const w = await (AgentService as any).GetSessionWorkingDir?.(id)
      setWorkDir(w || '')
    } catch { /* ignore */ }
    try {
      setRoots((await AgentService.GetSessionRoots(id)) || null)
      setRootsFor(id)
    } catch { setRoots(null); setRootsFor(id) }
  }, [])

  // refreshProjects re-reads the project table for the sidebar's groups. It is a separate call
  // from the session list on purpose: the two answer different questions, and a project with no
  // members must still render its header.
  const refreshProjects = useCallback(async () => {
    try {
      setProjects((await AgentService.ListProjects()) || [])
    } catch { /* keep what we have */ }
  }, [])

  // ── Scheduled tasks ────────────────────────────────────────────────────────
  // The panel and the page are readers: everything is pulled when they open and
  // re-pulled on agent:cron_changed. A job's next/last run and its target's title
  // are resolved in Go, so the frontend never parses a compaction chain.
  const refreshCron = useCallback(async () => {
    setCronLoading(true)
    try {
      const [jobs, scheduled] = await Promise.all([
        AgentService.ListCronJobs().catch(() => null),
        AgentService.IsCronScheduled().catch(() => false),
      ])
      setCronJobs(jobs || [])
      setCronScheduled(!!scheduled)
    } finally {
      setCronLoading(false)
    }
  }, [])

  const refreshCronTargets = useCallback(async () => {
    try {
      setCronTargets((await AgentService.ListCronTargets()) || [])
    } catch { /* keep the previous list */ }
  }, [])

  // refreshSessionList re-pulls the sidebar rows. The scheduled-task counts are
  // DERIVED on the backend (crons.json + each conversation's logical id), so a
  // job created or deleted anywhere — the page, the scheduler, or the Cron tool
  // inside a turn — only shows up in a row's badge after this read.
  //
  // The highlight is read from currentIdRef when the list LANDS, not from the id this callback
  // closed over (see the ref): the events that call it can be in flight across a switch, and a
  // stable callback also means the two listeners below subscribe once instead of on every switch.
  const refreshSessionList = useCallback(async () => {
    const list = (await AgentService.ListSessions().catch(() => null)) || []
    setSessions(list.map((s) => ({ ...s, active: s.id === currentIdRef.current })))
  }, [])

  // openCronPage is the ONE way into the management view: the sidebar button,
  // the popover's 新建/打开, and a row's 编辑 all land here. `creating` picks the
  // empty form; a null selection with creating=false shows the page's own
  // "choose a task" state rather than an unexplained blank editor.
  const openCronPage = useCallback((jobID: string | null, creating = false) => {
    setCronOpen(false)
    setCronSelected(jobID)
    setCronCreating(creating)
    setCronNotice('')
    setCronLoading(true)
    setView('cron')
  }, [])

  useEffect(() => {
    if (cronOpen) void refreshCron()
  }, [cronOpen, refreshCron])

  useEffect(() => {
    if (view !== 'cron') return
    void refreshCron()
    void refreshCronTargets()
    void refreshProjects()
  }, [view, refreshCron, refreshCronTargets, refreshProjects])

  // A job write can happen in the other entry point too (a channel process that
  // shares crons.json); the event is the only way this panel hears about it.
  useEffect(() => {
    const off = Events.On('agent:cron_changed', () => {
      if (cronOpen || view === 'cron') void refreshCron()
      // The badge counts are session-derived; the tool can change them in the
      // middle of a turn, so this is the live half of "实时更新".
      void refreshSessionList()
    })
    return () => off?.()
  }, [cronOpen, view, refreshCron, refreshSessionList])

  // A dedicated conversation is created by the backend on a task's first run.
  // The sidebar has to know it exists before a click on its notification can
  // land anywhere.
  useEffect(() => {
    const off = Events.On('agent:sessions_changed', () => {
      void refreshSessionList()
      if (showQuick) void refreshQuickRows(true)
    })
    return () => off?.()
  }, [refreshSessionList, showQuick, refreshQuickRows])

  const toggleCronJob = useCallback(async (job: CronJobVO) => {
    const res = await AgentService.SetCronJobPaused(job.id, job.status === 'active').catch((e) => String(e))
    if (res !== 'ok') { setCronNotice(res || '操作失败'); return }
    setCronNotice('')
    await refreshCron()
  }, [refreshCron])

  const runCronNow = useCallback(async (job: CronJobVO) => {
    const res = await AgentService.RunCronJobNow(job.id).catch((e) => String(e))
    if (res !== 'ok') { setCronNotice(res || '运行失败'); return }
    setCronNotice('')
    await refreshCron()
  }, [refreshCron])

  const deleteCronJob = useCallback(async (job: CronJobVO) => {
    const res = await AgentService.DeleteCronJob(job.id).catch((e) => String(e))
    if (res !== 'ok') { setCronNotice(res || '删除失败'); return }
    setCronNotice('')
    setCronSelected((prev) => (prev === job.id ? null : prev))
    setCronCreating(false)
    await refreshCron()
  }, [refreshCron])

  // A project write moves the ground under sessions the frontend already rendered (design
  // §7.4). Everything it shows was PULLED, so the backend's own write is not visible until the
  // reader re-reads: the group headers and their names, the rows' membership, and — for the
  // session on screen — its chip and roots panel. This is that re-read.
  useWorkspaceChanged(useCallback(() => {
    void refreshProjects()
    void AgentService.ListSessions()
      .then((list) => { if (list) setSessions(list.map((s) => ({ ...s, active: s.id === currentIdRef.current }))) })
      .catch(() => {})
    if (currentId) void refreshWorkspace(currentId)
  }, [refreshProjects, refreshWorkspace, currentId]))

  // saveProject runs the create/edit form. Both paths go through the same two backend calls
  // (CreateProject / SetProjectRoots) and the same refusal string, which is why the form can be
  // one component: its job is to collect paths, not to decide what is valid.
  const saveProject = useCallback(async () => {
    const f = projectForm
    if (!f) return
    const res = f.mode === 'create'
      ? await AgentService.CreateProject(f.name, f.primary, f.additional).catch((e) => String(e))
      : await AgentService.SetProjectRoots(f.id || '', f.primary, f.additional).catch((e) => String(e))
    if (res !== 'ok') {
      setProjectForm((prev) => (prev ? { ...prev, error: res || '保存失败' } : prev))
      return
    }
    // A rename that came with an edit: the form carries both, and RenameProject is the only
    // writer of a name. Only asked when it actually changed.
    if (f.mode === 'edit' && f.id) {
      const before = projects.find((p) => p.id === f.id)
      if (before && before.name !== f.name) {
        const rres = await AgentService.RenameProject(f.id, f.name).catch((e) => String(e))
        if (rres !== 'ok') {
          setProjectForm((prev) => (prev ? { ...prev, error: rres || '重命名失败' } : prev))
          return
        }
      }
    }
    setProjectForm(null)
    // The backend also emits agent:workspace_changed, but this form OWNS the fact it just
    // changed something — waiting for the event to come back would leave the dialog's own
    // commit invisible for a frame.
    await refreshProjects()
    if (currentId) await refreshWorkspace(currentId)
    const list = (await AgentService.ListSessions().catch(() => null)) || []
    setSessions(list.map((s) => ({ ...s, active: s.id === currentIdRef.current })))
  }, [projectForm, projects, refreshProjects, refreshWorkspace, currentId])

  // openProjectEditor opens the create form, or the edit form prefilled from a project.
  const openProjectEditor = useCallback((p?: ProjectVO) => {
    setProjectMenu(null)
    setProjectForm(p
      ? {
        mode: 'edit', id: p.id, name: p.name, primary: p.workingDir,
        additional: (p.additionalDirs || []).map((r) => r.path),
      }
      : { mode: 'create', name: '', primary: '', additional: [] })
  }, [])

  const commitProjectRename = useCallback(async (id: string, name: string) => {
    const trimmed = name.trim()
    // Nothing typed is the editor's own cancel (Escape, or blur with an empty box), not a
    // refusal to report: 项目名不能为空 would be answering a keystroke that never meant to commit.
    if (!trimmed) { setEditingProject(null); setProjectNotice(null); return }
    const res = await AgentService.RenameProject(id, trimmed).catch((e) => String(e))
    if (res !== 'ok') {
      // The editor stays open with the reason under it: a refused rename that merely closes
      // reads as "the app ignored me", and these refusals are actionable (empty / duplicate).
      setProjectNotice({ id, msg: res || '重命名失败' })
      return
    }
    setEditingProject(null)
    setProjectNotice(null)
    await refreshProjects()
  }, [refreshProjects])

  // deleteProject confirms first (§6.2 lists the affected session count), then detaches.
  const deleteProject = useCallback(async (id: string) => {
    const res = await AgentService.DeleteProject(id).catch((e) => String(e))
    if (res !== 'ok') {
      setConfirmDelProject((prev) => (prev && prev.id === id ? { ...prev, error: res || '删除失败' } : prev))
      return
    }
    setConfirmDelProject(null)
    await refreshProjects()
    if (currentId) await refreshWorkspace(currentId)
    const list = (await AgentService.ListSessions().catch(() => null)) || []
    setSessions(list.map((s) => ({ ...s, active: s.id === currentIdRef.current })))
  }, [refreshProjects, refreshWorkspace, currentId])

  // The project form's two pickers. Same Wails dialog and the same shape as the session's own
  // (single-select for the primary, multi-select for the rest) — validation lives in the
  // backend in both cases, so the form never has to decide what a valid root is.
  const pickProjectPrimary = useCallback(async () => {
    try {
      const picked: string | string[] = await Dialogs.OpenFile({
        CanChooseDirectories: true,
        CanChooseFiles: false,
        CanCreateDirectories: true,
        AllowsMultipleSelection: false,
        Title: '选择项目主目录',
        Directory: projectForm?.primary || undefined,
      })
      if (typeof picked !== 'string' || !picked) return
      setProjectForm((prev) => (prev ? { ...prev, primary: picked, error: undefined } : prev))
    } catch { /* ignore */ }
  }, [projectForm?.primary])

  const addProjectRoots = useCallback(async () => {
    try {
      const picked: string | string[] = await Dialogs.OpenFile({
        CanChooseDirectories: true,
        CanChooseFiles: false,
        CanCreateDirectories: false,
        AllowsMultipleSelection: true,
        Title: '添加项目附加目录（可多选）',
        Directory: projectForm?.primary || undefined,
      })
      const dirs = Array.isArray(picked) ? picked : picked ? [picked] : []
      if (dirs.length === 0) return
      // Duplicates are dropped here only so the list the user sees matches what they picked;
      // the backend normalizes (and drops the primary itself) on save.
      setProjectForm((prev) => (prev
        ? { ...prev, additional: Array.from(new Set([...prev.additional, ...dirs])), error: undefined }
        : prev))
    } catch { /* ignore */ }
  }, [projectForm?.primary])

  // pickWorkDir opens a native folder picker (seeded at the session's current
  // working directory) and applies the chosen directory to the session. It stays
  // SINGLE-select, and separate from "add directory": which folder is primary is
  // never something to guess from the order of a multi-selection.
  const pickWorkDir = useCallback(async (id: string) => {
    try {
      const picked: string | string[] = await Dialogs.OpenFile({
        CanChooseDirectories: true,
        CanChooseFiles: false,
        CanCreateDirectories: true,
        AllowsMultipleSelection: false,
        Title: '选择主工作目录',
        Directory: workDir || undefined,
      })
      if (typeof picked !== 'string' || !picked) return
      const res = await (AgentService as any).SetSessionWorkingDir?.(id, picked).catch((e: unknown) => String(e))
      if (res && res !== 'ok') setRootsError(res)
      setWorkDir(picked)
      // A directory that just became the primary stops being an additional root, so
      // the list is re-read rather than patched.
      await refreshWorkspace(id)
    } catch { /* ignore */ }
  }, [workDir, refreshWorkspace])

  // addRoots appends additional workspace roots through a MULTI-select picker (the
  // Wails dialog returns a list when AllowsMultipleSelection is set). Validation —
  // absolute, no whitespace, exists, is a directory — lives in the backend, and its
  // message is what the popover shows.
  const addRoots = useCallback(async (id: string) => {
    setRootsError('')
    setRootsBusy(true)
    try {
      const picked: string | string[] = await Dialogs.OpenFile({
        CanChooseDirectories: true,
        CanChooseFiles: false,
        CanCreateDirectories: false,
        AllowsMultipleSelection: true,
        Title: '添加工作区目录（可多选）',
        Directory: workDir || undefined,
      })
      const dirs = Array.isArray(picked) ? picked : picked ? [picked] : []
      if (dirs.length === 0) return
      const res = await AgentService.AddSessionRoots(id, dirs).catch((e) => String(e))
      if (res !== 'ok') setRootsError(res || '添加失败')
      await refreshWorkspace(id)
    } catch (e) {
      setRootsError(String(e))
    } finally {
      setRootsBusy(false)
    }
  }, [workDir, refreshWorkspace])

  // A review is over when its RUN is over — and the session's busy flag cannot decide that: between
  // the click and the fork going busy the session is still idle, so a "clear while idle" rule fired
  // in exactly that window and dropped the pending state before the run had even started. That rule
  // was put back for one control run, and the chip's observed sequence went
  // 评审本轮改动 → 已评审 1 条 · 查看 (the middle state never appears) against
  // 评审中… → 已评审 1 条 · 查看 with this effect deciding — i.e. the reader's report
  // 「立刻会变成已评审查看，但没法点击」. The run's own end event is the fact; it is paired to the
  // turn through reviewForRef, which is why the clearing lives in the effect below.
  // The DISPLAYED session's busy flag (useAgentStatus is keyed by session id — a neighbour's
  // turn must not disable this session's chip).
  const sessionBusy = state.status !== 'idle' && state.status !== 'error'

  // runReview starts one review fork and pairs it back to the footer that asked for it. The
  // scope itself is the caller's call (a thunk), because the two entries ask different questions
  // — one turn's own two checkpoint trees, or the whole working tree against HEAD — while
  // everything around the ask is the same.
  //
  // The run is a normal turn as far as the backend is concerned (the session goes busy, Stop
  // cancels it), but its process goes to the side-channel panel: the conversation keeps this
  // turn's footer as the anchor, the panel shows the rest.
  //
  // `slot` is null when there is no footer to light up (a re-run from the panel of a run that
  // recorded no turn). The run is worth starting either way; what it cannot do is report back.
  const runReview = useCallback(async (slot: ReviewSlot | null, start: (sid: string) => Promise<string>) => {
    const sid = currentId
    setReviewNotice(null)
    const clearPendingIf = (s: ReviewSlot) => setReviewPending((prev) =>
      prev && prev.msgId === s.msgId && prev.whole === s.whole ? null : prev)
    if (slot) {
      setReviewPending(slot)
      // Remember which slot this is for. The run's result arrives as an event, and by then this
      // state may already be cleared (the session going idle does that), so the pairing cannot
      // lean on reviewPending still being set. Keyed by session so a review finishing in one
      // conversation pairs with ITS chip even while another conversation is on screen.
      reviewForRef.current[sid] = slot
    }
    try {
      const res = await start(sid)
      // A refusal means no run started, so the pending state ends HERE. Success must NOT clear
      // it: this call only ever STARTS the fork (it runs on in the background), so clearing here
      // made the chip flash 「评审中…」 and fall straight back — onto 「已评审 · 查看」, because
      // the record (with its reviewed_msg) is on disk from the first line, while the run was
      // still going. Measured report: 「点击评审按钮后，立刻会变成已评审查看，但没法点击」 —
      // and it WAS unclickable, because the session is busy running the review.
      if (res) {
        delete reviewForRef.current[sid]
        if (slot) {
          clearPendingIf(slot)
          // The refusal belongs to the chip that asked (if one did); a re-run from the panel has
          // nowhere to show it, and its own pane says what happened to the run.
          setReviewNotice({ ...slot, text: res })
        }
      }
    } catch (e) {
      delete reviewForRef.current[sid]
      if (slot) {
        clearPendingIf(slot)
        setReviewNotice({ ...slot, text: String(e) })
      }
    }
  }, [currentId])

  // startReview is the turn-scoped entry: the files this turn changed, read from its own two
  // checkpoint trees when they have a pair (which is why a review of already-committed changes
  // still has something to read).
  const startReview = useCallback((turn: number, paths: string[], msgId?: string) => {
    void runReview(msgId ? { msgId, whole: false } : null,
      (sid) => AgentService.ReviewChanges(sid, turn, paths, msgId || ''))
  }, [runReview])

  // startReviewAll is the working-tree entry: everything uncommitted against HEAD, from any turn.
  // It reads that list from the backend at click time rather than taking it from the footer —
  // the footer's count is a hint that was true a moment ago, and the run has to name what it
  // actually reviewed.
  const startReviewAll = useCallback((msgId: string) => {
    void runReview(msgId ? { msgId, whole: true } : null, (sid) => AgentService.ReviewAllChanges(sid, msgId))
  }, [runReview])

  // wholeTreeFiles is how many files the working tree holds uncommitted against HEAD: the gate of
  // the 「评审所有改动」 entry (>0 means there is something to review) AND its evidence when the turn
  // carrying it changed nothing of its own — the row then has nothing else to say with.
  //
  // Asked when the session comes to REST, not on every render: it is a git walk per root, and the
  // answer only moves when a turn ends, when the reader switches sessions, or when a side-channel
  // run ends (a /commit commits exactly what the entry was offering to review). While a turn is
  // running the last answer is left in place rather than cleared — the entry stays on screen,
  // disabled, the way 评审本轮改动 does, instead of blinking out and back once per turn.
  const [wholeTreeFiles, setWholeTreeFiles] = useState(0)
  useEffect(() => {
    if (!currentId || isCurrentRunning) return
    let alive = true
    AgentService.CountWorkingTreeChanges(currentId)
      .then((n) => { if (alive) setWholeTreeFiles(n || 0) })
      .catch(() => { if (alive) setWholeTreeFiles(0) })
    return () => { alive = false }
  }, [currentId, isCurrentRunning, oneoffRun.result])

// ── The conversation's one line about a side-channel run ─────────────────────
  // A review's process no longer streams into the transcript, so what is left here is the
  // anchor: the turn's footer says how it ended and opens the panel, and a typed /review or
  // /commit closes its placeholder bubble with a single line. Design §5.4.
  //
  // The result pairs with the turn that started it through reviewForRef rather than through
  // reviewPending: the two states change at different moments (this event ends the pending one),
  // and the pairing must survive everything that re-renders in between.
  useEffect(() => {
    const run = oneoffRun.result
    if (!run || run.kind !== 'review') return
    const slot = reviewForRef.current[run.sessionId]
    if (!slot) return // started from the composer: the notice path owns it
    delete reviewForRef.current[run.sessionId]
    setReviewResult({ ...slot, run })
    // The run is over, so the chip leaves 评审中… — the end EVENT is what says so (see the note
    // above about the idle-flag rule that used to clear it too early).
    setReviewPending((prev) =>
      prev && prev.msgId === slot.msgId && prev.whole === slot.whole ? null : prev)
  }, [oneoffRun.result])

  // A run started → show it. The reader just launched it, and this is where its output goes;
  // nothing else opens the panel on its own.
  //
  // A /commit run is the one exception: its RESULT is a line in the transcript (what was
  // committed), and the panel holds only its process — so taking a 420px column, and pushing
  // the conversation and the file tree aside to watch bash run, costs more than it gives. The
  // reader can still open it: the anchor line says 查看过程, and the titlebar button is there.
  //
  // The RESULT opens it too only when `live` never committed (e.g. a sub-frame mock run):
  // if `live` already opened the panel and the user dismissed it with Esc while the run was
  // still in flight, finishing must not pop it back open in their face.
  const autoOpenedLiveRef = useRef(0)
  const autoOpenSidRef = useRef(currentId)
  useEffect(() => { autoOpenedLiveRef.current = 0 }, [currentId])
  useEffect(() => {
    const opensByItself = (kind: string) => kind !== 'commit'
    // Switching conversations brings the new conversation's stored run state into view; that is
    // not a new event and must not pop the panel open by itself.
    if (autoOpenSidRef.current !== currentId) {
      autoOpenSidRef.current = currentId
      autoOpenedLiveRef.current = oneoffRun.live ? oneoffRun.live.at : 0
      return
    }
    if (oneoffRun.live) {
      autoOpenedLiveRef.current = oneoffRun.live.at
      if (opensByItself(oneoffRun.live.kind)) setOneOffOpen(true)
      return
    }
    if (oneoffRun.result) {
      if (autoOpenedLiveRef.current === 0 && opensByItself(oneoffRun.result.kind)) setOneOffOpen(true)
      autoOpenedLiveRef.current = 0
    }
  }, [currentId, oneoffRun.live?.at, oneoffRun.result?.at, setOneOffOpen])

  // openDiffPanel is the turn's 「完整 diff」 entry: what THIS turn changed, in a lightbox over the
  // conversation, with real file line numbers. The baseline is the backend's choice, stated on the
  // pane's own head line: the turn's two checkpoint trees when it has a pair (exact — a shell
  // command's writes are in it — and frozen, so a commit since does not empty it), otherwise the
  // working tree against HEAD limited to the tool-declared paths.
  //
  // It used to hand the job to the side-channel panel, which is scoped to a RUN — so a turn
  // nobody had reviewed opened an empty column (there is no run to show, and the panel's list
  // says so), and a reviewed one showed the SELECTED run's file set rather than this turn's.
  // The paths are the click's own: fetched on open, dropped on close, and never stored per run
  // — which is also what keeps them from becoming the stale anchor P4 removed, and why git runs
  // once per open rather than once per render.
  const openDiffPanel = useCallback((turn: number, paths: string[]) => {
    setTurnDiff({ sessionId: currentId, turn, paths })
  }, [currentId])

  // sendFindings is how the panel's findings leave: the picked ones become one ordinary user
  // message. It rides the composer's route (submit) instead of a channel of its own — while
  // a turn is running the message queues for the next steer point, because startTurn refuses
  // a busy session (so sending directly would drop the text in silence). The reply then
  // streams into the transcript, and the panel stays where it is.
  const sendFindings = useCallback((text: string) => {
    composer.submit(text)
  }, [composer])

  const removeRoot = useCallback(async (id: string, path: string) => {
    setRootsError('')
    setRootsBusy(true)
    try {
      const res = await AgentService.RemoveSessionRoot(id, path).catch((e) => String(e))
      if (res !== 'ok') setRootsError(res || '移除失败')
      await refreshWorkspace(id)
    } finally {
      setRootsBusy(false)
    }
  }, [refreshWorkspace])

  // refreshMCP reloads the MCP servers/tools + profile for the current session. It is also
  // what an authorization's "ok" event triggers (useMCPAuth): the panel holds each row's
  // connected flag and tool list by value, so the row would otherwise keep saying 需要授权
  // after the server came up.
  const refreshMCP = useCallback(async () => {
    try {
      const sv = (await (AgentService as any).ListMCPServers?.()) || []
      setMcpServers(sv)
      const prof = await (AgentService as any).ListMCPProfiles?.()
      if (prof) setMcpProfile({ active: prof.active || '', available: prof.available || [] })
    } catch { /* ignore */ }
  }, [])

  // loadAgents reads the board as it stands (no waiting on the network) — what a panel opened for
  // the first time needs, since nobody has asked those nodes anything yet.
  const loadAgents = useCallback(async () => {
    try {
      setAgentsBoard(await AgentService.PeerBoard())
    } catch { /* leave the panel empty rather than claiming anything */ }
  }, [])

  // refreshAgents is the panel's 刷新: it asks every node NOW (the backend drops its cached cards)
  // and waits for the answers, which is why the button says 检查中… while it runs.
  const refreshAgents = useCallback(async () => {
    setAgentsBusy(true)
    try {
      setAgentsBoard(await AgentService.RefreshPeerBoard())
    } catch { /* keep what the panel already shows */ }
    finally { setAgentsBusy(false) }
  }, [])

  // Opening the panel reads once; it does not poll. What makes a reading current is the backend
  // saying it moved (below) or the button.
  useEffect(() => {
    if (agentsOpen) void loadAgents()
  }, [agentsOpen, loadAgents])
  // And ONCE when the view first appears, because the count on the TRIGGER is drawn from this same
  // snapshot: a snapshot nobody has read yet is an empty badge, and an empty badge reads as "this
  // machine has nobody to delegate to" rather than as "nobody has looked yet" — the reader has no way
  // to tell those apart from the trigger.
  //
  // It is also the one gap the event below cannot close by itself: the startup warm-up
  // (desktop/main.go warmPeers) probes before this webview exists, so the round of answers it lands
  // with can be reported to nobody — and the event is not replayed. This read picks up whatever that
  // warm-up learned, and the event covers everything after it. (The MCP panel's count is read at boot
  // the same way, inside loadAll — this is that house rule, not a second mechanism.)
  useEffect(() => { void loadAgents() }, [loadAgents])
  // The backend says when the node reading moved: a machine discovery just found, or a round of
  // answers that came back different from the last. Both are moments the panel has no other way to
  // hear about — the probe that opening the panel kicks off lands after the read that kicked it —
  // and the count on the trigger is drawn from the same snapshot, so a closed panel follows too.
  usePeersChanged(loadAgents)

  // ── Background tasks (current session) ─────────────────────────────────────
  // Every session owns its own ProcessManager and sub-agent runner; the ref
  // guards against a stale response landing after the reader switched sessions.
  const bgTasksSessionRef = useRef(currentId)
  bgTasksSessionRef.current = currentId
  const loadBgTasks = useCallback(async (sid: string) => {
    if (!sid) {
      setBgTasks([])
      return
    }
    try {
      const list = (await AgentService.ListBackgroundTasks(sid)) || []
      if (bgTasksSessionRef.current === sid) setBgTasks(list)
    } catch {
      if (bgTasksSessionRef.current === sid) setBgTasks([])
    }
  }, [])

  const autoOpenedWaitRef = useRef('')
  const loadTerminalWaiting = useCallback(async (sid: string) => {
    if (!sid) {
      setWaitingTerminal(null)
      setHasLiveTerminal(false)
      autoOpenedWaitRef.current = ''
      return
    }
    try {
      const list = (await AgentService.ListSessionTerminals(sid)) || []
      if (bgTasksSessionRef.current !== sid) return
      const hit = list.find((t) => t.running && t.waitingInput)
      setWaitingTerminal(hit ? { name: hit.name, reason: hit.waitingReason || '等待输入' } : null)
      setHasLiveTerminal(list.some((t) => t.running))
      if (hit) {
        const waitKey = `${sid}\0${hit.name}`
        if (autoOpenedWaitRef.current !== waitKey) {
          autoOpenedWaitRef.current = waitKey
          setTerminalVisible(true, hit.name)
        }
      } else {
        autoOpenedWaitRef.current = ''
      }
    } catch {
      /* ignore transient read errors */
    }
  }, [setTerminalVisible])

  useEffect(() => {
    setBgTasks([])
    setWaitingTerminal(null)
    setHasLiveTerminal(false)
    autoOpenedWaitRef.current = ''
    setTasksNotice('')
    setStoppingTasks({})
    setStoppingAllTasks(false)
    if (currentId) {
      void loadBgTasks(currentId)
      void loadTerminalWaiting(currentId)
    }
  }, [currentId, loadBgTasks, loadTerminalWaiting])

  useEffect(() => {
    if (tasksOpen && currentId) void loadBgTasks(currentId)
  }, [tasksOpen, currentId, loadBgTasks])

  useTasksChanged((sid) => {
    if (!sid || sid === bgTasksSessionRef.current) {
      void loadBgTasks(bgTasksSessionRef.current)
      void loadTerminalWaiting(bgTasksSessionRef.current)
    }
  })

  useTerminalUpdated((sid) => {
    if (!sid || sid === bgTasksSessionRef.current) {
      void loadTerminalWaiting(bgTasksSessionRef.current)
    }
  })

  const stopBackgroundTask = useCallback(async (task: BackgroundTaskVO) => {
    const sid = bgTasksSessionRef.current
    if (!sid) return
    const key = taskKey(task)
    setStoppingTasks((prev) => ({ ...prev, [key]: true }))
    try {
      const res = await AgentService.StopBackgroundTask(sid, task.kind, task.name).catch((e) => String(e))
      if (bgTasksSessionRef.current === sid) {
        setTasksNotice(res || '')
        await loadBgTasks(sid)
      }
    } finally {
      setStoppingTasks((prev) => {
        const next = { ...prev }
        delete next[key]
        return next
      })
    }
  }, [loadBgTasks])

  const stopAllBackgroundTasks = useCallback(async () => {
    const sid = bgTasksSessionRef.current
    if (!sid) return
    setStoppingAllTasks(true)
    try {
      const res = await AgentService.StopAllBackgroundTasks(sid).catch((e) => String(e))
      if (bgTasksSessionRef.current === sid) {
        setTasksNotice(res || '')
        await loadBgTasks(sid)
      }
    } finally {
      setStoppingAllTasks(false)
    }
  }, [loadBgTasks])
  const { auth: mcpAuth, setAuth: setMCPAuth, clearAuth: clearMCPAuth } = useMCPAuth(refreshMCP)
  // ...and once more when the backend says its pool is settled: a panel that was already open
  // while the servers were still coming up would otherwise keep the empty snapshot it read.
  useMCPReady(refreshMCP)
  const toggleServer = useCallback(async (name: string, enabled: boolean) => {
    setMcpLoading((p) => ({ ...p, [name]: true }))
    // The answer is a string, not a boolean: the backend says WHY it refused, and
    // discarding it is what made 启用 look like a no-op on a server that needs
    // authorization (the one failure the user can do something about). It lands in the
    // same per-server slot the authorization progress uses, so the row shows the reason
    // exactly where it shows the fix.
    const res = await (AgentService as any).SetMCPServerEnabled?.(name, enabled).catch((e: unknown) => String(e))
    if (res && res !== 'ok') setMCPAuth(name, { phase: 'error', message: res, authUrl: '' })
    else clearMCPAuth(name)
    refreshMCP()
    setMcpLoading((p) => ({ ...p, [name]: false }))
  }, [refreshMCP, setMCPAuth, clearMCPAuth])
  // authorizeServer starts the OAuth flow. The call returns as soon as the flow is
  // running — the progress (and the URL to open) arrives as agent:mcp_auth events — so the
  // only thing to do with its answer is to show a refusal.
  const authorizeServer = useCallback(async (name: string) => {
    setMCPAuth(name, { phase: 'starting', message: '正在启动授权流程…', authUrl: '' })
    const res = await (AgentService as any).AuthorizeMCPServer?.(name).catch((e: unknown) => String(e))
    if (res && res !== 'ok') setMCPAuth(name, { phase: 'error', message: res, authUrl: '' })
  }, [setMCPAuth])
  // completeMCPAuth hands back the redirect URL the browser could not deliver (or the user
  // copied faster than it arrived).
  const completeMCPAuth = useCallback(async (name: string, url: string) => {
    const res = await (AgentService as any).CompleteMCPServerAuth?.(name, url).catch((e: unknown) => String(e))
    if (res && res !== 'ok') setMCPAuth(name, { phase: 'error', message: res, authUrl: '' })
    refreshMCP()
  }, [refreshMCP, setMCPAuth])
  const toggleTool = useCallback(async (name: string, enabled: boolean) => {
    setMcpLoading((p) => ({ ...p, [name]: true }))
    try { await (AgentService as any).SetMCPToolEnabled?.(name, enabled) } catch { /* ignore */ }
    refreshMCP()
    setMcpLoading((p) => ({ ...p, [name]: false }))
  }, [refreshMCP])
  const toggleProfile = useCallback(async (name: string) => {
    if (name === mcpProfile.active) return
    setMcpLoading((p) => ({ ...p, __profile__: true }))
    try { await (AgentService as any).SetMCPProfile?.(name) } catch { /* ignore */ }
    refreshMCP()
    setMcpLoading((p) => ({ ...p, __profile__: false }))
  }, [mcpProfile.active, refreshMCP])

  // The panel's data is re-read EVERY time it opens, and that is not a nicety: the snapshot
  // it renders can be taken while the servers are still coming up. The manager registers a
  // connection as soon as its own handshake and tools/list succeed, but the shared pool is
  // filled only after EVERY server has answered (ConnectAll waits for the slowest one), so
  // "已连接 + 池子里还没有工具" is a real window — seconds wide when one server is slow. A
  // panel opened on a snapshot from inside it showed a connected server with nothing to
  // expand, forever, because nothing re-read afterwards.
  useEffect(() => {
    if (mcpOpen) refreshMCP()
  }, [mcpOpen, refreshMCP])

  const commitRename = useCallback(async (id: string) => {
    const t = editTitle.trim()
    setEditingId(''); setEditTitle('')
    if (!t) return
    await (AgentService as any).RenameSession?.(id, t).catch(() => {})
    setSessions((prev) => prev.map((s) => (s.id === id ? { ...s, title: t } : s)))
    setQuickRows((prev) => prev.map((s) => (s.id === id ? { ...s, title: t } : s)))
  }, [editTitle])

  // togglePin pins or unpins a session (the row's 置顶 / 取消置顶).
  //
  // The local list is updated FIRST: the row moves to the head of its own group on the very next
  // render (sessionGroups sorts pinned-first), so the click lands immediately instead of after a
  // round trip. The backend call is then the record of it — the flag lives in meta.json, which is
  // what makes the order survive a restart — and a refusal puts the row back where it was rather
  // than leaving the UI claiming something the disk does not say.
  const togglePin = useCallback(async (sid: string, pinned: boolean) => {
    setSessions((prev) => prev.map((s) => (s.id === sid ? { ...s, pinned } : s)))
    setQuickRows((prev) => prev.map((s) => (s.id === sid ? { ...s, pinned } : s)))
    const res = await (AgentService as any).SetSessionPinned?.(sid, pinned).catch((e: unknown) => String(e))
    if (res && res !== 'ok') {
      setSessions((prev) => prev.map((s) => (s.id === sid ? { ...s, pinned: !pinned } : s)))
      setQuickRows((prev) => prev.map((s) => (s.id === sid ? { ...s, pinned: !pinned } : s)))
    }
  }, [])

  // actionNotice is a one-line, transient acknowledgement for actions whose only
  // lasting evidence is a menu label the reader has already closed (memory
  // consolidation, today). It NEVER takes a click — feedback is not a control —
  // and it clears itself.
  const [actionNotice, setActionNotice] = useState('')
  const actionNoticeTimer = useRef(0)
  const flashAction = useCallback((text: string) => {
    setActionNotice(text)
    window.clearTimeout(actionNoticeTimer.current)
    actionNoticeTimer.current = window.setTimeout(() => setActionNotice(''), 2400)
  }, [])

  // toggleSkipDream turns background memory consolidation on or off for one
  // conversation (the row's 跳过记忆整理 / 恢复记忆整理). The flag lives on the
  // session record, so it covers every entry point — not just this window — and
  // survives a restart. The local row is flipped first for an immediate menu,
  // and a refusal (a session a subsystem owns) puts it back.
  const toggleSkipDream = useCallback(async (sid: string, skip: boolean) => {
    setSessions((prev) => prev.map((s) => (s.id === sid ? { ...s, skipDream: skip } : s)))
    setQuickRows((prev) => prev.map((s) => (s.id === sid ? { ...s, skipDream: skip } : s)))
    const res = await (AgentService as any).SetSessionSkipDream?.(sid, skip).catch((e: unknown) => String(e))
    if (res && res !== 'ok') {
      setSessions((prev) => prev.map((s) => (s.id === sid ? { ...s, skipDream: !skip } : s)))
      setQuickRows((prev) => prev.map((s) => (s.id === sid ? { ...s, skipDream: !skip } : s)))
      flashAction(res)
      return
    }
    flashAction(skip ? '已跳过这个会话的记忆整理' : '已恢复这个会话的记忆整理')
  }, [flashAction])

  const loadAll = useCallback(async () => {
    setLoading(true)
    const list = (await AgentService.ListSessions().catch(() => null)) || []
    void refreshProjects()
    let cur = await AgentService.CurrentSession().catch(() => null)
    if (!cur && list.length > 0) cur = list[0]
    if (cur) {
      setCurrentId(cur.id); setCurrentTitle(cur.title || 'Tachi')
      if (!msgCache[cur.id]) {
        const page: any = await (AgentService as any).LoadSession?.(cur.id, PAGE_SIZE)
        if (page?.messages) {
          setSessionPage(cur.id, { messages: buildTurns(page.messages), hasMore: !!page.hasMore, earliestTs: page.messages[0]?.timestamp || '' })
        }
      }
      refreshUsage(cur.id)
      scrollToBottom(true)
    } else {
      const ns = await AgentService.NewSession('').catch(() => null)
      // `ns.id`, not just `ns`: NewSession answers with a ZERO-VALUE SessionInfo when it could not
      // create one (no session manager, or sm.New failed — desktop/agent_session.go), and a zero
      // struct is truthy. Treating that as success set the current session to "", opened it, and
      // drew an empty conversation — a failure that looks like an app with no sessions at all.
      if (ns && ns.id) {
        setCurrentId(ns.id); setCurrentTitle(ns.title || 'Tachi')
        openSession(ns.id)
        clearUsage(); resetTps()
        // A session created at launch is an empty conversation too, so the caret starts in
        // the composer (the welcome text below asks the user to type there).
        composer.focusInput()
        refreshUsage(ns.id)
        refreshWorkspace(ns.id)
      }
    }
    setSessions(list.map((s) => ({ ...s, active: s.id === cur?.id })))
    // The ONE group the boot opens: the one holding the session it just resumed. Every other
    // project stays folded (the empty-map default) — this is the single exception the "the active
    // row must be visible" rule needs, since at boot the reader has chosen nothing yet.
    if (cur && !bootOpenedGroup.current) {
      bootOpenedGroup.current = true
      focusGroup(cur.projectId || LOOSE_GROUP_KEY)
    }
    setLoading(false)
    refreshProvider()
    refreshMCP()
    if (cur) refreshWorkspace(cur.id)
  }, [msgCache, openSession, setSessionPage, scrollToBottom, refreshProvider, refreshUsage, refreshMCP, refreshWorkspace, clearUsage, composer.focusInput, focusGroup])
  // openRewindMenu asks the backend where this session's turns begin and opens the
  // bubble's menu. The list is fetched per open rather than cached: a running turn keeps
  // adding boundaries, and a stale list would resolve a bubble to the wrong turn.
  const openRewindMenu = useCallback(async (e: React.MouseEvent, m: Message, sid: string) => {
    e.preventDefault()
    const turns: RewindTurnVO[] = (await AgentService.RewindTurns(sid).catch(() => null)) || []
    setRewindMenu({ x: e.clientX, y: e.clientY, msg: m, sid, turns })
  }, [])

  // openRewindCard asks what the rewind would do and shows it. Nothing is touched here —
  // the preview is a read, and the card is where the reader agrees to it.
  //
  // It takes (sid, turn) rather than a resolved menu target because there are two ways in — the
  // bubble's menu and the chain — and they must land on the SAME card: one rewind, one set of
  // questions (what is restored, what is deleted, what cannot be undone).
  const openRewindCard = useCallback(async (sid: string, turn: number) => {
    setRewindMenu(null)
    let preview: RewindPreviewVO
    try {
      preview = await AgentService.PreviewRewind(sid, turn)
    } catch (e) {
      // A preview that cannot be read still opens the card: a menu item that closes the
      // menu and shows nothing is indistinguishable from a broken button, and the reason
      // is exactly what the reader needs.
      preview = { turn, target: turn, blocked: `读取回退预览失败：${String(e)}` } as RewindPreviewVO
    }
    // The card opens on the DEFAULT scope: the files move with the conversation. The
    // conversation-only choice is made in the card, and the preview above is the same
    // either way — it describes what a FULL rewind would touch, which is exactly the hint
    // the toggle needs to be an informed one. So flipping the toggle is local, not a
    // re-fetch: nothing about the file half changes when the reader decides not to act on it.
    setRewindCard({ sid, turn, conversationOnly: false, preview })
  }, [])

  // openChain lists the session's rewind points. The list comes from the manifest, so it covers
  // every turn — including the ones whose opening record is not on screen — and opening it runs
  // no git at all (the per-turn numbers were recorded when each turn ended).
  //
  // A chain with NOTHING to do (no checkpoints at all) still opens: the empty state says why,
  // and 「点了没反应」 is the one outcome a list must never have.
  const openChain = useCallback(async (sid: string, title: string) => {
    setMenu(null)
    const chainVO = await AgentService.RewindChain(sid).catch(() => null)
    setChain({
      sid, title, turns: chainVO?.turns || [], blocked: chainVO?.blocked || '',
      // -1 = the position is unknown (the call failed); 0 is a real one (a rewind to the first
      // turn leaves no records at all), so the two must not be collapsed.
      position: chainVO?.position ?? -1,
    })
  }, [])

  // confirmRewind runs it. A refusal (a running turn, a pruned checkpoint, an
  // unavailable snapshot) lands in the card that asked, next to the button that was
  // pressed — the backend has the last word, so it is shown verbatim.
  const confirmRewind = useCallback(async (card: { sid: string; turn: number; conversationOnly: boolean }) => {
    const res = await AgentService.ApplyRewind(card.sid, card.turn, card.conversationOnly).catch((e) => String(e))
    if (res === 'ok') { setRewindCard(null); return }
    setRewindCard((c) => (c ? { ...c, error: res } : c))
  }, [])


  const clickSession = useCallback(async (id: string, row?: SessionItem) => {
    // Landing in a session decides the one open group (see focusGroup), and it is asked of the
    // session's RECORD rather than of the id that was picked: a conversation whose project is gone
    // is grouped under 无项目, and this is the same rule the grouping uses (sessionGroupKey).
    //
    // Every switch funnels through here — the row's own click, both palettes' picks, the successor a
    // delete hands the reader to, and a session that was just forked — so the rule cannot be missing
    // from one of them.
    //
    // `row` is for the caller that has a FRESHER record than this component is rendering: a fork's
    // new session is not in `sessions` yet (setSessions has been called, but this callback still
    // closes over the old array), and leaving the title and the group to a lookup that misses would
    // show the wrong name AND leave the new row inside a folded group — indistinguishable from a
    // fork that was never created.
    const arrived = row || allSessions.find((s) => s.id === id)
    setView((v) => (v === 'file' ? 'chat' : v))
    setCurrentId(id)
    setCurrentTitle(arrived?.title || 'Tachi')
    setSessions((prev) => prev.map((s) => ({ ...s, active: s.id === id })))
    if (arrived) focusGroup(sessionGroupKey(arrived, projects))
    // Always sync the backend's active session (cheap) so provider/thinking
    // selectors reflect this session even when its messages are already cached.
    //
    // The value is a STRING, not a thrown error: "ok", or what went wrong
    // (ActivateSession reports through its return, see desktop/agent_session.go
    // — prepareSession's failure becomes the string). Ignoring it is how a switch
    // the backend REFUSED looked exactly like one that landed: the reader stays on
    // the old conversation, and the only thing on screen that disagreed was the
    // session list's highlight. Same shape as toggleSkipDream above.
    const activated = await (AgentService as any).ActivateSession?.(id).catch((e: unknown) => String(e))
    if (activated && activated !== 'ok') flashAction(activated)
    if (!msgCache[id]) {
      setLoading(true)
      const page: any = await (AgentService as any).LoadSession?.(id, PAGE_SIZE)
      if (page?.messages) {
        setSessionPage(id, { messages: buildTurns(page.messages), hasMore: !!page.hasMore, earliestTs: page.messages[0]?.timestamp || '' })
      }
      setLoading(false)
    }
    resetTps()
    scrollToBottom(true)
    refreshRunning()
    refreshUsage(id)
    refreshProvider()
    refreshMCP()
    refreshWorkspace(id)
  }, [allSessions, projects, focusGroup, msgCache, setSessionPage, scrollToBottom, refreshRunning, refreshProvider, refreshUsage, refreshMCP, refreshWorkspace, flashAction])

  // forkAt copies the conversation up through the assistant reply ending at `keepRecords`
  // (or the whole conversation when keepRecords < 0) into a NEW session and lands in it.
  //
  // The original session, its workspace, and its checkpoints are left untouched — the reader
  // simply continues from after that reply in a new branch.
  const forkAt = useCallback(async (sid: string, keepRecords: number) => {
    const res = await AgentService.ForkSessionAt(sid, keepRecords).catch((e: unknown) => ({ session: undefined, error: String(e) }))
    if (!res?.session?.id) {
      updateSession(sid, (list) => [...list, {
        id: `notice-fork-${Date.now()}`, role: 'assistant',
        parts: [{ type: 'notice', label: '没有创建分支', summary: res?.error || '未知原因', done: true }],
      }])
      return
    }
    const list = ((await AgentService.ListSessions().catch(() => null)) || []) as SessionItem[]
    setSessions(list.map((s) => ({ ...s, active: s.id === res.session!.id })))
    const created = list.find((s) => s.id === res.session!.id) || res.session
    await clickSession(res.session.id, created)
  }, [updateSession, clickSession])

  const forkAtTurn = useCallback((recordIndex?: number) => {
    void forkAt(currentId, recordIndex != null ? recordIndex + 1 : -1)
  }, [forkAt, currentId])

  // restoreFromProject puts the session back on what its project points at NOW. It is a plain
  // directory change (the project owns nothing here), which is also why it is safe: no file moves.
  const restoreFromProject = useCallback(async (id: string) => {
    const target = roots?.projectPrimary
    if (!target) return
    setRootsBusy(true)
    setRootsError('')
    try {
      const res = await (AgentService as any).SetSessionWorkingDir?.(id, target).catch((e: unknown) => String(e))
      if (res && res !== 'ok') setRootsError(res)
      await refreshWorkspace(id)
      await loadAll()
    } finally {
      setRootsBusy(false)
    }
  }, [roots?.projectPrimary, refreshWorkspace, loadAll])

  // openWorktree reads what the form needs (repo, branches, which ones are already checked out) and
  // opens it. A session that cannot have a worktree comes back with err set — that is the sentence
  // the panel shows, rather than a button that does nothing.
  const openWorktree = useCallback(async (id: string) => {
    setRootsError('')
    setRootsBusy(true)
    try {
      const vo = await AgentService.GetWorktreeBranches(id)
      if (vo.err) { setRootsError(vo.err); return }
      const branches = vo.branches || []
      setWorktreeError('')
      setWorktreeForm({
        sessionId: id,
        repo: vo.repo,
        current: vo.current || '',
        branches,
        checkedOut: (vo.checkedOut || {}) as Record<string, string>,
        // Default the base to where the session stands now; if HEAD is detached, the first branch.
        base: vo.current && branches.includes(vo.current) ? vo.current : (branches[0] || ''),
        branch: vo.suggestedBranch || '',
        dir: vo.suggestedDir || '',
      })
    } catch (e) {
      setRootsError(String(e))
    } finally {
      setRootsBusy(false)
    }
  }, [])

  const patchWorktree = useCallback((patch: Partial<WorktreeFormState>) => {
    setWorktreeForm((prev) => (prev ? { ...prev, ...patch } : prev))
  }, [])

  // pickWorktreeDir is the checkout's destination. It defaults under Tachi's state dir, so the
  // common path never opens a picker; this is for the reader who wants the checkout beside the repo.
  const pickWorktreeDir = useCallback(async () => {
    try {
      const picked = await Dialogs.OpenFile({
        CanChooseDirectories: true,
        CanChooseFiles: false,
        CanCreateDirectories: true,
        AllowsMultipleSelection: false,
        Title: 'worktree 放在哪里',
        Directory: worktreeForm?.dir || worktreeForm?.repo || undefined,
      })
      if (typeof picked !== 'string' || !picked) return
      patchWorktree({ dir: picked })
    } catch { /* ignore */ }
  }, [worktreeForm?.dir, worktreeForm?.repo, patchWorktree])

  const createWorktree = useCallback(async () => {
    const f = worktreeForm
    if (!f) return
    setWorktreeBusy(true)
    setWorktreeError('')
    try {
      const res = await AgentService.CreateSessionWorktree(f.sessionId, f.base, f.branch.trim(), f.dir)
      if (res !== 'ok') { setWorktreeError(res || '创建失败'); return }
      setWorktreeForm(null)
      setRootsOpen(false)
      await refreshWorkspace(f.sessionId)
      await loadAll()
    } catch (e) {
      setWorktreeError(String(e))
    } finally {
      setWorktreeBusy(false)
    }
  }, [worktreeForm, refreshWorkspace, loadAll])

  // confirmDelete deletes for real and hands the reader to the NEXT session — the row below the
  // deleted one inside its own group, or the row above when it was that group's last (nextSessionAfter).
  // Two rules make that safe. The successor is computed BEFORE the reload, because `sessions` still
  // holds the deleted row then and that is the only moment "the row below it" is computable at all.
  // And the selection moves ONLY when the deleted session was the one on screen: deleting some other
  // row must not yank the reader out of the conversation they are reading.
  //
  // An "" answer (nothing left to pick, or a row no group claims) keeps the old behaviour: whatever
  // the reload selects, including the session it creates when the list has run empty.
  //
  // It sits AFTER clickSession because it now calls it — a useCallback's dependency array is read
  // while the component renders, so naming a const declared below would be a TDZ error.
  const confirmDelete = useCallback(async (id: string, alsoWorktree = false) => {
    const res = await (AgentService as any).DeleteSession?.(id, alsoWorktree).catch(() => null)
    // "ok" (or a missing binding) is the only success. Anything else — in practice the
    // backend refusing because a turn is still running — keeps the box open with the
    // reason in it, and does NOT reload the list (nothing changed).
    if (res && res !== 'ok') {
      setConfirmDel((prev) => (prev && prev.sid === id ? { ...prev, error: res } : prev))
      return
    }
    setConfirmDel(null)
    const successor = id === currentId ? nextSessionAfter(sessions, projects, id) : ''
    await loadAll()
    if (successor) void clickSession(successor)
  }, [loadAll, clickSession, sessions, projects, currentId])

  // Ending the execution a node is running in this session.
  //
  // The banner is where the reader already is — it is the thing that explains this session — and
  // the button only appears while something is actually running, a state the session list carries
  // (heldByTask, read from the retention record by ListSessions). The backend refuses politely
  // when the state it saw is already gone, so a stale button is a sentence, not an error.
  const [stopNote, setStopNote] = useState('')
  useEffect(() => { setStopNote('') }, [currentId])
  const endSessionTask = useCallback(async (id: string) => {
    setStopNote('')
    const res = await (AgentService as any).EndSessionTask?.(id).catch(() => null)
    if (res && res !== 'ok') {
      setStopNote(res)
      return
    }
    await loadAll()
  }, [loadAll])

  // newChat creates a session. projectID is "" for the sidebar's own button; a project group's
  // ＋ passes its id, which is the only way a session is ever BOUND (design §6.1) — the backend
  // writes the snapshot and project_id, so nothing here needs to know about roots.
  const newChat = useCallback(async (projectID = '') => {
    const ns = await AgentService.NewSession(projectID).catch(() => null)
    // Same guard as loadAll: a zero-value SessionInfo means the backend could not create the
    // session, and a zero struct is truthy — continuing with its empty id would switch to "",
    // fail ActivateSession, and leave the reader on an empty conversation with no explanation.
    if (ns && ns.id) {
      setView((v) => (v === 'file' ? 'chat' : v))
      setCurrentId(ns.id); setCurrentTitle(ns.title || 'Tachi')
      // The row and its `active` land HERE — in the same render as `currentId`, not after the
      // `ListSessions` read below. That read is an IPC round trip, and in between the sidebar can
      // already hold rows from another writer (`refreshProjects` triggers one) with NONE of them
      // marked active: the reader sees the new conversation's title in the transcript but no row
      // highlighted for it, and clicking away is then a one-way trip. The smoke driver's
      // `新建的会话就是当前会话（未命名）— 标题（空）` is exactly that window: a row exists,
      // `.session.active` does not. The read below still replaces this provisional row with the
      // backend's own record — it just cannot be what makes the session appear at all.
      setSessions((prev) => [
        { ...ns, active: true },
        ...prev.filter((s) => s.id !== ns.id),
      ].map((s) => ({ ...s, active: s.id === ns.id })))
      openSession(ns.id)
      clearUsage(); resetTps()
      // The new session is an empty conversation, so the caret belongs in the composer and
      // the user can start typing. It goes here rather than at the end of the function for
      // the same reason it exists at all: the click that created the session (or ⌘N) leaves
      // focus on the button, and this is the last place that must own focus — the refreshes
      // below are pure reads and must not race it.
      composer.focusInput()
      refreshUsage(ns.id)
      refreshWorkspace(ns.id)
      void refreshProjects()
      const list = (await AgentService.ListSessions().catch(() => null)) || []
      // The backend just said this session exists (`ns.id` is set), so the sidebar has to show it.
      // A read that came back WITHOUT it would leave the current conversation with no row at all:
      // nothing on screen is marked active, and switching away is a one-way trip the reader cannot
      // undo by clicking (the smoke driver's `session-running` red is exactly this — a fresh
      // session's `data-session-id` did not match any row's `data-sid`). The same read already
      // carries this fallback for the GROUP below; this is the row half of it.
      const rows = list.some((s) => s.id === ns.id) ? list : [{ ...ns, active: true }, ...list]
      setSessions(rows.map((s) => ({ ...s, active: s.id === ns.id })))
      // The group the new session ACTUALLY landed in opens, asked of the record just read back: a
      // project that cannot drive a session produces a 无项目 one (the backend binds nothing), and
      // focusing the requested project's group would fold the only group holding a row — the one
      // the ＋ just made. The requested id is the fallback for a list read that came back without
      // it, because the group it names is where the session was meant to be.
      const created = rows.find((s) => s.id === ns.id)
      focusGroup(created ? sessionGroupKey(created, projects) : projectID || LOOSE_GROUP_KEY)
      refreshProvider()
    }
  }, [refreshProvider, refreshWorkspace, refreshProjects, refreshUsage, clearUsage, composer.focusInput, focusGroup, projects])

  // newChatLikeCurrent makes another conversation like the one on screen: if that session belongs
  // to a project, its successor starts INSIDE it — the project is what supplies the workspace, the
  // extra roots and the skills, so a project-less successor would silently drop all three while
  // looking like a fresh start.
  //
  // Membership is resolved exactly the way the sidebar groups it (sessionGroups): only a project
  // that still exists counts, so a session the reader sees under 无项目 (its project was deleted,
  // or lost out of projects.json) makes a session there too, instead of one bound to an id that no
  // longer names anything.
  //
  // It is the ONE rule behind both 「再来一个」 entry points — ⌘N and the menu bar's 「新会话」.
  const newChatLikeCurrent = useCallback(() => {
    const pid = sessions.find((x) => x.id === currentId)?.projectId
    void newChat(pid && projects.some((p) => p.id === pid) ? pid : '')
  }, [sessions, projects, currentId, newChat])

  // askDeleteCurrent opens the delete confirmation for the session ON SCREEN — the keyboard form of
  // the row's right-click 「删除」. It never deletes anything itself: the box that comes up is the
  // same one the row opens, so the backend's refusal (a session with a turn in flight) lands in the
  // same place, and the reader's answer is the same button.
  //
  // The title comes from the LIST rather than from the titlebar's own derivation further down (that
  // const is declared after this in the body, and reading it from here would be a TDZ error): a
  // session not listed yet shows 未命名会话, which is the words its row would carry too.
  const askDeleteCurrent = useCallback(() => {
    if (!currentId) return
    const cur = sessions.find((s) => s.id === currentId)
    setConfirmDel({ sid: currentId, title: cur?.title || '未命名会话', cron: cur?.cronCount || 0, worktreePath: cur?.worktreePath || '', alsoWorktree: false })
  }, [currentId, sessions])

  // The menu bar's 「新会话」 arrives as ui:new_session (desktop/tray.go): the shell brings the
  // window forward and asks, and the session is made HERE — one creation path, shared with the
  // sidebar's ＋ and ⌘N.
  //
  // The settings page gets out of the way first, which ⌘N does not do (it is gated on that page
  // instead): a tray click is an explicit 「我要新会话」, and taking the session behind an opaque
  // page would leave the user looking at nothing having happened. Switching back to the chat is
  // that page's own way out, which is why nothing here needs to ask.
  useEffect(() => {
    const off = Events.On('ui:new_session', () => {
      setView('chat')
      newChatLikeCurrent()
    })
    return () => off?.()
  }, [newChatLikeCurrent])

  // 电脑操作浮条上的「切后台 / 切前台」：切后台时把主窗口拉回并展开右侧「电脑画面」面板，
  // 切前台时收起该面板（释放虚拟屏，浮条接回控制）。
  useEffect(() => {
    const offOpen = Events.On('ui:open_computer_view', () => {
      setView('chat')
      setComputerViewVisible(true)
    })
    const offClose = Events.On('ui:close_computer_view', () => {
      setComputerViewVisible(false)
    })
    return () => {
      offOpen?.()
      offClose?.()
    }
  }, [setComputerViewVisible])

  // A clicked notification arrives as ui:open_session with the conversation it was about
  // (desktop/notify.go): the reader asked for THAT one, so it takes the same funnel every
  // other switch uses — clickSession, which owns the group that opens, the scroll into view
  // and the refreshes a landed-on conversation needs. The window is already in front by
  // then; the click did that.
  //
  // A session that is no longer in the list is skipped, not opened: it was deleted (or the
  // list is older than the notification), and switching to an id the sidebar does not have
  // would leave the view on a conversation with no row — the window coming forward is the
  // whole answer then. The settings page gets out of the way for the same reason
  // ui:new_session does it: an explicit request from outside the app must not land behind
  // an opaque page, where it looks like nothing happened.
  useEffect(() => {
    const off = Events.On('ui:open_session', (event) => {
      const sessionId = event.data
      if (!sessionId) return
      if (sessionId === currentId) {
        setView('chat')
        return
      }
      const known = sessions.find((s) => s.id === sessionId)
      if (known) {
        setView('chat')
        void clickSession(sessionId, known)
        return
      }
      // Not in this list (yet). The launcher's ⌘J clears a conversation's quick flag and asks for
      // it to be opened in the same breath, so the sidebar's refresh may still be in flight —
      // asking the backend once is the difference between "just promoted" and "deleted earlier",
      // and clickSession takes the fresher row so the title and group are right.
      void AgentService.ListSessions().then((fresh) => {
        const row = (fresh || []).find((s) => s.id === sessionId)
        if (!row) return
        setView('chat')
        void clickSession(sessionId, row as SessionItem)
      }).catch(() => {})
    })
    return () => off?.()
  }, [clickSession, currentId, sessions])

  useEffect(() => { loadAll(); refreshRunning(); /* eslint-disable-next-line react-hooks/exhaustive-deps */ }, [])

  // focusAfterPalette puts the caret in the composer once the palette is gone — the two palettes are
  // the entry points that close a dialog on their way to a session, and the box's own input is what
  // holds focus while it is open, so a focus taken DURING the pick is dropped with the input when React
  // removes it (focus falls back to <body> and the next keystroke goes nowhere). The timeout is what
  // gets behind that commit: a discrete keydown flushes its state updates before the browser runs the
  // callback, so this is ordered after the unmount rather than racing it.
  const focusAfterPalette = useCallback(() => {
    window.setTimeout(() => composer.focusInput(), 0)
  }, [composer.focusInput])

  // pickProject answers the ⌘P palette (see palette.tsx): open the chosen row's most recent
  // conversation, or make one. It returns "" when it acted — the palette then closes — or the
  // reason to show IN the palette instead of closing it, because a refusal that dismisses the box
  // reads as success.
  //
  // Two kinds of row, and each has its own rule about creating:
  //   • a PROJECT opens its existing sessions as usual (those fall back to their own snapshot by
  //     design), and refuses to create when its primary directory is gone: the backend's NewSession
  //     falls back to the last used workspace and binds nothing when a project does not drive, so
  //     Enter on 「新建会话」 would quietly produce a 无项目 session — i.e. the row below it.
  //   • the 无项目 BUCKET can refuse nothing: its newest session is opened, and when it has none the
  //     session made is the project-less one (newChat('')), the same one the sidebar's ＋ and ⌘⇧N
  //     make. Nothing about it can be unusable, since it needs no workspace of anyone's.
  //
  // The way IN also decides which group is open — but it does not do that here: opening the group
  // the reader lands in belongs to the two functions that land them (clickSession for an existing
  // conversation, newChat for a new one), and this entry point is one of the several that reach
  // them. A second copy here is how ⌘P's group comes to disagree with the row's own click.
  //
  // A refusal expands nothing, because nothing was switched.
  const pickProject = useCallback((c: ProjectChoice, forceNew = false) => {
    if (c.kind === 'loose') {
      if (!forceNew) {
        const latest = newestOf(looseMembers(allSessions, projects))
        if (latest) {
          void clickSession(latest.id)
          focusAfterPalette()
          return ''
        }
      }
      void newChat()
      focusAfterPalette()
      return ''
    }
    const p = c.project
    if (!forceNew) {
      const latest = latestSessionOf(allSessions, p.id)
      if (latest) {
        void clickSession(latest.id)
        focusAfterPalette()
        return ''
      }
    }
    if (!p.rootsUsable) {
      return `「${p.name}」的主目录已不可用，不能在这里新建会话；请先在项目组上右键「编辑目录」修好它`
    }
    void newChat(p.id)
    focusAfterPalette()
    return ''
  }, [allSessions, projects, clickSession, newChat, focusAfterPalette])

  // pickSession answers the ⌘K palette (see palette.tsx): switch to the chosen conversation.
  // Nothing can refuse it — ⌘P's reason string exists for the projects that cannot be opened into
  // anything — so the palette closes on the pick, and the caret goes to the composer for the same
  // reason it does there.
  //
  // Which group that opens is clickSession's business (⌘K means 「带我去那次对话」, and the switch is
  // the switch) — this palette picks the conversation and nothing else.
  const pickSession = useCallback((s: SessionItem) => {
    void clickSession(s.id)
    focusAfterPalette()
  }, [clickSession, focusAfterPalette])

  // The app body is INERT while the settings page is up: the page is fixed, opaque and covers the
  // window (settings.css), so what is behind it needs to leave the tab order and the accessibility
  // tree — and nothing else. NOT `visibility: hidden`: WebKit does not paint a hidden subtree and
  // does not reliably resume painting the runs inside it that carry a `text-overflow: ellipsis`, so
  // the sidebar's session titles came back BLANK after every visit to the settings page until
  // something repainted the row (issue #27). `inert` leaves the paint alone, which is also what
  // keeps the transcript's scroll offset and the composer's draft alive across the round trip.
  const appBodyRef = useRef<HTMLDivElement>(null)
  // The three views that COVER this window rather than appear inside it. One fact, read in two
  // places (the inert effect below and the is-covered class on the shell), so the shell cannot be
  // left painting a second veil under a page that is already drawing one.
  const pageCovering = view === 'settings' || view === 'cron' || view === 'remote'
  useLayoutEffect(() => {
    appBodyRef.current?.toggleAttribute('inert', pageCovering)
  }, [pageCovering])

  // The chat surfaces are INERT while the file view is up, for exactly the same reason and by exactly
  // the same mechanism as the settings page: that view covers them, so they must leave the tab order and
  // the accessibility tree — while staying MOUNTED and PAINTED, which is what keeps the scroll offset,
  // the composer's draft and a streaming reply alive. `visibility: hidden` was the bug here once
  // (issue #27: WebKit never repaints the ellipsis runs it skipped); `display: none` would throw the
  // scroll position away.
  //
  // ⚠ The element this lands on is the COVERED half, never the column that also holds the file view:
  // an `inert` subtree is skipped by hit testing, so a scroller inside it cannot be scrolled by the
  // reader — a file view nested under this attribute is a document you can look at but not move.
  const chatCoveredRef = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    chatCoveredRef.current?.toggleAttribute('inert', view === 'file')
  }, [view])

  // jumpToAttention switches to the next session that needs the user's attention: waiting on a
  // permission/question first, falling back to unseen finished conversations. Cycles cleanly when
  // several sessions are waiting at once.
  const jumpToAttention = useCallback(() => {
    const waiting = allSessions.filter((s) => !!waitingOf(s.id))
    const pool = waiting.length > 0 ? waiting : allSessions.filter((s) => !!unseen[s.id])
    const others = pool.filter((s) => s.id !== currentId)
    if (others.length === 0) {
      flashAction(pool.length > 0 ? '当前会话正在等待处理' : '没有等待处理或未读的会话')
      return
    }
    const curIdx = pool.findIndex((s) => s.id === currentId)
    const target = curIdx >= 0 ? pool[(curIdx + 1) % pool.length] : others[0]
    setRevealRow(target.id)
    void clickSession(target.id, target)
  }, [allSessions, waitingOf, unseen, currentId, clickSession, flashAction])

  // Keyboard shortcuts: Cmd+/ focuses the composer, Cmd+B toggles the sidebar,
  // Cmd+N starts a new session like the one on screen, Cmd+Shift+N one that belongs to no
  // project, Cmd+P searches projects, Cmd+K searches conversations. (No native menu binds
  // them, so the webview sees the key events.)
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      // The settings page has no conversation shortcuts. Gating here rather than leaving it to
      // focus is deliberate: the chat view is still MOUNTED (inert), so its windows-level
      // listeners are alive, and ⌘N on the settings page must not quietly start a session
      // behind it. Escape is gated with the rest — the page's own dismissals are its own.
      if (view === 'settings' || view === 'cron' || view === 'remote') return
      if (e.key === 'Escape') {
        // Claim the gesture only when something here was actually dismissed: the side panel
        // listens for Escape too (its × promises 「关闭（Esc）」), and it treats `defaultPrevented`
        // as "somebody else used this key". An unconditional preventDefault would swallow every
        // Escape before the panel's handler could see it as unclaimed.
        if (shortcutsOpen || confirmDel || menu || rewindMenu || rewindCard || reminderModal || chain
          || projectMenu || projectForm || confirmDelProject || editingProject || searchPalette !== null
          || !!modelPalette) e.preventDefault()
        setShortcutsOpen(false); setConfirmDel(null); setMenu(null); setRewindMenu(null)
        setRewindCard(null); setReminderModal(null); setChain(null)
        // The project surfaces dismiss with the same gesture. The rename editor is last: it is
        // the one the user is typing in, so a stray Escape there closes the editor, not the
        // window's other layers.
        setProjectMenu(null); setConfirmDelProject(null); setEditingProject(null)
        setSearchPalette(null); setModelPalette(null)
        if (projectForm) setProjectForm(null)
        return
      }
      if (!isMod(e)) return
      // A palette OWNS the box while it is up — on a platform whose shortcut modifier IS Ctrl
      // (everywhere but macOS) its list navigation is Ctrl+N / Ctrl+P (listNav), which is the very
      // key ⌘N / ⌘P ride: without this, Ctrl+N inside the box would move the highlight AND start a
      // session behind it, and Ctrl+P would close the palette it was navigating. macOS needs no
      // such rule — its navigation is Ctrl while its shortcuts are ⌘ — which is why the collision
      // only ever showed up on Linux. ⌘K stays out of it: no list key is named k, so its toggle
      // still closes the box (see the two branches below).
      const paletteUp = (searchPalette !== null || !!modelPalette) && !IS_MAC
      if (e.key === '/' && !e.shiftKey) { e.preventDefault(); composer.focusInput() }
      else if (e.key === ',') { e.preventDefault(); setView('settings') }
      // The reading size (or terminal font size when focus is inside the terminal panel). ⌘= / ⌘⇧=
      // and ⌘- / ⌘⇧- are the same press on a US layout (the shifted forms type + and _), and ⌘0
      // returns to the stylesheet's own size. The keys reach the page only because the app menu no
      // longer carries Wails' View → Zoom items, which magnified the WHOLE window (see desktop/menu.go).
      else if (e.key === '=' || e.key === '+') { e.preventDefault(); bumpFocusedFontSize(1, e.target) }
      else if (e.key === '-' || e.key === '_') { e.preventDefault(); bumpFocusedFontSize(-1, e.target) }
      else if (e.key === '0') { e.preventDefault(); resetFocusedFontSize(e.target) }
      else if (e.key.toLowerCase() === 'b' && !e.shiftKey) { e.preventDefault(); setSidebarCollapsed((v) => !v) }
      // ⌘⇧B toggles the right-side managed browser panel (pairs with ⌘B for sidebar, ⌘E for file tree, ⌘J for terminal).
      else if (e.shiftKey && e.key.toLowerCase() === 'b') {
        e.preventDefault()
        setBrowserVisible(!browserOpen)
      }
      // ⌘E is the file tree: the right column's navigator, and the way into the file view. It works in
      // the file view too (that is how a reader gets back to the tree without leaving what they are
      // reading) and on the settings page it does not, which is the `view === 'settings'` guard above.
      else if (e.key.toLowerCase() === 'e' && !e.shiftKey) {
        e.preventDefault()
        setFileTreeVisible(!fileTreeOpen)
      }
      // ⌘J toggles the right-side terminal panel (live background command output).
      else if (e.key.toLowerCase() === 'j' && !e.shiftKey) {
        e.preventDefault()
        setTerminalVisible(!terminalOpen, !terminalOpen && waitingTerminal ? waitingTerminal.name : undefined)
      }
      // ⌘[ / ⌘] widens / narrows whichever right-hand column is on screen. The focused
      // handle's ← / → do the same step, but only once Tab has reached the handle; this is
      // the step from anywhere. Shift is required off so the terminal's ⌘⇧[ / ] tab switcher
      // (terminal.tsx) keeps its pair.
      else if (!e.shiftKey && (e.key === '[' || e.code === 'BracketLeft')) {
        e.preventDefault()
        stepVisibleRightPanel(1)
      }
      else if (!e.shiftKey && (e.key === ']' || e.code === 'BracketRight')) {
        e.preventDefault()
        stepVisibleRightPanel(-1)
      }
      // One search box: the three keys land on different tabs of it, and each is a toggle — the
      // same key closes it again, a different one switches the tab.
      else if (e.key.toLowerCase() === 'p' && !e.shiftKey && !paletteUp) {
        e.preventDefault(); setModelPalette(null); setSearchPalette((v) => (v === 'projects' ? null : 'projects'))
      }
      else if (e.key.toLowerCase() === 'k' && !e.shiftKey) {
        e.preventDefault(); setModelPalette(null); setSearchPalette((v) => (v === 'all' ? null : 'all'))
      }
      // ⌘O is 「打开文件」: the keyboard's way into the file view (the tree is the pointer's). It
      // opens the same box on its 文件 tab.
      else if (e.key.toLowerCase() === 'o' && !e.shiftKey) {
        e.preventDefault(); setModelPalette(null); setSearchPalette((v) => (v === 'files' ? null : 'files'))
      }
      else if (e.key.toLowerCase() === 'n' && !e.shiftKey && !paletteUp) {
        e.preventDefault()
        newChatLikeCurrent()
      }
      // ⌘⇧N is the other half of ⌘N: 「随便开一个新的」, with NO project — the session behind it may
      // supply a workspace that is not what this conversation is about, and until now the only way
      // to get a project-less session was the sidebar's own ＋ (which is at the foot of the list,
      // and that is not a keyboard gesture). Shift is what makes it a different command rather than
      // a spelling of ⌘N; the two are the same key on purpose, so the pair reads as one idea.
      else if (e.shiftKey && e.key.toLowerCase() === 'n' && !paletteUp) {
        e.preventDefault()
        void newChat()
      }
      // ⌘⇧⌫ deletes the session on screen — through its confirmation, always (see askDeleteCurrent).
      // Delete is accepted beside Backspace for the keyboards that have a forward-delete key: it is
      // the same gesture on those, and nothing else in the app binds it.
      else if (e.shiftKey && (e.key === 'Backspace' || e.key === 'Delete')) {
        e.preventDefault()
        askDeleteCurrent()
      }
      // The chain. Shift is what keeps it off ⌘H (macOS hides the window on that one) — and
      // off anything the app already binds.
      else if (e.shiftKey && e.key.toLowerCase() === 'h') {
        e.preventDefault()
        void openChain(currentId, allSessions.find((x) => x.id === currentId)?.title || '会话')
      }
      else if (e.shiftKey && e.key.toLowerCase() === 'j') {
        e.preventDefault()
        jumpToAttention()
      }
      // Voice input: the same toggle the microphone button calls, so the two entry points cannot
      // disagree about what a press means. `repeat` is checked on this one and nowhere else because
      // this key STARTS AND STOPS a recording: holding it down would flip the microphone on and off
      // for as long as the key is held (⌘B repeating just toggles a sidebar).
      else if (e.shiftKey && !e.repeat && e.key.toLowerCase() === 'm') {
        if (!composer.voiceAvailable) return
        e.preventDefault()
        composer.toggleVoice()
      }
      else if (e.key === '?' || (e.shiftKey && e.code === 'Slash')) { e.preventDefault(); setShortcutsOpen((v) => !v) }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [newChat, newChatLikeCurrent, askDeleteCurrent, jumpToAttention, shortcutsOpen, confirmDel, menu, rewindMenu, rewindCard, reminderModal, chain, openChain, currentId, allSessions,
    projectMenu, projectForm, confirmDelProject, editingProject, searchPalette, modelPalette, view,
    // ⌘E, ⌘J, and ⌘⇧B carry their right-column states (all are toggles), so both halves are dependencies.
    fileTreeOpen, setFileTreeVisible, terminalOpen, setTerminalVisible, waitingTerminal, browserOpen, setBrowserVisible,
    // ⌘[ / ⌘] picks the right column on screen and steps its width; the callback already closes
    // over every panel's width and commit, so those ride with it.
    stepVisibleRightPanel,
    // Listed because it is captured by value: availability arrives once, after mount, and a closure
    // from the first render would hold `false` forever (⌘⇧M would be a dead key). `composer` itself
    // is deliberately absent — every method this handler calls is a stable useCallback.
    composer.voiceAvailable])

  // A context menu is dismissed the way every other popover here is: a press outside it
  // (this effect), or Escape (above). `onMouseLeave` alone is NOT a dismissal — it only
  // fires once the pointer has been INSIDE the menu, and the menu is drawn at the click
  // point and animates in, so a right-click can leave it on screen with no gesture that
  // closes it (measured from use: 「右键点空白处关不掉，一直显示着」).
  //
  // `mousedown` rather than `click`: the menu must be gone before the press lands on
  // whatever is underneath it, and a press that lands INSIDE the menu is left alone —
  // the entry's own click closes it after doing its work.
  useEffect(() => {
    if (!menu && !rewindMenu && !projectMenu) return
    const onDown = (e: MouseEvent) => {
      const t = e.target as HTMLElement | null
      if (!t || t.closest('.ctx-menu')) return
      setMenu(null); setRewindMenu(null); setProjectMenu(null)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [menu, rewindMenu, projectMenu])

  // The reading size's two stores are settled once, at mount: the boot script has already painted
  // the step this webview remembers, and the file takes over when it has none (see fontsize.ts).
  useEffect(() => {
    reconcileFontScale()
  }, [])

  useEffect(() => {
    const loadProv = async () => {
      await refreshProviders()
      try {
        const info = await (AgentService as any).GetProviderInfo?.()
        if (info) { setProviderName(info.provider) }
      } catch { /* ignore */ }
    }
    loadProv()
  }, [refreshProviders])

  // A save can change more than the page that made it: the provider list is the one config value the
  // conversation holds a copy of. A save that WROTE tells the picker to re-read, together with the
  // active provider's own facts (a rename or a deleted provider moves the select's value too) — and
  // only a save that wrote, because a refused one changed nothing anywhere (SaveSettingsResultVO).
  const onSettingsSaved = useCallback(() => {
    void refreshProviders()
    void refreshProvider()
  }, [refreshProviders, refreshProvider])

  // The generated title arrives as an event; the sidebar renders a list fetched at
  // load/switch, so the row has to be patched in place or it keeps saying 未命名会话.
  const setSessionTitle = useCallback((sid: string, title: string) => {
    setSessions((prev) => prev.map((s) => (s.id === sid ? { ...s, title } : s)))
  }, [])

  // Everything the running turn reports about itself, applied to the transcript
  // (agent:event / agent:tool / agent:turn / agent:error — see agentEvents.ts). The steer
  // reply and the question cleanup come from the composer: both are about the queue/form
  // that lives there.
  // A phone (or another window) changed the model or the approval switch: this window shows the
  // same pair immediately, because both live in the session record and the event is just that
  // record becoming visible here. Only the session on screen has a control for them.
  const applySessionPrefs = useCallback((sid: string, provider: string, skip: boolean) => {
    if (sid !== currentId) return
    setProviderName(provider)
    setSkipApproval(skip)
    // The provider decides which thinking levels exist, so re-derive them the way a local
    // switch does; the values above are already right for the moment the event lands.
    void refreshProvider()
  }, [currentId, refreshProvider])

  useAgentStream({
    currentId,
    updateSession, applyToSession, enqueueDelta, flushDeltas, refreshRunning,
    injectSteerVisual, onSessionPrefs: applySessionPrefs,
    refreshProvider, answerSteer: composer.answerSteer, clearAsk: composer.clearAsk,
    onSessionTitle: setSessionTitle,
  })

  // moveSession follows a conversation that auto-compaction moved into a new
  // session. It is deliberately NOT a cache rename: the compacted session is a
  // different conversation — it begins at the summary, not at the messages that
  // were summarised — so the old transcript is dropped and the new session is
  // loaded from disk like any other. Carrying the transcript over left the
  // pre-compaction messages visible under the new session, which is exactly what
  // a user scrolling up must not see.
  //
  // What DOES move is what belongs to the conversation rather than to the view:
  // the queue of messages typed while the turn ran, and a pending question. The
  // metrics (context estimate, cost/credit including the cache-hit ring) are
  // re-read for the new session — they are per-session on the backend, and the
  // child has its own ledger from here on.
  const moveSession = useCallback((from: string, to: string) => {
    if (!from || !to || from === to) return
    // The queue of messages typed while the turn ran and its pending question are the
    // conversation's, so they follow it; the transcript's half of the same move (drop the
    // parent's window, carry the running flag over) is the store's own rule — see rekeySession
    // in useTranscript.ts.
    composer.rekeySessions(from, to)
    rekeySession(from, to)
    setSelectedTerminals((prev) => (prev[from] && !prev[to] ? { ...prev, [to]: prev[from] } : prev))
    setCurrentId(to)
    // The compacted child is a new row in the sidebar (the parent stays as the
    // pre-compaction history, exactly as in the TUI). `active` is frontend state,
    // so it is re-derived rather than fetched.
    setSessions((prev) => prev.map((s) => ({ ...s, active: s.id === to })))
    void AgentService.ListSessions()
      .then((list) => { if (list) setSessions(list.map((s) => ({ ...s, active: s.id === to }))) })
      .catch(() => {})
    resetTps()
    void (async () => {
      setLoading(true)
      const page: any = await (AgentService as any).LoadSession?.(to, PAGE_SIZE).catch(() => null)
      setSessionPage(to, {
        messages: page?.messages ? buildTurns(page.messages) : [],
        hasMore: !!page?.hasMore,
        earliestTs: page?.messages?.[0]?.timestamp || '',
      })
      setLoading(false)
      scrollToBottom(true)
    })()
    refreshRunning()
    refreshUsage(to)
    refreshProvider()
    refreshMCP()
    refreshWorkspace(to)
  }, [rekeySession, setSessionPage, refreshRunning, refreshProvider, refreshUsage, refreshMCP, refreshWorkspace, scrollToBottom])

  // Auto-compaction: when the token estimate crosses the configured threshold
  // the agent compacts in-flight and moves the conversation into a new (child)
  // session. The notices carry Go's wording — the TUI and ACP show the same
  // event — and the switch arrives once the stream has settled, because a
  // mid-turn re-key would move the transcript out from under the running
  // message.
  useEffect(() => {
    const offStart = Events.On('agent:compact_start', (event) => {
      const d = event.data as { sessionId: string }
      applyToSession(d.sessionId, 'assistant', (m) => pushPart(m, { type: 'notice', label: '正在压缩对话历史…', done: false }))
    })
    const offDone = Events.On('agent:compact_done', (event) => {
      const d = event.data as { sessionId: string; error?: string; reason?: string; oldCount?: number; summary?: string }
      // A user stop and the compact timeout are not failures worth alarming
      // about: the first is what the stop button is for, the second is retried
      // by the agent loop on its next iteration.
      const label = d.reason === 'cancelled' ? '对话压缩已终止'
        : d.reason === 'timeout' ? '对话压缩超时，稍后重试'
        : d.error ? `对话压缩失败：${d.error}`
        : `对话已压缩（旧消息数 ${d.oldCount ?? 0} 条）`
      applyToSession(d.sessionId, 'assistant', (m) => finishNotice(m, label, d.summary))
    })
    const offSwitch = Events.On('agent:session_switched', (event) => {
      const d = event.data as { previousId: string; sessionId: string }
      moveSession(d.previousId, d.sessionId)
    })
    return () => { offStart?.(); offDone?.(); offSwitch?.() }
  }, [applyToSession, moveSession])

  // A completed rewind moves the conversation backwards in place. The transcript is
  // reloaded from disk rather than patched: the tail is gone, and only the session's own
  // records know what the remaining history looks like. The prompt that started the
  // rewound turn goes back into the composer, so the reader can edit and re-send it —
  // which is the point of going back to it.
  useEffect(() => {
    const off = Events.On('agent:rewound', async (event) => {
      const d = event.data as { sessionId: string; preview: RewindPreviewVO }
      const page: any = await (AgentService as any).LoadSession?.(d.sessionId, PAGE_SIZE)
      if (page?.messages) {
        setSessionPage(d.sessionId, {
          messages: buildTurns(page.messages), hasMore: !!page.hasMore,
          earliestTs: page.messages[0]?.timestamp || '',
        })
      }
      const p = d.preview || ({} as RewindPreviewVO)
      let changed = 0, deleted = 0, added = 0
      for (const r of p.roots || []) {
        changed += r.changed?.length || 0
        deleted += r.deleted?.length || 0
        added += r.added?.length || 0
      }
      // The outcomes of the workspace half, said out loud in the same words the card
      // used — a rewind whose files did not move must never read as one whose files did.
      // ConversationOnly comes FIRST because it outranks them: it is not a file state at
      // all but the mode the reader chose, and in it the counts below would describe work
      // that deliberately did not happen. The root note rides along: the tree that was
      // restored is not always the one on screen, and the notice is the last thing the
      // reader sees.
      const summary = (p.conversationOnly
        ? '只回退对话，工作区文件保持不动'
        : p.noFiles
          ? `未还原任何文件：${p.noFiles}`
          : p.filesUnchanged
            ? '这一轮之后没有文件改动，无需还原'
            : added + changed + deleted === 0 ? '文件无变化'
              : `还原 ${changed} · 删回 ${deleted} · 删除 ${added}`)
        + (p.rootMismatch ? `（${p.rootMismatch}）` : '')
      // Appended as its own message rather than through applyToSession: after a rewind the
      // transcript can be EMPTY (every turn was undone), and applyToSession only attaches to
      // the newest RUNNING assistant — so the one moment the notice matters most is the one
      // moment it would be dropped.
      updateSession(d.sessionId, (list) => [...list, {
        id: `notice-${Date.now()}`, role: 'assistant',
        parts: [{ type: 'notice', label: `已回退到第 ${p.turn} 轮之前`, summary, done: true }],
      }])
      if (p.userText) composer.setInput(p.userText)
    })
    return () => { off?.() }
  }, [updateSession, setSessionPage, composer])

  // A completed /trim rewrote old tool outputs in place: the session is the same one,
  // with the same turns, but some result cards no longer hold what they showed. The
  // transcript is reloaded from disk for exactly the reason a rewind reloads it — the
  // records are the only thing that knows what the conversation looks like now — and
  // the notice says what was removed and that the original is still on disk.
  useEffect(() => {
    const off = Events.On('agent:trimmed', async (event) => {
      const d = event.data as { sessionId: string; trimmed?: number; charsSaved?: number; bytesSaved?: number }
      const page: any = await (AgentService as any).LoadSession?.(d.sessionId, PAGE_SIZE)
      if (page?.messages) {
        setSessionPage(d.sessionId, {
          messages: buildTurns(page.messages), hasMore: !!page.hasMore,
          earliestTs: page.messages[0]?.timestamp || '',
        })
      }
      // Its own message rather than applyToSession: a trim does not run inside an
      // assistant reply, so there may be no running message to attach it to.
      updateSession(d.sessionId, (list) => [...list, {
        id: `notice-trim-${Date.now()}`, role: 'assistant',
        parts: [{
          type: 'notice',
          label: `已裁剪 ${d.trimmed ?? 0} 条旧工具输出`,
          summary: `释放约 ${trimFreed(d.charsSaved ?? 0, d.bytesSaved ?? 0)}，原文仍在会话目录里；下一次请求会重读一遍剩余历史，之后就小了`,
          done: true,
        }],
      }])
    })
    return () => { off?.() }
  }, [updateSession, setSessionPage])

  // toggleGroup opens/closes a sidebar group — a project's, or the 无项目 bucket's, which is why it
  // takes a group KEY and not a project id. The header owns the click; the caret button keeps its
  // own handler (stopping propagation) so a pointer already aimed at the caret still toggles exactly
  // once, while a click meant for ＋ or the rename box never toggles at all.
  const toggleGroup = useCallback((key: string) => {
    setExpandedProjects((p) => ({ ...p, [key]: !p[key] }))
  }, [])

  // activeInGroup returns the session the CURRENT conversation is, when it hangs in this group —
  // a pre-compaction link counts, since a folded chain hides it exactly like the group does. It
  // is what the collapsed header's marker names; nothing else reads it.
  const activeInGroup = (g: { rows: SessionRow<SessionItem>[] }): SessionItem | null => {
    for (const row of g.rows) {
      if (row.session.active) return row.session
      const inChain = row.compactedFrom.find((s) => s.active)
      if (inChain) return inChain
    }
    return null
  }

  // stopChat aborts the running turn in the current session (backend cancels
  // the turn ctx — same mechanism as tui Ctrl+C / acp prompt cancel).
  const stopChat = useCallback(() => {
    AgentService.Stop().catch(() => {})
  }, [])

  // cronMark draws a row's clock badge. One function so the visible text and its tooltip come from
  // the same formatting call (see cronMarkLabel), and so the row body stays a list of marks.
  const cronMark = (s: SessionItem) => {
    const { text, label } = cronMarkLabel(s.cronCount || 0, s.cronNextRun)
    return (
      <span className="session-cron" title={label} aria-label={label}>
        <Icon as={Clock} size={ICON_XS} />
        {text}
      </span>
    )
  }

  // sessionRow renders one session's line in the sidebar. It is a function rather than an inline
  // map body because the chain folding needs it twice: once for the conversation's newest link and
  // once per session it was compacted from (see sessionRows). `data-sid` is the row's own handle,
  // the only way to find one row among rows that carry the same classes (see the revealRow effect).
  //
  // `overview` is the 「进行中」 group's copy of the row: the same line, with the project it belongs
  // to on a second line under the title — the one fact a title cannot carry, and the reason that
  // group exists (its rows come from every project). A second line rather than a tag beside the
  // title: the first line already carries the title, the marks and the time, and at 280px a
  // project name squeezed in beside them left the title two characters long.
  //
  // That copy does NOT host the title editor: a conversation listed twice would otherwise grow two
  // rename boxes for one title, so here a double-click does nothing and the row's context menu comes
  // up without 重命名. The row in its own project group is where a title is renamed; everything
  // else on the row is the same in both copies.
  const sessionRow = (s: SessionItem, compacted: boolean, overview?: { where: string }) => {
    const title = editingId === s.id && !overview ? (
      <input className="session-rename" autoFocus value={editTitle}
        onChange={(e) => setEditTitle(e.target.value)}
        onClick={(e) => e.stopPropagation()}
        /* Losing focus ends the rename: clicking anywhere else is the same decision as Enter
           ("done"), while Escape already means "never mind". A box that waits for a key kept
           the row in edit mode after the reader had moved on, so the NEXT click landed in a
           text box instead of on whatever it aimed at. An empty box is just an exit. */
        onBlur={() => commitRename(s.id)}
        onKeyDown={(e) => {
          // Enter/Escape during IME composition belong to the
          // candidate window, not to rename/commit.
          if (imeActive(e)) return
          if (e.key === 'Enter') { e.stopPropagation(); commitRename(s.id) }
          else if (e.key === 'Escape') { e.stopPropagation(); setEditingId(''); setEditTitle('') }
        }} />
    ) : (
      <div className="session-title" onDoubleClick={overview ? undefined : () => { setEditingId(s.id); setEditTitle(s.title || ''); setMenu(null) }}>{s.title || '未命名会话'}</div>
    )
    return (
    /* Row (not a <button>): it hosts a rename <input> and a context
       menu, so it takes role/tabIndex + Enter/Space instead. */
    <div key={s.id} className={`session ${s.active ? 'active' : ''}${runningSet.has(s.id) || unseen[s.id] ? ' is-unseen' : ''}${compacted ? ' is-compacted' : ''}`}
      data-sid={s.id}
      onClick={() => clickSession(s.id, s)}
      role="button" tabIndex={0} onKeyDown={actOnKey(() => clickSession(s.id, s))}
      onContextMenu={(e) => { e.preventDefault(); setMenu({ sid: s.id, x: e.clientX, y: e.clientY, noRename: !!overview }) }}>
      {overview ? (
        <div className="session-main">
          {title}
          {/* Which project this conversation belongs to. The full name is the tooltip, since a long
              one gives way here exactly as the title gives way to the time. */}
          <div className="session-where" title={overview.where}>{overview.where}</div>
        </div>
      ) : title}
      <div className="session-marks">
        {/* A conversation parked on the reader says so on its row — FIRST of the marks, because it
            is the one mark here that asks for something. It is not the spinner's twin: a parked turn
            IS running (the spinner spins beside it), but "running" and "waiting for YOU" are
            different facts, and only the second is actionable. */}
        {waitingOf(s.id)
          ? <span className="wait-dot" role="img" aria-label={waitingOf(s.id)} title={waitingOf(s.id)} />
          : null}
        {runningSet.has(s.id) ? <span className="spin-dot" title="运行中" /> : null}
        {/* A conversation a scheduled task writes into: the clock says when it next wakes up by
            itself, plus the number of jobs when there is more than one. Both are derived by the
            backend from crons.json, so deleting or re-binding a task clears them with no
            migration, and both move while a turn's Cron tool changes the table. */}
        {(s.cronCount || 0) > 0 ? cronMark(s) : null}
        {/* A pinned row says so on its own line: the list is sorted pinned-first, and a row that
            jumped to the top with no mark would read as an arbitrary order. The title states the
            RULE, so the reader learns where the pin applies (this group) without having to try it. */}
        {s.pinned ? <span className="session-pin" title="已置顶：排在本组最前（项目内的会话排在项目内）"><PinIcon /></span> : null}
        {/* A compacted-away session says what it is: same title, older time, and it is history. */}
        {compacted ? <span className="session-tag" title="这一段对话在压缩时被摘要取代，可以回看">压缩前</span> : null}
        {/* A session a subsystem owns says so too, and for a stronger reason than 压缩前: its
            title came from a REMOTE prompt, so an unmarked row reads as a conversation the
            reader had. Opening it is allowed (the transcript is worth reading) — the mark is
            what stops it being mistaken for one more row of their own. The chip is short (只读 ·
            某台机器) and the full sentence is its title: see managedChip in lib.ts. */}
        {s.kind ? (
          <span className="session-tag is-managed" title={managedLabel(s.kind, s.sourceNodeId, s.sourceNode)}>{managedChip(s.kind, s.sourceNodeId, s.sourceNode)}</span>
        ) : null}
        {/* A conversation working in its own checkout: the branch is the one thing that says 「your
            changes are not in the main directory」, and it is read from the record rather than
            probed — one git process per row is not a price a list of conversations should pay. */}
        {s.worktreeBranch ? (
          <span className="session-wt" title={`独立的 worktree：${s.worktreePath || ''}（分支 ${s.worktreeBranch}）`}>
            <BranchIcon />{s.worktreeBranch}
          </span>
        ) : null}
        {/* Moved away from what its project would hand a new session. A dot, not a word: the panel
            is where the difference is explained, and the row only has to make it visible. */}
        {s.workspaceChanged ? (
          <span className="session-dot" role="img" aria-label="工作区已改动，不再跟随项目"
            title="工作区已改动，不再跟随项目" />
        ) : null}
      </div>
      {/* The time closes the row, hard against its right edge, so the times form one column down the
          list whatever marks stand in front of them: the title gives way instead. fmtRowWhen is the
          short form (15:12 today, 12/04 otherwise) and the full time is the tooltip — a list row is
          a 「when did I last touch this」 hint, and the hour is a detail the row cannot afford. */}
      <span className="session-when" title={fmtTime(s.updatedAt)}>{fmtRowWhen(s.updatedAt)}</span>
    </div>
    )
  }

  // groupRows renders one group's conversation rows, each with its folded chain. A function for
  // the same reason sessionRow is one: a project group wraps them in its own container (the
  // indent) and the 无项目 bucket does not, and duplicating this markup twice is how the two
  // copies would drift apart.
  const groupRows = (rows: SessionRow<SessionItem>[]) => rows.map((row) => (
    <Fragment key={row.session.id}>
      {sessionRow(row.session, false)}
      {row.compactedFrom.length > 0 ? (
        <button type="button" className={`session-chain${openChains[row.session.id] ? ' is-open' : ''}`}
          aria-expanded={!!openChains[row.session.id]}
          title={openChains[row.session.id] ? '收起压缩前的会话' : '展开压缩前的会话（同一段对话的上一节）'}
          onClick={() => setOpenChains((p) => ({ ...p, [row.session.id]: !p[row.session.id] }))}>
          <span className="session-chain-caret"><Caret open={!!openChains[row.session.id]} /></span>
          压缩前 {row.compactedFrom.length} 节
        </button>
      ) : null}
      {openChains[row.session.id] ? row.compactedFrom.map((s) => sessionRow(s, true)) : null}
      {/* A chain the fold could not reach the end of: its pre-compaction session is not in the list
          any more (deleted by hand, or swept by session cleanup's max_keep). This is a NOTE and not
          a control — there is nothing to unfold, and a button that cannot act is worse than a
          sentence — and it is the whole reason the child's record carries the parent's title: the
          link alone points at a session the row cannot show, and the row would otherwise look like
          a conversation that had never been compacted. */}
      {row.compactedMissing === null ? null : (
        <div className="session-chain-gone"
          title="压缩前的对话已被清理，无法回看">
          {row.compactedFrom.length > 0 ? '更早的压缩前会话已不在列表' : '压缩前的会话已不在列表'}
          {row.compactedMissing ? `：${row.compactedMissing}` : ''}
        </div>
      )}
    </Fragment>
  ))

  // foldedMarks is what a FOLDED group says about the rows it hides: the spinner for the members
  // still working, an amber count for the ones parked on the reader, an accent count for the ones
  // that finished while the reader was elsewhere. Expanded, the rows say all three themselves — so
  // a group renders these only while folded.
  //
  // A plain function (like sessionRow / groupRows above), not a component: it is called in place,
  // so React reconciles the chips by position and a chip that has the keyboard focus keeps it
  // across the re-renders a turn makes on every streamed frame.
  //
  // One function for every group, because there are three kinds of group now (a project, the 无项目
  // bucket, 「进行中」) and a second copy of these chips is how a folded header comes to disagree
  // with its own rows about who is waiting. Each chip jumps straight to one of the conversations it
  // counts, skipping the one on screen when there is another to go to — a jump that does not move
  // is a dead button.
  // jumpToSession switches to the first conversation in `list` that is not the one on screen —
  // a jump that does not move is a dead button. Shared by the folded group headers and the
  // collapsed sidebar rail, which count the same set of conversations.
  const jumpToSession = (list: SessionItem[]) => {
    const target = list.find((s) => s.id !== currentId) || list[0]
    if (target) void clickSession(target.id, target)
  }

  const foldedMarks = (running: SessionItem[], waiting: SessionItem[], unseen: SessionItem[]) => {
    return (
      <>
        {running.length > 0 ? (
          <button type="button" className="proj-run"
            title={`在运行：${running.map((s) => s.title || '未命名会话').join('；')}（点击直接切过去）`}
            aria-label={`打开运行中的会话（${running.length} 个）`}
            onClick={(e) => { e.stopPropagation(); jumpToSession(running) }}>
            <span className="spin-dot" />
            {running.length > 1 ? running.length : null}
          </button>
        ) : null}
        {waiting.length > 0 ? (
          <button type="button" className="proj-wait"
            title={`在等你：${waiting.map((s) => `${s.title || '未命名会话'}（${waitingOf(s.id)}）`).join('；')}（点击直接切过去）`}
            aria-label={`打开等你确认的会话（${waiting.length} 个）`}
            onClick={(e) => { e.stopPropagation(); jumpToSession(waiting) }}>
            {waiting.length}
          </button>
        ) : null}
        {unseen.length > 0 ? (
          <button type="button" className="proj-unseen"
            title={`还没看：${unseen.map((s) => s.title || '未命名会话').join('；')}（点击直接切过去）`}
            aria-label={`打开未读会话（${unseen.length} 个）`}
            onClick={(e) => { e.stopPropagation(); jumpToSession(unseen) }}>
            {unseen.length}
          </button>
        ) : null}
      </>
    )
  }

  // The provider picker lists names only; the selected provider's model is
  // exposed as its tooltip instead.
  const currentProvider = providers.find((p) => (p.name ?? p.Name) === providerName)
  const currentProviderModel = currentProvider?.model ?? currentProvider?.Model ?? ''

  // What the titlebar names: the session on screen, in the sidebar's own words. Two cases are
  // deliberately NOT the same. A session that is not in the list yet (a launch, or the moment
  // between clicking a row and the list coming back) leaves the bar EMPTY rather than showing
  // 未命名会话, which would flash a name that is about to be replaced by the real one. A session
  // that IS listed with no title yet shows 未命名会话 — the same words its row carries, because a
  // conversation's name is one fact and two surfaces must not spell it differently.
  const currentSessionItem = allSessions.find((s) => s.id === currentId)
  const sessionTitle = currentSessionItem ? currentSessionItem.title || '未命名会话' : ''

  // A session a SUBSYSTEM drives (today a receiving node's A2A execution — see lib.ts). It can be
  // opened — reading it is the point — but not driven: the composer is replaced by the reason,
  // because every send from here would be refused by the agent's own entry (agent/managed.go),
  // and an input box that silently cannot send is worse than no box. The refusal there is the
  // boundary; this is the courtesy that keeps a reader from walking into it.
  const managedSession = currentSessionItem?.kind ? currentSessionItem : null

  // 选区菜单点「引用」之后，把内容以缩略引用块放入输入框，人留在原地继续读、继续选。
  // 只在普通会话里启用（受管只读会话没有输入框）。若当前在文件视图或全屏预览浮层里，
  // 输入框被盖在下面，顺手弹一条轻提示确认已经放进去。
  useEffect(() => {
    if (managedSession) return
    return onQuoteSelection((q) => {
      composer.insertQuote(q.source, q.text)
      if (viewRef.current !== 'chat' || document.querySelector('.viewer-overlay')) {
        flashAction('已引用到输入框')
      }
    })
  }, [managedSession, composer.insertQuote, flashAction])

  // The sidebar's grouping (see the memo above): the list renders the project groups, then the
  // plain 新建会话 button, then the 无项目 bucket — so it has to know whether that bucket exists.

  // The row the context menu is open on, resolved once: both the 置顶 item's label (置顶 /
  // 取消置顶) and its target read from it. Undefined when the row is gone (deleted while the
  // menu stood open) — then the toggle is offered for a session that no longer exists, and the
  // backend answers for it, which is the same path every other stale target takes.
  const menuSession = menu ? allSessions.find((s) => s.id === menu.sid) : undefined

  // Busy sessions across every project, INCLUDING the one currently on screen if it is waiting or
  // running — so 「进行中」 always shows every active conversation in one place.
  const busy = useMemo(() => {
    const projNames = new Map(projects.map((p) => [p.id, p.name]))
    const waiting: AttentionItem[] = []
    const unseenList: AttentionItem[] = []
    const running: AttentionItem[] = []
    for (const s of allSessions) {
      const groupName = (s.projectId && projNames.get(s.projectId)) || LOOSE_LABEL
      const waitReason = waitingOf(s.id)
      if (waitReason) {
        waiting.push({ session: s, groupName, kind: 'waiting', detail: waitReason })
      } else if (unseen[s.id]) {
        unseenList.push({ session: s, groupName, kind: 'unseen', detail: '已完成' })
      } else if (runningSet.has(s.id)) {
        running.push({ session: s, groupName, kind: 'running', detail: '运行中' })
      }
    }
    return { waiting, unseen: unseenList, running }
  }, [allSessions, projects, waitingOf, unseen, runningSet])

  // Titlebar 「并行会话提醒」 only surfaces OTHER sessions (you are already looking at currentId).
  const attention = useMemo(() => ({
    waiting: busy.waiting.filter((i) => i.session.id !== currentId),
    unseen: busy.unseen.filter((i) => i.session.id !== currentId),
    running: busy.running.filter((i) => i.session.id !== currentId),
  }), [busy, currentId])

  // The 「进行中」 group's rows, in the order they are shown: the ones parked on the reader first
  // (they are the only rows here that ask for something), then the ones still working, then the
  // ones that finished while the reader was elsewhere — each bucket in the list's own order (most
  // recently updated first, which is what the buckets already are). Includes the current session
  // whenever it is waiting or running.
  const busyItems = useMemo(
    () => [...busy.waiting, ...busy.running, ...busy.unseen],
    [busy])
  // The same row window every other group gets: 「跑完没看」 accumulates (a scheduled task's
  // conversations finish in the background) exactly as the 无项目 bucket does.
  const busyShown = shownRows(BUSY_GROUP_KEY, busyItems)
  const busyHidden = busyItems.length - busyShown.length

  return (
    // data-session-id is the ONLY place the displayed session's id is readable now that the
    // titlebar stopped showing it: the smoke drivers use it to tell "switched to another session"
    // from "still on the same one" — a title cannot do that, because 未命名会话 repeats as soon as a
    // second session exists.
    <div className="app" data-session-id={currentId}>
      {/* sidebar-folded exists for ONE reason: folded away, the sidebar is a narrow rail
          (--sidebar-rail-w), which covers only part of the window's own traffic lights' room,
          and the titlebar has to buy the rest back with its left padding (see the .titlebar
          rules in layout.css). Where there are no lights that padding floors at the bar's own,
          so the class changes nothing there — it stays on for the macOS rule. */}
      {/* is-covered: a full page (settings / cron / remote) is over this shell. It still has to stay
          MOUNTED and PAINTED (see the inert effect above), but on the glass window its rails are
          themselves veils over the desktop, and the covering page draws its own rail right on top of
          this one — two veils in the same place is a nearly solid block where the frost should be.
          So while a page is up, this shell stops painting its veil and lets the page's own rail be the
          one you see. */}
      <div className={`app-body${sidebarCollapsed ? ' sidebar-folded' : ''}${pageCovering ? ' is-covered' : ''}`} ref={appBodyRef}>
        <aside ref={sidebarW.ref as React.RefObject<HTMLElement>}
          className={`sidebar${sidebarCollapsed ? ' collapsed' : ''}${sidebarW.resizing ? ' is-resizing' : ''}`}
          style={sidebarW.width === null ? undefined : { width: sidebarW.width, minWidth: sidebarW.width }}>
          {/* The window's top strip: the traffic lights are painted onto it on macOS, and off
              macOS — where the window is frameless — it is the handle that window has no bar for.
              It stays empty either way: no brand, no controls. Whether it is a drag region is the
              platform's answer (macOS has one already, at the window level). */}
          <div className={`window-strip${IS_MAC ? '' : ' drag-region'}`} aria-hidden="true" />
          {/* The collapsed rail: folding the list must not take every common action with it. It is
              always in the DOM and CSS shows it only on .sidebar.collapsed (hiding the list column
              above it), so nothing here changes what the expanded sidebar renders. */}
          <nav className="sidebar-rail" aria-label="侧栏快捷入口">
            <button className="rail-btn rail-expand" onClick={() => setSidebarCollapsed(false)}
              aria-label="展开会话侧栏" title={`展开会话侧栏（${MOD_KEY}B）`}>
              <Icon as={PanelLeft} size={ICON_MD} />
            </button>
            {/* Folded, the list and its 「进行中」 group leave layout — so the rail itself carries
                what that group would have said: the number of conversations running, and the two
                counts that ask something of the reader (waiting on you, finished unseen). Same
                `busy` memo and the same click-to-jump rule as the folded group headers, so the
                counts cannot disagree with what unfolding shows. */}
            {busyItems.length > 0 ? (
              <div className="rail-busy" aria-label="进行中的会话" role="group">
                {busy.running.length > 0 ? (
                  <button type="button" className="rail-busy-btn is-run"
                    title={`在运行：${busy.running.map((i) => i.session.title || '未命名会话').join('；')}（点击直接切过去）`}
                    aria-label={`打开运行中的会话（${busy.running.length} 个）`}
                    onClick={() => jumpToSession(busy.running.map((i) => i.session))}>
                    <span className="spin-dot" aria-hidden="true" />
                    <span>{busy.running.length}</span>
                  </button>
                ) : null}
                {busy.waiting.length > 0 ? (
                  <button type="button" className="rail-busy-btn is-wait"
                    title={`在等你：${busy.waiting.map((i) => `${i.session.title || '未命名会话'}（${waitingOf(i.session.id)}）`).join('；')}（点击直接切过去）`}
                    aria-label={`打开等你确认的会话（${busy.waiting.length} 个）`}
                    onClick={() => jumpToSession(busy.waiting.map((i) => i.session))}>
                    {busy.waiting.length}
                  </button>
                ) : null}
                {busy.unseen.length > 0 ? (
                  <button type="button" className="rail-busy-btn is-unseen"
                    title={`还没看：${busy.unseen.map((i) => i.session.title || '未命名会话').join('；')}（点击直接切过去）`}
                    aria-label={`打开未读会话（${busy.unseen.length} 个）`}
                    onClick={() => jumpToSession(busy.unseen.map((i) => i.session))}>
                    {busy.unseen.length}
                  </button>
                ) : null}
              </div>
            ) : null}
            <button className="rail-btn" onClick={openSessionPalette}
              aria-label="搜索会话" title={`搜索会话（${MOD_KEY}K）`}>
              <Icon as={Search} size={ICON_MD} />
            </button>
            <button className="rail-btn" onClick={() => { void newChat('') }}
              aria-label="新建会话" title={`新建会话（${MOD_KEY}⇧N）`}>
              <Icon as={PenLine} size={ICON_MD} />
            </button>
            <button className={`rail-btn${view === 'cron' ? ' is-on' : ''}`} onClick={() => openCronPage(null, false)}
              aria-label="定时任务" title="定时任务（所有后台任务）">
              <Icon as={Clock} size={ICON_MD} />
            </button>
            <button className={`rail-btn${view === 'remote' ? ' is-on' : ''}`} onClick={() => setView('remote')}
              aria-label="远端机器" title="远端机器（连上一台无头宿主）">
              <Icon as={Server} size={ICON_MD} />
            </button>
            <div className="rail-spacer" />
            <ThemeToggle theme={theme} onToggle={toggleTheme} />
            <button className={`rail-btn${view === 'settings' ? ' is-on' : ''}`} onClick={() => setView('settings')}
              aria-label="设置" title="设置：config.yaml 里的可配置项">
              <SettingsIcon size={ICON_MD} />
            </button>
          </nav>
          {/* The sidebar's own top row: the app's name, and ONE button — search.
              The strip above stays empty on purpose (it is the traffic lights' room off macOS and
              the window's drag handle), so this is where the sidebar's own chrome begins.

              Search earns the space: ⌘K has always opened the conversation palette, and until now
              nothing on screen offered it. A reader looking for one conversation among a hundred
              rows had to know the key. The palette itself is unchanged — this only names it. */}
          <div className="sidebar-top">
            <span className="sidebar-brand">Tachi</span>
            <div className="sidebar-actions">
              <button className="sidebar-search" aria-label="搜索会话" title={`搜索会话（${MOD_KEY}K）`}
                onClick={openSessionPalette}>
                <Icon as={Search} size={ICON_SM} />
              </button>
              {/* The full page's other door. The popover in the composer is the quick look;
                  this one is where a reader goes to manage tasks — and it is beside search
                  because both are "the app's own lists", not the conversation's. */}
              <button className={`sidebar-search${view === 'cron' ? ' is-on' : ''}`}
                aria-label="定时任务" title="定时任务（所有后台任务）"
                onClick={() => openCronPage(null, false)}>
                <Icon as={Clock} size={ICON_SM} />
              </button>
              {/* 别的机器：一台跑在 NAS / VPS 上的无头宿主。它是同一个应用的第二块屏，能力收窄
                  （见 remote.tsx），所以给的是一个页面而不是第三条侧栏入口。 */}
              <button className={`sidebar-search${view === 'remote' ? ' is-on' : ''}`}
                aria-label="远端机器" title="远端机器（连上一台无头宿主）"
                onClick={() => setView('remote')}>
                <Icon as={Server} size={ICON_SM} />
              </button>
            </div>
          </div>
          {/* 新会话 — the sidebar's own create button, and the only one that is not tied to a
              group. Until now a new conversation was reachable from a group header's ＋ (which is
              how a session gets BOUND to a project) or from ⌘N; there was no plain 「start a
              conversation」 on screen, which is the most repeated action in the app.

              It goes to `newChat('')` — a session belonging to no project, the same thing ⌘⇧N does,
              because a project is a workspace decision and this button is only 「一个空的开始」. A
              reader who wants the current conversation's project already has ⌘N (「再来一个这类的」)
              and that project's own ＋. */}
          <button className="new-chat" onClick={() => { void newChat('') }}
            title="新建会话（⌘⇧N）">
            <Icon as={PenLine} size={ICON_SM} />
            <span>新会话</span>
          </button>
          {/* The list, then the organising action under it: 新建项目 is how a reader groups
              conversations, which is not what they do every day — the top of the sidebar was the
              wrong place for it (a dashed box above the list competing with the conversations it
              organises). It stays a real button and keeps its class, so the form-text driver and a
              reader both still find it; only its weight and position changed. */}
          <nav className="session-list" ref={sessionListRef}>
            {/* 「进行中」: the conversations that are working, parked on the reader, or finished and
                not looked at yet — gathered from every project, so a reader with several projects
                busy at once has ONE place to look instead of a column of folded headers with a
                spinner on each. It is a group on the same terms as the others (the whole header
                folds it, the rows are the same rows, the window is the same window) and differs
                only where it must: no ＋ (nothing is created in it), no name to rename, no menu —
                and it is not there at all while nothing is busy, because a heading that says
                「进行中 (0)」 is noise on every launch. Its fold is the reader's own (busyOpen), so
                a switch — which decides which PROJECT is open — never folds it back. */}
            {busyItems.length > 0 ? (
              <>
                <div className="proj-head is-busy" role="button" tabIndex={0}
                  onClick={() => setBusyOpen((v) => !v)}
                  onKeyDown={actOnKey(() => setBusyOpen((v) => !v))}>
                  <button type="button" className="proj-toggle" aria-expanded={busyOpen}
                    title={`${busyOpen ? '收起' : '展开'}「${BUSY_LABEL}」`}
                    onClick={(e) => { e.stopPropagation(); setBusyOpen((v) => !v) }}>
                    <Caret open={busyOpen} />
                  </button>
                  <span className="proj-name" title="在跑、在等你确认，或跑完了你还没看的会话">{BUSY_LABEL}</span>
                  <span className="proj-count" title={`${busyItems.length} 个会话`}>({busyItems.length})</span>
                  {/* Folded, the rows that carry the marks are gone, so the header says what they
                      would have said: the same three chips every other folded group wears. */}
                  {busyOpen ? null : foldedMarks(
                    busy.running.map((i) => i.session),
                    busy.waiting.map((i) => i.session),
                    busy.unseen.map((i) => i.session))}
                </div>
                {busyOpen ? (
                  <div className="proj-rows is-busy">
                    {busyShown.map((item) => sessionRow(item.session, false, { where: item.groupName }))}
                    {busyHidden > 0 ? <MoreRows hidden={busyHidden} onGrow={() => growRows(BUSY_GROUP_KEY)} /> : null}
                  </div>
                ) : null}
              </>
            ) : null}
            {/* Groups, not one flat list (design §7.1): a project's sessions hang under its
                header, and everything no live project owns — including a session whose
                project_id points at a project that is gone — is the 无项目 bucket. The rows
                themselves are the same conversation rows as before (sessionRows folds a
                compaction chain INSIDE its group, because a chain shares its project). */}
            {groups.map((group) => {
              // What THIS group's window shows, and what it does not (see rowWindow above). The
              // window is per group, so a short group (a project with three sessions) is never held
              // back by the hundred-row bucket beside it.
              const key = groupKey(group)
              const open = !!expandedProjects[key]
              const shown = shownRows(key, group.rows)
              const hidden = group.rows.length - shown.length
              const active = activeInGroup(group)
              // The members parked on the reader. Read from the same per-conversation state the
              // rows themselves mark with, so the header and the rows can never disagree about
              // who is waiting.
              const waiting = group.rows.map((r) => r.session).filter((s) => waitingOf(s.id))
              // …and the members still working. Also read from the rows' own source (runningSet),
              // for the same reason: two facts, one answer each.
              const running = group.rows.map((r) => r.session).filter((s) => runningSet.has(s.id))
              // …and the members whose work finished while the reader was elsewhere (useUnseenSessions).
              const unseenMembers = group.rows.map((r) => r.session).filter((s) => unseen[s.id])
              // A group is either a project (a record with a name, a working directory and a member
              // count) or the 无项目 bucket — which is a group on the same terms and has none of
              // those, so the few places the two differ are each spelled out where they differ.
              const count = group.project ? group.project.sessionCount : looseCount
              return (
              <Fragment key={key}>
                {/* The WHOLE header toggles (the caret is one way to say it, not the only one):
                    role=button already covered the row for the keyboard, and a header whose only
                    live spot is a 16px caret reads as a label. The controls inside stopPropagation,
                    or ＋ would collapse the group it creates a session in.

                    The 无项目 bucket wears the same header as a project (is-loose is the whole
                    difference). It IS a group of rows like any other — it folds, it counts, and its
                    ＋ makes a row that lands in it — so a reader reads it with the same eye. What it
                    has no header for is what only a project has: a name of its own to rename, a
                    working directory, a menu to edit or delete it. */}
                <div className={`proj-head${group.project ? '' : ' is-loose'}`} role="button" tabIndex={0}
                  onClick={() => toggleGroup(key)}
                  onKeyDown={actOnKey(() => toggleGroup(key))}
                  onContextMenu={group.project ? (e) => { e.preventDefault(); setProjectMenu({ id: group.project!.id, x: e.clientX, y: e.clientY }) } : undefined}>
                  <button type="button" className="proj-toggle" aria-expanded={open}
                    title={`${open ? '收起' : '展开'}${group.project ? '该项目' : `「${LOOSE_LABEL}」`}`}
                    onClick={(e) => { e.stopPropagation(); toggleGroup(key) }}>
                    <Caret open={open} />
                  </button>
                  {group.project ? (
                    editingProject?.id === group.project.id ? (
                      <input className="project-rename" autoFocus value={editingProject.name}
                        onClick={(e) => e.stopPropagation()}
                        onChange={(e) => setEditingProject({ id: group.project!.id, name: e.target.value })}
                        onBlur={() => { if (editingProject) void commitProjectRename(group.project!.id, editingProject.name) }}
                        onKeyDown={(e) => {
                          if (imeActive(e)) return
                          if (e.key === 'Enter') { e.stopPropagation(); void commitProjectRename(group.project!.id, editingProject.name) }
                          else if (e.key === 'Escape') { e.stopPropagation(); setEditingProject(null); setProjectNotice(null) }
                        }} />
                    ) : (
                      /* No rename on double-click: the header's click toggles the group, so a
                         double-click would toggle twice, and the context menu already offers
                         重命名 (with the refusal notice next to the box). */
                      <span className="proj-name" title={`主目录：${group.project.workingDir}`}>
                        {group.project.name}
                      </span>
                    )
                  ) : (
                    /* The bucket's name is a constant, not a record — the app's one word for 「a
                       conversation that belongs to no project」, spelled the same way in the two
                       palettes (LOOSE_LABEL). */
                    <span className="proj-name" title="不属于任何项目的会话">{LOOSE_LABEL}</span>
                  )}
                  <span className="proj-count" title={`${count} 个会话`}>({count})</span>
                  {/* A COLLAPSED group hides its rows, so a reader whose conversation is in
                      there cannot see where they are — the marker says so and names the session
                      (a bare dot would say "something here", not "you are here"). Collapsed
                      only: expanded, the row's own highlight says it. */}
                  {!open && active
                    ? <span className="proj-current" title={`当前会话「${active.title || '未命名会话'}」在${group.project ? '这个项目' : `「${LOOSE_LABEL}」这一组`}里`}>●</span>
                    : null}
                  {/* A COLLAPSED group hides the rows that carry the marks, so the group says what
                      they would have said: the running spinner (with the count once more than one
                      session is running — a spinner already says "here", where the waiting badge
                      beside it says how many), the amber count of the members parked on the reader,
                      the accent count of the ones that finished while they were elsewhere. Running
                      and waiting are two facts and both can stand at once — folding the second one
                      away would hide exactly what the reader folded the group to keep an eye on.
                      See foldedMarks: one function, every kind of group. */}
                  {!open ? foldedMarks(running, waiting, unseenMembers) : null}
                  {group.project && !group.project.rootsUsable ? (
                    <span className="proj-bad" title="主目录不可用：暂用会话自己的快照">目录不可用</span>
                  ) : null}
                  <button type="button" className="proj-add"
                    title={group.project ? '在该项目里新建会话' : '新建一个不属于任何项目的会话'}
                    aria-label={group.project ? '在该项目里新建会话' : '新建无项目会话'}
                    onClick={(e) => { e.stopPropagation(); void newChat(group.project?.id ?? '') }}>
                    <Icon as={Plus} size={ICON_SM} />
                  </button>
                </div>
                {projectNotice && projectNotice.id === group.project?.id ? (
                  <div className="proj-notice">⚠ {projectNotice.msg}</div>
                ) : null}
                {!open ? null : (
                  // is-empty: an EMPTY group gets no rail (see .proj-rows in layout.css) — the rail
                  // says 「the group's rows hang here」, and there are none to hang.
                  <div className={`proj-rows${group.rows.length === 0 ? ' is-empty' : ''}${group.project ? '' : ' is-loose'}`}>
                    {group.rows.length === 0
                      // A group with no sessions yet is a normal state (a project was just made, or
                      // a group's last session was deleted): the header above is where its first
                      // session is created, and this line says why the group is empty rather than
                      // leaving the reader wondering whether the group even exists.
                      ? <div className="proj-empty">{group.project
                          ? '还没有会话，点上面的 ＋ 在这个项目里新建'
                          : '还没有会话，点上面的 ＋ 新建一个'}</div>
                      : groupRows(shown)}
                    {hidden > 0 ? <MoreRows hidden={hidden} onGrow={() => growRows(key)} /> : null}
                  </div>
                )}
              </Fragment>
              )
            })}
          </nav>
          {/* The organising action, under the list it organises. It keeps its own class and its own
              word (「新建项目」) so the form-text driver and a reader both still find it; what changed
              is its weight and position (it used to be a dashed box above the conversations). */}
          <button className="new-project" onClick={() => openProjectEditor()}
            title="新建项目：一组会话共用工作区的容器">
            <span className="new-chat-plus"><Icon as={Plus} size={ICON_SM} /></span> 新建项目
          </button>
          <footer className="sidebar-footer">
            {/* 设置 opens the settings page (a whole view, not a panel — see view in App). Theme
                switching lives beside it so the conversation titlebar stays calm and uncluttered. */}
            <button className={`footer-item${showQuick ? ' is-on' : ''}`}
              onClick={() => setShowQuick((v) => !v)}
              title="在列表里显示快捷对话（启动器里按 Tab 发起、还没搬到主窗口的那些）">
              <span className="footer-ico"><Icon as={Sparkles} size={ICON_SM} /></span> 快捷对话
            </button>
            <div className="sidebar-footer-row">
              <button className="footer-item" onClick={() => setView('settings')}
                title="设置：config.yaml 里的可配置项">
                <span className="footer-ico"><SettingsIcon /></span> 设置
              </button>
              <ThemeToggle theme={theme} onToggle={toggleTheme} />
            </div>
          </footer>
          {/* The grab strip along the sidebar's right edge — inside it, like the panel's, because the
              sidebar clips its own overflow and a handle hanging outside would be cut off. A real
              focusable separator: a drag is not the only way to widen the list. Absent while the
              sidebar is folded, where there is no width to drag. */}
          {sidebarCollapsed ? null : <div className={`sidebar-resizer${sidebarW.resizing ? ' is-dragging' : ''}`} {...sidebarW.handleProps} />}
        </aside>

        <main className="main">
          {/* The toolbar belongs to the CONTENT COLUMN, not to the window: the sidebar runs the
              window's full height beside it (see docs/agents/desktop.md). What it carries is
              therefore the content column's own facts — which conversation this is, and the two
              toggles that change how the column is laid out. The session ID used to sit here and
              does not any more: it is an implementation handle, and the one gesture it offered now
              lives in the session row's context menu (「复制 session id」). The TITLE is different —
              it is what the reader calls this conversation, and with the sidebar folded there was
              otherwise nothing on screen saying which one was open. */}
          <header className="titlebar drag-region">
            {sidebarCollapsed ? null : (
              <button className="sidebar-toggle no-drag" onClick={() => setSidebarCollapsed(true)} title={`收起会话侧栏（${MOD_KEY}B）`}>
                <Icon as={PanelLeft} size={ICON_MD} />
              </button>
            )}
            <div className="titlebar-title" title={sessionTitle || undefined}>{sessionTitle}</div>
            <div className="titlebar-right no-drag">
              <AttentionPill
                waiting={attention.waiting}
                unseen={attention.unseen}
                running={attention.running}
                currentId={currentId}
                onPick={(s) => void clickSession(s.id, s)}
                onJumpNext={jumpToAttention}
              />
              {/* The run's numbers live with the conversation's name, not in the composer's status
                  row: that row answers "what will the next message use" (model, thinking, approval),
                  while these five are facts about the conversation on screen. The ring keeps its
                  popover — and in the titlebar it opens DOWNWARD, which is now flip's decision
                  (popover.ts: there is no room above a titlebar) rather than a titlebar-only
                  CSS rule. */}
              <div className="titlebar-metrics">
                {tps > 0 ? <span className={`usage-tps tps-${tpsTier(tps)}`} title="当前输出速率">{tps}/s</span>
                  : lastTps > 0 ? <span className="usage-tps tps-paused" title="最近输出速率">{lastTps}/s</span>
                  : null}
                <ContextMeter sessionId={currentId} estimate={ctxEstimate} window={ctxWindow} />
                <span className="usage-meta">
                  {hasCacheHit ? <CacheRing rate={cacheHitRate} /> : null}
                  {cost > 0 ? <span className="usage-cost" title="当前会话成本">¥{cost.toFixed(3)}</span> : null}
                  {credit > 0 ? <span className="usage-credit" title="当前会话积分">{fmtCredit(credit)} 积分</span> : null}
                </span>
              </div>
              <span className="titlebar-sep" aria-hidden="true" />
              <button className={`sidebar-toggle filetree-toggle no-drag ${fileTreeOpen ? '' : 'is-collapsed'}`}
                onClick={() => setFileTreeVisible(!fileTreeOpen)}
                title={fileTreeOpen ? '收起文件树' : `展开文件树（${MOD_KEY}E）`}>
                <Icon as={FileText} size={ICON_MD} />
              </button>
              <button className={`sidebar-toggle terminal-toggle no-drag ${terminalOpen ? '' : 'is-collapsed'} ${waitingTerminal ? 'is-waiting' : (hasLiveTerminal || bgTasks.some((t) => t.kind === 'process')) ? 'has-live' : ''}`}
                onClick={() => setTerminalVisible(!terminalOpen, !terminalOpen && waitingTerminal ? waitingTerminal.name : undefined)}
                title={waitingTerminal
                  ? `终端等待输入：${waitingTerminal.name}（${waitingTerminal.reason} · ${MOD_KEY}J）`
                  : terminalOpen ? '收起终端面板' : `展开终端面板（${MOD_KEY}J）`}>
                <Icon as={Terminal} size={ICON_MD} />
              </button>
              <button className={`sidebar-toggle browser-toggle no-drag ${browserOpen ? '' : 'is-collapsed'} ${browserWaiting ? 'is-waiting' : browserRunning ? 'has-live' : ''}`}
                onClick={() => setBrowserVisible(!browserOpen)}
                title={browserWaiting
                  ? `浏览器${browserWaiting}（${MOD_KEY}⇧B）`
                  : browserOpen ? `收起浏览器面板（${MOD_KEY}⇧B）` : browserRunning ? `展开浏览器面板（运行中 · ${MOD_KEY}⇧B）` : `展开浏览器面板（${MOD_KEY}⇧B）`}>
                <Icon as={Globe} size={ICON_MD} />
              </button>
              <button className={`sidebar-toggle oneoff-toggle no-drag ${oneoffOpen ? '' : 'is-collapsed'}`}
                onClick={() => setOneOffOpen(!oneoffOpen)}
                title={oneoffOpen ? '收起旁路面板' : '展开旁路面板（评审 / 提交的过程）'}>
                <Icon as={PanelRight} size={ICON_MD} />
              </button>
              <button className={`sidebar-toggle computer-view-toggle no-drag ${computerViewOpen ? '' : 'is-collapsed'}`}
                onClick={() => setComputerViewVisible(!computerViewOpen)}
                title={computerViewOpen ? '收起电脑画面' : '展开电脑画面（虚拟桌面）'}>
                <Icon as={Monitor} size={ICON_MD} />
              </button>
            </div>
          </header>

          {/* The chat column: the conversation (banner, transcript, composer) plus the file view that
              may be covering it. Two nested boxes, and the split between them is load-bearing:
              `.chat-covered` is everything the file view COVERS (that is what goes `inert`), while
              `.chat-column` is the positioning context the covering view is laid out in — putting the
              attribute on the column would make the file view itself inert, and an inert subtree is
              skipped by hit testing, i.e. a scroller inside it cannot be scrolled by the reader. */}
          <div className="chat-column">
          <div className={`chat-covered${view === 'file' ? ' is-covered' : ''}`} ref={chatCoveredRef}>
          {/* A read-only banner at the top of the transcript: the row in the sidebar marks the
              session, but a reader who came straight to the window never saw that row. The composer
              below is replaced by the same reason, so the two say one thing.

              It is a ROW OF THIS COLUMN — a sibling of the header and the composer — and NOT a
              child of .chat-wrap. That box is `display: flex` in its default ROW direction and holds
              the scroller plus the floats anchored to it (the jump pill, the find bar), so a second
              in-flow child there lays out BESIDE the transcript: the banner's `flex-shrink: 0` let it
              take the left half of the window and squeezed the messages into a right-hand strip. */}
          {managedSession ? (
            <div className="managed-banner" role="note">
              <span className="managed-banner-tag">{managedLabel(managedSession.kind, managedSession.sourceNodeId, managedSession.sourceNode)}</span>
              <span className="managed-banner-note">{managedReadOnlyNote(managedSession.kind!, managedSession.sourceNodeId, managedSession.sourceNode)}</span>
              {/* The escape hatch, and only while there is something to escape: a task that will
                  never end by itself (a peer that died, a state a bug left running) holds this
                  session, and the delete the reader probably wants is refused until it ends. */}
              {managedSession.heldByTask ? (
                <button className="managed-banner-stop"
                  onClick={() => void endSessionTask(managedSession.id)}
                  title="停止这一轮执行（本机所有者操作）">结束正在运行的任务</button>
              ) : null}
              {stopNote ? <span className="managed-banner-stop-note">{stopNote}</span> : null}
            </div>
          ) : null}

          <div className="chat-wrap">
            {/* The bar floats over the transcript (its own position: .find-bar.is-chat) rather than
                taking a row: it appears on a keypress, and a row appearing would shift every message
                down at the moment the reader is trying to read one. */}
            {chatFind.open ? <FindBar find={chatFind} className="is-chat" /> : null}
            <div className="chat" ref={chatRef} onScroll={handleScroll} tabIndex={0} onKeyDown={onChatKey}>
            {/* 会话全文里选中的文字照样可以「提问」（host 就是这个滚动容器）。来源为空：这些字
                本来就在这次对话的历史里，模型自己看得见，不必写「文件：」那一行。 */}
            <SelectionAsk hostRef={chatRef} source="" />
            {/* The transcript's own box, and the thing follow-the-bottom watches: the
                SCROLLPORT's box does not change when its content grows, so the observer has to
                sit on the content. See the ResizeObserver effect. */}
            <div className="chat-content" ref={chatContentRef}>
            {loading ? <div className="chat-loading">加载会话…</div> : (
              <>
                {messages.length === 0 && (
                  <div className="welcome">
                    <div className="welcome-mark" aria-hidden="true">
                      <svg width="26" height="26" viewBox="0 0 26 26" fill="none">
                        <rect x="2.5" y="2.5" width="21" height="21" rx="6.5" stroke="currentColor" strokeWidth="1.6" opacity="0.32" />
                        <path d="M8.5 9.5H17.5M13 9.5V17.5" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" />
                        <circle cx="17.5" cy="16.5" r="1.5" fill="currentColor" />
                      </svg>
                    </div>
                    <div className="welcome-title">你好，我是 Tachi</div>
                    <div className="welcome-sub">读代码、跑命令、改文件——把要做的事说出来就行。</div>
                    {workDir ? (
                      <div className="welcome-ctx" title={workDir}>
                        <Icon as={Folder} size={ICON_XS} />
                        <span>{workDir.split('/').filter(Boolean).pop()}</span>
                        {rootsFor === currentId && roots?.primaryBranch ? (
                          <span className="welcome-ctx-branch">
                            <BranchIcon />
                            <span>{roots.primaryBranch}</span>
                          </span>
                        ) : null}
                      </div>
                    ) : null}
                    <div className="welcome-hints">
                      <span className="welcome-hint"><kbd>@</kbd>引用文件</span>
                      <span className="welcome-hint"><kbd>#</kbd>引用会话或节点</span>
                      <span className="welcome-hint"><kbd>{MOD_KEY}</kbd><kbd>K</kbd>找一段旧对话</span>
                    </div>
                  </div>
                )}
                <TranscriptList
                  messages={messages}
                  currentId={currentId}
                  workDir={workDir}
                  latestTurnMsgId={latestTurnMsgId}
                  wholeTreeFiles={wholeTreeFiles}
                  sessionBusy={sessionBusy}
                  ask={isCurrentRunning ? (composer.ask?.questions || null) : null}
                  onAnswer={composer.answerCurrent}
                  perms={isCurrentRunning ? composer.perms : EMPTY_PERMS}
                  onPermAnswer={composer.answerPerm}
                  repinAfterFoldToggle={repinAfterFoldToggle}
                  onToggleDiff={toggleTurnPartDiff}
                  onToggleAllDiffs={toggleTurnAllDiffs}
                  onOpenDiffPanel={openDiffPanel}
                  onReviewChanges={startReview}
                  onReviewAll={startReviewAll}
                  onOpenOneOff={openOneOffPanel}
                  onFork={forkAtTurn}
                  onRewind={openRewindMenu}
                  onShowReminder={setReminderModal}
                  reviewPending={reviewPending}
                  reviewResult={reviewResult}
                  reviewNotice={reviewNotice}
                  oneoffItems={oneoff.items}
                  fallbackPlan={fallbackPlan}
                  onOpenPlanPanel={openPlanPanel}
                />
              </>
            )}
            </div>
            </div>
            {showJump && (
              <button className="jump-latest" onClick={() => scrollToBottom(true)} title="回到最新消息">
                <span className="jump-ico"><Icon as={ArrowDown} size={ICON_XS} /></span>回到最新
              </button>
            )}
          </div>

          <footer className="composer">
            {(() => {
              const statusBar = (
                <ComposerStatus>
                  <div className="work-dir-wrap popover-anchor" ref={rootsPopover.anchorRef}>
                    {rootsOpen ? (
                      <RootsPanel roots={roots} error={rootsError} busy={rootsBusy}
                        onPickPrimary={() => pickWorkDir(currentId)}
                        onAdd={() => addRoots(currentId)}
                        onRemove={(p) => removeRoot(currentId, p)}
                        onRestore={() => void restoreFromProject(currentId)}
                        onWorktree={() => void openWorktree(currentId)}
                        canWorktree={!!roots?.canWorktree}
                        onClose={() => setRootsOpen(false)} floating={rootsPopover} />
                    ) : null}
                    <button type="button" className="work-dir" aria-expanded={rootsOpen}
                      title={workDir ? `工作区目录：${workDir}（点击管理）` : '工作区目录（点击管理）'}
                      onClick={() => { setRootsError(''); setRootsOpen((v) => !v) }}>
                      <span className="work-dir-ico"><Icon as={Folder} size={ICON_XS} /></span>
                      {/* The chip names the DIRECTORY, not the project: the directory is the session's
                          own now, and two sessions of one project routinely stand in different trees
                          (one of them may be in a worktree). The full path is the chip's title. */}
                      {workDir
                        ? <span className="work-dir-name" title={workDir}>{workDir.split('/').filter(Boolean).pop()}</span>
                        : '未设置工作目录'}
                      {/* The branch is on the chip, not only behind the popover: this application edits
                          files, so "which branch am I about to send into" is something a reader checks
                          before pressing Enter — one click deeper is a click nobody makes. It is read
                          from the same GetSessionRoots answer, guarded by rootsFor so a session switch
                          never leaves the previous conversation's branch on screen. */}
                      {rootsFor === currentId && roots?.primaryBranch ? (
                        <span className="work-dir-branch"
                          title={roots.primaryDetached ? `游离 HEAD，不在任何分支上（${roots.primaryBranch}）` : `git 分支：${roots.primaryBranch}`}>
                          <BranchIcon /><span className="work-dir-branch-name">{roots.primaryBranch}</span>
                        </span>
                      ) : null}
                      {extraRootCount > 0 ? <span className="work-dir-count" title={`${extraRootCount} 个附加目录`}>+{extraRootCount}</span> : null}
                    </button>
                  </div>
                  {/* The plan (P1). Only present when this session has saved one: an always-
                      visible chip that usually says "no plan" is a chip that trains you to
                      ignore it. */}
                  {plan?.steps?.length ? (
                    <div className="plan-wrap popover-anchor" ref={planPopover.anchorRef}>
                      {planOpen ? <PlanPanel plan={plan} workDir={workDir}
                        onSelect={(p) => void refreshPlan(p)} onDelete={deletePlan}
                        onClose={() => setPlanOpen(false)} floating={planPopover} /> : null}
                      <PlanChip plan={plan} open={planOpen} onToggle={() => setPlanOpen((v) => !v)} />
                    </div>
                  ) : null}
                  <div className="provider-picker">
                    {/* The picker is a menu with a filter box, not a <select>: this config holds dozens of
                        models and a native dropdown cannot be typed into (see ProviderPicker). */}
                    <ProviderPicker providers={providers} value={providerName} model={currentProviderModel}
                      onPick={(name) => { void switchProvider(name) }} />
                    <ThinkingSelect
                      levels={thinkingLevels}
                      labels={THINKING_LEVEL_LABEL}
                      value={thinkingLevel}
                      onChange={async (lv) => {
                        const res = await (AgentService as any).SetThinkingLevel?.(lv)
                        if (res && res !== 'ok') { refreshProvider(); return }
                        setThinkingLevel(lv)
                      }}
                    />
                    <ApprovalSelect skip={skipApproval} disabled={!currentId}
                      onChange={async (skip) => {
                        const res = await (AgentService as any).SetSkipApproval?.(skip)
                        if (res && res !== 'ok') { refreshProvider(); return }
                        setSkipApproval(skip)
                      }} />
                    {computerSupported ? (
                      <span className="popover-anchor" ref={computerPermPopover.anchorRef}>
                        <button
                          type="button"
                          className={`computer-mode-btn${computerMode ? ' is-active' : ''}`}
                          disabled={!currentId}
                          title={computerMode ? '已进入电脑模式（点击退出，恢复常规工具）' : '进入电脑模式（专注操作本机软件，屏蔽内置浏览器与命令行）'}
                          aria-pressed={computerMode}
                          onClick={() => { void toggleComputerMode() }}
                        >
                          <span className="computer-mode-ico">
                            <Icon as={Monitor} size={ICON_XS} />
                          </span>
                          <span>电脑模式</span>
                        </button>
                        {computerPermBlock ? (
                          <div
                            ref={computerPermPopover.panelRef}
                            style={computerPermPopover.style}
                            className="popover-panel computer-perm-popover"
                            role="dialog"
                            aria-label="需要系统权限"
                          >
                            <div className="computer-perm-title">需要系统权限</div>
                            <div className="computer-perm-msg">{computerPermBlock.message || '开启电脑模式需要先授予 macOS 权限'}</div>
                            <div className="computer-perm-actions">
                              {computerPermBlock.missingAccessibility ? (
                                <div className="computer-perm-row">
                                  <span>辅助功能</span>
                                  <button type="button" className="btn" onClick={() => { void AgentService.OpenComputerPermission('accessibility').catch(() => {}) }}>
                                    前往系统设置
                                  </button>
                                </div>
                              ) : null}
                              {computerPermBlock.missingScreenCapture ? (
                                <div className="computer-perm-row">
                                  <span>屏幕录制</span>
                                  <button type="button" className="btn" onClick={() => { void AgentService.OpenComputerPermission('screenCapture').catch(() => {}) }}>
                                    前往系统设置
                                  </button>
                                </div>
                              ) : null}
                            </div>
                            <div className="computer-perm-foot">
                              <button type="button" className="btn ghost" onClick={() => setComputerPermBlock(null)}>取消</button>
                              <button type="button" className="btn" onClick={() => { void toggleComputerMode() }}>重新检测</button>
                            </div>
                          </div>
                        ) : null}
                      </span>
                    ) : null}
                    <span className="status-sep" aria-hidden="true" />
                    <span className="popover-anchor" ref={agentsPopover.anchorRef}>
                      <button className="agents-btn" title="Agents（可委派的节点）" onClick={() => setAgentsOpen((v) => !v)}>
                        <span className="agents-ico"><AgentsIcon /></span>
                        <span className="agents-count">{(agentsBoard?.peers || []).filter((p) => p.reachable).length || ''}</span>
                      </button>
                      {agentsOpen && (
                        <AgentsPanel
                          board={agentsBoard}
                          busy={agentsBusy}
                          onClose={() => setAgentsOpen(false)}
                          onRefresh={() => void refreshAgents()}
                          floating={agentsPopover}
                        />
                      )}
                    </span>
                    <span className="popover-anchor" ref={mcpPopover.anchorRef}>
                      <button className="mcp-btn" title="MCP 服务器 / 工具" onClick={() => setMcpOpen((v) => !v)}>
                        <span className="mcp-ico"><MCPIcon /></span>
                        <span className="mcp-count">{mcpServers.filter((s) => s.connected).length || ''}</span>
                      </button>
                      {mcpOpen && (
                        <MCPPanel
                          servers={mcpServers}
                          loading={mcpLoading}
                          profile={mcpProfile}
                          auth={mcpAuth}
                          computerMode={computerMode}
                          onClose={() => setMcpOpen(false)}
                          onToggleServer={toggleServer}
                          onToggleTool={toggleTool}
                          onToggleProfile={toggleProfile}
                          onAuthorize={authorizeServer}
                          onCompleteAuth={completeMCPAuth}
                          floating={mcpPopover}
                        />
                      )}
                    </span>
                    <span className="popover-anchor" ref={cronPopover.anchorRef}>
                      <button className="cron-btn"
                        title={currentCronCount > 0 ? `定时任务（本会话 ${currentCronCount} 个）` : '定时任务'}
                        aria-label="定时任务" onClick={() => setCronOpen((v) => !v)}>
                        <span className="cron-ico">
                          <Icon as={Clock} size={ICON_XS} />
                        </span>
                        {currentCronCount > 0 ? <span className="cron-btn-count">{currentCronCount}</span> : null}
                      </button>
                      {cronOpen ? (
                        <CronPanel
                          jobs={cronJobs}
                          loading={cronLoading}
                          scheduled={cronScheduled}
                          notice={cronNotice || undefined}
                          onClose={() => { setCronOpen(false); setCronNotice('') }}
                          onNew={() => openCronPage(null, true)}
                          onEdit={(job) => openCronPage(job.id, false)}
                          onOpenPage={() => openCronPage(null, false)}
                          onTogglePaused={(job) => void toggleCronJob(job)}
                          onRunNow={(job) => void runCronNow(job)}
                          onDelete={(job) => void deleteCronJob(job)}
                          floating={cronPopover}
                        />
                      ) : null}
                    </span>
                    <span className="popover-anchor" ref={tasksPopover.anchorRef}>
                      <button
                        className={`tasks-btn ${bgTasks.length > 0 ? 'is-active' : ''}`}
                        title={bgTasks.length > 0 ? `后台任务（${bgTasks.length} 个运行中）` : '后台任务'}
                        aria-label="后台任务"
                        onClick={() => setTasksOpen((v) => !v)}
                      >
                        <span className="tasks-ico">
                          <Icon as={Activity} size={ICON_XS} />
                        </span>
                        {bgTasks.length > 0 ? <span className="tasks-btn-count">{bgTasks.length}</span> : null}
                      </button>
                      {tasksOpen ? (
                        <TasksPanel
                          tasks={bgTasks}
                          stopping={stoppingTasks}
                          stoppingAll={stoppingAllTasks}
                          notice={tasksNotice || undefined}
                          onOpenTerminal={(name) => {
                            setTasksOpen(false)
                            setTasksNotice('')
                            setTerminalVisible(true, name)
                          }}
                          onStop={(task) => void stopBackgroundTask(task)}
                          onStopAll={() => void stopAllBackgroundTasks()}
                          onClose={() => { setTasksOpen(false); setTasksNotice('') }}
                          floating={tasksPopover}
                        />
                      ) : null}
                    </span>
                  </div>
                </ComposerStatus>
              )
              if (managedSession) {
                return (
                  <>
                    <div className="composer-readonly" role="note">
                      <span className="composer-readonly-title">只读</span>
                      <span className="composer-readonly-note">{managedReadOnlyNote(managedSession.kind!, managedSession.sourceNodeId, managedSession.sourceNode)}</span>
                    </div>
                    {statusBar}
                  </>
                )
              }
              return (
                <Composer api={composer} running={isCurrentRunning}
                  cronRunning={!!cronRunningSessions[currentId]}
                  onStop={stopChat} onPageTurn={scrollByHalfPage}
                  status={statusBar} />
              )
            })()}
          </footer>
          </div>
          {/* The file view covers the conversation (CSS), and it is rendered INSIDE the column it
              covers — as the SIBLING of `.chat-covered`, never a child of it: that box is the one
              carrying `inert`, and an inert subtree is out of reach of the reader's pointer (a
              document in there could be read but not scrolled). It takes the whole column: a document
              needs the width the conversation was using, which is the whole reason it is not a panel
              in the right-hand column (design §1). */}
          {view === 'file' ? (
            <FileView api={tree} sessionId={currentId} onBack={() => setView('chat')}
              onInsertRef={(p) => { void insertTreeRef(p) }} />
          ) : null}
          </div>
        </main>
        {/* The right column holds ONE of the two: the file tree (navigation) or the side-channel panel
            (a /review or /commit running). Both are 300px+ on the same edge and the conversation has a
            floor, so opening one closes the other (see setFileTreeVisible / setOneOffOpen). */}
        {preview ? (
          <PreviewPanel target={preview} width={previewWidth}
            onResizeCommit={commitPreviewWidth} onClose={() => setPreview(null)} />
        ) : null}
        {!preview && browserOpen ? (
          <BrowserPanel
            sessionId={currentId}
            otherWaiting={otherBrowserWaiting}
            width={widePanelWidth}
            onResizeCommit={commitWidePanelWidth}
            onSelectSession={(sid) => { void clickSession(sid) }}
            onPickElement={!managedSession ? (source, text, image) => {
              composer.insertQuote(source, text)
              composer.focusInput()
              if (image?.base64) {
                void composer.attachImage(image.mediaType, image.base64).then((ok) => {
                  flashAction(ok ? '已放入输入框（含元素截图）' : '已放入输入框（截图保存失败）')
                })
              } else {
                flashAction('已放入输入框')
              }
            } : undefined}
            onClose={() => setBrowserVisible(false)}
          />
        ) : null}
        {!preview && !browserOpen && computerViewOpen ? (
          <ComputerViewPanel width={widePanelWidth} onResizeCommit={commitWidePanelWidth} onClose={() => setComputerViewVisible(false)} />
        ) : null}
        {!preview && !browserOpen && !computerViewOpen && fileTreeOpen ? (
          <FileTreePanel api={tree} roots={treeRoots} width={fileTreeWidth}
            onResizeCommit={commitFileTreeWidth} onOpenFile={openTreeFile}
            onInsertRef={(path) => void insertTreeRef(path)}
            onClose={() => setFileTreeVisible(false)} />
        ) : null}
        {!preview && !browserOpen && !computerViewOpen && oneoffOpen && !fileTreeOpen && !terminalOpen ? <OneOffPanel api={oneoff} workDir={workDir} busy={isCurrentRunning} width={oneoffWidth}
          onResizeCommit={commitOneOffWidth} onSend={sendFindings}
          /* The re-run asks the SAME question the record says was asked: a whole-tree run is
             re-run as a whole-tree run (re-reading the working tree, which is the point — the
             changes may have moved since), and a turn-scoped one over that turn's files. */
          onRerun={(turn, paths, msgId, whole) => void (whole ? startReviewAll(msgId) : startReview(turn, paths, msgId))}
          onClose={() => setOneOffOpen(false)} /> : null}
        {!preview && !browserOpen && !computerViewOpen && terminalOpen && !fileTreeOpen && !oneoffOpen ? (
          <TerminalPanel
            sessionId={currentId}
            selectedName={selectedTerminal}
            onSelectName={setSelectedTerminal}
            width={widePanelWidth}
            onResizeCommit={commitWidePanelWidth}
            onStopProcess={async (name) => {
              if (!currentId) return
              await AgentService.StopSessionTerminal(currentId, name)
              await loadBgTasks(currentId)
              await loadTerminalWaiting(currentId)
            }}
            onQuoteToComposer={!managedSession ? (source, text) => {
              composer.insertQuote(source, text)
              composer.focusInput()
              flashAction('已放入输入框')
            } : undefined}
            onOpenFile={openTreeFile}
            onClose={() => setTerminalVisible(false)}
          />
        ) : null}
      </div>
      {rewindMenu && (() => {
        // The menu is built here rather than inline so the target resolution reads in one
        // place: which turn contains this bubble, and whether it can start a rewind at all.
        const rt = rewindTargetForMessage(rewindMenu.msg, rewindMenu.turns || [])
        const why = rt.kind === 'steer'
          ? '插话不单独成检查点：请用本轮开头那条消息'
          : rt.kind === 'none' ? '这一轮没有检查点（可能已被裁剪）' : undefined
        return (
          <div className="ctx-menu" role="menu" ref={clampMenu(rewindMenu.x, rewindMenu.y)} style={{ left: rewindMenu.x, top: rewindMenu.y }}>
            <button className="ctx-item" role="menuitem" disabled={!rewindMenu.msg.text}
              onClick={() => { copyText(rewindMenu.msg.text || ''); flashAction('已复制消息'); setRewindMenu(null) }}>复制内容</button>
            <button className="ctx-item" role="menuitem" disabled={!rewindMenu.msg.text}
              onClick={() => { composer.setInput(rewindMenu.msg.text || ''); composer.focusInput(); setRewindMenu(null) }}>填入输入框</button>
            <button className="ctx-item" role="menuitem" disabled={rt.kind !== 'ok'}
              title={why}
              onClick={() => { if (rt.kind === 'ok' && rt.turn != null) void openRewindCard(rewindMenu.sid, rt.turn) }}>回退到这里</button>
          </div>
        )
      })()}
      {rewindCard && (
        <div className="confirm-overlay" onClick={() => setRewindCard(null)}>
          <div className="confirm-box" onClick={(e) => e.stopPropagation()}>
            <div className="confirm-msg">回退到第 {rewindCard.preview.turn} 轮之前？</div>
            <div className="confirm-sub">
              {rewindCard.preview.blocked
                ? `不能回退：${rewindCard.preview.blocked}`
                : rewindCard.preview.userText
                  ? rewindCard.conversationOnly
                    ? `只退对话，文件不动；把「${rewindCard.preview.userText.slice(0, 60)}${rewindCard.preview.userText.length > 60 ? '…' : ''}」放回输入框。`
                    : `撤销这一轮之后的改动，把「${rewindCard.preview.userText.slice(0, 60)}${rewindCard.preview.userText.length > 60 ? '…' : ''}」放回输入框。`
                  : rewindCard.conversationOnly
                    ? '只退对话，文件不动；把该轮的提示词放回输入框。'
                    : '撤销这一轮之后的改动，把该轮的提示词放回输入框。'}
            </div>
            {/* The one thing a reader may want to change about a rewind: whether the
                workspace goes back with it. Off by default (a rewind moves both), and the
                file hint below stays visible either way — 「这些会被改动」 is what makes
                the choice an informed one. Only offered when the rewind can run at all: a
                toggle on a card that refuses would be a control that cannot do anything. */}
            {!rewindCard.preview.blocked ? (
              <label className="rewind-scope">
                <input type="checkbox" checked={rewindCard.conversationOnly}
                  onChange={(e) => setRewindCard((c) => (c ? { ...c, conversationOnly: e.target.checked } : c))} />
                只回退对话，工作区文件保持不动
              </label>
            ) : null}
            {/* The workspace half is a three-way answer and the card has to say which one
                it is BEFORE the button: files to restore (the list below), nothing to
                restore because nothing wrote (a fact, not a warning), or nothing WAS
                restored (the conversation moves back and the workspace does not — the one
                outcome a reader must never discover afterwards). The first two are about
                an action this rewind will NOT take when the reader picked
                conversation-only, so they are said only in the mode that takes it. */}
            {!rewindCard.preview.blocked && rewindCard.conversationOnly ? (
              <div className="rewind-note">文件保留不改动：不会还原，也不会删除任何文件。</div>
            ) : null}
            {!rewindCard.preview.blocked && !rewindCard.conversationOnly && rewindCard.preview.filesUnchanged ? (
              <div className="rewind-note">这一轮及之后没有文件改动，无需还原。</div>
            ) : null}
            {!rewindCard.preview.blocked && !rewindCard.conversationOnly && rewindCard.preview.noFiles ? (
              <div className="confirm-error">
                ⚠ 不会还原任何文件：{rewindCard.preview.noFiles}。对话照样回退，工作区保持现状。
              </div>
            ) : null}
            {/* The tree that would be restored is not always the one on screen: the
                session may have been pointed elsewhere since that turn. Saying it here,
                above the list, is what keeps "the workspace went back" from reading as
                "the files I am looking at moved" — and it is about a tree that only a
                FULL rewind writes, so it is dropped in conversation-only. */}
            {!rewindCard.preview.blocked && !rewindCard.conversationOnly && rewindCard.preview.rootMismatch ? (
              <div className="rewind-note">
                ⚠ {rewindCard.preview.rootMismatch}。回退的是那一轮所在的工作区。
              </div>
            ) : null}
            {rewindCard.preview.roots?.length ? (
              <div className="rewind-roots">
                {rewindCard.conversationOnly ? (
                  <div className="rewind-roots-head">如果一并回退文件，会改动这些（本次不动）：</div>
                ) : null}
                {rewindCard.preview.roots.map((r) => (
                  <div key={r.root} className="rewind-root">
                    <div className="rewind-root-head">{r.root}</div>
                    <div className="rewind-root-counts">
                      还原 {r.changed?.length || 0} · 删回 {r.deleted?.length || 0} · <b>删除 {r.added?.length || 0}</b>
                    </div>
                    {r.added?.length ? (
                      <ul className="rewind-added">{r.added.slice(0, 8).map((f) => <li key={f}>{f}</li>)}
                        {r.added.length > 8 ? <li>…还有 {r.added.length - 8} 个</li> : null}</ul>
                    ) : null}
                  </div>
                ))}
              </div>
            ) : null}
            {rewindCard.preview.irreversible?.length ? (
              <div className="confirm-error">无法撤销：{rewindCard.preview.irreversible.join('；')}</div>
            ) : null}
            {rewindCard.error ? <div className="confirm-error">⚠ {rewindCard.error}</div> : null}
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setRewindCard(null)}>取消</button>
              <button className="btn danger" disabled={!!rewindCard.preview.blocked}
                onClick={() => { void confirmRewind(rewindCard) }}>{rewindCard.conversationOnly ? '只回退对话' : '回退'}</button>
            </div>
          </div>
        </div>
      )}
      {menu && (
        <div className="ctx-menu" role="menu" ref={clampMenu(menu.x, menu.y)} style={{ left: menu.x, top: menu.y }}>
          {/* 置顶 first: it is the item a reader reaches for while scanning the list, and the only
              one here that is about WHERE the row sits rather than what happens to it. */}
          <button className="ctx-item" role="menuitem"
            onClick={() => { void togglePin(menu.sid, !menuSession?.pinned); setMenu(null) }}>{menuSession?.pinned ? '取消置顶' : '置顶'}</button>
          {/* Rename sits right after 置顶: it is the second thing a reader reaches for while
              scanning this list, and it used to be buried under the two developer-facing entries
              (打开会话目录 / 复制 session id), which are exactly what a reader does least often.
              It is the one item the 「进行中」 group's copy of a row does not offer: that copy
              does not host the title editor (see sessionRow's `overview`), and an item that
              opened a box somewhere else — or nowhere at all, when the row's own group is folded
              — would be a promise the menu cannot keep. */}
          {menu.noRename ? null : (
            <button className="ctx-item" role="menuitem" onClick={() => { setEditingId(menu.sid); setEditTitle(menuSession?.title || ''); setMenu(null) }}>重命名</button>
          )}
          {/* Memory consolidation is a property of the conversation, not of this window:
              the flag sits in meta.json and every entry point reads it. A session a
              subsystem owns (a remote execution) is fixed at skipped — the item says why
              instead of pretending the choice exists. */}
          <button className="ctx-item" role="menuitem" disabled={!!menuSession?.kind}
            title={menuSession?.kind ? '远端执行的会话固定不参与记忆整理' : '后台整理不读这个会话；随时恢复'}
            onClick={() => { void toggleSkipDream(menu.sid, !menuSession?.skipDream); setMenu(null) }}>
            {menuSession?.skipDream ? '恢复记忆整理' : '跳过记忆整理'}
          </button>
          <button className="ctx-item" role="menuitem" onClick={() => { void openChain(menu.sid, menuSession?.title || '会话') }}>回退链…</button>
          <button className="ctx-item" role="menuitem" onClick={() => { AgentService.OpenSessionDir(menu.sid).catch(() => {}); setMenu(null) }}>打开会话目录</button>
          {/* No 「已复制」 flash: the menu is gone by the time the promise settles, and the click
              closing it IS the acknowledgement — the same bargain the titlebar's affordance made.
              copyText, not navigator.clipboard: this page is not a secure context, and the bare call
              reads as a no-op there (the clipboard stayed empty — see lib.ts). */}
          <button className="ctx-item" role="menuitem"
            onClick={() => { copyText(menu.sid); setMenu(null) }}>复制 session id</button>
          <button className="ctx-item danger" role="menuitem" disabled={runningSet.has(menu.sid)}
            title={runningSet.has(menu.sid) ? '会话正在运行，请先停止这一轮' : undefined}
            onClick={() => { setConfirmDel({ sid: menu.sid, title: menuSession?.title || '', cron: menuSession?.cronCount || 0, worktreePath: menuSession?.worktreePath || '', alsoWorktree: false }); setMenu(null) }}>删除</button>
        </div>
      )}
      {actionNotice && <div className="app-toast" role="status" aria-live="polite">{actionNotice}</div>}
      {projectMenu && (
        <div className="ctx-menu" role="menu" ref={clampMenu(projectMenu.x, projectMenu.y)} style={{ left: projectMenu.x, top: projectMenu.y }}>
          <button className="ctx-item" role="menuitem"
            onClick={() => {
              const p = projects.find((x) => x.id === projectMenu.id)
              if (p) { setEditingProject({ id: p.id, name: p.name }); setProjectNotice(null) }
              setProjectMenu(null)
            }}>重命名</button>
          <button className="ctx-item" role="menuitem"
            onClick={() => openProjectEditor(projects.find((x) => x.id === projectMenu.id))}>编辑目录…</button>
          <button className="ctx-item danger" role="menuitem"
            onClick={() => {
              const p = projects.find((x) => x.id === projectMenu.id)
              setConfirmDelProject({ id: projectMenu.id, name: p?.name || '项目', count: p?.sessionCount || 0 })
              setProjectMenu(null)
            }}>删除项目…</button>
        </div>
      )}
      {confirmDelProject && (
        <div className="confirm-overlay" onClick={() => setConfirmDelProject(null)}>
          <div className="confirm-box" onClick={(e) => e.stopPropagation()}>
            <div className="confirm-msg">删除项目「{confirmDelProject.name}」？</div>
            {/* What the user is agreeing to, in their own terms: the sessions are NOT deleted —
                they keep their workspace and become ordinary conversations again (§6.2). */}
            <div className="confirm-sub">
              {confirmDelProject.count > 0
                ? `项目里的 ${confirmDelProject.count} 个会话会保留下来（工作区不变），只是不再由项目统一管理。`
                : '该项目还没有会话。'}
              {' '}项目本身会被移除，此操作不可恢复。
            </div>
            {confirmDelProject.error ? <div className="confirm-error">⚠ {confirmDelProject.error}</div> : null}
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setConfirmDelProject(null)}>取消</button>
              <button className="btn danger" onClick={() => { const id = confirmDelProject.id; void deleteProject(id) }}>删除项目</button>
            </div>
          </div>
        </div>
      )}
      {projectForm && (
        <div className="confirm-overlay" onClick={() => setProjectForm(null)}>
          <div className="confirm-box project-form" onClick={(e) => e.stopPropagation()}>
            <div className="confirm-msg">{projectForm.mode === 'create' ? '新建项目' : '编辑项目'}</div>
            <div className="confirm-sub">项目是一组会话共用的工作区：主目录加若干附加目录，项目里所有会话都跟着它走。</div>

            <div className="form-row">
              <label className="form-label" htmlFor="proj-name">名字</label>
              <input id="proj-name" className="form-input" value={projectForm.name} placeholder="留空则取主目录的名字"
                onChange={(e) => setProjectForm({ ...projectForm, name: e.target.value, error: undefined })} />
            </div>

            <div className="form-row">
              <span className="form-label">主目录</span>
              <div className="form-path">
                <span className="form-path-value" title={projectForm.primary || undefined}>
                  <bdi>{projectForm.primary || '未选择'}</bdi>
                </span>
                <button className="roots-btn" onClick={() => void pickProjectPrimary()}>
                  {projectForm.primary ? '更换…' : '选择…'}
                </button>
              </div>
            </div>

            <div className="form-row">
              <span className="form-label">附加目录</span>
              <div className="form-roots">
                {projectForm.additional.length === 0
                  ? <div className="roots-empty">还没有附加目录</div>
                  : projectForm.additional.map((p) => (
                    <div key={p} className="roots-row">
                      <span className="roots-path" title={p}><bdi>{p}</bdi></span>
                      <button className="roots-btn"
                        onClick={() => setProjectForm({
                          ...projectForm,
                          additional: projectForm.additional.filter((x) => x !== p),
                          error: undefined,
                        })}>移除</button>
                    </div>
                  ))}
                <button className="roots-add" onClick={() => void addProjectRoots()}>＋ 添加目录</button>
              </div>
            </div>

            {projectForm.error ? <div className="confirm-error">⚠ {projectForm.error}</div> : null}
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setProjectForm(null)}>取消</button>
              <button className="btn" disabled={!projectForm.primary} onClick={() => void saveProject()}>保存</button>
            </div>
          </div>
        </div>
      )}
      {worktreeForm && (
        <WorktreeForm form={worktreeForm} busy={worktreeBusy} error={worktreeError}
          onChange={patchWorktree} onPickDir={() => void pickWorktreeDir()}
          onSubmit={() => void createWorktree()} onClose={() => setWorktreeForm(null)} />
      )}
      {confirmDel && (
        <div className="confirm-overlay" onClick={() => setConfirmDel(null)}>
          {/* The box TAKES FOCUS (see confirmBoxRef): Enter has to mean 「确认」 here, and a box that
              leaves the caret in the composer would send a message instead — which is exactly where
              the caret is when ⌘⇧⌫ is pressed. tabIndex={-1} makes a div focusable without putting it
              in the Tab order. */}
          <div className="confirm-box" role="dialog" aria-label="删除会话" tabIndex={-1} ref={confirmBoxRef}
            onClick={(e) => e.stopPropagation()}
            onKeyDown={(e) => {
              // IME composition keys belong to the candidate window, as everywhere else in the app.
              if (imeActive(e)) return
              if (e.key === 'Enter') { e.preventDefault(); void confirmDelete(confirmDel.sid, !!confirmDel.alsoWorktree) }
            }}>
            <div className="confirm-msg">删除会话「{confirmDel.title || '未命名会话'}」？</div>
            {confirmDel.cron ? (
              <div className="confirm-sub">这个会话的 {confirmDel.cron} 个定时任务也会一并删除。</div>
            ) : null}
            {/* The worktree half is offered ONLY for a session that has a checkout of ours, and it
                starts unchecked: the conversation is the thing being deleted, the directory is an
                extra decision. That is also why it lives in this box rather than in the row menu. */}
            {confirmDel.worktreePath ? (
              <label className="confirm-check">
                <input type="checkbox" checked={!!confirmDel.alsoWorktree}
                  onChange={(e) => setConfirmDel({ ...confirmDel, alsoWorktree: e.target.checked, error: undefined })} />
                <span className="confirm-check-text">
                  同时删掉它的 worktree 目录
                  <code>{confirmDel.worktreePath}</code>
                  <span className="confirm-check-note">分支会留着；有未提交的改动就删不了</span>
                </span>
              </label>
            ) : null}
            <div className="confirm-sub">此操作不可恢复。</div>
            {confirmDel.error ? <div className="confirm-error">⚠ {confirmDel.error}</div> : null}
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setConfirmDel(null)}>取消</button>
              <button className="btn danger" onClick={() => { const c = confirmDel; void confirmDelete(c.sid, !!c.alsoWorktree) }}>删除</button>
            </div>
          </div>
        </div>
      )}
      {searchPalette !== null && (
        <SearchPalette key={searchPalette} initialTab={searchPalette}
          sessions={allSessions} projects={projects} activeId={currentId}
          waitingOf={waitingOf} running={runningSet}
          sessionId={currentId} gitStatus={tree.gitStatus}
          onPickSession={pickSession} onPickProject={pickProject} onPickFile={openSearchedFile}
          onClose={() => setSearchPalette(null)} />
      )}
      {modelPalette && (
        <ModelPalette providers={providers} activeProvider={providerName}
          initialQuery={modelPalette.initialQuery}
          onPick={switchProvider} onClose={closeModelPalette} />
      )}
      {shortcutsOpen && (
        <div className="confirm-overlay" onClick={() => setShortcutsOpen(false)}>
          <div className="confirm-box shortcuts-box" onClick={(e) => e.stopPropagation()}>
            <div className="confirm-msg">快捷键</div>
            {/* The rows scroll, the title and the 关闭 button do not: every binding in the app is in
                here, so the sheet outgrows a short window — and a 关闭 that has scrolled away is the
                one control the reader needs to leave. */}
            <div className="shortcut-body">
              <div className="shortcut-section">全局</div>
              <div className="shortcut-row"><kbd>{MOD_KEY} /</kbd><span>聚焦输入框</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} = / {MOD_KEY} -</kbd><span>放大 / 缩小字号（{MOD_KEY} 0 复位；焦点在终端内调终端字号，否则调阅读字号）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ,</kbd><span>打开设置（设置页里按 Esc 返回会话）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} N</kbd><span>新建会话（当前会话属于项目时，就在该项目里新建）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ N</kbd><span>新建会话（不属于任何项目，侧栏停在新建的那一行）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ ⌫</kbd><span>删除当前会话（先弹确认框，按 Enter 确认）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} K</kbd><span>搜索：会话、项目、文件一个框（Tab 切换分组，回车打开当前行）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} P</kbd><span>搜索框打开在「项目」分组（回车打开该项目最近的会话，没有就新建）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} O</kbd><span>搜索框打开在「文件」分组（模糊匹配工作区里的文件名或路径，回车打开预览）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ ↑ / ↓</kbd><span>加高 / 变矮输入框（在输入框里按）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ J</kbd><span>跳到下一个等待审批/提问或未读的会话</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ H</kbd><span>回退链（本会话的可回退点）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ M</kbd><span>语音输入：开始 / 结束录音（文字进输入框，不自动发送）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} B</kbd><span>折叠 / 展开侧栏</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} E</kbd><span>文件树（右侧的工作区目录；点一个文件就在会话这一列打开它）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} J</kbd><span>终端面板（右侧的后台命令实时画面）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ B</kbd><span>内置浏览器面板（展开 / 收起）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} [ / ]</kbd><span>加宽 / 缩窄右侧当前面板（文件树、预览、终端、浏览器……）</span></div>
              <div className="shortcut-row"><kbd>{IS_MAC ? `${MOD_KEY} T` : `${MOD_KEY} ⇧ T`}</kbd><span>在当前会话新建辅助终端标签（终端面板打开时生效）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ⇧ [ / ]</kbd><span>切换上一个 / 下一个终端标签（焦点在终端内时也支持 {MOD_KEY} ⇧ ← / → 与 {MOD_KEY} 1~9）</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} F / 点击</kbd><span>终端内查找；按住 {MOD_KEY} 点击链接打开浏览器，点击文件路径（支持 :行号）直达预览</span></div>
              <div className="shortcut-row"><kbd>{MOD_KEY} ?</kbd><span>显示本快捷键列表</span></div>
              <div className="shortcut-section">旁路面板 / diff / 文件预览</div>
              <div className="shortcut-row"><kbd>{MOD_KEY} F</kbd><span>在本页查找（Enter / Shift+Enter 上下，Esc 关闭）</span></div>
              <div className="shortcut-section">消息区（聚焦时）</div>
              <div className="shortcut-row"><kbd>G</kbd><span>跳到最新消息</span></div>
              <div className="shortcut-row"><kbd>gg</kbd><span>回到顶部</span></div>
              <div className="shortcut-row"><kbd>Ctrl U / D</kbd><span>上 / 下翻半页（焦点在消息区或输入框时都生效）</span></div>
              <div className="shortcut-row"><kbd>Y / A / N</kbd><span>审批等待中的权限卡片（允许一次 / 本会话都允许 / 拒绝）</span></div>
            </div>
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setShortcutsOpen(false)}>关闭（Esc）</button>
            </div>
          </div>
        </div>
      )}
      {reminderModal && (
        <div className="confirm-overlay" onClick={() => setReminderModal(null)}>
          <div className="confirm-box" onClick={(e) => e.stopPropagation()}>
            <div className="confirm-msg">系统提醒</div>
            <div className="reminder-modal-body">{reminderModal}</div>
            <div className="confirm-actions">
              <button className="btn ghost" onClick={() => setReminderModal(null)}>关闭（Esc）</button>
            </div>
          </div>
        </div>
      )}
      {turnDiff ? <TurnDiffOverlay sessionId={turnDiff.sessionId} turn={turnDiff.turn} paths={turnDiff.paths}
        onClose={() => setTurnDiff(null)} /> : null}
      {chain ? <RewindChainOverlay turns={chain.turns} title={chain.title} position={chain.position ?? -1}
        blocked={chain.blocked}
        onPick={(turn) => { const sid = chain.sid; setChain(null); void openRewindCard(sid, turn) }}
        onClose={() => setChain(null)} /> : null}
      {/* Last, so it is above the floating chat surfaces as well as over them by z-index (see
          settings.css): a settings page opened while one of them was up must still be the page
          on screen, and it must be the page the keyboard belongs to.

          Rendered only while it is the current view — unlike the chat view, which is hidden
          rather than unmounted. Nothing here is worth keeping across a visit, and a fresh read
          of the schema on the way in is exactly what makes the values on screen the values in
          the file. */}
      {view === 'settings' ? <SettingsPage onBack={() => setView('chat')} onSaved={onSettingsSaved} /> : null}
      {view === 'remote' ? <RemotePage onBack={() => setView('chat')} /> : null}
      {view === 'cron' ? (
        <CronPage
          jobs={cronJobs}
          targets={cronTargets}
          projects={projects}
          loading={cronLoading}
          scheduled={cronScheduled}
          selectedId={cronSelected}
          creating={cronCreating}
          notice={cronNotice}
          onBack={() => setView('chat')}
          onSelect={(id) => { setCronSelected(id); setCronCreating(false); setCronNotice('') }}
          onNew={() => { setCronSelected(null); setCronCreating(true); setCronNotice('') }}
          onSaved={async (id) => {
            // Refresh FIRST, then select: the new job must be in the list when
            // the selection moves, or the form would flash the empty state.
            await refreshCron()
            setCronSelected(id)
            setCronCreating(false)
            void refreshCronTargets()
          }}
          onTogglePaused={(job) => void toggleCronJob(job)}
          onRunNow={(job) => void runCronNow(job)}
          onDelete={(job) => void deleteCronJob(job)}
        />
      ) : null}
    </div>
  )
}

function renderUserMessageText(text?: string) {
  if (!text) return null
  const tokens = parseDisplayTokens(text)
  if (tokens.length === 1 && tokens[0].type === 'text') return text
  return tokens.map((tok, i) => (
    tok.type === 'text' ? <Fragment key={i}>{tok.text}</Fragment> : (
      <span className="msg-quote" key={i}>
        {tok.source ? <span className="msg-quote-src">{tok.source}</span> : null}
        <span className="msg-quote-text">“{tok.snippet}”</span>
      </span>
    )
  ))
}

// humanize renders a token count as a compact human-friendly number, e.g.
// 128512 → "128.5K", 2000000 → "2M". Used for the context-ring tooltip.
// Token counts never reach the G scale (context windows max out around M), so
// only K/M are emitted; anything above M is shown verbatim as a fallback.
export default App
