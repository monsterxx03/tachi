// Transcript mutations: the pure half of the live view's message model.
//
// A live turn accumulates the same ordered `parts` array a rebuilt transcript has (see
// buildTurns), so both render through one model — these helpers are what a streaming event
// applies to it. They were lifted out of App.tsx because they hold no React state: reading
// or changing them should not mean reading a 2000-line component.

import { fileFromSendFileArgs, parsePlanArgs } from './lib'
import type { Message, Part } from './types'
import type { FileChangeVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

// ── Ordered turn parts ──────────────────────────────────────────────────────
// A live turn accumulates the SAME ordered `parts` array a rebuilt transcript
// has (see buildTurns): deltas extend the trailing part of their own kind, a
// tool start appends a part, its result closes that part. Without this the
// live view sorted everything into fixed buckets (all tools, then all text),
// so a multi-step turn rendered in the wrong order until a restart rebuilt it.
export function appendPartDelta(m: Message, type: 'thinking' | 'text', delta: string): Message {
  if (!delta) return m
  const parts = [...(m.parts || [])]
  const last = parts[parts.length - 1]
  if (last && last.type === type) parts[parts.length - 1] = { ...last, text: (last.text || '') + delta }
  else parts.push({ type, text: delta })
  return { ...m, parts }
}

export function pushPart(m: Message, p: Part): Message {
  return { ...m, parts: [...(m.parts || []), p] }
}

// reconcileParts replaces a live card's parts with the ones the RECORD holds, once its turn is
// over (the backend re-reads the turn and pushes it — see desktop/agent_turn.go emitTurnRecords).
//
// The record is the authority: one dropped live event otherwise leaves a card 执行中 forever, and
// whatever the record would have turned it into (an attachment card, a diff) never appears. Three
// things the record does NOT hold survive from the live side:
//   - a notice (auto-compaction's one-line event, drawn but not recorded);
//   - the ⚠ line a failed turn appends (the record has no failure of its own to show);
//   - each call's measured duration and the card's open state (diffOpen) — a reader who unfolded a
//     diff must not have it close under them a second later.
export function reconcileParts(live: Message, recorded: Message): Message {
  const before = live.parts || []
  const known = new Map<string, Part>()
  for (const p of before) {
    if (p.type === 'tool' && p.toolCallId) known.set(p.toolCallId, p)
  }
  const parts: Part[] = (recorded.parts || []).map((p) => {
    if (p.type !== 'tool' || !p.toolCallId) return p
    const old = known.get(p.toolCallId)
    if (!old) return p
    return { ...p, durationMs: old.durationMs, diffOpen: old.diffOpen, expand: old.expand ?? p.expand }
  })
  for (const p of before) {
    if (p.type === 'notice') parts.push(p)
    if (p.type === 'text' && (p.text || '').startsWith('⚠ ')) parts.push(p)
  }
  return {
    ...live, parts,
    ts: live.ts || recorded.ts,
    turn: live.turn ?? recorded.turn,
    changes: live.changes ?? recorded.changes,
    recordIndex: recorded.recordIndex ?? live.recordIndex,
  }
}

// finishToolPart closes the call a result belongs to (see matchToolPart for how "belongs to" is
// decided).
export function finishToolPart(m: Message, toolCallId: string, name: string, summary: string, ok: boolean, durationMs?: number): Message {
  const parts = [...(m.parts || [])]
  const i = matchToolPart(parts, toolCallId, name)
  if (i >= 0) parts[i] = { ...parts[i], summary, ok, done: true, durationMs }
  return { ...m, parts }
}

// matchToolPart answers the one question every tool event asks: WHICH card is this about?
//
// The tool call's own ID when the event carries one, and — only for an event that has none — the
// newest unfinished card of the same name. The id is what makes it correct, because a parallel
// burst arrives as all the STARTS first and all the ARGS after them: the response streams four
// tool-call blocks (the consumer emits a start per block, see stream_consumer.go), and the executor
// emits the args when it is about to run them (executeToolCallsParallel does it as one phase). A
// name match therefore put every arg on the NEWEST card — of four parallel `SubAgent` calls the
// first three stayed 「执行中…」 with no args, and the fourth showed the last one's (issue #39). The
// name rule stays as the fallback for an event without an id (nothing sends one today; it keeps a
// missing field from silently dropping the update).
function matchToolPart(parts: Part[], toolCallId: string, name: string): number {
  if (toolCallId) {
    const i = parts.findIndex((p) => p.type === 'tool' && p.toolCallId === toolCallId)
    if (i >= 0) return i
  }
  for (let i = parts.length - 1; i >= 0; i--) {
    const p = parts[i]
    if (p.type === 'tool' && !p.done && p.name === name) return i
  }
  return -1
}

// finishNotice completes the newest in-flight notice (auto-compaction pushes one
// when it starts and fills in its outcome here). A notice that never had a start
// — the window was opened while a compaction was already running — is appended
// as an already-finished one rather than dropped.
//
// action is what clicking the finished line opens (see Part.action): a side-channel command's
// anchor passes 'oneoff' so the line leads to the run's process, while a compaction notice
// passes nothing and stays an ordinary line.
export function finishNotice(m: Message, label: string, summary?: string, action?: Part['action']): Message {
  const parts = [...(m.parts || [])]
  for (let i = parts.length - 1; i >= 0; i--) {
    if (parts[i].type === 'notice' && parts[i].done === false) {
      parts[i] = { ...parts[i], label, summary, done: true, action: action ?? parts[i].action }
      return { ...m, parts }
    }
  }
  return { ...m, parts: [...parts, { type: 'notice', label, summary, done: true, action }] }
}

// updateToolPart fills in the human-readable title/args (and the derived change) for
// the newest in-flight call, pushed by the separate agent:tool event. That event
// fires twice — once when the model starts the call (args still empty) and once with
// the complete arguments right before execution — so the second patch is what
// actually brings the diff in.
export function updateToolPart(m: Message, toolCallId: string, name: string, title: string, args: string, change?: FileChangeVO | null): Message {
  const parts = [...(m.parts || [])]
  const i = matchToolPart(parts, toolCallId, name)
  if (i >= 0) parts[i] = { ...parts[i], title, args, change: change ?? parts[i].change }
  return { ...m, parts }
}

// setPartDiffs sets diffOpen on every diff-carrying part of ONE message: the turn
// footer's chip opens/closes the whole turn at once. value undefined = toggle each
// part on its own current state... which is why the chip passes an explicit value.
export function setPartDiffs(m: Message, value: boolean): Message {
  return {
    ...m,
    parts: (m.parts || []).map((p) => (p.type === 'tool' && p.change ? { ...p, diffOpen: value } : p)),
  }
}

// togglePartDiff flips one card's diff (the per-card entry).
export function togglePartDiff(m: Message, index: number): Message {
  return {
    ...m,
    parts: (m.parts || []).map((p, i) => (i === index && p.type === 'tool' ? { ...p, diffOpen: !p.diffOpen } : p)),
  }
}

// turnDiffStat aggregates a turn's changes for the footer chip: files deduped by path
// (the same file edited twice counts once), fragment line counts summed, and whether
// the turn ran shell commands at all — whose changes never show up in a diff derived
// from tool arguments.
export function turnDiffStat(parts: Part[] | undefined): { files: number; added: number; removed: number; shell: boolean; paths: string[] } {
  const byPath = new Map<string, { added: number; removed: number }>()
  let shell = false
  for (const p of parts || []) {
    if (p.type !== 'tool') continue
    if (p.name === 'Bash') shell = true
    if (!p.change || !p.done || !p.ok) continue
    const cur = byPath.get(p.change.path) || { added: 0, removed: 0 }
    byPath.set(p.change.path, { added: cur.added + (p.change.added || 0), removed: cur.removed + (p.change.removed || 0) })
  }
  let added = 0
  let removed = 0
  for (const v of byPath.values()) {
    added += v.added
    removed += v.removed
  }
  return { files: byPath.size, added, removed, shell, paths: [...byPath.keys()] }
}

// closeOpenToolParts marks every unfinished call as aborted — used when a turn
// is stopped/errors and no tool_result will ever arrive.
export function closeOpenToolParts(parts: Part[] | undefined, summary: string): Part[] {
  return (parts || []).map((p) => (p.type === 'tool' && !p.done ? { ...p, ok: false, done: true, summary } : p))
}

export function lastRunningAssistantIndex(list: Message[]): number {
  for (let i = list.length - 1; i >= 0; i--) {
    if (list[i].role === 'assistant' && list[i].running) return i
  }
  return -1
}

// lastAssistantIndex is the newest assistant message: "the latest turn" as the transcript sees
// it. It decides which footer carries the whole-working-tree review entry (评审所有改动), whose
// subject is the tree as it is NOW — so it belongs to the turn just watched, not to every turn in
// the history. Deliberately not "the newest turn WITH a checkpoint": reviewing the working tree
// needs none, and a session without checkpoints must still get the entry.
export function lastAssistantIndex(list: Message[]): number {
  for (let i = list.length - 1; i >= 0; i--) {
    if (list[i].role === 'assistant') return i
  }
  return -1
}

// ── Turn view: the process fold ─────────────────────────────────────────────
//
// A long turn renders one row per part (thinking, tool card, intermediate text), so a
// 30-step turn is 30 rows of skeleton. The noise is the ROW COUNT — every part is already
// collapsed on its own (ThinkingPart defaults to collapsed, ToolCard to folded) — so the
// conversation folds a turn's PROCESS into one strip and keeps its CONCLUSION visible.
// What must never be hidden stays outside the fold: the call a permission card is parked on,
// the call an AskUserQuestion form is waiting on, explicit user-requested expansions (`/sh`),
// and notices. Failed calls stay folded inside the process timeline (while the strip surfaces
// their count) so expanding the strip reveals which steps failed without cluttering the turn.
//
// A DELIVERED attachment is not process either, and unlike the rest it does not stay in its
// own place: a call that handed a file over IS the file card, so it is pinned to the turn's
// TAIL (App renders view.attachments after the conclusion). A file the agent sent is the
// point of the turn, not a step of it — behind the fold it did not merely collapse, it was
// never in the DOM at all, so the reader had to open the process row to find what they asked
// for. It is also NOT rendered inside the timeline: the strip stands in for the process, and
// one card must never appear twice on one turn.
//
// Rendering the timeline is still TurnPart's job: the one-off panel replays the same parts
// and exists to show them all, so the fold belongs to the conversation, not to the part
// renderer. This helper only decides WHAT is visible, and it is pure so both render paths
// (live and rebuilt) share it.
// See docs/2026-09-13-desktop-transcript-density-design.md.

export interface IndexedPart {
  part: Part
  index: number
}

// ProcessSummary counts a turn's process. Every field is derived from the parts alone —
// never from prose, and never from a model call: a summary that needed an API call would
// cost a request per turn and could disagree with the history after a reload.
export interface ProcessSummary {
  steps: number // tool calls
  thinking: number // thinking blocks
  notes: number // intermediate prose folded away (not the conclusion)
  failed: number // tool calls that did not succeed
  files: number // ReadFile
  edits: number // EditFile / WriteFile
  sent: number // SendFile — shown at the turn's tail, so the row must not call them 其它
  commands: number // Bash
  searches: number // Grep / Glob / WebSearch / WebFetch / MCP search
  browsers: number // BrowserOpen / BrowserSnapshot / BrowserAct / BrowserTabs / BrowserWait / BrowserEval
  computers: number // ComputerListWindows / ComputerSnapshot / ComputerAct
  other: number // everything else (SubAgent, SavePlan, Skill, …)
}

// LiveStep is the call a running turn is executing RIGHT NOW: what the strip reports while
// the turn is in flight, so "still working" is visible without watching cards scroll by.
export interface LiveStep {
  name: string
  title?: string
  // step is its ordinal among the turn's tool calls (第 N 步) — with the finished ones
  // counted, because the reader is following the turn, not a card.
  step: number
}

export interface TurnView {
  summary: ProcessSummary
  // folded: what the strip hides until the reader opens it.
  folded: IndexedPart[]
  // exposed: parts that stay visible whether or not the strip is open.
  exposed: IndexedPart[]
  // attachments: the turn's delivered files (a SendFile call), to be rendered as a group at
  // the turn's TAIL — after the conclusion, in the order they were sent. Never in `folded`
  // (see the header comment) and never in the timeline.
  attachments: IndexedPart[]
  // plans: the latest snapshot per plan key saved in this turn, rendered inline after the
  // conclusion rather than hidden behind the process fold.
  plans: IndexedPart[]
  // conclusion: the turn's LAST prose — the answer, always visible.
  conclusion: IndexedPart | null
  // live: the call running right now, or null (finished, between calls, or parked on a form).
  live: LiveStep | null
  // unfinished: how many of the turn's tool calls are still running. `live` names the NEWEST one,
  // and one name alone reads as "this is the only thing happening" — a model that opens a batch of
  // parallel calls is running several at once (see processLiveText).
  unfinished: number
  // phase: what the MODEL itself is doing, read from the turn's TRAILING part. The strip reports
  // it while a turn runs with no tool in flight (see processLiveText): a turn that has only
  // streamed prose has no call to name, and "the answer is being written" is its whole status
  // then. '' when the turn has produced nothing yet.
  phase: 'thinking' | 'writing' | ''
}

export interface TurnViewOptions {
  // The tool call(s) a permission card is parked on (matched by call id).
  permissionToolCallId?: string
  permissionToolCallIds?: string[]
  // An AskUserQuestion form is waiting for an answer.
  pendingAsk?: boolean
}

export function turnView(parts: Part[] | undefined, opts: TurnViewOptions = {}): TurnView {
  const list = parts || []

  let conclusionIndex = -1
  for (let i = list.length - 1; i >= 0; i--) {
    if (list[i].type === 'text') {
      conclusionIndex = i
      break
    }
  }
  // The newest unfinished call: it supplies the strip's LIVE line ("正在 X · 第 N 步"), but it is
  // NOT exposed. An exposed running card was the P1 stopgap (with no live row, it was the only
  // thing answering "is it still working?"), and it cost a row that appeared and vanished once
  // per step — the turn's prose jumped down and back up as each call started and finished. The
  // live row says the same thing in place, and a reader who wants the card itself opens the
  // timeline, where it stays put and updates in place.
  let runningIndex = -1
  for (let i = list.length - 1; i >= 0; i--) {
    if (list[i].type === 'tool' && !list[i].done) {
      runningIndex = i
      break
    }
  }
  let askIndex = -1
  if (opts.pendingAsk) {
    askIndex = list.findIndex((p) => p.type === 'tool' && p.name === 'AskUserQuestion' && !p.done)
  }
  // Calls parked on a permission card are WAITING, not running: their cards are replaced by forms
  // (which say so themselves), and the live row must not claim they are 正在执行.
  const parkedIndices = new Set<number>()
  const parkedIds = new Set<string>()
  if (opts.permissionToolCallId) parkedIds.add(opts.permissionToolCallId)
  for (const id of opts.permissionToolCallIds || []) {
    if (id) parkedIds.add(id)
  }
  if (parkedIds.size > 0) {
    list.forEach((p, idx) => {
      if (p.type === 'tool' && p.toolCallId && parkedIds.has(p.toolCallId)) parkedIndices.add(idx)
    })
  }

  const summary: ProcessSummary = { steps: 0, thinking: 0, notes: 0, failed: 0, files: 0, edits: 0, sent: 0, commands: 0, searches: 0, browsers: 0, computers: 0, other: 0 }
  const folded: IndexedPart[] = []
  const exposed: IndexedPart[] = []
  const attachments: IndexedPart[] = []
  const plansByKey = new Map<string, IndexedPart>()
  let live: LiveStep | null = null
  let unfinished = 0

  list.forEach((part, index) => {
    const parsedPlan = savedPlanPart(part) ? parsePlanArgs(part.args) : null
    if (parsedPlan) {
      // Keep only the newest snapshot per plan key within this single turn and leave
      // it out of the process strip so plan updates don't inflate step counts.
      plansByKey.set(parsedPlan.key, { part, index })
      return
    }
    if (part.type === 'tool') {
      summary.steps++
      if (!part.done) unfinished++
      if (index === runningIndex && !parkedIndices.has(index) && index !== askIndex) {
        live = { name: part.name || '', title: part.title, step: summary.steps }
      }
      if (part.done && !part.ok) summary.failed++
      countTool(summary, part.name || '')
    } else if (part.type === 'thinking') {
      summary.thinking++
    } else if (part.type === 'text') {
      summary.notes++
    }

    // A call that HANDED A FILE OVER is not process: the card is what the reader asked for, so it
    // goes to the tail group instead of the fold. The predicate is deliberately the renderer's own
    // (TurnPart draws a FileCard for exactly these), which is why a FAILED send stays put as a
    // failure card — it delivered nothing — and a call whose args do not parse stays a tool card.
    if (deliveredAttachment(part)) {
      attachments.push({ part, index })
      return
    }

    // A call the USER asked for (`expand`, see Part.expand — the desktop's /sh) is not process:
    // its output IS the answer, so it belongs on screen, not behind the strip's row. This is the
    // half that was missing: the hint only ever opened the CARD, and a card folded into a closed
    // strip is never drawn at all — which is why /sh looked like nothing but 「1 步」.
    //
    // The consequence for a command-only turn is deliberate: with nothing left folded the strip
    // does not render at all (see App's `view.folded.length > 0`), so a /sh turn shows the card
    // and no summary row above it. While it runs the strip is still the status line.
    const staysVisible =
      part.type === 'notice' ||
      (part.type === 'tool' && part.expand === true) ||
      index === conclusionIndex ||
      index === askIndex ||
      parkedIndices.has(index)
    if (staysVisible) exposed.push({ part, index })
    else folded.push({ part, index })
  })

  // A folded prose part is a NOTE, never the conclusion; keep the count honest by
  // excluding the conclusion from it.
  if (conclusionIndex >= 0) summary.notes--

  let conclusion: IndexedPart | null = null
  if (conclusionIndex >= 0) {
    const at = exposed.findIndex((it) => it.index === conclusionIndex)
    conclusion = at >= 0 ? exposed.splice(at, 1)[0] : null
  }
  // The phase reads the TRAILING part: it is the last thing the model put on the wire, so a turn
  // whose newest part is prose is writing, one whose newest is reasoning is thinking, and one whose
  // newest is a finished call is back to generating ('' → 正在思考…, see processLiveText).
  const tail = list[list.length - 1]
  const phase: TurnView['phase'] = !tail ? '' : tail.type === 'thinking' ? 'thinking' : tail.type === 'text' ? 'writing' : ''
  const plans = Array.from(plansByKey.values())
  return { summary, folded, exposed, attachments, plans, conclusion, live, unfinished, phase }
}

// savedPlanPart reports whether a part is an active or successful SavePlan call carrying args.
// Failed SavePlan calls stay in the normal process timeline as failed tool steps.
export function savedPlanPart(part: Part): boolean {
  return part.type === 'tool' && part.name === 'SavePlan' && (!part.done || !!part.ok) && !!part.args
}

// deliveredAttachment reports whether a part IS the file card of a SendFile that succeeded.
function deliveredAttachment(part: Part): boolean {
  return part.type === 'tool' && part.name === 'SendFile' && !!part.done && !!part.ok
    && fileFromSendFileArgs(part.args || '') !== null
}

// countTool buckets a tool call for the strip's mix line. Unknown names (a new tool, an
// MCP server's) land in `other` rather than being dropped.
function countTool(s: ProcessSummary, name: string): void {
  switch (name) {
    case 'ReadFile':
      s.files++
      return
    case 'EditFile':
    case 'WriteFile':
      s.edits++
      return
    case 'SendFile':
      s.sent++
      return
    case 'Bash':
      s.commands++
      return
    case 'Grep':
    case 'Glob':
    case 'WebSearch':
    case 'WebFetch':
    case 'MCPSearchTools':
      s.searches++
      return
    case 'BrowserOpen':
    case 'BrowserSnapshot':
    case 'BrowserAct':
    case 'BrowserTabs':
    case 'BrowserWait':
    case 'BrowserEval':
      s.browsers++
      return
    case 'ComputerListWindows':
    case 'ComputerSnapshot':
    case 'ComputerAct':
      s.computers++
      return
  }
  if (name.startsWith('mcp__')) s.searches++
  else s.other++
}

// processSummaryLine renders the strip's middle: only the categories that happened.
export function processSummaryLine(s: ProcessSummary): string {
  const bits: string[] = []
  if (s.files) bits.push(`读了 ${s.files} 个文件`)
  if (s.edits) bits.push(`改了 ${s.edits} 个文件`)
  if (s.sent) bits.push(`发了 ${s.sent} 个文件`)
  if (s.commands) bits.push(`跑了 ${s.commands} 条命令`)
  if (s.searches) bits.push(`搜了 ${s.searches} 次`)
  if (s.browsers) bits.push(`操作了 ${s.browsers} 次浏览器`)
  if (s.computers) bits.push(`看了 ${s.computers} 次桌面`)
  if (s.other) bits.push(`其它 ${s.other}`)
  if (s.notes > 0) bits.push(`含 ${s.notes} 段过程说明`)
  return bits.join(' · ')
}

// processLiveState is the SWITCHING half of the strip's live row: what the turn is doing right
// now — which tool, and which step.
//
// It is split from the elapsed time because the two change on different clocks: the state on
// every thinking/tool transition (arbitrarily fast — the model can go 思考 → 工具 → 思考 faster
// than a reader can register a word), the clock once a second. The strip ROLLS the first and
// leaves the second in place (see RollingLine in components.tsx); one string for both would make
// the roll fire on a metronome.
//
// The strip is the only consumer: the composer's own status row reads AgentState (label/detail)
// from the backend, not this.
export function processLiveState(live: LiveStep): string {
  return `正在 ${live.name}${live.title ? ` · ${live.title}` : ''} · 第 ${live.step} 步`
}

// processLiveText is the strip's ONE status line while a turn runs: the call in flight when there
// is one, else what the model itself is doing.
//
// It is one line on purpose. The turn used to say it twice — this row, and a second row under the
// prose being written — and while a tool ran the two disagreed in wording (the strip named the
// call, the row below said 正在执行…) about the same fact, which reads as two different things
// happening. The row under the prose is gone; this is what replaced it (see AssistantBubble).
//
// Several calls in flight at once is its own case: naming the newest one alone ("正在 ReadFile")
// says the other three are not running, so the count takes over from the name.
export function processLiveText(live: LiveStep | null, phase: TurnView['phase'], unfinished: number): string {
  if (live && unfinished > 1) return `正在执行 ${unfinished} 个工具调用 · 第 ${live.step} 步`
  if (live) return processLiveState(live)
  return phase === 'writing' ? '正在回答…' : '正在思考…'
}

// answerTextOf is what 「复制回答」 copies: the model's own prose, in order, and nothing else — a
// tool call's arguments, its output and a notice are not the answer, and copying them alongside it
// is how "copy this for me" turns into a paste nobody wants. The parts are already the turn's
// ordered model output, so this is the reader's "what did it actually say".
export function answerTextOf(parts: Part[] | undefined): string {
  return (parts || [])
    .filter((p) => p.type === 'text' && p.text)
    .map((p) => (p.text || '').trim())
    .filter(Boolean)
    .join('\n\n')
}

// processStepLabel is the strip's leading count. A turn with only reasoning shows its
// thinking blocks instead of a meaningless "0 步".
export function processStepLabel(s: ProcessSummary): string {
  if (s.steps > 0) return `${s.steps} 步`
  if (s.thinking > 0) return `思考 ${s.thinking} 段`
  return ''
}

