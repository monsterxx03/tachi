// The composer: everything between the user's hands and a running turn — the text they are
// typing, the @-file picker and the "/" palette that assist it, the queue of messages typed
// while a turn is already running, and the answers to a question the agent is parked on.
//
// Those four are one unit because of one fact: what the user is *about to say* becomes a
// turn through a single decision — send it now, queue it for the next steer point, or
// dispatch it as a slash command (see `route`). Keeping that decision next to the queue it
// feeds is what stops the two from drifting apart; the queue is also the state that has to
// follow its own conversation (keyed by session, moved on auto-compaction).

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from 'react'
import { createPortal, flushSync } from 'react-dom'
import { Events } from '@wailsio/runtime'
import { AgentService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import type { Question } from '../bindings/github.com/monsterxx03/tachi/agent/tools'
import { ArrowUp, Mic, Pause, Pencil, Square, X } from 'lucide-react'
import { Icon, ICON_MD, ICON_XS } from './icons'
import {
  AT_MAX_RESULTS,
  AT_SEARCH_DEBOUNCE_MS,
  type AtMatch,
  type AtPickerState,
  type Message,
  type PermissionDecision,
  type PermissionRequest,
} from './types'
import type { SteerVisual } from './useTranscript'
import type { AgentMatchVO, CommandVO, SessionMatchVO, SessionRootsVO, TabMatchVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { oneOffRunFrom, type OneOffRun } from './agentEvents'
import {
  REF_MARK,
  REF_AGENT_PREFIX,
  REF_SESSION_PREFIX,
  REF_TAB_PREFIX,
  atRefAt,
  countAtRefs,
  refNamespace,
  imeActive,
  listNav,
  toLocalAsset,
} from './lib'
import { isMod } from './platform'
import { finishNotice } from './transcript'
import { AtFilePicker, CommandPicker, CommitRootPicker, type CommitRootItem } from './components'
import { oneOffDoneLabel, oneOffKindLabel } from './oneoff'
import {
  type ChipCallbacks,
  type DraftSegment,
  type QuoteBlock,
  baseName,
  buildDraftDisplayText,
  buildDraftModelText,
  getTextRunAtCaret,
  getTrailingTextRun,
  handleChipKeyDown,
  hasDraftContent,
  insertNewlineAtCaret,
  insertQuoteAtSavedRange,
  insertTextAtCaretInEditor,
  isCaretInsideEditor,
  parseEditorDom,
  plainTextFromSegments,
  quoteSourceLabel,
  removeChipEl,
  renderSegmentsIntoEditor,
  replaceTextInCurrentRun,
  segmentsHaveQuotes,
  setCaretAtEnd,
  syncSentinels,
} from './drafteditor'

// The input box's height.
//
// The box HUGS its text: with nothing in it the box is one line tall (the stylesheet's
// min-height, mirrored by COMPOSER_INPUT_MIN_H, so "dragged back down" and "never dragged" are
// the same look), and it grows with what is typed up to COMPOSER_INPUT_MAX_H — the stylesheet's
// max-height — where the text starts to scroll instead. A textarea does not size itself, so that
// measurement is one layout pass per keystroke (see the effect in useComposer).
//
// The READER can override all of it by dragging the box's top edge; their number then wins, and
// its ceiling is a FRACTION of the window rather than a pixel count: the box may grow to be
// comfortable, never to swallow the conversation it is written into, and that ratio is what
// holds on a small screen too.
//
// The reader's own number is not persisted, deliberately — unlike the side panel's width, which
// is a layout choice the reader makes once. The box's height is about the message being written
// now; what the box does on its own is about the same message.
const COMPOSER_INPUT_MIN_H = 24
const COMPOSER_INPUT_MAX_FRACTION = 0.6
const COMPOSER_INPUT_KEY_STEP = 24

// BTW_COMMAND is the one command whose answer does NOT land in a reply bubble: a side question
// streams back as its own note (see agentEvents.ts, 'agent:btw') and draws its own card, question
// included. The composer has to know the name, because handing /btw to runCommand would open a
// user bubble plus a running placeholder that nothing ever closes — the answer goes elsewhere —
// leaving 「正在思考…」 under it forever and the session held busy for a run that never took the
// turn.
const BTW_COMMAND = 'btw'
const MODEL_COMMAND = 'model'

export const SKILL_SUBCOMMANDS: CommandVO[] = [
  { name: 'skill list', description: '列出当前会话可用的技能' },
  { name: 'skill reload', description: '重新扫描技能目录' },
]

// ── /commit's workspace argument ───────────────────────────────────────────
// A session can declare several workspace roots (primary + additional). In a
// multi-root session the backend refuses a bare /commit instead of guessing
// which repositories to write commits into, so the composer completes the
// argument right after "/commit ": one row per root plus "所有工作区". Tab (or
// a click) toggles a row so several roots can be picked; the chosen roots are
// written into the draft as space-separated tokens — the backend resolves
// paths, labels and 1-based positions alike.
const COMMIT_COMMAND = 'commit'
const COMMIT_ALL_TOKEN = 'all'
// COMMIT_PRIMARY_LABEL is the word the roots panel and the diff panel use for
// the session's primary directory (diff.tsx's PRIMARY_ROOT_LABEL).
const COMMIT_PRIMARY_LABEL = '主目录'

type CommitChoice = {
  key: string   // stable identity: the root's path, or '__all__'
  token: string // what is written into the draft argument
  label: string // display name
  desc: string  // secondary line (path + branch, or the count for 所有)
  all?: boolean
}

// commitChoices builds the picker's rows, or [] when the session is not
// multi-root (then /commit has nothing to choose and behaves as before). The
// roots are taken exactly as GetSessionRoots returns them — existence is NOT
// filtered here, so the frontend and the backend count roots the same way.
function commitChoices(roots: SessionRootsVO | null): CommitChoice[] {
  if (!roots) return []
  const rows: CommitChoice[] = []
  if (roots.primary) {
    rows.push({ key: roots.primary, token: roots.primary, label: COMMIT_PRIMARY_LABEL, desc: roots.primary })
  }
  for (const r of roots.additional || []) {
    const label = r.label || baseName(r.path)
    rows.push({ key: r.path, token: r.path, label, desc: r.branch ? `${r.path} · ${r.branch}` : r.path })
  }
  if (rows.length < 2) return []
  return [
    { key: '__all__', token: COMMIT_ALL_TOKEN, label: '所有工作区', desc: `全部 ${rows.length} 个工作区`, all: true },
    ...rows,
  ]
}

// parseCommitRest splits what was typed after "/commit ": the complete tokens
// (double quotes honoured, like the backend's splitCommitArgs) and the token
// still being typed — the trailing one when the text does not end in whitespace.
function parseCommitRest(rest: string): { tokens: string[]; query: string } {
  const tokens: string[] = []
  let cur = ''
  let inQuote = false
  let hasToken = false
  for (const ch of rest) {
    if (ch === '"') {
      inQuote = !inQuote
      hasToken = true
      continue
    }
    if (!inQuote && /\s/.test(ch)) {
      if (hasToken) {
        tokens.push(cur)
        cur = ''
        hasToken = false
      }
      continue
    }
    cur += ch
    hasToken = true
  }
  // hasToken is true only for an unfinished last token (whitespace resets it
  // after pushing), which is the query being typed rather than a selection.
  return { tokens, query: hasToken ? cur : '' }
}

// commitChoiceForToken resolves one draft token the way the backend resolves
// an argument: "all"/"所有", a root's path, its label or base name
// (case-insensitive), or its 1-based position (the list's index is the
// position because "all" sits at 0).
function commitChoiceForToken(choices: CommitChoice[], tok: string): CommitChoice | null {
  const t = tok.trim()
  if (!t) return null
  if (t.toLowerCase() === COMMIT_ALL_TOKEN || t === '所有' || t === '所有工作区') {
    return choices.find((c) => c.all) || null
  }
  if (/^\d+$/.test(t)) {
    const n = Number(t)
    if (n >= 1 && n < choices.length) return choices[n]
  }
  const bare = t.replace(/\/+$/, '')
  const byPath = choices.find((c) => !c.all && c.key.replace(/\/+$/, '') === bare)
  if (byPath) return byPath
  const lower = t.toLowerCase()
  return choices.find((c) => !c.all && (c.label.toLowerCase() === lower || baseName(c.key).toLowerCase() === lower)) || null
}

// matchSlashCommands filters commands case-insensitively: prefix matches first, then substring
// matches, preserving order within each tier. `keyOf` extracts the portion matched against `query`
// (full command name for top-level "/", subcommand/skill name for "/skill ").
export function matchSlashCommands(list: CommandVO[], query: string, keyOf: (c: CommandVO) => string = (c) => c.name): CommandVO[] {
  const q = query.trim().toLowerCase()
  if (!q) return list
  const prefix: CommandVO[] = []
  const sub: CommandVO[] = []
  for (const c of list) {
    const k = keyOf(c).toLowerCase()
    if (k.startsWith(q)) prefix.push(c)
    else if (k.includes(q)) sub.push(c)
  }
  return [...prefix, ...sub]
}

// isBtwCommand reports whether a committed text is the /btw side question. Prefix-matched the
// way the backend parses commands ("btw" followed by a space or nothing), so a bare "/btw" still
// takes the note path and its empty-question refusal reads as a notice.
function isBtwCommand(text: string): boolean {
  return text === `/${BTW_COMMAND}` || text.startsWith(`/${BTW_COMMAND} `)
}

// parseModelCommand reports whether a committed text is `/model` (with optional search text) and
// returns the trimmed query, or null for any other input.
export function parseModelCommand(text: string): string | null {
  const trimmed = text.trim()
  if (trimmed === `/${MODEL_COMMAND}`) return ''
  if (trimmed.startsWith(`/${MODEL_COMMAND} `)) return trimmed.slice(MODEL_COMMAND.length + 2).trim()
  return null
}

// commandName is the command a committed text asked for ("/commit please" → "commit"), which is
// what a placeholder says when it has to close WITHOUT the run's own end event (see
// closeCommandOnIdle). The backend's parser (desktop/commands.go's parseCommand) is the
// authority on what a command is; this only names it for a line of text, so an unparseable
// string simply yields "", and the caller's line then says 「命令」.
function commandName(text: string): string {
  const body = text.trim().replace(/^\//, '')
  return body.split(/\s+/, 1)[0] || ''
}

// commandWord is the name a slash-led text names — the first field after the leading "/"
// ("/commit now" → "commit") — or "" when the text does not start with "/". Trimmed the way the
// backend's parseCommand trims it (text, slash, then the body), so " /commit" and "/commit"
// name the same command.
function commandWord(text: string): string {
  const trimmed = text.trim()
  if (!trimmed.startsWith('/')) return ''
  const body = trimmed.slice(1).trim()
  return body.split(/\s+/, 1)[0] || ''
}

// isKnownCommand reports whether a committed text names a command this desktop can actually run:
// a built-in it implements (cmdList — the same list the "/" palette shows, so a registry entry
// this frontend never implemented is not one) or an enabled skill of the session (skillCmdList).
// Anything else — a pasted path, a URL that happens to start with "/" — is ordinary text and goes
// to the model as a message instead of being answered with 「未知命令」 (the TUI has always worked
// this way). The match mirrors the backend (desktop/commands.go's parseCommand and
// matchSkillCommand): built-ins exactly, skills case-insensitively.
//
// An EMPTY cmdList means the built-in list has not arrived (or the fetch failed): the answer is
// true then, so the text goes to the backend, which is the authority and can still resolve it —
// a late fetch must never turn a real command into prose.
function isKnownCommand(text: string, cmdList: readonly CommandVO[], skillCmdList: readonly CommandVO[]): boolean {
  const word = commandWord(text)
  if (!word) return false
  if (cmdList.length === 0) return true
  if (cmdList.some((c) => c.name === word)) return true
  const lower = word.toLowerCase()
  return skillCmdList.some((s) => s.name.toLowerCase() === lower)
}

function composerInputMaxH(): number {
  if (typeof window === 'undefined') return COMPOSER_INPUT_MIN_H * 4
  return Math.max(COMPOSER_INPUT_MIN_H * 2, Math.round(window.innerHeight * COMPOSER_INPUT_MAX_FRACTION))
}

// DraftAttachment is one picture waiting in the box. The @-REFERENCE is what the model is handed
// (expansion turns it into a multi-modal part, unchanged); PATH is the same file in the form the
// strip draws it from; NAME is what a tooltip calls it.
//
// The two strings are kept apart on purpose: the reference is a reference (absolute, prefixed with
// '@', spelled by the backend), and the path is a file (what /local?p= serves).
export type DraftAttachment = { ref: string; path: string; name: string }

// Outgoing is one COMMITTED message — the shape the queue and every send path carry once the
// composer has folded its draft together. text is what the model receives (with the @-references),
// display is what a transcript shows, images are the pictures the bubble draws. The two strings
// differ only when the message carried attachments: exactly the split the phone's uploads make
// (mobileMessageWithFiles), so both screens keep showing the words the reader typed rather than a
// path, and the record keeps both halves.
type Outgoing = {
  text: string
  display: string
  images: string[]
  draftText?: string
  segments?: DraftSegment[]
  attachments?: DraftAttachment[]
}

// composeMessage folds draft segments (text + quote chips) and image attachments into what gets sent.
function composeMessage(segments: readonly DraftSegment[], attachments: DraftAttachment[]): Outgoing {
  const modelText = buildDraftModelText(segments)
  const displayText = buildDraftDisplayText(segments)
  const cloned = segments.map((s) => (s.type === 'quote' ? { type: 'quote' as const, quote: { ...s.quote } } : { ...s }))
  if (attachments.length === 0) {
    return {
      text: modelText,
      display: displayText || modelText,
      images: [],
      draftText: displayText,
      segments: cloned,
    }
  }
  const refs = attachments.map((a) => a.ref).join(' ')
  return {
    text: modelText ? modelText + '\n\n' + refs : refs,
    display: displayText || `📎 图片${attachments.length > 1 ? ` ×${attachments.length}` : ''}`,
    images: attachments.map((a) => a.path),
    draftText: displayText,
    segments: cloned,
    attachments: [...attachments],
  }
}

// baseName is imported from ./drafteditor.

// sessionAtMatch maps a backend session match into a popup row. The TITLE is what
// the row reads and the REFERENCE is what gets inserted; both are the backend's
// call (which is the side that expands the reference again), and the date is the
// row's label of which conversation this is — a session has no path to show.
function sessionAtMatch(s: SessionMatchVO): AtMatch {
  return {
    path: s.title || '(untitled)',
    isDir: false,
    ref: s.ref,
    kind: 'session',
    date: s.date,
    workingDir: s.workingDir,
  }
}

// agentAtMatch maps a backend node match into a popup row. Everything it shows is
// already worded by the backend (idLabel, reach): the TUI shows the same two facts about the same
// node, and this must not become the place where they start being phrased differently.
//
// The row's text is what the NODE IS CALLED (a.name): the label config gave it, else what it calls
// itself, else the front of its identity. What the row INSERTS is a.ref, which carries the identity
// — a name names nothing (agentref), so the two are deliberately different strings.
function agentAtMatch(a: AgentMatchVO): AtMatch {
  return {
    path: a.name,
    isDir: false,
    ref: a.ref,
    kind: 'agent',
    idLabel: a.idLabel,
    reach: a.reach,
    note: a.note,
  }
}

// tabAtMatch maps a backend browser-tab match into a popup row: the TITLE is what the row reads
// (falling back to the URL for a tab that has no title yet) and the NOTE is the URL, plus a word
// when this is the tab the panel is showing. What the row inserts is the @tab: reference; the
// title + URL the model receives are filled in at expansion time.
function tabAtMatch(t: TabMatchVO): AtMatch {
  return {
    path: t.title || t.url || '(untitled)',
    isDir: false,
    ref: t.ref,
    kind: 'tab',
    note: t.url + (t.active ? ' · 当前标签' : ''),
  }
}

// REF_PREFIX_CANDIDATES is the picker's namespace rows for '@': offered (ahead of the file
// matches for the same text) the moment the mark or part of a prefix is typed, so the spelling
// does not have to be remembered. They are built here rather than fetched, because they are three
// constants and a request would arrive after the keystroke that asked for them. The words mirror
// agentref.PrefixCandidates (the TUI's copy): one fact, one sentence, two renderers.
const REF_PREFIX_CANDIDATES = [
  { ref: REF_MARK + REF_AGENT_PREFIX, note: 'agent：另一台机器上的 Tachi 节点，可把活派过去' },
  { ref: REF_MARK + REF_SESSION_PREFIX, note: 'session：另一段对话（只引用它的位置，不内联全文）' },
  { ref: REF_MARK + REF_TAB_PREFIX, note: 'tab：内置浏览器里打开的标签页（引用它的标题和 URL）' },
]

// refPrefixMatches narrows those rows by what has been typed after the mark. Picking one OPENS
// that namespace instead of finishing the reference (a 'prefix' row): the popup stays up on the
// new prefix, which is what makes "@" → "@agent:" → the node list one gesture.
function refPrefixMatches(query: string): AtMatch[] {
  const typed = REF_MARK + query
  return REF_PREFIX_CANDIDATES.filter((c) => c.ref.startsWith(typed)).map((c) => ({
    path: c.ref,
    isDir: false,
    ref: c.ref,
    kind: 'prefix' as const,
    note: c.note,
  }))
}

export type ComposerDeps = {
  currentId: string
  // A turn is already running in the session on screen, so text belongs in the queue rather
  // than in a second, competing turn.
  running: boolean
  // The transcript store (useTranscript.ts): what a send writes into.
  transcript: {
    updateSession: (sid: string, fn: (list: Message[]) => Message[]) => void
    applyToSession: (sid: string, role: 'user' | 'assistant', fn: (m: Message) => Message, openIfMissing?: boolean) => void
    // The transcript's steer splitter, and its undo: the caller draws the interjection first and
    // takes it back if the backend refuses the text (see answerSteer).
    injectSteerVisual: (sid: string, text: string, ts: string, images?: string[]) => SteerVisual
    retractSteerVisual: (sid: string, placed: SteerVisual) => void
    sealRunningSegment: (sid: string) => void
    markRunning: (sid: string, running: boolean) => void
    refreshRunning: () => void
    // holdLocal/releaseLocal: the bubbles this composer places on its own, held against a page
    // that was read before them (see useTranscript's comment) — a send that races a compaction
    // switch's re-read must not lose the reader's own message. releaseLocal runs when the turn the
    // send started is over.
    holdLocal: (sid: string, messages: Message[]) => void
    releaseLocal: (sid: string) => void
  }
  scrollToBottom: (force?: boolean) => void
  // Esc in the composer hands focus to the message area (the Vim-like keys live there).
  chatRef: RefObject<HTMLDivElement | null>
  // /model opens the searchable model-picker modal directly instead of running a backend turn.
  onOpenModelPalette?: (initialQuery: string) => void
  // The session's workspace roots (GetSessionRoots), used to complete /commit's
  // workspace argument in a multi-root session; null while unknown/loading.
  roots?: SessionRootsVO | null
}

export function useComposer(deps: ComposerDeps) {
  const { currentId, running, transcript, scrollToBottom, chatRef, onOpenModelPalette, roots } = deps
  const { updateSession, applyToSession, injectSteerVisual, retractSteerVisual, sealRunningSegment, markRunning, refreshRunning,
    holdLocal, releaseLocal } = transcript

  const [segments, setSegments] = useState<DraftSegment[]>([])
  const input = plainTextFromSegments(segments)
  const [inspected, setInspected] = useState<{ quote: QuoteBlock; chipEl: HTMLElement; left: number; top: number } | null>(null)
  // The pictures this draft carries, in the order they were pasted or dropped. They live BESIDE the
  // text rather than in it: the reference that attaches one is folded in at send time
  // (composeMessage), so the box shows a thumbnail strip instead of an absolute path.
  //
  // Like `segments`, this is one draft for the window rather than one per session — switching
  // conversations keeps what you were writing, and an attachment is an absolute reference, so it
  // still resolves from the next conversation.
  const [attachments, setAttachments] = useState<DraftAttachment[]>([])
  const [sendingNow, setSendingNow] = useState(false)
  // Why the last pasted image was not stored ("" when the last paste was fine or there was none).
  // A paste failure has no bubble to land in — unlike a refused message, nothing was sent — so it
  // gets a line of its own above the box rather than being swallowed.
  const [pasteError, setPasteError] = useState('')
  // The voice button's own four states, and the one line it may need to say.
  //
  // The state is NOT computed here: whether the microphone is actually open is a fact only the
  // backend has (it owns the engine and the watchdog), so the button DRAWS what `voice:state`
  // pushes. A click only asks for a change (see toggleVoice). voiceAvailable is asked once —
  // whether this machine can transcribe at all does not change while the app runs.
  const [voiceState, setVoiceState] = useState<VoiceUiState>('idle')
  const [voiceAvailable, setVoiceAvailable] = useState(false)
  const [voiceNotice, setVoiceNotice] = useState('')
  // 录音中麦克风的实时音量（0..1，后端约 70ms 推一次），只驱动状态行里那条音量条。
  const [voiceLevel, setVoiceLevel] = useState(0)
  // IME composition state. Some WebKit builds fire compositionend BEFORE the Enter keydown
  // that commits the candidate, so the ref is cleared on the next macrotask — that keeps the
  // guard active for the committing Enter without swallowing a later, genuine Enter-to-send.
  const composingRef = useRef(false)
  const composerRef = useRef<HTMLDivElement>(null)
  const quotesByIdRef = useRef<Map<string, QuoteBlock>>(new Map())
  const nextQuoteIdRef = useRef(1)
  const savedRangeRef = useRef<Range | null>(null)
  // The assistant bubbles slash commands opened, per session, waiting to be closed: a
  // side-channel command's output goes to the panel, so this is what its one-line anchor is
  // written into. KEYED BY SESSION, because a command outlives the reader's attention — one
  // run can be finishing in a conversation they have already left, while the one on screen is
  // asked for something else (see closeCommandSlot).
  const commandSlots = useRef<Map<string, { id: string; kind: string }>>(new Map())

  // ── @-file completion ─────────────────────────────────────────────────────
  // Typing "@" opens a fuzzy picker over the session's working directory. Accepting a match
  // splices a reference into the text; the reference is expanded backend-side at turn start
  // (agent/atfile), so the transcript keeps showing the raw text the user typed. The trigger
  // rule in atRefAt mirrors agent/atfile.IsRefBoundary — the popup must offer exactly what
  // the backend will expand.
  const [at, setAt] = useState<AtPickerState | null>(null)
  // Slash commands the backend supports (built-ins fetched once + session skills refreshed per
  // session and whenever "/" is opened) and the "/" palette's highlight. The palette is derived
  // from the input below rather than stored, so there is no way for it to go stale.
  const [cmdList, setCmdList] = useState<CommandVO[]>([])
  const [skillCmdList, setSkillCmdList] = useState<CommandVO[]>([])
  const skillCmdSeqRef = useRef(0)
  const [cmdDismissed, setCmdDismissed] = useState<string | null>(null)
  const [cmdIdx, setCmdIdx] = useState(0)
  // /commit workspace picker: its own highlight and its own dismissal key (the
  // draft text it was dismissed for, so typing again brings it back).
  const [commitIdx, setCommitIdx] = useState(0)
  const [commitDismissed, setCommitDismissed] = useState<string | null>(null)
  // One transient line above the box for a composer-side hint (today: a
  // multi-root /commit pressed with no workspace chosen).
  const [slashHint, setSlashHint] = useState('')
  // The /commit workspace choices of the session on screen; empty unless it is
  // multi-root. Defined here because send() consults it for the bare-/commit guard.
  const commitChoicesList = useMemo(() => commitChoices(roots || null), [roots])
  // Query of the last scheduled search — null (not "") means "none yet": the empty query is a
  // real query (it lists the working directory), so "" cannot double as the sentinel or the
  // very first "@" would never be searched.
  const atQueryRef = useRef<string | null>(null)
  const atSeqRef = useRef(0) // stale-response guard
  const atTimerRef = useRef<number | null>(null)
  // Per-session draft store: switching conversations saves the current segments + attachments
  // under the outgoing session id and restores the target session's draft, so a half-written
  // prompt never leaks into another conversation.
  const draftsRef = useRef<Record<string, { segments: DraftSegment[]; attachments: DraftAttachment[] }>>({})
  const prevSidRef = useRef<string>(currentId)
  // segmentsRef / attachmentsRef mirror the live draft for event listeners and session-switch saves.
  const segmentsRef = useRef<DraftSegment[]>(segments)
  useEffect(() => { segmentsRef.current = segments }, [segments])
  const attachmentsRef = useRef(attachments)
  useEffect(() => { attachmentsRef.current = attachments }, [attachments])
  // atStateRef mirrors the picker state for the same reason (see the file-drop listener: a
  // drop with the picker open must replace the reference being typed, not append after it).
  const atStateRef = useRef<AtPickerState | null>(null)
  useEffect(() => { atStateRef.current = at }, [at])

  const closeAt = useCallback(() => {
    atQueryRef.current = null
    atSeqRef.current++
    if (atTimerRef.current !== null) {
      window.clearTimeout(atTimerRef.current)
      atTimerRef.current = null
    }
    setAt(null)
  }, [])

  // scheduleAtSearch runs the (debounced) backend search for the reference being typed. What
  // follows the '@' mark says which namespace: "agent:" this machine's nodes, "session:" other
  // conversations, "tab:" the built-in browser's tabs; a partial prefix (including the bare mark)
  // offers the namespace rows alongside the file matches for the same text; anything else searches
  // paths. Every namespace answers with the SAME row shape, because every row is just a reference
  // to be inserted.
  const scheduleAtSearch = useCallback((mark: string, query: string) => {
    if (mark !== REF_MARK) return
    const sid = currentId
    atQueryRef.current = query
    if (atTimerRef.current !== null) window.clearTimeout(atTimerRef.current)
    const seq = ++atSeqRef.current
    atTimerRef.current = window.setTimeout(() => {
      atTimerRef.current = null
      // Clear the spinner on every path — a rejected (or even synchronously throwing) call
      // must not leave the picker stuck on "搜索中…".
      const applyResult = (items: AtMatch[]) => {
        if (seq !== atSeqRef.current) return // superseded by a newer query
        setAt((p) => (p && p.query === query ? { ...p, items, idx: 0, loading: false } : p))
      }
      const { ns, rest } = refNamespace(query)
      // The namespace rows are local: no round trip for three constants. On a partial prefix they
      // are listed ahead of the file matches for the same text — one list, namespaces first.
      if (ns === 'candidates') {
        const rows = refPrefixMatches(query)
        try {
          AgentService.SearchFiles(sid, query, AT_MAX_RESULTS)
            .then((res) => applyResult([...rows, ...((res || []) as AtMatch[])]))
            .catch(() => applyResult(rows))
        } catch {
          applyResult(rows)
        }
        return
      }
      try {
        let search: Promise<AtMatch[]>
        if (ns === 'sessions') {
          search = AgentService.SearchSessions(sid, rest, AT_MAX_RESULTS).then((res) => (res || []).map(sessionAtMatch))
        } else if (ns === 'tabs') {
          search = AgentService.SearchBrowserTabs(sid, rest, AT_MAX_RESULTS).then((res) => (res || []).map(tabAtMatch))
        } else if (ns === 'agents') {
          search = AgentService.SearchAgents(rest, AT_MAX_RESULTS).then((res) => (res || []).map(agentAtMatch))
        } else {
          search = AgentService.SearchFiles(sid, query, AT_MAX_RESULTS).then((res) => res || [])
        }
        search.then(applyResult).catch(() => applyResult([]))
      } catch {
        applyResult([])
      }
    }, AT_SEARCH_DEBOUNCE_MS)
  }, [currentId])

  // syncAtRef recomputes the picker from the current text run + caret inside the contenteditable
  // editor (each quote chip acts as a boundary so @-queries stay local to the text between chips).
  const syncAtRef = useCallback((allowEndFallback = false) => {
    const editor = composerRef.current
    if (!editor) { closeAt(); return }
    const run = getTextRunAtCaret(editor) ?? (allowEndFallback ? getTrailingTextRun(editor) : null)
    if (!run) { closeAt(); return }
    const ref = atRefAt(run.text, run.caret)
    if (!ref) {
      closeAt()
      return
    }
    if (refNamespace(ref.query).ns === 'candidates' || refNamespace(ref.query).ns === 'agents') {
      try {
        void Promise.resolve(AgentService.WarmAgents()).catch(() => {})
      } catch {
        /* the picker still works: reachability just stays "检查中…" */
      }
    }
    const count = countAtRefs(plainTextFromSegments(segmentsRef.current))
    setAt((prev) => (prev && prev.start === ref.start && prev.mark === ref.mark && prev.query === ref.query
      ? { ...prev, count }
      : { start: ref.start, mark: ref.mark, query: ref.query, items: [], idx: 0, loading: true, count }))
    if (atQueryRef.current !== ref.query) scheduleAtSearch(ref.mark, ref.query)
  }, [closeAt, scheduleAtSearch])

  const saveCurrentRange = useCallback(() => {
    const editor = composerRef.current
    if (!editor) return
    const sel = window.getSelection()
    if (!sel || sel.rangeCount === 0) return
    const r = sel.getRangeAt(0)
    if (editor.contains(r.startContainer)) {
      savedRangeRef.current = r.cloneRange()
    }
  }, [])

  const syncFromEditor = useCallback(() => {
    const editor = composerRef.current
    if (!editor) return
    syncSentinels(editor)
    const next = parseEditorDom(editor, quotesByIdRef.current)
    segmentsRef.current = next
    setSegments(next)
    saveCurrentRange()
    syncAtRef(true)
  }, [saveCurrentRange, syncAtRef])

  const chipCallbacksRef = useRef<ChipCallbacks>({ onRemove: () => {}, onInspect: () => {} })
  const chipCallbacks = useMemo<ChipCallbacks>(() => ({
    onRemove: (id, chipEl) => chipCallbacksRef.current.onRemove(id, chipEl),
    onInspect: (quote, chipEl) => chipCallbacksRef.current.onInspect(quote, chipEl),
  }), [])

  chipCallbacksRef.current = {
    onRemove: (id, chipEl) => {
      const editor = composerRef.current
      if (!editor || !editor.contains(chipEl)) return
      const keepCaret = document.activeElement === editor
      removeChipEl(editor, chipEl, keepCaret)
      setInspected((cur) => (cur && cur.quote.id === id ? null : cur))
      syncFromEditor()
    },
    onInspect: (quote, chipEl) => {
      setInspected((cur) => {
        if (cur && cur.quote.id === quote.id) return null
        const r = chipEl.getBoundingClientRect()
        return { quote, chipEl, left: r.left, top: r.top }
      })
    },
  }

  const applySegments = useCallback((next: DraftSegment[], focusAndEnd = false) => {
    segmentsRef.current = next
    setSegments(next)
    savedRangeRef.current = null
    setInspected(null)
    const editor = composerRef.current
    if (!editor) return
    renderSegmentsIntoEditor(editor, next, quotesByIdRef.current, chipCallbacks)
    if (focusAndEnd) {
      requestAnimationFrame(() => {
        const node = composerRef.current
        if (!node) return
        node.focus()
        setCaretAtEnd(node)
        saveCurrentRange()
      })
    }
  }, [chipCallbacks, saveCurrentRange])

  useLayoutEffect(() => {
    const prev = prevSidRef.current
    if (prev && prev !== currentId) {
      if (segmentsRef.current.length > 0 || attachmentsRef.current.length > 0) {
        draftsRef.current[prev] = {
          segments: segmentsRef.current.map((s) => (s.type === 'quote' ? { type: 'quote', quote: { ...s.quote } } : { ...s })),
          attachments: attachmentsRef.current,
        }
      } else {
        delete draftsRef.current[prev]
      }
      const next = draftsRef.current[currentId] || { segments: [], attachments: [] }
      applySegments(next.segments, false)
      setAttachments(next.attachments)
      setAt(null)
      setCmdDismissed(null)
      setPasteError('')
    }
    prevSidRef.current = currentId
  }, [currentId, applySegments])

  // Expose `.value` on the contenteditable div so smoke drivers & demo.go keep working.
  useLayoutEffect(() => {
    const el = composerRef.current
    if (!el) return
    Object.defineProperty(el, 'value', {
      configurable: true,
      get() {
        const segs = segmentsRef.current
        return segmentsHaveQuotes(segs) ? buildDraftDisplayText(segs) : plainTextFromSegments(segs)
      },
      set(v: string) {
        const str = v == null ? '' : String(v)
        const next: DraftSegment[] = str ? [{ type: 'text', text: str }] : []
        segmentsRef.current = next
        savedRangeRef.current = null
        setInspected(null)
        renderSegmentsIntoEditor(el, next, quotesByIdRef.current, chipCallbacks)
        if (document.activeElement === el) setCaretAtEnd(el)
        if (el.lastChild instanceof Text) {
          const r = document.createRange()
          r.setStart(el.lastChild, el.lastChild.data.length)
          r.collapse(true)
          savedRangeRef.current = r
        }
        flushSync(() => setSegments(next))
      },
    })
  }, [chipCallbacks])

  // Close the quote inspect popover on outside click or Escape.
  useEffect(() => {
    if (!inspected) return
    const onDown = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null
      if (target?.closest('.composer-quote-popover')) return
      if (inspected.chipEl.contains(target)) return
      setInspected(null)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setInspected(null)
    }
    window.addEventListener('mousedown', onDown, true)
    window.addEventListener('keydown', onKey, true)
    return () => {
      window.removeEventListener('mousedown', onDown, true)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [inspected])

  // insertAtCaret splices text into the composer at the caret, keeping the focus and the
  // caret after the inserted text.
  const insertAtCaret = useCallback((text: string, trailingSpace: boolean, resync: boolean) => {
    const editor = composerRef.current
    if (!editor) return
    const hadCaret = isCaretInsideEditor(editor)
    editor.focus()
    if (!hadCaret) {
      if (savedRangeRef.current && editor.contains(savedRangeRef.current.startContainer)) {
        const sel = window.getSelection()
        sel?.removeAllRanges()
        sel?.addRange(savedRangeRef.current.cloneRange())
      } else {
        setCaretAtEnd(editor)
      }
    }
    const run = getTextRunAtCaret(editor)
    const chBefore = run && run.caret > 0 ? run.text[run.caret - 1] : ''
    const lead = chBefore && !/\s/.test(chBefore) ? ' ' : ''
    const insert = lead + text + (trailingSpace ? ' ' : '')
    insertTextAtCaretInEditor(editor, insert, true)
    const next = parseEditorDom(editor, quotesByIdRef.current)
    segmentsRef.current = next
    setSegments(next)
    saveCurrentRange()
    if (resync) syncAtRef()
  }, [saveCurrentRange, syncAtRef])

  // A pasted image is BYTES with no path, so the backend stores it first (under the session's own
  // directory) and answers with what is needed to keep it in the draft: the @-reference that
  // attaches it (folded into the text at send, the same route a dropped FILE takes — and the route
  // an image already travels to the model) and the stored path the strip draws it from.
  // Plain text paste strips HTML formatting so rich text never leaks into the contenteditable box.
  const onPaste = useCallback((e: React.ClipboardEvent<HTMLDivElement>) => {
    const items = e.clipboardData?.items
    const images: File[] = []
    if (items) {
      for (let i = 0; i < items.length; i++) {
        const item = items[i]
        if (item.kind !== 'file' || !item.type.startsWith('image/')) continue
        const f = item.getAsFile()
        if (f) images.push(f)
      }
    }
    if (images.length > 0) {
      e.preventDefault()
      void (async () => {
        for (const f of images) {
          try {
            const url = await readAsDataURL(f)
            const res = await AgentService.SavePastedImage(currentId, f.type, url.slice(url.indexOf(',') + 1))
            const ref = res?.ref
            const path = res?.path
            if (ref && path) {
              setAttachments((prev) => [...prev, { ref, path, name: baseName(path) }])
              continue
            }
            setPasteError(res?.error || '粘贴的图片没有存下来')
          } catch {
            setPasteError('粘贴的图片没有存下来')
          }
        }
      })()
      return
    }
    const plain = e.clipboardData?.getData('text/plain')
    if (plain != null) {
      e.preventDefault()
      const editor = composerRef.current
      if (!editor) return
      if (!document.execCommand?.('insertText', false, plain)) {
        insertTextAtCaretInEditor(editor, plain, true)
      }
      syncFromEditor()
    }
  }, [currentId, syncFromEditor])

  // removeAttachment drops one picture from the draft. The stored file stays: it is the reference
  // the reader may re-paste into a later message, and a deleted screenshot is not something they
  // could notice going missing.
  const removeAttachment = useCallback((index: number) => {
    setAttachments((prev) => prev.filter((_, i) => i !== index))
  }, [])

  // attachImage stores a base64 image (e.g. a cropped element screenshot from the browser picker)
  // through the same session-image route as pasted images and adds it to the draft strip.
  const attachImage = useCallback(async (mediaType: string, base64Data: string): Promise<boolean> => {
    if (!currentId || !base64Data) return false
    try {
      const res = await AgentService.SavePastedImage(currentId, mediaType || 'image/jpeg', base64Data)
      const ref = res?.ref
      const path = res?.path
      if (ref && path) {
        setAttachments((prev) => [...prev, { ref, path, name: baseName(path) }])
        return true
      }
      setPasteError(res?.error || '元素截图没有存下来')
      return false
    } catch {
      setPasteError('元素截图没有存下来')
      return false
    }
  }, [currentId])

  // The notice is transient: it reports a paste that did not happen, and the reader either retries
  // (their screenshot is still on the clipboard) or moves on.
  useEffect(() => {
    if (!pasteError) return
    const t = window.setTimeout(() => setPasteError(''), PASTE_NOTICE_MS)
    return () => window.clearTimeout(t)
  }, [pasteError])

  // acceptAt REPLACES the reference being typed with the picked row's own reference.
  const acceptAt = useCallback((match?: AtMatch) => {
    if (!match || !at) return
    const editor = composerRef.current
    if (!editor) return
    const dir = !!match.isDir
    const opens = dir || match.kind === 'prefix'
    const text = (match.ref || '@' + match.path) + (dir ? '/' : opens ? '' : ' ')
    atQueryRef.current = null
    setAt(null)
    const hadCaret = isCaretInsideEditor(editor)
    editor.focus()
    if (!hadCaret) {
      if (savedRangeRef.current && editor.contains(savedRangeRef.current.startContainer)) {
        const sel = window.getSelection()
        sel?.removeAllRanges()
        sel?.addRange(savedRangeRef.current.cloneRange())
      } else {
        setCaretAtEnd(editor)
      }
    }
    replaceTextInCurrentRun(editor, at.start, at.start + 1 + at.query.length, text)
    const next = parseEditorDom(editor, quotesByIdRef.current)
    segmentsRef.current = next
    setSegments(next)
    saveCurrentRange()
    if (opens) syncAtRef()
  }, [at, saveCurrentRange, syncAtRef])

  // ── AskUserQuestion ───────────────────────────────────────────────────────
  // The agent parks the turn and waits for answers; the questions arrive as an event and are
  // answered through AgentService.AnswerQuestion (the TUI answers the same channel via
  // RespondToAskUser). Pending questions are kept per session so a background session's
  // question never hijacks the foreground UI — and NOT cleared on session switch: the agent
  // is still parked, so switching back must show the same form.
  const [asks, setAsks] = useState<Record<string, { toolId: string; questions: Question[] }>>({})
  const clearAsk = useCallback((sid: string) => {
    setAsks((prev) => {
      if (!prev[sid]) return prev
      const next = { ...prev }
      delete next[sid]
      return next
    })
  }, [])
  const answer = useCallback((sid: string, answers: Record<string, string> | null) => {
    clearAsk(sid)
    // nil answers = the user declined; the model is told the question went unanswered instead
    // of being handed a made-up choice.
    AgentService.AnswerQuestion(sid, answers, null).catch(() => {})
  }, [clearAsk])
  // answerCurrent is the stable callback the transcript form uses for the session on screen.
  const answerCurrent = useCallback((a: Record<string, string> | null) => answer(currentId, a), [currentId, answer])

  // ── Bash 权限确认 ─────────────────────────────────────────────────────────
  // A bash `ask` rule parks the turn until the user decides in the app; the request arrives
  // as an event and is answered through AgentService.AnswerPermission with the tool call id
  // it names. Same keying as the questions above (per session, NOT cleared on session switch
  // — the agent is still parked), and the same reason: a background session's ask must not
  // hijack the foreground UI, but switching back must still show it.
  //
  // The entry keeps the answer's own state (busy / err) rather than dropping on click: the
  // wait is ended by the BACKEND accepting the answer, and a refused one (the run is gone, the
  // ask was already answered) must stay visible with its reason instead of vanishing into a
  // turn that will never move again.
  type PermEntry = { req: PermissionRequest; busy?: boolean; err?: string }
  const [perms, setPerms] = useState<Record<string, PermEntry[]>>({})
  const clearPerm = useCallback((sid: string, toolId?: string) => {
    setPerms((prev) => {
      const list = prev[sid]
      if (!list || list.length === 0) return prev
      const next = { ...prev }
      if (!toolId) {
        delete next[sid]
        return next
      }
      const kept = list.filter((e) => e.req.toolId !== toolId)
      if (kept.length === list.length) return prev
      if (kept.length === 0) delete next[sid]
      else next[sid] = kept
      return next
    })
  }, [])
  const answerPerm = useCallback((sid: string, req: PermissionRequest, decision: PermissionDecision) => {
    setPerms((prev) => {
      const list = prev[sid]
      if (!list) return prev
      const idx = list.findIndex((e) => e.req.toolId === req.toolId)
      if (idx < 0 || list[idx].busy) return prev
      const nextList = list.slice()
      nextList[idx] = { ...list[idx], busy: true, err: undefined }
      return { ...prev, [sid]: nextList }
    })
    AgentService.AnswerPermission(sid, req.toolId, decision)
      .then((res) => {
        if (res === 'ok') {
          clearPerm(sid, req.toolId) // the backend took the decision: this call is no longer waiting
          return
        }
        setPerms((prev) => {
          const list = prev[sid]
          if (!list) return prev
          const idx = list.findIndex((e) => e.req.toolId === req.toolId)
          if (idx < 0) return prev
          const nextList = list.slice()
          nextList[idx] = { req: list[idx].req, err: res || '回答失败' }
          return { ...prev, [sid]: nextList }
        })
      })
      .catch(() => {
        setPerms((prev) => {
          const list = prev[sid]
          if (!list) return prev
          const idx = list.findIndex((e) => e.req.toolId === req.toolId)
          if (idx < 0) return prev
          const nextList = list.slice()
          nextList[idx] = { req: list[idx].req, err: '回答失败（后端不可达）' }
          return { ...prev, [sid]: nextList }
        })
      })
  }, [clearPerm])
  // answerPermCurrent is the stable callback the transcript form uses for the session on screen.
  const answerPermCurrent = useCallback((toolId: string, decision: PermissionDecision) => {
    const cur = (perms[currentId] || []).find((e) => e.req.toolId === toolId)
    if (cur) answerPerm(currentId, cur.req, decision)
  }, [currentId, perms, answerPerm])

  // ── Pending queue / steer ─────────────────────────────────────────────────
  // Queue ops keep pendingRef in sync so event listeners (which can only see the latest
  // values through refs, not stale render closures) always act on the freshest queue.
  //
  // An entry is a COMMITTED message (Outgoing), not a string: a queued message may carry
  // attachments, and the references that reach the model plus the display a bubble shows have to
  // travel with it until the steer point drains the queue.
  const [pending, setPending] = useState<Record<string, Outgoing[]>>({})
  const pendingRef = useRef<Record<string, Outgoing[]>>({})
  const enqueuePending = useCallback((sid: string, out: Outgoing) => {
    const next = { ...pendingRef.current, [sid]: [...(pendingRef.current[sid] || []), out] }
    pendingRef.current = next
    setPending(next)
  }, [])
  const dropPending = useCallback((sid: string, idx: number) => {
    const list = pendingRef.current[sid] || []
    const next = { ...pendingRef.current, [sid]: list.filter((_, i) => i !== idx) }
    pendingRef.current = next
    setPending(next)
  }, [])
  const editPending = useCallback((sid: string, idx: number) => {
    const list = pendingRef.current[sid] || []
    const item = list[idx]
    if (!item) return
    const next = { ...pendingRef.current, [sid]: list.filter((_, i) => i !== idx) }
    pendingRef.current = next
    setPending(next)
    const pieceSegments: DraftSegment[] = item.segments?.length
      ? item.segments.map((s) => (s.type === 'quote' ? { type: 'quote', quote: { ...s.quote } } : { ...s }))
      : (item.draftText ?? item.display) ? [{ type: 'text', text: item.draftText ?? item.display }] : []
    const cur = segmentsRef.current
    const combined: DraftSegment[] = hasDraftContent(cur) && pieceSegments.length
      ? [...pieceSegments, { type: 'text', text: '\n' }, ...cur]
      : pieceSegments.length ? pieceSegments : cur
    applySegments(combined, true)
    if (item.attachments?.length) {
      setAttachments((c) => [...item.attachments!, ...c])
    }
  }, [applySegments])
  const clearPending = useCallback((sid: string) => {
    if (!(pendingRef.current[sid] || []).length) return
    const next = { ...pendingRef.current, [sid]: [] }
    pendingRef.current = next
    setPending(next)
  }, [])
  // takePending joins and clears the queue — the single drain point for steer injection / send-now /
  // auto-flush. The three halves join the way they were queued: texts separated by a blank line,
  // displays the same, pictures in order.
  const takePending = useCallback((sid: string): Outgoing | null => {
    const list = pendingRef.current[sid] || []
    if (!list.length) return null
    const next = { ...pendingRef.current, [sid]: [] }
    pendingRef.current = next
    setPending(next)
    return {
      text: list.map((q) => q.text).join('\n\n'),
      display: list.map((q) => q.display).join('\n\n'),
      images: list.flatMap((q) => q.images),
    }
  }, [])
  // rekeySessions follows auto-compaction: the queued messages are the conversation's, so
  // they move to the child session with it (the transcript does NOT — see useTranscript).
  const rekeySessions = useCallback((from: string, to: string) => {
    if (!from || !to || from === to) return
    const moveKey = <T,>(rec: Record<string, T>): Record<string, T> => {
      if (!(from in rec)) return rec
      const { [from]: kept, ...rest } = rec
      return { ...rest, [to]: kept }
    }
    setPending(moveKey)
    pendingRef.current = moveKey(pendingRef.current)
    setAsks(moveKey)
    setPerms(moveKey)
    if (prevSidRef.current === from) {
      prevSidRef.current = to
    } else if (from in draftsRef.current) {
      draftsRef.current[to] = draftsRef.current[from]
      delete draftsRef.current[from]
    }
  }, [])

  // ── Sending ───────────────────────────────────────────────────────────────
  // sendText appends the user message + a running assistant placeholder and starts a backend
  // turn. Shared by the composer, the queue's "send now" and the auto-flush after a naturally
  // completed turn.
  //
  // The bubble is drawn from DISPLAY, so a message that attached pictures shows the reader's own
  // words (plus the pictures) rather than the references folded into what the model receives.
  const sendText = useCallback((out: Outgoing, targetSid?: string) => {
    const text = out.text.trim()
    if (!text) return
    const display = out.display.trim() || text
    const sid = targetSid || currentId
    const ts = Date.now()
    const tsStr = new Date().toISOString()
    const placeholder = `a-${ts}`
    const bubble: Message = {
      id: `u-${ts}`, role: 'user', text: display, ts: tsStr,
      images: out.images.length ? out.images : undefined,
    }
    const waiting: Message = { id: placeholder, role: 'assistant', running: true, parts: [], ts: tsStr }
    updateSession(sid, (prev) => [...prev, bubble, waiting])
    // Held against a page that is already in flight: a compaction switch re-reads the conversation
    // from disk, and this send can land in that window (see useTranscript's holdLocal).
    holdLocal(sid, [bubble, waiting])
    markRunning(sid, true)
    if (sid === currentId) scrollToBottom(true)
    // The backend is told WHICH session this belongs to and answers with a reason when no turn
    // starts (no such session, or one already running). Rendering that reason in the placeholder
    // this call just opened is what keeps a message that never went out from looking like one that
    // did: otherwise the bubble sits at 正在执行 forever, waiting for a reply to a turn nobody is
    // running, with nothing on screen saying so.
    AgentService.SendMessage(sid, text, display).then((why) => {
      if (!why || why === 'ok') return
      updateSession(sid, (list) => list.map((m) => (
        m.id === placeholder ? { ...finishNotice(m, why), running: false } : m
      )))
      markRunning(sid, false)
    }).catch(() => {
      updateSession(sid, (list) => list.map((m) => (
        m.id === placeholder ? { ...finishNotice(m, '消息没有发出去'), running: false } : m
      )))
      markRunning(sid, false)
    })
  }, [currentId, updateSession, markRunning, scrollToBottom])

  // runCommand sends a slash command. It renders exactly like a message — user bubble plus a
  // running assistant placeholder, so the command's streamed output has somewhere to land —
  // but the backend dispatches it instead of starting a chat turn. A non-empty result means
  // the command never ran (unknown, or the session is busy): that is shown as a notice rather
  // than an empty reply.
  const runCommand = useCallback((text: string) => {
    const sid = currentId
    const ts = Date.now()
    const tsStr = new Date().toISOString()
    // The placeholder is a bubble this composer opened, and it is the composer that closes it:
    // a side-channel command (/review, /commit) sends no content into the conversation, so the
    // bubble has to become one line saying what happened (see closeCommandOnOneOff).
    // Addressing it by the id remembered here beats "the newest running assistant".
    commandSlots.current.set(sid, { id: `a-${ts}`, kind: commandName(text) })
    const bubble: Message = { id: `u-${ts}`, role: 'user', text, ts: tsStr }
    // command is what the status line says while a side-channel run works (see
    // oneOffRunningLabel): this placeholder has no parts for its whole life, so without it the
    // bubble reports 「正在思考…」 while /commit or /review is running bash.
    const waiting: Message = { id: `a-${ts}`, role: 'assistant', running: true, parts: [], ts: tsStr, command: commandName(text) }
    updateSession(sid, (prev) => [...prev, bubble, waiting])
    // Held for the same reason a send is: /compact switches the conversation to its child mid-command
    holdLocal(sid, [bubble, waiting])
    markRunning(sid, true)
    scrollToBottom(true)
    const refuse = (label: string) => {
      commandSlots.current.delete(sid)
      applyToSession(sid, 'assistant', (m) => ({ ...finishNotice(m, label), running: false }))
      markRunning(sid, false)
    }
    AgentService.RunCommand(text).then((refusal) => {
      if (refusal) refuse(refusal)
    }).catch(() => refuse('命令执行失败'))
  }, [currentId, updateSession, markRunning, scrollToBottom, applyToSession])

  // closeCommandSlot turns the placeholder a command opened into its one-line anchor, and is the
  // ONE place that does so — the two facts below differ only in how much they know.
  //
  // It addresses the slot BY SESSION: the run that is ending may belong to a conversation the
  // reader has left, and its bubble is still in that conversation's store (which is per session),
  // so there is no reason to drop the news just because it is off screen.
  //
  // A bubble that has STOPPED is left alone: a command whose output IS the conversation (/sh,
  // /compact, /trim) has already had its placeholder closed by the turn_complete it streamed
  // (see agentEvents.ts's agent:event), and that output must not gain a 「命令已结束」 line on
  // top of it. Both endings arrive as events in order, turn_complete first — so "still running"
  // is exactly the question "did anything close this?", and the answer decides whether this
  // handler speaks.
  //
  // The line carries the 'oneoff' action: this path only ever closes a SIDE-CHANNEL run, so the
  // click leads to the run's process in the panel — which, for a /commit, is the only place it
  // lives (the run does not open the panel by itself).
  const closeCommandSlot = useCallback((sid: string, label: string) => {
    const slot = commandSlots.current.get(sid)
    if (!slot) return
    commandSlots.current.delete(sid)
    updateSession(sid, (list) => list.map((m) => (
      m.id === slot.id && m.running ? { ...finishNotice(m, label, undefined, 'oneoff'), running: false } : m
    )))
    markRunning(sid, false)
  }, [updateSession, markRunning])

  // The placeholder's PRECISE end: the run's own `agent:oneoff` end event, which knows how it
  // ended and — for /commit — what the commit was.
  //
  // It is read HERE rather than handed down from App's one-off stream because that stream is
  // per displayed session and travels through React state, while the slot is the composer's,
  // keyed per session, and has to close on the very event that ended the run — in order, before
  // `agent:idle` arrives right behind it. That ordering is the fix for a real race: the state
  // path could land after the idle handler had already taken the slot, leaving the generic
  // 「已完成」 line instead of the run's own result.
  const closeCommandOnOneOff = useCallback((run: OneOffRun) => {
    closeCommandSlot(run.sessionId, oneOffDoneLabel(run))
  }, [closeCommandSlot])

  // The placeholder's DURABLE end. `agent:idle` is emitted for a session whatever is displayed,
  // so it is what closes a slot whose precise event was missed (a restart between the two, a run
  // that ended while its event had nowhere to land). It arrives after the precise event, which
  // has already taken the slot — this only ever speaks when that one did not, and then it knows
  // just what the command was and whether it finished.
  const closeCommandOnIdle = useCallback((sid: string, reason: string) => {
    const slot = commandSlots.current.get(sid)
    if (!slot) return
    // A command the panel has no word for (/dream) is named the way the reader typed it.
    const named = oneOffKindLabel(slot.kind)
    const what = !slot.kind ? '命令' : named === slot.kind ? `/${slot.kind}` : named
    // /commit has no report to point at; its line names the run and stops there.
    const reportTail = slot.kind === 'commit' ? '' : ' · 过程与报告在右侧面板'
    if (reason === 'complete') {
      closeCommandSlot(sid, `⤴ ${what}已完成${reportTail}`)
      return
    }
    if (reason === 'interrupted') {
      closeCommandSlot(sid, `⏹ ${what}已停止 · 过程在右侧面板`)
      return
    }
    closeCommandSlot(sid, `⚠ ${what}没有跑完 · 过程在右侧面板`)
  }, [closeCommandSlot])

  // Both listeners are deliberately subscribed ONCE, reading the current callback through a
  // ref: they are the two halves of a command's ending, and a re-subscribe on every session
  // switch would open a gap in exactly the moment one of them is the only thing that reports it.
  const closeOnIdleRef = useRef(closeCommandOnIdle)
  closeOnIdleRef.current = closeCommandOnIdle
  const closeOnOneOffRef = useRef(closeCommandOnOneOff)
  closeOnOneOffRef.current = closeCommandOnOneOff
  useEffect(() => {
    const offOneOff = Events.On('agent:oneoff', (event) => {
      const run = oneOffRunFrom(event.data)
      if (!run || run.phase === 'start') return
      closeOnOneOffRef.current(run)
    })
    const offIdle = Events.On('agent:idle', (event) => {
      const d = event.data as { sessionId?: string; reason?: string }
      if (d?.sessionId) closeOnIdleRef.current(d.sessionId, d.reason || '')
    })
    return () => {
      offOneOff?.()
      offIdle?.()
    }
  }, [])

  // runBtw sends a /btw side question. It deliberately renders NOTHING of its own: the note's
  // card carries the question and the answer (agentEvents.ts inserts it on the 'start' event), so
  // the user bubble and the running placeholder runCommand opens would be a second copy that
  // nothing closes. A refusal (session busy, another note still answering) has no card to land
  // in, so it becomes a notice of its own — the one thing this path does draw.
  const runBtw = useCallback((text: string) => {
    const sid = currentId
    const refuse = (label: string) => {
      if (!sid) return
      updateSession(sid, (list) => [...list, {
        id: `notice-btw-${Date.now()}`, role: 'assistant', ts: new Date().toISOString(),
        parts: [{ type: 'notice', label, done: true }],
      }])
    }
    AgentService.RunCommand(text).then((refusal) => {
      if (refusal) refuse(refusal)
    }).catch(() => refuse('旁注没有发出去'))
  }, [currentId, updateSession])

  // route is the single decision about a committed message: a "/..." text that names a command
  // this desktop knows (a built-in in cmdList, a skill in skillCmdList) is dispatched as that
  // command; any other "/..." text is an ordinary message, the same as the TUI; while a turn is
  // running the message queues for the next steer point instead of starting a competing turn;
  // otherwise it starts one.
  const route = useCallback((out: Outgoing) => {
    if (isKnownCommand(out.text, cmdList, skillCmdList)) {
      const modelQuery = parseModelCommand(out.text)
      if (modelQuery !== null && onOpenModelPalette) {
        onOpenModelPalette(modelQuery)
        return
      }
      if (isBtwCommand(out.text)) runBtw(out.text)
      else runCommand(out.text)
      return
    }
    if (running) {
      enqueuePending(currentId, out)
      return
    }
    sendText(out)
  }, [running, currentId, enqueuePending, sendText, runCommand, runBtw, onOpenModelPalette, cmdList, skillCmdList])

  // submit sends text the user did not type into the box — the diff panel's 发给 agent.
  // It rides this route rather than a channel of its own, for the same reason: a busy
  // session has to queue, not refuse. There is no draft behind it, so what a transcript shows is
  // the text itself.
  const submit = useCallback((text: string) => {
    const t = text.trim()
    if (t) route({ text: t, display: t, images: [] })
  }, [route])

  // 设备上说的那句话。它和 diff 面板的「发给 agent」是同一种东西——一句「用户没说出口
  // 但已经定下来」的文本——所以走同一个 submit，也就自动继承了 route：空闲时开一个
  // turn，在跑时进队列等 steer 点（设计文档 §7）。
  //
  // 后端送来的 payload 只有文本、**没有会话 id**，这是有意的：哪个会话是「当前」的
  // 只有这里知道，所以也由这里决定它归谁（route 用的是 currentId）。
  useEffect(() => {
    const off = Events.On('badge:voice', (event) => {
      const text = (event.data as { text?: string } | undefined)?.text
      if (text) submit(text)
    })
    return () => off()
  }, [submit])

  // ── Voice input (the microphone button) ───────────────────────────────────
  //
  // The SAME transcription half as the badge's voice, a different delivery: the device has no
  // keyboard, so its text becomes a message on the spot (`badge:voice` → submit above); the desktop
  // has one, so this text becomes a DRAFT — spliced into the box at the caret, sent only when the
  // reader presses Enter. A misheard word is cheaper to fix than a sent message is to unsend.
  //
  // Three events, because the three do different things here: state redraws the button, text goes
  // into the box, notice says one line above it. The backend owns the state machine (it owns the
  // microphone and the 60s watchdog that closes an abandoned recording), so a click never guesses.
  useEffect(() => {
    AgentService.VoiceInputAvailable().then(setVoiceAvailable).catch(() => setVoiceAvailable(false))
  }, [])

  useEffect(() => {
    const offState = Events.On('voice:state', (event) => {
      const state = (event.data as { state?: string } | undefined)?.state
      if (state) {
        setVoiceState(state as VoiceUiState)
        // 离开录音后音量条归零：不会有一个残留的半格音量。
        if (state !== 'recording') setVoiceLevel(0)
      }
    })
    const offText = Events.On('voice:text', (event) => {
      const text = (event.data as { text?: string } | undefined)?.text
      // Trail space: dictation is almost always continued by typing (or by starting to type).
      if (text) insertAtCaret(text, true, false)
    })
    const offNotice = Events.On('voice:notice', (event) => {
      const message = (event.data as { message?: string } | undefined)?.message
      if (message) setVoiceNotice(message)
    })
    const offLevel = Events.On('voice:level', (event) => {
      const level = (event.data as { level?: number } | undefined)?.level
      if (typeof level === 'number') setVoiceLevel(Math.max(0, Math.min(1, level)))
    })
    return () => { offState(); offText(); offNotice(); offLevel() }
  }, [insertAtCaret])

  // toggleVoice is the whole gesture — the button's click and the ⌘⇧M shortcut call the same one.
  // It asks the BACKEND to flip, and the backend decides which way that is: the direction depends on
  // whether the microphone is open, and that is a fact only Go has (the state this component draws
  // arrives over events, which lag by exactly the moment that matters — the first authorization
  // window). A local boolean here would make a second press stop a recording that never started.
  const toggleVoice = useCallback(() => {
    AgentService.ToggleVoiceInput()
      .catch((err: unknown) => setVoiceNotice(err instanceof Error ? err.message : String(err)))
  }, [])

  // A voice notice is transient like the paste one: it reports something about the recording that
  // just ended, and the reader either retries or moves on.
  useEffect(() => {
    if (!voiceNotice) return
    const t = window.setTimeout(() => setVoiceNotice(''), VOICE_NOTICE_MS)
    return () => window.clearTimeout(t)
  }, [voiceNotice])

  // A composer hint (bare /commit in a multi-root session) is transient like
  // the voice notice: the picker that just opened is the real explanation.
  useEffect(() => {
    if (!slashHint) return
    const t = window.setTimeout(() => setSlashHint(''), VOICE_NOTICE_MS)
    return () => window.clearTimeout(t)
  }, [slashHint])

  // send is the composer's own entry point: it owns the text box and the attachment strip, so it
  // folds them together and clears both first.
  //
  // A "/..." text that names a command is a command, and a command takes no attachments: the
  // pictures STAY in the box (nothing is dropped silently) while the command runs on its own.
  // Folding them in would have appended the references as the command's arguments. Text that
  // merely starts with "/" (a pasted path…) is a message, so its pictures travel with it.
  const send = useCallback(() => {
    const segs = segmentsRef.current
    const plain = plainTextFromSegments(segs).trim()
    // Multi-root /commit with no workspace chosen: the run must not guess which
    // repositories to write commits in, so open the picker instead of sending.
    // The backend refuses the same thing as a backstop (desktop/commit_roots.go).
    if (commitChoicesList.length > 0 && !segmentsHaveQuotes(segs) && plain === `/${COMMIT_COMMAND}`) {
      applySegments([{ type: 'text', text: `/${COMMIT_COMMAND} ` }], true)
      setSlashHint('先选择要提交的工作区')
      return
    }
    const isCmd = !segmentsHaveQuotes(segs) && isKnownCommand(plain, cmdList, skillCmdList)
    const carried = isCmd ? [] : attachments
    const out = composeMessage(segs, carried)
    if (!out.text) return
    closeAt()
    applySegments([])
    if (carried.length) setAttachments([])
    route(out)
  }, [attachments, closeAt, applySegments, route, cmdList, skillCmdList, commitChoicesList])

  // acceptCommand completes the palette's highlighted name into the input, leaving a trailing
  // space so arguments follow naturally. Completing rather than sending is deliberate:
  // "/rev" + Enter should not run the wrong command.
  // The one exception is /model on Enter or click (`immediate`), which opens the searchable modal
  // directly — non-destructive, and the modal itself owns the search box. Tab still completes
  // `/model ` so arguments can be typed inline if desired.
  const acceptCommand = useCallback((cmd?: CommandVO, immediate = false) => {
    if (!cmd) return
    setCmdIdx(0)
    if (immediate && cmd.name === MODEL_COMMAND && onOpenModelPalette) {
      applySegments([])
      onOpenModelPalette('')
      return
    }
    applySegments([{ type: 'text', text: '/' + cmd.name + ' ' }], true)
  }, [applySegments, onOpenModelPalette])

  // sendPendingNow is the queue's "[立即发送]": interrupt the running turn and send the queued
  // text as the next one.
  //
  // Two things have to be true at once, and the ORDER is what makes them so:
  //   1. the interrupted turn's segment is sealed BEFORE the new message is placed — its
  //      terminal event (error / interrupted) targets "the newest running assistant", so a
  //      message placed first would be the one marked 已停止 (and its own reply dropped);
  //   2. the assistant placeholder is NOT placed here at all — the stream events open it (see
  //      applyToSession's openIfMissing), because the backend starts the next turn while the
  //      stop call is still on its way back, so its first delta can beat this function.
  // Only the user's bubble goes in now: it has to stay above the reply.
  const sendPendingNow = useCallback(async () => {
    const sid = currentId
    const out = takePending(sid)
    if (!out || !out.text.trim()) return
    setSendingNow(true)

    if (!running) {
      // Nothing to interrupt: the plain send path places both bubbles and owns the IPC.
      sendText(out)
      setSendingNow(false)
      return
    }

    sealRunningSegment(sid)
    const ts = Date.now()
    const bubble: Message = {
      id: `u-${ts}`, role: 'user', text: out.display || out.text, ts: new Date(ts).toISOString(),
      images: out.images.length ? out.images : undefined,
    }
    updateSession(sid, (prev) => [...prev, bubble])
    holdLocal(sid, [bubble])
    markRunning(sid, true)
    scrollToBottom(true)

    const requeue = () => {
      // Nothing was sent, so the segment we just opened must be closed again — and the message
      // belongs back in the queue rather than in the transcript as if it had gone out.
      sealRunningSegment(sid)
      enqueuePending(sid, out)
      refreshRunning()
    }
    try {
      const ret = await AgentService.StopAndSend(sid, out.text, out.display || out.text)
      if (ret && ret !== 'ok') requeue()
    } catch {
      requeue()
    }
    setSendingNow(false)
  }, [currentId, running, takePending, updateSession, enqueuePending, scrollToBottom,
      sealRunningSegment, markRunning, refreshRunning, sendText])

  // answerSteer replies to the agent's steer_check for a session: queued messages are drained,
  // shown in the transcript and injected; otherwise the empty string unblocks the agent loop
  // without steering.
  //
  // The injection is ACK'D, not assumed. Steer answers 'ok' only when the text reached the loop's
  // steer channel; 'not running' (the turn ended under the steer point) and 'dropped' (a value was
  // already in the channel) both mean the model will never see it — and before this was checked,
  // the transcript kept a bubble answering a question that was never asked. So the split is drawn
  // first (it has to be, or the segment after the tool work is the wrong one), and a refusal takes
  // it back and returns the message to the queue, where the reader sees it again and the next
  // steer point — or 「立即发送」, or the auto-flush after a natural end — sends it.
  const answerSteer = useCallback((sid: string) => {
    const out = takePending(sid)
    if (!out || !out.text) {
      AgentService.Steer(sid, '', '').catch(() => {})
      return
    }
    const display = out.display || out.text
    const placed = injectSteerVisual(sid, display, new Date().toISOString(), out.images)
    const backToQueue = () => {
      retractSteerVisual(sid, placed)
      enqueuePending(sid, out)
    }
    AgentService.Steer(sid, out.text, display).then((ret) => {
      if (ret && ret !== 'ok') backToQueue()
    }).catch(backToQueue)
  }, [takePending, injectSteerVisual, retractSteerVisual, enqueuePending])

  // ── Subscriptions ─────────────────────────────────────────────────────────
  // A session switch changes the working directory, so any open picker is stale.
  useEffect(() => { closeAt() }, [currentId, closeAt])

  // The slash commands the desktop supports. Built-ins are fetched once (baked into the build);
  // skills depend on the active session's workspace tree and can change on disk or via the Skill
  // tool, so they refresh on session switch and whenever the user starts typing "/".
  useEffect(() => {
    AgentService.ListCommands().then((list) => setCmdList(list || [])).catch(() => {})
  }, [])

  const refreshSkillCommands = useCallback((sid: string) => {
    const seq = ++skillCmdSeqRef.current
    AgentService.ListSkillCommands(sid)
      .then((list) => {
        if (seq !== skillCmdSeqRef.current) return
        setSkillCmdList(list || [])
      })
      .catch(() => {
        if (seq !== skillCmdSeqRef.current) return
        setSkillCmdList([])
      })
  }, [])

  useEffect(() => {
    refreshSkillCommands(currentId)
  }, [currentId, refreshSkillCommands])

  // Native file drops arrive from Go (the webview cannot read dropped paths): an IMAGE becomes a
  // draft attachment (the same thing a paste makes — the strip draws it, and its reference is
  // folded in at send), everything else is resolved into @-references and spliced in at the caret,
  // because a file the reader dragged in is usually something they want the agent to *read*.
  useEffect(() => {
    const off = Events.On('agent:filedrop', (event) => {
      const d = event.data as { paths?: string[] } | undefined
      if (!d?.paths?.length) return
      const paths = d.paths
      ;(async () => {
        try {
          const files = (await AgentService.ResolveDroppedPaths(currentId, paths)) || []
          const images = files.filter((f) => f.kind === 'image' && f.path)
          if (images.length) {
            setAttachments((prev) => [...prev, ...images.map((f) => ({ ref: f.ref, path: f.path, name: f.name }))])
          }
          const refs = files.filter((f) => f.kind !== 'image').map((f) => f.ref).filter(Boolean) as string[]
          if (!refs.length) return
          const batch = refs.join(' ')
          const open = atStateRef.current
          closeAt()
          if (open) {
            // Drop while the picker is open: replace the "@query" being typed.
            const editor = composerRef.current
            if (editor) {
              editor.focus()
              replaceTextInCurrentRun(editor, open.start, open.start + 1 + open.query.length, batch + ' ')
              syncFromEditor()
            }
            return
          }
          insertAtCaret(batch, true, false)
        } catch { /* ignore */ }
      })()
    })
    return () => off?.()
  }, [currentId, closeAt, insertAtCaret, syncFromEditor])

  // Questions arrive while the turn is parked; the form renders in the transcript (see
  // AssistantBubble), so pull the view down to it.
  useEffect(() => {
    const off = Events.On('agent:ask', (event) => {
      const d = event.data as { sessionId?: string; toolId?: string; questions?: Question[] } | undefined
      if (!d?.sessionId || !d.questions?.length) return
      setAsks((prev) => ({ ...prev, [d.sessionId as string]: { toolId: d.toolId || '', questions: d.questions as Question[] } }))
      // The form renders in the transcript, so follow it into view — but only while the user is
      // already parked at the bottom: yanking someone who is reading history down to a form
      // would be exactly the kind of interruption this UI should avoid.
      if (d.sessionId === currentId) scrollToBottom()
    })
    return () => off?.()
  }, [currentId, scrollToBottom])

  // 一条等待在别处被回答了——设备。前端自己回答时卡片是它自己清的，但设备走的是
  // 后端那条路直接调回答函数，窗口这边毫不知情：卡片会一直挂着，而且还能再点。
  // 回答成功后端就广播一次，这里按 kind 撤对应的那张。
  useEffect(() => {
    const off = Events.On('agent:ask_answered', (event) => {
      const d = event.data as { sessionId?: string; toolId?: string; kind?: string } | undefined
      if (!d?.sessionId) return
      if (d.kind === 'permission') clearPerm(d.sessionId, d.toolId)
      else clearAsk(d.sessionId)
    })
    return () => off?.()
  }, [clearAsk, clearPerm])

  // A permission request arrives while the turn is parked; same placement and same
  // follow-into-view rule as the questions above. Multiple parallel tool calls can
  // park concurrently under the same session, so each is tracked by its own toolId.
  useEffect(() => {
    const off = Events.On('agent:permission', (event) => {
      const d = event.data as PermissionRequest | undefined
      if (!d?.sessionId || !d.toolId) return
      setPerms((prev) => {
        const list = prev[d.sessionId] || []
        const idx = list.findIndex((e) => e.req.toolId === d.toolId)
        const nextList = idx >= 0 ? list.map((e, i) => (i === idx ? { req: d } : e)) : [...list, { req: d }]
        return { ...prev, [d.sessionId]: nextList }
      })
      // Only while the user is already parked at the bottom (see the ask listener).
      if (d.sessionId === currentId) scrollToBottom()
    })
    return () => off?.()
  }, [currentId, scrollToBottom])

  // agent:idle fires after a turn goroutine has fully exited (running already reset on the
  // backend). A NATURAL completion auto-sends whatever the user queued while the turn ran
  // (same drain semantics as TUI's TurnComplete); stopped/errored turns leave the queue for
  // the user to review, drop or send manually.
  useEffect(() => {
    const off = Events.On('agent:idle', (event) => {
      const d = event.data as { sessionId: string; reason: string; current?: boolean }
      clearAsk(d.sessionId) // the turn is over: nothing can still be waiting
      clearPerm(d.sessionId) // same fact for parked permissions
      // The read that the switch performed for the COMPACTION window is over by now — anything held
      // for this session either made it into the window or never had a page to land on (see
      // holdLocal). Dropping it here is what keeps the hold from outliving the send it was made for.
      releaseLocal(d.sessionId)
      if (d.reason !== 'complete') return
      const queued = pendingRef.current[d.sessionId] || []
      if (queued.length === 0) return
      const out = takePending(d.sessionId)
      if (out) sendText(out, d.sessionId)
    })
    return () => off?.()
  }, [sendText, takePending, clearAsk, clearPerm, releaseLocal])

  // ── Height (the contenteditable box hugs its content; the reader drags the top edge to overrule it) ──
  const [inputHeight, setInputHeight] = useState<number | null>(null)
  const dragHeightRef = useRef<number | null>(null)
  const heightDragRef = useRef<{ y: number; h: number } | null>(null)
  const heightDetachRef = useRef<(() => void) | null>(null)
  useEffect(() => () => heightDetachRef.current?.(), [])
  useLayoutEffect(() => {
    const h = dragHeightRef.current
    if (h !== null && composerRef.current) {
      composerRef.current.style.height = `${h}px`
      composerRef.current.style.maxHeight = `${h}px`
    }
  })
  useEffect(() => {
    const onResize = () => {
      setInputHeight((h) => (h === null ? h : Math.min(h, composerInputMaxH())))
    }
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [])

  const applyComposerHeight = (h: number | null) => {
    const el = composerRef.current
    if (!el) return
    el.style.height = h ? `${h}px` : ''
    el.style.maxHeight = h ? `${h}px` : ''
  }

  const startHeightDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    e.stopPropagation()
    const startH = inputHeight ?? composerRef.current?.offsetHeight ?? COMPOSER_INPUT_MIN_H
    const maxH = composerInputMaxH()
    heightDragRef.current = { y: e.clientY, h: startH }
    dragHeightRef.current = startH
    applyComposerHeight(startH)
    const heightAt = (clientY: number) => {
      const d = heightDragRef.current
      if (!d) return null
      return Math.max(COMPOSER_INPUT_MIN_H, Math.min(maxH, Math.round(d.h + (d.y - clientY))))
    }
    let raf = 0
    let pendingY: number | null = null
    const applyAt = (clientY: number) => {
      const h = heightAt(clientY)
      if (h === null || h === dragHeightRef.current) return
      dragHeightRef.current = h
      applyComposerHeight(h)
    }
    const move = (ev: PointerEvent) => {
      pendingY = ev.clientY
      if (!raf) {
        raf = window.requestAnimationFrame(() => {
          raf = 0
          if (pendingY !== null) {
            const y = pendingY
            pendingY = null
            applyAt(y)
          }
        })
      }
    }
    const finish = (ev: PointerEvent) => {
      const h = heightAt(ev.clientY)
      const committed = h !== null && h > COMPOSER_INPUT_MIN_H ? h : null
      heightDragRef.current = null
      dragHeightRef.current = null
      detach()
      applyComposerHeight(committed)
      setInputHeight(committed)
    }
    const detach = () => {
      if (raf) { window.cancelAnimationFrame(raf); raf = 0 }
      pendingY = null
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', finish)
      window.removeEventListener('pointercancel', finish)
      document.body.classList.remove('is-resizing-y')
      heightDetachRef.current = null
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', finish)
    window.addEventListener('pointercancel', finish)
    document.body.classList.add('is-resizing-y')
    heightDetachRef.current = detach
  }
  const nudgeHeight = (dir: number) => {
    const from = inputHeight ?? composerRef.current?.offsetHeight ?? COMPOSER_INPUT_MIN_H
    const next = Math.max(COMPOSER_INPUT_MIN_H, Math.min(composerInputMaxH(), from + dir * COMPOSER_INPUT_KEY_STEP))
    setInputHeight(next > COMPOSER_INPUT_MIN_H ? next : null)
  }
  const onHeightKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const dir = e.key === 'ArrowUp' ? 1 : e.key === 'ArrowDown' ? -1 : 0
    if (!dir) return
    e.preventDefault()
    nudgeHeight(dir)
  }
  const inputStyle = inputHeight
    ? { height: inputHeight, maxHeight: inputHeight }
    : undefined

  // ── Focus ─────────────────────────────────────────────────────────────────
  const focusInput = useCallback(() => composerRef.current?.focus(), [])
  const focusTranscript = useCallback(() => chatRef.current?.focus(), [chatRef])

  // insertRef puts a reference into the draft at the caret and focuses the box.
  const insertRef = useCallback((text: string) => {
    if (!text) return
    closeAt()
    insertAtCaret(text, true, false)
    composerRef.current?.focus()
  }, [closeAt, insertAtCaret])

  // insertQuote 把选中的文字以缩略引用块放入输入框（在记忆的光标处或末尾），不抢当前焦点。
  const insertQuote = useCallback((source: string, text: string) => {
    const body = text.trim()
    if (!body) return
    const editor = composerRef.current
    const quote: QuoteBlock = { id: `q-${nextQuoteIdRef.current++}`, source, text: body }
    if (!editor) {
      const next: DraftSegment[] = [...segmentsRef.current, { type: 'quote', quote }]
      segmentsRef.current = next
      setSegments(next)
      return
    }
    savedRangeRef.current = insertQuoteAtSavedRange(editor, quote, savedRangeRef.current, quotesByIdRef.current, chipCallbacks)
    const next = parseEditorDom(editor, quotesByIdRef.current)
    segmentsRef.current = next
    setSegments(next)
  }, [chipCallbacks])

  const hasQuotes = segmentsHaveQuotes(segments)
  const isEmpty = !hasDraftContent(segments)
  const canSend = !isEmpty || attachments.length > 0

  // The "/" palette is DERIVED from the plain text when there are no quote chips.
  // Supports both top-level `/<cmd-or-skill>` and `/skill <sub-or-skill>`.
  const allCmdList = useMemo(() => {
    if (skillCmdList.length === 0) return cmdList
    const seen = new Set(cmdList.map((c) => c.name.toLowerCase()))
    return [...cmdList, ...skillCmdList.filter((s) => !seen.has(s.name.toLowerCase()))]
  }, [cmdList, skillCmdList])

  const skillSubQuery = !hasQuotes && input.startsWith('/skill ') && !/\s/.test(input.slice('/skill '.length))
    ? input.slice('/skill '.length)
    : null
  const topCmdQuery = !hasQuotes && input.startsWith('/') && !/\s/.test(input.slice(1))
    ? input.slice(1)
    : null
  const cmdQuery = skillSubQuery !== null ? `skill ${skillSubQuery}` : topCmdQuery

  // Refresh the session's skill list when the user begins typing "/" so newly added/edited skills
  // or a changed workspace directory show up immediately without restarting or switching sessions.
  const prevSlashActiveRef = useRef(false)
  useEffect(() => {
    const active = cmdQuery !== null
    if (active && !prevSlashActiveRef.current) {
      refreshSkillCommands(currentId)
    }
    prevSlashActiveRef.current = active
  }, [cmdQuery, currentId, refreshSkillCommands])

  const skillSubList = useMemo<CommandVO[]>(() => [
    ...SKILL_SUBCOMMANDS,
    ...skillCmdList.map((s) => ({ name: `skill ${s.name}`, description: s.description, kind: 'skill' })),
  ], [skillCmdList])

  const cmdMatches = useMemo(() => {
    if (skillSubQuery !== null) {
      return matchSlashCommands(skillSubList, skillSubQuery, (c) => c.name.slice('skill '.length))
    }
    if (topCmdQuery !== null) {
      return matchSlashCommands(allCmdList, topCmdQuery)
    }
    return []
  }, [skillSubQuery, skillSubList, topCmdQuery, allCmdList])

  const cmdExact = cmdQuery !== null && (
    skillSubQuery !== null
      ? skillSubList.some((c) => c.name.toLowerCase() === cmdQuery.toLowerCase())
      : allCmdList.some((c) => c.name.toLowerCase() === cmdQuery.toLowerCase())
  )
  const cmdOpen = cmdQuery !== null && cmdDismissed !== cmdQuery && !cmdExact
  // A dismissal belongs to the query it was pressed on: once the query moves anywhere else —
  // including out of a slash draft altogether — it is forgotten, so coming back to the same text
  // (most of all the empty query of a bare "/") opens the palette again. Without this a dismissal
  // outlived its draft and the palette stayed silently shut until a session switch.
  useEffect(() => {
    if (cmdDismissed !== null && cmdDismissed !== cmdQuery) setCmdDismissed(null)
  }, [cmdDismissed, cmdQuery])

  // The /commit workspace picker. It owns the text after "/commit " while the
  // session is multi-root: the complete tokens are the chosen roots, the
  // trailing partial token is the query being typed. Mutually exclusive with
  // the "/" command palette (which closes once whitespace follows the name).
  const commitRest = !hasQuotes && input.startsWith(`/${COMMIT_COMMAND} `) && commitChoicesList.length > 0
    ? input.slice(COMMIT_COMMAND.length + 2)
    : null
  const commitParse = commitRest !== null ? parseCommitRest(commitRest) : null
  const commitSelectedKeys = new Set<string>()
  if (commitParse) {
    for (const tok of commitParse.tokens) {
      const c = commitChoiceForToken(commitChoicesList, tok)
      if (c) commitSelectedKeys.add(c.key)
    }
  }
  const commitItems: CommitRootItem[] = useMemo(() => {
    if (!commitParse) return []
    const q = commitParse.query.trim().toLowerCase()
    const rows = q
      ? [
          ...commitChoicesList.filter((c) => c.label.toLowerCase().startsWith(q) || c.key.toLowerCase().startsWith(q)),
          ...commitChoicesList.filter((c) => !c.label.toLowerCase().startsWith(q) && !c.key.toLowerCase().startsWith(q) &&
            (c.label.toLowerCase().includes(q) || c.desc.toLowerCase().includes(q))),
        ]
      : commitChoicesList
    return rows.map((c) => ({ key: c.key, label: c.label, desc: c.desc, selected: commitSelectedKeys.has(c.key) }))
    // commitSelectedKeys is rebuilt each render from commitParse; the two strings
    // it derives from are the real inputs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [commitParse?.query, commitParse?.tokens.join(' '), commitChoicesList])
  const commitOpen = commitParse !== null && commitDismissed !== input

  // toggleCommitChoice adds or removes one root in the draft argument (the
  // "all" row replaces the lot and closes the picker — it is complete).
  const toggleCommitChoice = useCallback((choice: CommitChoice) => {
    const cur = segmentsRef.current
    const plain = cur.length > 0 && !segmentsHaveQuotes(cur) ? plainTextFromSegments(cur) : ''
    const prevTokens = plain.startsWith(`/${COMMIT_COMMAND} `)
      ? parseCommitRest(plain.slice(COMMIT_COMMAND.length + 2)).tokens
      : []
    let nextTokens: string[]
    if (choice.all) {
      nextTokens = [choice.token]
    } else {
      const sel = new Set<string>()
      for (const tok of prevTokens) {
        const c = commitChoiceForToken(commitChoicesList, tok)
        if (c && !c.all) sel.add(c.key)
      }
      if (sel.has(choice.key)) sel.delete(choice.key)
      else sel.add(choice.key)
      nextTokens = commitChoicesList.filter((c) => !c.all && sel.has(c.key)).map((c) => c.token)
    }
    const text = nextTokens.length > 0
      ? `/${COMMIT_COMMAND} ${nextTokens.join(' ')} `
      : `/${COMMIT_COMMAND} `
    setCommitIdx(0)
    applySegments([{ type: 'text', text }], true)
    if (choice.all) setCommitDismissed(text)
  }, [commitChoicesList, applySegments])

  // commitChoiceAt maps a picker row index back to its choice.
  const commitChoiceAt = useCallback((i: number): CommitChoice | null => {
    const item = commitItems[i]
    if (!item) return null
    return commitChoicesList.find((c) => c.key === item.key) || null
  }, [commitItems, commitChoicesList])

  // dismissCommitPicker closes the picker for the draft text it was showing.
  const dismissCommitPicker = useCallback(() => {
    const segs = segmentsRef.current
    setCommitDismissed(segs.length > 0 ? plainTextFromSegments(segs) : '')
  }, [])

  const removeInspectedQuote = useCallback(() => {
    if (!inspected) return
    chipCallbacks.onRemove(inspected.quote.id, inspected.chipEl)
  }, [inspected, chipCallbacks])

  const setInput = useCallback((v: string) => {
    applySegments(v ? [{ type: 'text', text: v }] : [], false)
  }, [applySegments])

  return {
    // input box
    input, setInput, segments, isEmpty, canSend, composerRef, composingRef, syncFromEditor, saveCurrentRange, syncAtRef, closeAt, focusInput, focusTranscript, insertRef,
    // quote chips
    insertQuote, inspected, setInspected, removeInspectedQuote,
    // input box height (drag / arrow keys; never persisted)
    inputStyle, startHeightDrag, onHeightKey, nudgeHeight,
    // @-picker + "/" palette
    at, setAt, acceptAt, cmdOpen, cmdMatches, cmdIdx, setCmdIdx, cmdQuery, setCmdDismissed, acceptCommand,
    // /commit workspace picker (multi-root sessions only)
    commitOpen, commitItems, commitIdx, setCommitIdx, commitChoiceAt, toggleCommitChoice, dismissCommitPicker,
    // queue
    pending: pending[currentId] || [], dropPending: (i: number) => dropPending(currentId, i),
    editPending: (i: number) => editPending(currentId, i),
    clearPending: () => clearPending(currentId), sendPendingNow, sendingNow, rekeySessions,
    // questions
    ask: asks[currentId] || null, answer, answerCurrent, clearAsk,
    // bash permission (a policy `ask` rule parked the turn on the user)
    perms: perms[currentId] || [], answerPerm: answerPermCurrent, clearPerm,
    // sending
    send, submit, answerSteer,
    // pasted/dropped images (the strip above the box; folded into the text at send)
    onPaste, pasteError, attachments, attachImage, removeAttachment,
    // voice input (the microphone button; the backend owns the state, this reads it)
    voiceState, voiceAvailable, voiceNotice, voiceLevel, toggleVoice,
    // transient composer hint (bare /commit in a multi-root session)
    slashHint,
  }
}

// DraftAttachments is the strip of pictures the draft carries, drawn above the text. It is a
// THUMBNAIL, not a second way to name the file: the reference stays in the backend's hands (it is
// folded into the text at send), so nothing here decides how the model is handed the picture.
//
// Each one can be taken back before sending; the stored file stays behind, because the same
// screenshot may be pasted into a later message and a missing one is not something a reader could
// notice.
function DraftAttachments({ items, onRemove }: { items: DraftAttachment[]; onRemove: (index: number) => void }) {
  if (items.length === 0) return null
  return (
    <div className="composer-attachments">
      {items.map((a, i) => (
        <div className="composer-attachment" key={`${a.ref}-${i}`}>
          <img src={toLocalAsset(a.path, '')} alt={a.name} title={a.name} />
          <button className="composer-attachment-del" title="移除这张图" aria-label={`移除 ${a.name}`}
            onClick={() => onRemove(i)}><Icon as={X} size={11} /></button>
        </div>
      ))}
    </div>
  )
}

// PASTE_NOTICE_MS is how long a failed paste stays on screen: long enough to read one line, short
// enough that the box is clean again by the time the reader has retried the paste.
const PASTE_NOTICE_MS = 5000

// VOICE_NOTICE_MS is the same idea for what a recording has to say ("没有听到内容", "麦克风权限被
// 拒绝…"). Longer than a paste's: the remedy is sometimes "go and change a system setting", so the
// line has to survive being read twice.
const VOICE_NOTICE_MS = 8000

// VoiceUiState 是后端推给按钮的四个状态（desktop/voice.go 的 voiceState）。
//
// idle 什么都没发生；preparing 正在准备（首次使用多半是在等那个授权窗）；recording 麦克风开着，
// 再点一下结束；transcribing 音频到手、识别在跑。
type VoiceUiState = 'idle' | 'preparing' | 'recording' | 'transcribing'

// voiceButtonLabel 是按钮悬停时那一句话（也是它的 aria-label）。
//
// 它随状态变，因为每一步用户要做的动作都不一样——而「首次使用要先去弹窗里点允许」这件事尤其
// 说不出口就没有第二次机会：那个弹窗在系统那一层，页面上没有任何别的地方能提示它。
function voiceButtonLabel(state: VoiceUiState): string {
  switch (state) {
    case 'recording': return '正在录音，再点一下结束（语音输入）'
    case 'preparing': return '正在连接麦克风…就绪后会响一声提示音（首次使用需在系统弹窗里点「允许」）'
    case 'transcribing': return '正在识别…'
    default: return '语音输入：点一下开始录音'
  }
}

// readAsDataURL reads a clipboard File — a pasted image exists only as bytes, so this is the only
// way to reach them from the page.
export function readAsDataURL(f: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader()
    r.onload = () => resolve(String(r.result || ''))
    r.onerror = () => reject(new Error('read failed'))
    r.readAsDataURL(f)
  })
}

export type ComposerApi = ReturnType<typeof useComposer>

// ── The pieces the remote view shares ────────────────────────────────────────
// The desktop's input row is not one component the remote page can mount: useComposer owns
// local-only capabilities (the @/# pickers, slash commands, voice, file drops, the drag
// resizer) and talks to this app's AgentService. What the two views DO have in common is the
// queue and the two controls — so those are extracted here rather than copied, and a change to
// "排队 or 发送" or to the stop button's red ring reaches both.

// pendingBarTitle is the one sentence above the queue. `cronRunning` says the turn in flight is
// a scheduled task's, which refuses steering — a different promise from "will be inserted".
export function pendingBarTitle(running: boolean, cronRunning: boolean): string {
  if (!running) return '待发送消息'
  return cronRunning ? '待发送 · 等定时任务结束后发送' : '待发送 · 会在本轮工具调用结束后自动插入'
}

export function PendingBar({ running, cronRunning, items, sendingNow, onSendNow, onClear, onDrop, onEdit }: {
  running: boolean
  cronRunning?: boolean
  items: string[]
  sendingNow?: boolean
  onSendNow: () => void
  onClear: () => void
  onDrop: (index: number) => void
  onEdit?: (index: number) => void
}) {
  if (items.length === 0) return null
  return (
    <div className="pending-bar">
      <div className="pending-head">
        <span className="pending-title">
          {running ? <Icon as={Pause} size={11} /> : null}
          <span>{pendingBarTitle(running, !!cronRunning)}</span>
        </span>
        <span className="pending-actions">
          <button className="pending-send" disabled={sendingNow} onClick={onSendNow}>
            {sendingNow ? '正在停止…' : running ? '立即发送 · 打断' : '发送'}
          </button>
          <button className="pending-clear" onClick={onClear} title="清空待发送队列">清空</button>
        </span>
      </div>
      {items.map((t, i) => (
        <div className="pending-item" key={`${i}-${t.slice(0, 8)}`}>
          <span className="pending-bullet">·</span>
          <span className="pending-text" title={onEdit ? `${t}（点击放回输入框编辑）` : t}
            style={onEdit ? { cursor: 'pointer' } : undefined}
            onClick={onEdit ? () => onEdit(i) : undefined}>{t}</span>
          {onEdit ? (
            <button className="pending-del" title="放回输入框编辑" aria-label="放回输入框编辑" onClick={() => onEdit(i)}>
              <Icon as={Pencil} size={ICON_XS} />
            </button>
          ) : null}
          <button className="pending-del" title="撤回该条" aria-label="撤回该条" onClick={() => onDrop(i)}>
            <Icon as={X} size={ICON_XS} />
          </button>
        </div>
      ))}
    </div>
  )
}

// ComposerStatus is the row under the box, and its children ARE its modules: the desktop passes
// the working directory, the plan and the model/approval/agents/MCP/cron cluster; the remote view
// passes only the model and the approval switch, because the other modules act on THIS machine
// and would be dead controls there. The container is shared so the row cannot drift apart in
// padding, order or alignment between the two.
export function ComposerStatus({ children, className }: { children?: ReactNode; className?: string }) {
  return <div className={`composer-status${className ? ' ' + className : ''}`}>{children}</div>
}

// ComposerControls is the right-hand cluster: the stop control (with the red ring that says a
// turn is in flight) and the send button whose word is the queue's promise. `children` is where
// the desktop puts the microphone; the remote view has nothing to put there.
export function ComposerControls({ running, canSend, sendingNow, onSend, onStop, children }: {
  running: boolean
  canSend: boolean
  sendingNow?: boolean
  onSend: () => void
  onStop: () => void
  children?: ReactNode
}) {
  return (
    <div className="composer-actions">
      {children}
      {running && (
        <button className="stop-btn" title="停止生成" onClick={onStop} aria-label="停止生成">
          <Icon as={Square} className="stop-glyph" />
        </button>
      )}
      <button
        className={`send-btn${running ? ' is-queue' : ' is-icon'}`}
        onClick={onSend}
        disabled={!canSend || sendingNow}
        aria-label={running ? '排队发送' : '发送'}
        title={running ? '加入待发送队列（Enter）' : '发送（Enter）'}
      >
        <Icon as={ArrowUp} size={ICON_MD} />
        {running ? <span>排队</span> : null}
      </button>
    </div>
  )
}

// Composer renders the input row: the pending queue above it, the two pickers and the
// textarea, and the stop/send buttons. It owns no state — `api` is useComposer's return
// value — so what is rendered and what is sent can never disagree. The <footer> around it
// (and the status row that shares that footer) belongs to the caller.
export function Composer({ api, running, cronRunning, onStop, onPageTurn, status }: { api: ComposerApi; running: boolean; cronRunning?: boolean; onStop: () => void; onPageTurn: (delta: number) => void; status?: ReactNode }) {
  const { input, isEmpty, canSend, composerRef, composingRef, syncFromEditor, saveCurrentRange, syncAtRef, closeAt, at, setAt, acceptAt, cmdOpen, cmdMatches, cmdIdx, setCmdIdx, setCmdDismissed, cmdQuery, acceptCommand, commitOpen, commitItems, commitIdx, setCommitIdx, commitChoiceAt, toggleCommitChoice, dismissCommitPicker, pending, dropPending, editPending, clearPending, sendPendingNow, sendingNow, send, focusTranscript, inputStyle, startHeightDrag, onHeightKey, nudgeHeight, onPaste, pasteError, attachments, removeAttachment, voiceState, voiceAvailable, voiceNotice, voiceLevel, slashHint, toggleVoice, inspected, setInspected, removeInspectedQuote } = api
  const [composing, setComposing] = useState(false)

  // 斜杠补全打开时把系统输入法切到英文（和终端面板同一套原生切换 `SetInputMethod`），
  // 关掉再切回中文 —— 命令名是英文，中文输入法会把字母拼成候选词，补全筛不出来。
  // 只在开关跳变时切一次（`cmdOpen` 每次渲染重算，只在它变了时才动系统输入法）。
  const slashImeOpenRef = useRef(false)
  useEffect(() => {
    if (cmdOpen === slashImeOpenRef.current) return
    slashImeOpenRef.current = cmdOpen
    void AgentService.SetInputMethod(cmdOpen ? 'en' : 'zh').catch(() => {})
  }, [cmdOpen])

  // ONE line above the box: the voice status (preparing / recording / transcribing) or a paste
  // failure or a recording's complaint or a slash hint — they are never news at the same moment,
  // and two stacked lines would push the conversation up twice.
  const notice = pasteError ? `⚠ ${pasteError}` : voiceNotice ? voiceNotice : slashHint
  const voiceStatusText =
    voiceState === 'preparing' ? '正在连接麦克风…就绪后会响一声提示音'
      : voiceState === 'recording' ? '正在录音，再点一下结束'
        : voiceState === 'transcribing' ? '正在识别…'
          : ''
  const voiceLabel = voiceButtonLabel(voiceState)
  const placeholder = running ? '正在运行…Enter 加入待发送' : '发送消息给 Tachi…（@ 文件，# 会话/节点）'

  return (
    <>
      <PendingBar running={running} cronRunning={cronRunning} items={pending.map((q) => q.display)} sendingNow={sendingNow}
        onSendNow={sendPendingNow} onClear={clearPending} onDrop={dropPending} onEdit={editPending} />
      <div className="composer-box" data-file-drop-target="true">
        {/* The grab strip along the box's top edge: a real focusable separator, and the only way
            the reader says "I need more room to write this than the text itself asks for". It sits
            INSIDE the box — as an overlay on its top padding, so it costs the box no height — and
            it must not swallow the box's own focus (a click on it never focuses the field:
            that is what preventDefault is for). */}
        <div className="composer-resizer" role="separator"
          aria-orientation="horizontal" aria-label="调整输入框高度" tabIndex={0}
          title="向上拖动加高输入框（↑ ↓ 也可以）"
          onPointerDown={startHeightDrag} onKeyDown={onHeightKey} />
        {voiceStatusText ? (
          <div className={`voice-status${voiceState === 'recording' ? ' is-recording' : ''}`} role="status">
            {voiceState === 'recording' && <span className="voice-status-dot" aria-hidden="true" />}
            <span>{voiceStatusText}</span>
            {voiceState === 'recording' && (
              <span className="voice-level" aria-hidden="true">
                <span className="voice-level-fill" style={{ width: `${Math.round(voiceLevel * 100)}%` }} />
              </span>
            )}
          </div>
        ) : notice && <div className="paste-notice">{notice}</div>}
        {cmdOpen && (
          <CommandPicker
            items={cmdMatches}
            selected={Math.min(cmdIdx, Math.max(0, cmdMatches.length - 1))}
            onPick={(i) => acceptCommand(cmdMatches[i], true)}
            onHover={(i) => setCmdIdx(i)}
          />
        )}
        {commitOpen && (
          <CommitRootPicker
            items={commitItems}
            selected={Math.min(commitIdx, Math.max(0, commitItems.length - 1))}
            onToggle={(i) => { const c = commitChoiceAt(i); if (c) toggleCommitChoice(c) }}
            onHover={(i) => setCommitIdx(i)}
          />
        )}
        {at && (
          <AtFilePicker
            query={at.query}
            items={at.items}
            selected={at.idx}
            loading={at.loading}
            refCount={at.count}
            onPick={(i) => acceptAt(at.items[i])}
            onHover={(i) => setAt((p) => (p ? { ...p, idx: i } : p))}
          />
        )}
        {/* Pictures the draft carries, above the text: a paste or a dropped image is something the
            reader wants to SEE before sending, and the reference that attaches it is folded into the
            text only at send time (composeMessage) — that is what keeps a path out of the box. */}
        <DraftAttachments items={attachments} onRemove={removeAttachment} />
        {/* One row: the text + inline quote chips, and the controls beside it (bottom-aligned). */}
        <div className="composer-row">
          <div className="composer-input-wrap">
            {/* 占位文字是叠在输入框上的独立元素，不是 contenteditable 里的 ::before 伪元素——
                WebKit 会把伪元素当成可编辑内容的一部分，点进空输入框时光标偶尔落在它后面。 */}
            {isEmpty && !composing && <span className="composer-placeholder" aria-hidden="true">{placeholder}</span>}
            <div
              className="composer-input"
              ref={composerRef}
              contentEditable
              suppressContentEditableWarning
              role="textbox"
              aria-multiline="true"
              aria-label="发送消息给 Tachi"
              style={inputStyle}
              onFocus={() => {
                // Focus keeps the slash palette's promise: an open palette is typed in English
                // even when focus arrives after the palette opened (click away and back).
                void AgentService.SetInputMethod(cmdOpen ? 'en' : 'zh').catch(() => {})
              }}
              onInput={() => {
                if (composingRef.current) return
                syncFromEditor()
              }}
              onKeyUp={() => {
                if (composingRef.current) return
                saveCurrentRange()
                syncAtRef()
              }}
              onMouseUp={() => {
                saveCurrentRange()
                syncAtRef()
              }}
              onBlur={() => {
                saveCurrentRange()
                closeAt()
              }}
              onCompositionStart={() => {
                composingRef.current = true
                setComposing(true)
              }}
              onCompositionEnd={() => {
                window.setTimeout(() => {
                  composingRef.current = false
                  setComposing(false)
                  syncFromEditor()
                }, 0)
              }}
              onKeyDown={(e) => {
                const ime = composingRef.current || imeActive(e)
                const editor = composerRef.current
                // "/" is about to start a slash command: ask for English on the keydown itself
                // instead of waiting for the cmdOpen effect after the render. The switch is
                // asynchronous, so a fast next letter otherwise reaches the Chinese IME and gets
                // composed — the query never sees the Latin the reader typed.
                if (!ime && e.key === '/' && input === '') {
                  void AgentService.SetInputMethod('en').catch(() => {})
                }
                // ⌃U / ⌃D page the transcript.
                if (!ime && e.ctrlKey && (e.key === 'u' || e.key === 'd')) {
                  e.preventDefault()
                  onPageTurn(e.key === 'd' ? 1 : -1)
                  return
                }
                // ⌘⇧↑/⌘⇧↓ resize the box from INSIDE the field.
                if (!ime && isMod(e) && e.shiftKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
                  e.preventDefault()
                  nudgeHeight(e.key === 'ArrowUp' ? 1 : -1)
                  return
                }
                // While the @-picker is open it owns the navigation keys; an IME composing
                // (candidate selection) owns them first.
                if (!ime && at) {
                  const delta = listNav(e)
                  if (delta) {
                    e.preventDefault()
                    setAt((p) => (p && p.items.length
                      ? { ...p, idx: Math.max(0, Math.min(p.items.length - 1, p.idx + delta)) }
                      : p))
                    return
                  }
                  if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
                    if (at.items.length > 0) { e.preventDefault(); acceptAt(at.items[at.idx]); return }
                    if (e.key === 'Tab') { e.preventDefault(); closeAt(); return }
                  }
                  if (e.key === 'Escape') { e.preventDefault(); closeAt(); return }
                }
                // The /commit workspace picker owns the keys while it is open:
                // Tab toggles the highlighted row; Enter sends once a root is
                // chosen (or toggles the highlighted row while none is); Esc
                // dismisses it for this draft text.
                if (!ime && commitOpen) {
                  const delta = listNav(e)
                  if (delta) {
                    e.preventDefault()
                    setCommitIdx((i) => Math.max(0, Math.min(commitItems.length - 1, i + delta)))
                    return
                  }
                  if (e.key === 'Tab') {
                    e.preventDefault()
                    const c = commitChoiceAt(Math.min(commitIdx, Math.max(0, commitItems.length - 1)))
                    if (c) toggleCommitChoice(c)
                    return
                  }
                  if (e.key === 'Escape') { e.preventDefault(); dismissCommitPicker(); return }
                  if (e.key === 'Enter' && !e.shiftKey) {
                    e.preventDefault()
                    if (commitItems.length > 0 && commitItems.some((it) => it.selected)) { send(); return }
                    const c = commitChoiceAt(Math.min(commitIdx, Math.max(0, commitItems.length - 1)))
                    if (c) { toggleCommitChoice(c); return }
                    // Nothing matches the typed text and nothing is chosen: let the
                    // backend answer (it names the unknown workspace as a refusal).
                    if (commitItems.length === 0) { send(); return }
                  }
                }
                // The "/" palette owns the navigation keys while it is open.
                if (!ime && cmdOpen) {
                  const delta = listNav(e)
                  if (delta) {
                    e.preventDefault()
                    setCmdIdx((i) => Math.max(0, Math.min(cmdMatches.length - 1, i + delta)))
                    return
                  }
                  if (e.key === 'Tab') { e.preventDefault(); acceptCommand(cmdMatches[Math.min(cmdIdx, cmdMatches.length - 1)]); return }
                  if (e.key === 'Escape') { e.preventDefault(); setCmdDismissed(cmdQuery); return }
                  if (e.key === 'Enter' && !e.shiftKey && cmdMatches.length > 0) {
                    e.preventDefault()
                    acceptCommand(cmdMatches[Math.min(cmdIdx, cmdMatches.length - 1)], true)
                    return
                  }
                }
                if (!ime && editor && handleChipKeyDown(e, editor, syncFromEditor)) return
                if (e.key === 'Escape') {
                  if (ime) return
                  if (inspected) { e.preventDefault(); setInspected(null); return }
                  // When the box has a draft, claim Escape so leaving the input does not also
                  // dismiss an open side panel behind it. When the box is empty (e.g. right after
                  // running /commit or /review), leave focus without calling preventDefault so
                  // OneOffPanel can close on the very first Esc press.
                  if (!isEmpty) e.preventDefault()
                  focusTranscript()
                  return
                }
                if (e.key === 'Enter' && e.shiftKey) {
                  if (ime || !editor) return
                  e.preventDefault()
                  insertNewlineAtCaret(editor)
                  syncFromEditor()
                  return
                }
                if (e.key !== 'Enter') return
                if (ime) return
                e.preventDefault()
                send()
              }}
              onPaste={onPaste}
            />
          </div>
          <ComposerControls running={running} canSend={canSend} sendingNow={sendingNow}
            onSend={send} onStop={onStop}>
            {voiceAvailable && (
              <button
                className={`mic-btn${voiceState === 'recording' ? ' is-recording' : ''}`}
                onClick={toggleVoice}
                disabled={voiceState === 'preparing' || voiceState === 'transcribing'}
                title={voiceLabel} aria-label={voiceLabel}>
                <Icon as={Mic} />
              </button>
            )}
          </ComposerControls>
        </div>
        {status}
      </div>
      {inspected && createPortal(
        <div
          className="composer-quote-popover"
          role="dialog"
          aria-label="引用全文"
          style={{
            left: Math.min(Math.max(12, inspected.left), Math.max(12, window.innerWidth - 360)),
            bottom: Math.max(12, window.innerHeight - inspected.top + 8),
          }}
        >
          <div className="composer-quote-popover-head">
            <span className="composer-quote-popover-src" title={inspected.quote.source || '来自对话'}>
              {inspected.quote.source ? `${quoteSourceLabel(inspected.quote.source)} · ${inspected.quote.source}` : '来自对话消息'}
            </span>
            <button type="button" className="composer-quote-popover-del" onClick={removeInspectedQuote}>删除</button>
          </div>
          <div className="composer-quote-popover-body">{inspected.quote.text}</div>
        </div>,
        document.body,
      )}
    </>
  )
}
