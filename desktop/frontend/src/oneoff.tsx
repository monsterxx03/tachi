// The side-channel panel (third column): what a one-off run (/review, /commit) did, kept
// out of the conversation on purpose.
//
// The panel is a READER, not a second transcript. A record is replayed through the same
// messages (Go: buildSessionMessages) and the same parts (parts.tsx) the conversation uses,
// so a tool card here shows the same fragment diff and a reply the same markdown — there is
// no second rendering to keep in step.
//
// Design: docs/2026-09-12-desktop-oneoff-panel-design.md §5

import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { AgentService, type FilePreviewVO, type OneOffDetailVO, type OneOffVO, type TurnDiffVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import type { OneOffRun } from './agentEvents'
import { buildTurns, copyText, fmtTime, imeActive, panelRoom as panelRoomFor, clampPanelWidth as clampSharedWidth, stepPanelWidth } from './lib'
import { TurnPart } from './parts'
import { DiffFindingsPane } from './diff'
import { MarkdownBlock } from './markdown'
import { UserBubble } from './components'
import { CloseButton } from './viewer'
import { FindBar, FindButton, useFind } from './find'

// ONE_OFF_LIVE_POLL_MS is how often a RUNNING run's record is re-read. The record is written
// line by line as the run goes, so this is a read of a file that is still growing: fast
// enough to watch it work, slow enough that re-parsing a few hundred KB costs nothing.
const ONE_OFF_LIVE_POLL_MS = 1200

// The panel's width and its bounds. Mirrored by Go (desktop/uitheme.go's
// oneOffPanelMinWidth/MaxWidth), which refuses to store a width outside them — a preference
// file is editable by hand, and a number the layout cannot honour is worse than the default.
export const ONE_OFF_PANEL_DEFAULT_WIDTH = 420
export const ONE_OFF_PANEL_MIN_WIDTH = 320
const ONE_OFF_PANEL_MAX_WIDTH = 1000

// The room this panel may have, and the clamp applied to what it shows, are the SHARED right-column
// rule (lib.ts's panelRoom / clampPanelWidth): the file tree occupies the same edge with the same
// bargain, and two copies of "how much of the window is left" is how the two panels end up
// disagreeing about the conversation's floor.
const panelRoom = () => panelRoomFor(ONE_OFF_PANEL_MIN_WIDTH, ONE_OFF_PANEL_MAX_WIDTH)
const clampPanelWidth = (px: number, room: number) => clampSharedWidth(px, room, ONE_OFF_PANEL_MIN_WIDTH)

/** One ⌘[ / ⌘] step for the side-channel column (see lib.ts's stepPanelWidth). */
export function stepOneOffWidth(width: number, delta: number): number {
  return stepPanelWidth(width, delta, panelRoom(), ONE_OFF_PANEL_MIN_WIDTH)
}

// oneOffKindLabel names a run in the reader's words. The kind is the recorded one
// (review / review-round-N / commit), which is the same string the usage ledger uses.
export function oneOffKindLabel(kind: string): string {
  const rounds = /^review-round-(\d+)$/.exec(kind)
  if (rounds) return `评审 第 ${rounds[1]} 轮`
  if (kind === 'review') return '评审'
  if (kind === 'commit') return '提交'
  return kind
}

// oneOffRunningLabel is what a turn's status line says while a side-channel run is working.
//
// Such a run streams nothing into the transcript, so the bubble that announced it holds no
// parts and would report the generic 「正在思考…」 for its whole (long) life — wrong about what
// is happening, and worrying when the panel is not even open. The command name is the one
// thing the placeholder knows, so it is what decides the words here; an unknown kind returns
// "" and the caller falls back to the generic line.
export function oneOffRunningLabel(kind?: string): string {
  if (!kind) return ''
  if (/^review(-round-\d+)?$/.test(kind)) return '评审中…'
  if (kind === 'commit') return '提交中…'
  return ''
}

// oneOffDoneLabel is the ONE LINE the conversation keeps about a side-channel run.
//
// A /commit run's line names the commit instead of saying "finished": the commit IS its
// result, and its panel holds only the process (which is also why a commit is the one run that
// does not open the panel by itself). Every other run points at the panel because there IS
// something to read there — findings, a report.
export function oneOffDoneLabel(run: OneOffRun): string {
  if (run.kind === 'commit') return commitDoneLabel(run)
  const what = oneOffKindLabel(run.kind) || '旁路运行'
  if (run.phase === 'error') {
    return run.interrupted ? `⏹ ${what}已停止 · 过程在右侧面板` : `⚠ ${what}失败：${run.error || '见日志'}`
  }
  const findings = run.findings ? ` · ${run.findings} 条意见` : ''
  return `⤴ ${what}已完成${findings} · 过程与报告在右侧面板`
}

// commitDoneLabel is a /commit run's result as one line: what it did to git, as far as the
// backend could read it. It says nothing about the panel — that is the line's own action.
function commitDoneLabel(run: OneOffRun): string {
  return commitOutcomeLine(run)
}

// commitOutcomeLine is the sentence above without the run around it: shared with the remote page,
// whose `oneoff` event carries the same facts (phase / commit / error / interrupted) and no panel
// to point at.
export function commitOutcomeLine(run: { phase: string; error?: string; interrupted?: boolean; commit?: OneOffRun['commit'] }): string {
  if (run.interrupted) return '⏹ 提交已停止'
  if (run.phase === 'error') return `⚠ 提交失败：${run.error || '见日志'}`
  const c = run.commit
  if (c?.committed) {
    // Multi-root: name each workspace (a root with nothing to commit is named
    // as such rather than hidden). Single root keeps the short hash + subject.
    if (c.roots && c.roots.length > 0) {
      const committed = c.roots.filter((r) => r.committed)
      const idle = c.roots.filter((r) => !r.committed).map((r) => r.label)
      const parts = committed.map((r) => `${r.label} ${r.hash || ''}${r.subject ? ' · ' + r.subject : ''}`.trim())
      let line = committed.length === 1 ? `⤴ 已提交 ${parts[0]}` : `⤴ 已提交 ${committed.length} 个工作区：${parts.join('；')}`
      if (idle.length > 0) line += `（${idle.join('、')} 没有新提交）`
      return line
    }
    return `⤴ 已提交 ${c.hash || ''}${c.subject ? ' · ' + c.subject : ''}`.trim()
  }
  if (c) return '⚠ 没有产生新提交（没有可提交的改动，或这次运行没有提交）'
  return '⤴ 提交已完成'
}

// oneOffRunLabel is the footer chip's state text for the turn a review was started from.
export function oneOffRunLabel(run: { findings: number; interrupted?: boolean }): string {
  if (run.interrupted) return '评审已停止 · 查看'
  return run.findings ? `已评审 ${run.findings} 条 · 查看` : '已评审 · 未报问题'
}

// oneOffLabel is one switcher entry: what it was, when it started, and the two facts a
// reader picks it by (which model, how many findings).
function oneOffLabel(it: OneOffVO, busy: boolean): string {
  const bits = [oneOffKindLabel(it.kind), fmtTime(it.startedAt) || '—']
  if (it.model) bits.push(it.model)
  if (it.findings) bits.push(`${it.findings} 条意见`)
  if (it.running && busy) bits.push('运行中')
  return bits.join(' · ')
}

export type OneOffApi = ReturnType<typeof useOneOffs>

// reportMissNote is what the 报告 pane says when the read produced no text. The kinds are the
// ones desktop/preview.go decides (the attachment card reads the same table), and the path
// travels with the sentence because "which file we were pointed at" is the fact a reader needs
// when it is not where the record said it would be.
function reportMissNote(vo: FilePreviewVO | null | undefined, file: string): string {
  if (!vo) return `报告读不出来：${file}`
  if (vo.kind === 'missing') return `报告还没写出来（磁盘上还没有这个文件）：${file}`
  if (vo.error) return `无法读取报告（${vo.error}）：${file}`
  if (!vo.previewable) return `报告是 ${vo.kind}，这里预览不了：${file}`
  return `报告是空的：${file}`
}

// OneOffFocus asks the panel to show a particular run: the footer chip's 查看 sends the review
// that belongs to its turn (reviewedMsg + which of the two entries), while a command anchor's
// 查看过程 sends no reviewedMsg and means "the run that just happened" (the newest). `at` makes
// two requests for the same run two requests, so the second click still acts.
export type OneOffFocus = { at: number; reviewedMsg?: string; whole?: boolean }

// OneOffTab is which pane the panel is showing. The findings/diff pane and the report pane
// exist for the runs that have them; a run that only produced prose shows 过程 alone.
export type OneOffTab = 'flow' | 'findings' | 'report'

// useOneOffs owns one session's side-channel runs: the list, which one is selected, and the
// selected run's replay. The list is refetched when the panel opens (a run may have
// finished while it was closed); switching runs loads a replay without touching the list,
// so the reader's place in the menu survives.
//
// focus asks the caller wants a run shown (see OneOffFocus): the newest when it names no review,
// else the newest run that records THAT review (a historical turn's chip must not open a later
// review of another turn). The panel deliberately keeps the reader's selection across a close
// and a reopen otherwise.
//
// A LIVE run is followed by polling its record rather than by consuming the run's events:
// the record is written as the run goes, it is the only source of content (the backend sends
// lifecycle facts only — see agentEvents.ts), and one reader cannot disagree with itself.
export function useOneOffs(sessionId: string, open: boolean, live: OneOffRun | null, focus: OneOffFocus | null = null) {
  const [items, setItems] = useState<OneOffVO[]>([])
  const [note, setNote] = useState('')
  const [selected, setSelected] = useState('')
  const [detail, setDetail] = useState<OneOffDetailVO | null>(null)
  const [listLoading, setListLoading] = useState(false)
  const [detailLoading, setDetailLoading] = useState(false)
  const [error, setError] = useState('')
  // tab: which pane is showing. It starts on 过程 (what the run DID); 意见 is a click on the tab.
  const [tab, setTab] = useState<OneOffTab>('flow')
  const [diff, setDiff] = useState<TurnDiffVO | null>(null)
  const [diffLoading, setDiffLoading] = useState(false)
  // Why the diff could not be read. Kept apart from `diff === null` because those are two
  // different facts — "no changes to show" and "the read failed" — and an empty pane cannot
  // tell the reader which one it is looking at.
  const [diffError, setDiffError] = useState('')
  // The report's text, tagged with the run it was read for. The text is a FILE fetched by name,
  // and the 报告 pane stays open across a switch in the switcher — so a cache without the run's
  // key would print one run's report under another run's file line, and refuse to refetch.
  //
  // ONLY a read that produced text is stored. The report's PATH is recorded when the run STARTS
  // (it is what the round's prompt tells the model to write), so the pane is openable against a
  // file that does not exist yet — and "not there yet" is a fact about this moment, not about
  // the run. Storing it under the run's key would freeze the pane on that answer for good, since
  // the key is what the reads below read as "already have it".
  const [report, setReport] = useState<{ key: string; text: string } | null>(null)
  // Why a read produced no text, keyed the same way: the reason is the only thing that tells a
  // file that is not written yet, one that cannot be read and one that is genuinely empty apart
  // (the diff pane's diffError says the same thing on its own surface).
  const [reportMiss, setReportMiss] = useState<{ key: string; note: string } | null>(null)

  // selectedRef mirrors the selection so a reply can be matched against it: a load for a run
  // the reader has already left must not land on top of the new one (the poll makes this
  // reachable, not just the switching effect).
  const selectedRef = useRef('')
  selectedRef.current = selected

  const refresh = useCallback(async (sid: string, silent = false): Promise<OneOffVO[]> => {
    if (!sid) {
      setItems([]); setNote('还没有会话'); setSelected(''); setDetail(null)
      return []
    }
    // `silent` is what the live follow passes: it re-reads the list every second or so, and a
    // poll must not flip the panel back into its "读取中…" state each time.
    if (!silent) setListLoading(true)
    setError('')
    try {
      const res = await AgentService.ListOneOffs(sid)
      const list = res?.items || []
      setItems(list)
      setNote(res?.note || '')
      // Keep the reader's selection across a refresh; fall back to the newest run when it
      // is gone (or when this is the first open).
      setSelected((prev) => (prev && list.some((it) => it.name === prev) ? prev : (list[0]?.name || '')))
      return list
    } catch (e) {
      setItems([]); setNote(''); setError('读取旁路记录失败：' + String(e)); setSelected('')
      return []
    } finally {
      if (!silent) setListLoading(false)
    }
  }, [])

  // loadDetail reads one run. `silent` is what the live poll passes: a poll must not flip the
  // panel into its "读取记录中…" state once a second.
  const loadDetail = useCallback(async (name: string, silent = false) => {
    if (!name) return
    if (!silent) {
      setDetailLoading(true)
      setError('')
    }
    try {
      const d = await AgentService.LoadOneOff(sessionId, name)
      if (selectedRef.current === name) setDetail(d)
    } catch (e) {
      if (selectedRef.current === name) setError('读取旁路记录失败：' + String(e))
    } finally {
      if (!silent) setDetailLoading(false)
    }
  }, [sessionId])

  useEffect(() => {
    if (!open) return
    void refresh(sessionId)
  }, [open, sessionId, refresh])

  // "Show me this run": a review chip names the turn's review, a command anchor names nothing
  // and gets the newest run. Mount has no request yet, so a panel restored from the preference
  // keeps whatever it was showing.
  useEffect(() => {
    if (!focus) return
    if (!focus.reviewedMsg) {
      setSelected('')
      void refresh(sessionId)
      return
    }
    let alive = true
    void (async () => {
      const list = await refresh(sessionId, true)
      if (!alive) return
      const match = list.find((it) => it.reviewedMsg === focus.reviewedMsg && !!it.wholeTree === !!focus.whole)
      setSelected(match ? match.name : (list[0]?.name || ''))
    })()
    return () => { alive = false }
  }, [focus, sessionId, refresh])

  useEffect(() => {
    if (!open || !sessionId || !selected) {
      setDetail(null)
      return
    }
    void loadDetail(selected)
  }, [open, sessionId, selected, loadDetail])

  // A run started. The panel is opened BY that event, and the run's record FILE is created a
  // moment AFTER it (the backend emits "start" before it opens the recorder), so a list read at
  // this instant comes back empty. Nothing else on this panel re-reads the list while a run is
  // going — and with nothing selected there is no record to follow either, because the detail
  // poll asks for `selected` — so the whole run hides behind 「这个会话还没有旁路运行（评审、提交）」.
  // The live follow therefore watches the LIST as well as the record.
  //
  // seenNewest is the newest record the panel has already accounted for. At the start that is
  // whatever was newest THEN (not this run: its record does not exist yet), and a newest that
  // CHANGES is this run's record landing. Comparing names rather than times leaves the reader's
  // own pick from the switcher alone — nothing here drags them off a run they chose.
  const seenNewest = useRef('')
  useEffect(() => {
    if (!open || !live) return
    let first = true
    const attach = async () => {
      const list = await refresh(sessionId, true)
      const newest = list[0]?.name || ''
      if (first) {
        first = false
        seenNewest.current = newest
        if (newest) setSelected(newest)
      } else if (newest && newest !== seenNewest.current) {
        seenNewest.current = newest
        setSelected(newest)
      }
      // The record follows on its own poll: fast enough to watch the run work, slow enough that
      // re-reading a few hundred KB costs nothing.
      void loadDetail(selectedRef.current, true)
    }
    void attach()
    const t = window.setInterval(() => void attach(), ONE_OFF_LIVE_POLL_MS)
    return () => window.clearInterval(t)
  }, [open, live, sessionId, refresh, loadDetail])

  // It ended: one last read. The final poll may have caught the record mid-write, and the
  // tail of a run is exactly what a reader came for.
  const wasLive = useRef(false)
  useEffect(() => {
    if (!open) return
    if (wasLive.current && !live) {
      void refresh(sessionId)
      void loadDetail(selectedRef.current, true)
    }
    wasLive.current = !!live
  }, [open, live, sessionId, refresh, loadDetail])

  // Everything cached per run is tagged with the SESSION as well as the run — a record's name is
  // a timestamp within its session, so two sessions can hold the same one.
  const runKey = detail ? `${sessionId}/${detail.header.name}` : ''

  // The files a diff can be built from: the scope the run recorded. One key, so the effect
  // below cannot fire on every render — and so switching runs re-reads instead of showing the
  // previous run's diff.
  const pathsKey = useMemo(() => (detail?.header.paths || []).join('\n'), [detail])
  // The turn the review was scoped to, when the run recorded one: the pane must read the SAME
  // diff the reviewer read (that turn's own two trees), or a review of changes that were
  // committed — or deleted — since renders as an empty pane whose findings all look like they
  // name files the turn never touched.
  const runTurn = detail?.header.turn ?? 0
  // …and whether the run was scoped to the WHOLE working tree instead (评审所有改动). Then the
  // same rule points at the other diff: the tree against HEAD, which is what that reviewer read.
  // The two are asked through different entries on purpose — GetTurnChanges answers about a TURN
  // and will not widen to the whole tree under a turn's heading (see its comment).
  // A review with NO recorded scope at all is a typed /review: its prompt told the reviewer to run
  // `git diff HEAD`, so its subject IS the whole working tree — the same thing 评审所有改动 records.
  // Older records predate the whole_tree marker (and typed runs never wrote one), so the fallback
  // is decided here; without it the findings pane had no diff to anchor findings under and showed
  // an empty column.
  const isReview = !!detail && detail.header.kind.startsWith('review')
  const recordedWholeTree = !!detail?.header.wholeTree
  const wholeTree = recordedWholeTree || (isReview && runTurn === 0 && pathsKey === '')
  const diffRunRef = useRef('')
  const [diffNonce, setDiffNonce] = useState(0)
  useEffect(() => {
    if (tab !== 'findings' || !runKey) return
    const files = pathsKey ? pathsKey.split('\n') : []
    if (files.length === 0 && runTurn === 0 && !wholeTree) {
      setDiff(null)
      setDiffError('')
      diffRunRef.current = ''
      return
    }
    const key = `${runKey}\n${runTurn}\n${pathsKey}\n${wholeTree}\n${diffNonce}`
    if (diffRunRef.current === key) return
    diffRunRef.current = key
    let alive = true
    setDiffLoading(true)
    setDiffError('')
    const read = wholeTree
      ? AgentService.GetWorkingTreeChanges(sessionId)
      : AgentService.GetTurnChanges(sessionId, runTurn, files)
    read
      .then((d) => { if (alive) setDiff(d || null) })
      .catch((e) => {
        if (!alive) return
        setDiff(null)
        // Read back for the reader instead of dropping it: an empty pane and a failed read
        // look identical, and the reason is the only thing that tells them apart.
        setDiffError(String(e))
        diffRunRef.current = '' // a retry (reopening the pane) may try again
      })
      .finally(() => { if (alive) setDiffLoading(false) })
    return () => { alive = false }
    // `wholeTree` is in the deps even though it is derived from `detail` (as runKey and pathsKey
    // are): it decides WHICH entry is read, and the key below records that choice — a re-render
    // where only the flag changed would then read the wrong diff and cache it under a key that
    // looks right. Derived-so-it-cannot-change-alone is a coincidence, not a guarantee.
  }, [tab, sessionId, runKey, pathsKey, runTurn, wholeTree, diffNonce])

  // openReport shows the pane; readReport does the reading. The read is driven by the PANE and
  // not by the click: every fact that can change the answer — which run is selected, whether the
  // pane is showing, whether the run is still going — has to reach it, and a click is only one
  // of the ways in (switching runs while the pane is open is another).
  //
  // The values it needs arrive through refs: it is handed to a timer, and an identity that
  // changed on every polled record update would restart that timer every second.
  const runKeyRef = useRef('')
  runKeyRef.current = runKey
  const reportFileRef = useRef('')
  reportFileRef.current = detail?.header.report || ''
  // The read in flight, by run key: a click and the live follow must not both start one.
  const reportBusy = useRef('')

  const readReport = useCallback(async () => {
    const key = runKeyRef.current
    const file = reportFileRef.current
    if (!file || !key || reportBusy.current === key) return
    reportBusy.current = key
    try {
      const vo = await AgentService.PreviewFile(file, true)
      if (runKeyRef.current !== key) return // the reader moved to another run
      if (vo?.text) {
        setReport({ key, text: vo.text })
        setReportMiss(null)
        return
      }
      setReportMiss({ key, note: reportMissNote(vo, file) })
    } catch (e) {
      if (runKeyRef.current === key) setReportMiss({ key, note: `无法读取报告（${String(e)}）：${file}` })
    } finally {
      reportBusy.current = ''
    }
  }, [])

  // Showing the pane reads it — once when the run is over, and FOLLOWING it while the run goes:
  // the report is the round's last act, so a reader watching the pane should get it the moment
  // it lands instead of having to look again. `report?.key` is a dependency on purpose: clearing
  // the cache is what asks for a re-read, which is how ⟳ and a repeat click work.
  useEffect(() => {
    if (tab !== 'report' || !runKey || report?.key === runKey) return
    void readReport()
    if (!live) return
    const t = window.setInterval(() => void readReport(), ONE_OFF_LIVE_POLL_MS)
    return () => window.clearInterval(t)
  }, [tab, runKey, live, report?.key, readReport])

  // The tab's own click, and the 意见 pane's 「报告」 button. A report that had not been written
  // yet is retried rather than being answered from a cached "empty".
  const openReport = useCallback(() => {
    setReportMiss(null)
    setTab('report')
    void readReport()
  }, [readReport])

  // The panel's ⟳. An ⟳ that leaves a pane still saying 读取失败 is not a refresh: it drops what
  // was read and lets the effect above read it again.
  const reloadReport = useCallback(() => {
    setReport(null)
    setReportMiss(null)
    void readReport()
  }, [readReport])

  // Only the shown run's report, so keeping the pane open across a switch is safe: a key that
  // does not match means "not read yet" and the pane asks for it again — for the text and for
  // the reason there is none.
  const reportText = report && runKey && report.key === runKey ? report.text : null
  const reportNote = reportMiss && runKey && reportMiss.key === runKey ? reportMiss.note : null

  // Memoized: App destructures this object and derives a callback from it that reaches a
  // memoized message bubble, so a fresh identity on every render would break that memo and
  // re-render the whole transcript on every streaming delta.
  const refreshCurrent = useCallback(() => {
    void refresh(sessionId)
    if (selectedRef.current) void loadDetail(selectedRef.current)
    diffRunRef.current = ''
    setDiffNonce((n) => n + 1)
  }, [refresh, loadDetail, sessionId])
  return useMemo(() => ({
    items, note, selected, detail, listLoading, detailLoading, error, live,
    select: setSelected, refresh: refreshCurrent, tab, setTab, pathsKey, runTurn, wholeTree, diff,
    diffLoading, diffError, reportText, reportNote, openReport, reloadReport, runKey,
  }), [
    items, note, selected, detail, listLoading, detailLoading, error, live,
    refreshCurrent, tab, pathsKey, runTurn, wholeTree, diff, diffLoading, diffError, reportText, reportNote,
    openReport, reloadReport, runKey,
  ])
}

// OneOffPanel is the third column: the run's process, its findings against the diff they came
// from, and its report — three panes over one record, so the reader never has to hold two
// overlays in their head.
export function OneOffPanel({ api, workDir, busy, width, onResizeCommit, onSend, onRerun, onClose }: {
  api: OneOffApi
  // Resolves relative paths inside the replayed parts (markdown images, attachment cards).
  workDir: string
  // Whether the session is mid-turn right now. The backend's per-record "running" flag is
  // an mtime heuristic (a record has no end marker), so a run that finished seconds ago
  // still looks in-flight; the session's own state is the precise half of that pair.
  busy: boolean
  // The width the reader CHOSE, owned by App because it is persisted there
  // (desktop_ui.json). What the panel shows is derived from it — see shownWidth below.
  width: number
  // Called once when a drag ends (and on each arrow-key step): that is what gets written.
  onResizeCommit: (px: number) => void
  // Sends the picked findings to the agent as one ordinary user message — the panel's way
  // out, shared with the composer's own path.
  onSend?: (text: string) => void
  // Runs another review over the same scope (see DiffFindingsPane's onRerun). The turn, the
  // paths and the reviewed message come from the run's own record, which is what makes a re-run
  // from a historical entry as ordinary as one from the chip — and what keeps it reading the
  // same two trees when the changes it reviewed are no longer in the working tree. `wholeTree`
  // says the record's scope was the WORKING TREE rather than a turn, which is the one case where
  // re-running deliberately does NOT ask the same question: it re-reads the tree as it is now,
  // which is what that entry is for.
  onRerun?: (turn: number, paths: string[], reviewedMsg: string, wholeTree: boolean) => void
  onClose: () => void
}) {
  const { items, note, selected, detail, listLoading, detailLoading, error, live, select, refresh, tab, setTab, pathsKey, runTurn, wholeTree, diff, diffLoading, reportText, reportNote, openReport, reloadReport } = api
  const [copiedReport, setCopiedReport] = useState(false)
  useEffect(() => {
    if (!copiedReport) return
    const t = window.setTimeout(() => setCopiedReport(false), 1200)
    return () => window.clearTimeout(t)
  }, [copiedReport])
  // Whether this run recorded a scope at all: a TURN is a scope too — a turn whose changes came
  // from a shell command declared no paths, and saying "no file list was recorded" about it would
  // deny the review that just read it. A typed /review is the whole working tree, which the
  // fallback above in useOneOffs marks as wholeTree for both old and new records.
  const hasScope = pathsKey.length > 0 || runTurn > 0 || wholeTree
  // The pane's scroller doubles as the find root: the bar sticks to its top, and a jump scrolls
  // it rather than the window.
  const bodyRef = useRef<HTMLDivElement>(null)
  const find = useFind(bodyRef)
  // The replay is rebuilt from the record's messages — the same input shape the transcript
  // feeds buildTurns, so the turns and their parts are the conversation's own.
  const turns = useMemo(() => (detail?.messages ? buildTurns(detail.messages) : []), [detail])
  // The tabs a run actually has: a commit has no findings and no diff, so offering the pane
  // would be offering an empty box. 过程 is always there — it is what the run did.
  const isReview = !!detail && detail.header.kind.startsWith('review')
  const findings = detail?.findings || []
  const tabs: { key: OneOffTab; label: string }[] = [
    { key: 'flow', label: '过程' },
    ...(isReview ? [{ key: 'findings' as const, label: findings.length ? `意见 ${findings.length}` : '意见' }] : []),
    ...(detail?.header.report ? [{ key: 'report' as const, label: '报告' }] : []),
  ]
  const shown = tabs.some((t) => t.key === tab) ? tab : 'flow'
  const header = detail?.header
  const headerPaths = header?.paths
  const headerReviewedMsg = header?.reviewedMsg
  const headerWholeTree = wholeTree
  const onRerunCurrent = useMemo(() => (
    hasScope && onRerun && header
      ? () => onRerun(runTurn, headerPaths || [], headerReviewedMsg || '', headerWholeTree)
      : undefined
  ), [hasScope, onRerun, header, runTurn, headerPaths, headerReviewedMsg, headerWholeTree])
  const onCopyReport = useCallback(() => {
    if (reportText === null) return
    copyText(reportText)
    setCopiedReport(true)
  }, [reportText])

  // ── Resizing ──────────────────────────────────────────────────────────────
  // A drag listens on the WINDOW, not on the handle: a pointer that leaves the 6px handle
  // mid-drag must keep resizing (that is what dragging means), and window listeners also work
  // for synthetic pointer events, where setPointerCapture refuses a pointer it never saw go
  // down.
  //
  // What is SHOWN and what is STORED are two different numbers. The reader's choice lives in
  // App (and on disk); the room there is for it is measured here, and re-measured when the
  // window resizes or the sidebar folds. So a narrow spell limits the panel without
  // overwriting the choice — and widening the window again gives the chosen width back.
  const [room, setRoom] = useState(() => panelRoom())
  useEffect(() => {
    const measure = () => setRoom(panelRoom())
    window.addEventListener('resize', measure)
    // Folding the sidebar frees a column's worth of room without resizing the window.
    const sidebar = document.querySelector('.sidebar')
    const ro = sidebar && typeof ResizeObserver !== 'undefined' ? new ResizeObserver(measure) : null
    if (sidebar && ro) ro.observe(sidebar)
    return () => { window.removeEventListener('resize', measure); ro?.disconnect() }
  }, [])
  // The width under the pointer while a drag is in flight; null means "the reader's own width,
  // as far as the window allows".
  //
  // The IN-FLIGHT width is NOT React state, and that is the whole point: the width lives on the
  // panel, so a state update per pointermove re-rendered the whole panel — the 意见 pane's diff
  // included, a couple of hundred rows and more on a real review — before the browser had even
  // laid the new width out. That is what 「左右拖动时很卡」 was. The drag now writes the width
  // straight to the element (one style write per move; the browser still lays out once per frame)
  // and hands the number back to React on release, where it is committed and persisted.
  const [dragging, setDragging] = useState(false)
  const panelRef = useRef<HTMLElement | null>(null)
  // The drag's own value, so a render that happens mid-drag (a streamed delta, a findings update,
  // a window resize re-measuring the room) cannot put React's older number back on screen.
  const dragPxRef = useRef<number | null>(null)
  useLayoutEffect(() => {
    if (dragPxRef.current !== null && panelRef.current) {
      panelRef.current.style.width = `${dragPxRef.current}px`
    }
  })
  // What React renders is the STORED width clamped to the room — unchanged while a drag is in
  // flight (the drag owns the element then, and re-asserts its own value after every commit).
  const shownWidth = clampPanelWidth(width, room)

  // Esc closes the panel — the × says exactly that (CloseButton's title, the same string every
  // viewer shows), and nothing used to listen here: the viewers' Esc handling lives in
  // ViewerOverlay, which this COLUMN is not. It is listened for on the window because the
  // gesture must work wherever the reader's attention is inside the panel — and WebKit does not
  // focus a div on click, so by the time they press it the focus may well be on the body.
  //
  // Two rules keep it from stealing other people's keys:
  //   - an Escape somebody has already claimed is not ours (`defaultPrevented`: the composer uses
  //     Esc to leave the input — where /review leaves the focus — the @-picker and "/" palette to
  //     close, App's menus and modals to dismiss). A modal surface that is up claims it even
  //     earlier: ViewerOverlay runs in the capture phase and stops the event there, so a viewer
  //     over the panel closes first, by construction;
  //   - a focused FIELD inside the panel owns the first one: it blurs, so a half-typed note is
  //     not destroyed by the same key that closes the pane, and the next press closes.
  // The second rule is ViewerOverlay's, verbatim; the first is what makes it safe for a column
  // that shares the screen with the composer, unlike a modal.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || imeActive(e)) return
      const el = document.activeElement
      if (el instanceof HTMLElement && panelRef.current?.contains(el) &&
        (el.tagName === 'TEXTAREA' || el.tagName === 'INPUT' || el.isContentEditable)) {
        e.preventDefault()
        el.blur()
        return
      }
      e.preventDefault()
      onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const dragRef = useRef<{ x: number; w: number } | null>(null)
  const detachRef = useRef<(() => void) | null>(null)
  // The panel can be closed mid-drag (⌘: the toggle) — then nothing would ever remove them.
  useEffect(() => () => detachRef.current?.(), [])

  const startDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    dragRef.current = { x: e.clientX, w: shownWidth }
    dragPxRef.current = shownWidth
    setDragging(true)
    // The listeners attach HERE, synchronously, rather than in an effect keyed on the drag
    // state: React commits that state asynchronously, and a fast drag delivers its first moves
    // before such an effect could run — the drag would start with a dead first frame (measured:
    // a synthetic down+move sent back to back moved nothing at all).
    const widthAt = (clientX: number) => {
      const d = dragRef.current
      return d ? clampPanelWidth(d.w + (d.x - clientX), room) : null
    }
    let raf = 0
    let pendingX: number | null = null
    const applyAt = (clientX: number) => {
      const px = widthAt(clientX)
      if (px === null || px === dragPxRef.current) return
      dragPxRef.current = px
      // The only thing this needs to change IS a width, so change it here rather than through a
      // re-render — see the note on `dragging` above.
      if (panelRef.current) panelRef.current.style.width = `${px}px`
    }
    const move = (ev: PointerEvent) => {
      if (!raf) {
        applyAt(ev.clientX)
        raf = window.requestAnimationFrame(() => {
          raf = 0
          if (pendingX !== null) {
            const x = pendingX
            pendingX = null
            applyAt(x)
          }
        })
      } else {
        pendingX = ev.clientX
      }
    }
    const finish = (ev: PointerEvent) => {
      const px = widthAt(ev.clientX)
      dragRef.current = null
      dragPxRef.current = null
      detach()
      setDragging(false)
      // The choice goes back to React (and to disk) here, once — the render that follows writes
      // the same number it was given, and the drag never had a state update of its own.
      if (px !== null) onResizeCommit(px)
    }
    const detach = () => {
      if (raf) { window.cancelAnimationFrame(raf); raf = 0 }
      pendingX = null
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', finish)
      window.removeEventListener('pointercancel', finish)
      // While dragging the pointer is over text: keep the selection from forming, and keep the
      // resize cursor even where the handle is not under the pointer.
      document.body.classList.remove('is-resizing')
      detachRef.current = null
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', finish)
    window.addEventListener('pointercancel', finish)
    document.body.classList.add('is-resizing')
    detachRef.current = detach
  }
  // Arrow keys resize too: a drag is not the only way to do this, and the handle is a real
  // focusable control (role=separator) rather than a decoration.
  const onHandleKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const delta = e.key === 'ArrowLeft' ? 1 : e.key === 'ArrowRight' ? -1 : 0
    if (!delta) return
    e.preventDefault()
    onResizeCommit(stepPanelWidth(width, delta, room, ONE_OFF_PANEL_MIN_WIDTH))
  }

  return (
    <aside className="oneoff-panel" aria-label="旁路运行" ref={panelRef} style={{ width: shownWidth }}>
      {/* The grab strip on the panel's edge. It sits INSIDE the panel because the panel clips
          its own overflow, and it carries the separator semantics a screen reader needs. */}
      <div className={`oneoff-resizer${dragging ? ' is-dragging' : ''}`} role="separator"
        aria-orientation="vertical" aria-label="调整旁路面板宽度" tabIndex={0}
        title="拖动调整宽度（← → 也可以）"
        onPointerDown={startDrag} onKeyDown={onHandleKey} />
      <div className="oneoff-head">
        <span className="oneoff-title">旁路</span>
        <select className="oneoff-select" value={selected} disabled={items.length === 0}
          title="本会话的所有旁路运行（评审、提交）"
          onChange={(e) => select(e.target.value)}>
          {items.length === 0 ? <option value="">（没有记录）</option> : null}
          {items.map((it) => <option key={it.name} value={it.name}>{oneOffLabel(it, busy)}</option>)}
        </select>
        <button type="button" className="oneoff-icon" title="重新读取"
          onClick={() => { refresh(); reloadReport() }}>⟳</button>
        <FindButton find={find} />
        <CloseButton onClose={onClose} />
      </div>

      {/* One run, three panes. The tabs only appear for the panes this run has: a commit has
          no findings and no report, and offering an empty box is worse than not offering it. */}
      {detail && !detail.notice && tabs.length > 1 ? (
        <div className="oneoff-tabs">
          {tabs.map((t) => (
            <button key={t.key} type="button"
              className={`oneoff-tab${shown === t.key ? ' active' : ''}`}
              onClick={() => (t.key === 'report' ? openReport() : setTab(t.key))}>
              {t.label}
            </button>
          ))}
        </div>
      ) : null}

      <div className="oneoff-body" ref={bodyRef}>
        {/* ⌘F searches whatever this pane is showing — the run's process, the findings with
            their diff, or the report. One host for the panel (not one per tab): the reader
            asks to find in "what I am looking at", and the pane is what decides that. */}
        {find.open ? <FindBar find={find} className="is-panel" /> : null}
        {error ? <div className="oneoff-empty">{error}</div> : null}
        {!error && items.length === 0 ? <div className="oneoff-empty">{listLoading ? '读取中…' : note}</div> : null}
        {!error && items.length > 0 && detailLoading ? <div className="oneoff-empty">读取记录中…</div> : null}
        {!error && detail?.notice ? <div className="oneoff-empty">{detail.notice}</div> : null}

        {detail && !detail.notice ? (
          <OneOffDetailBody
            detail={detail}
            shown={shown}
            live={!!live}
            turns={turns}
            workDir={workDir}
            diff={diff}
            diffLoading={diffLoading}
            diffError={api.diffError ?? undefined}
            findings={findings}
            runKey={api.runKey}
            hasScope={hasScope}
            reportText={reportText}
            reportNote={reportNote}
            copiedReport={copiedReport}
            onCopyReport={onCopyReport}
            onOpenReport={openReport}
            onSend={onSend}
            onRerun={onRerunCurrent}
          />
        ) : null}
      </div>
    </aside>
  )
}

const OneOffDetailBody = memo(function OneOffDetailBody({ detail, shown, live, turns, workDir, diff, diffLoading, diffError, findings, runKey, hasScope, reportText, reportNote, copiedReport, onCopyReport, onOpenReport, onSend, onRerun }: {
  detail: OneOffDetailVO
  shown: 'flow' | 'findings' | 'report'
  live: boolean
  turns: ReturnType<typeof buildTurns>
  workDir: string
  diff: TurnDiffVO | null
  diffLoading: boolean
  diffError?: string
  findings: NonNullable<OneOffDetailVO['findings']>
  runKey: string
  hasScope: boolean
  reportText: string | null
  reportNote: string | null
  copiedReport: boolean
  onCopyReport: () => void
  onOpenReport: () => void
  onSend?: (text: string) => void
  onRerun?: () => void
}) {
  return (
    <>
      <div className="oneoff-meta">
        {live ? <span className="oneoff-live" title="这个运行还在进行中，面板每秒重读它的记录">● 运行中</span> : null}
        <span>{oneOffKindLabel(detail.header.kind)}</span>
        {detail.header.provider || detail.header.model
          ? <span>{[detail.header.provider, detail.header.model].filter(Boolean).join(' / ')}</span> : null}
        {detail.header.startedAt ? <span>开始 {fmtTime(detail.header.startedAt)}</span> : null}
        {detail.header.findings ? <span>{detail.header.findings} 条意见</span> : null}
      </div>

      {shown === 'flow' ? (
        <>
          {turns.map((m) =>
            m.role === 'user'
              ? <UserBubble key={m.id}>{m.text}</UserBubble>
              : (
                <div className="msg msg-assistant oneoff-turn" key={m.id}>
                  <div className="msg-content">
                    <div className="turn-parts">
                      {(m.parts || []).map((p, i) => <TurnPart key={i} part={p} workDir={workDir} />)}
                    </div>
                  </div>
                </div>
              )
          )}
        </>
      ) : null}

      {/* The findings of THIS run against the diff they came from. The diff only exists
          when the caller knew the reviewed files (a review's own chip does); a run opened
          from the switcher says so instead of showing an empty box. */}
      {shown === 'findings' ? (
        <DiffFindingsPane diff={diff} loading={diffLoading} findings={findings} runKey={runKey}
          diffError={diffError}
          note={detail.header.findings ? undefined
            : detail.header.report ? '评审写了报告，但没有记录结构化意见 —— 意见只在报告正文里'
              : '这次评审没有报告问题'}
          report={detail.header.report} hasPaths={hasScope}
          onSend={onSend} onOpenReport={onOpenReport}
          onRerun={onRerun} />
      ) : null}

      {/* The report, in place: the narrative behind the findings, rendered with the app's
          own markdown pipeline rather than in another overlay. */}
      {shown === 'report' ? (
        reportText !== null ? (
          <>
            <div className="oneoff-meta">
              <span title={detail.header.report}>{(detail.header.report || '').split('/').pop()}</span>
              <button type="button" className="oneoff-open-report" title="复制完整报告内容"
                onClick={onCopyReport}>
                {copiedReport ? '已复制' : '复制'}
              </button>
              <button type="button" className="oneoff-open-report" title="用系统默认应用打开"
                onClick={() => { if (detail.header.report) AgentService.OpenPath(detail.header.report).catch(() => {}) }}>
                打开
              </button>
            </div>
            <MarkdownBlock text={reportText} workDir={workDir} />
          </>
        ) : reportNote !== null ? (
          <div className="oneoff-empty">{reportNote}</div>
        ) : (
          <div className="oneoff-empty">读取报告…</div>
        )
      ) : null}
    </>
  )
})
