import type { FileChangeVO, SessionInfo, SessionMessage, TurnChangesVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

export interface SessionItem extends SessionInfo { active?: boolean }

export interface ToolCardData {
  name: string
  title?: string
  arguments?: string
  summary: string
  ok: boolean
  done?: boolean
  durationMs?: number
}

// AttachmentInfo is a file the agent handed over (SendFile). It is derived from
// the recorded tool call itself, so the live turn and reloaded history render
// the very same card — one path, no duplicated rendering.
export interface AttachmentInfo {
  path: string
  name: string
}

export interface Part {
  type: 'thinking' | 'text' | 'tool' | 'notice'
  // notice: a one-line event in the transcript that is not part of the
  // conversation itself (auto-compaction). `label` is the line, `summary` the
  // optional body it can unfold, `done === false` while it is still running.
  label?: string
  text?: string
  name?: string
  title?: string
  args?: string
  summary?: string
  ok?: boolean
  done?: boolean
  durationMs?: number
  toolCallId?: string
  file?: AttachmentInfo
  // action names what a NOTICE line opens when clicked, so a command's one-line anchor can lead
  // to its process instead of telling the reader to go find it. Today the only one is the
  // side-channel panel ('oneoff'), which is exactly where a side-channel run's record lives; the
  // renderer draws it only when the caller supplied a handler for it (a replay has nowhere to go).
  action?: 'oneoff'
  // change: the file change this tool call set out to make (derived in Go from the
  // call's args, never persisted). Only rendered once the part is done and ok — a
  // running or failed call changed nothing.
  change?: FileChangeVO | null
  // diffOpen: whether the card shows its diff. Owned here (not inside the card)
  // because the turn footer's chip opens/closes every diff of the turn at once.
  diffOpen?: boolean
  // expand: the card opens with its output showing, AND the part is never folded into the
  // turn's process strip. Set for tool calls the USER asked for directly (the /sh slash
  // command) — that output is the answer, so folding it away would hide what was requested.
  // Both halves are needed: a card inside a closed strip is not drawn at all, so opening it
  // alone left /sh showing nothing but 「1 步」.
  expand?: boolean
}

export interface Message {
  id: string
  // 'btw' is a /btw side question's answer: a note in the timeline, not a turn. It exists only
  // in this view (the backend writes nothing), so it is gone after a reload — which is the
  // point, not a gap.
  role: 'user' | 'assistant' | 'btw'
  text?: string
  ts?: string
  // The note's own fields: the question its header shows, the tool calls it made (one dim line
  // each), and what it failed with. `running` covers the answer still streaming.
  btwQuestion?: string
  btwTools?: string[]
  btwError?: string
  // images are the pictures a USER message carried, as absolute paths (the session's own blobs when
  // the message was reloaded, the file the composer stored when it is the live bubble). The bubble
  // draws them below the text; the text itself is the reader's own words (see SessionMessage.images).
  images?: string[]
  // recordIndex is where this message sits in the SESSION's record list (not in the
  // transcript). A checkpoint boundary is expressed the same way, which is what lets
  // "回退到这里" resolve a bubble to a turn without duplicating any bookkeeping.
  recordIndex?: number
  // checkpointTurn is the checkpoint this turn was recorded as. A bubble loaded from
  // disk resolves its turn from recordIndex instead; a LIVE one is stamped here when the
  // turn completes, because the frontend assembles that bubble itself.
  checkpointTurn?: number
  // steer marks a user bubble that was typed WHILE the agent was working (an
  // interjection, recorded as a user message too). It has no checkpoint of its own:
  // the loop checkpoints turns, not messages.
  steer?: boolean
  reminder?: string
  reminderCollapsed?: boolean
  // command is the slash command this placeholder is waiting on ("commit"). A side-channel
  // command streams nothing into the transcript, so while it runs the bubble would otherwise
  // report the generic 「正在思考…」 for its whole (long) life; the name lets the status line say
  // what is actually happening. Local to the view: the backend writes nothing for it.
  command?: string
  parts?: Part[]             // historical assistant turn: ordered segments
  thinking?: string          // streaming turn
  thinkingCollapsed?: boolean
  tools?: ToolCardData[]     // streaming turn
  running?: boolean
  stopped?: boolean          // turn was stopped by the user (not an error)
  summary?: { durationMs: number; iterations: number; cost: number; credit: number }
  // turn is the checkpointed turn this assistant card belongs to: stamped by agent:turn for a
  // live turn, or carried from the record that began it when loaded from disk. The diff panel
  // and the review are scoped BY TURN, so both read it from here.
  turn?: number
  // changes is what that turn changed, from the turn's own two checkpoint trees: exact (a
  // shell command's writes are in it) and frozen. Absent when the checkpoints have no pair for
  // the turn — the footer chip then falls back to what the tool calls declared, and says so.
  changes?: TurnChangesVO | null
}

export interface AgentEvent {
  Type: string
  TextDelta: string
  ThinkingDelta: string
  ToolName: string
  // ToolID names the tool CALL a tool event belongs to. It is what lets a
  // permission card attach to the call that is waiting (see PermissionRequest) —
  // matching by tool name would land on whichever call of that name started last,
  // and a model emits a whole batch of calls before any of them runs.
  ToolID?: string
  ToolResult: string
  ToolIsError: boolean
  ToolDuration?: number
  Result?: { ExitReason?: string }
  // Auto-compaction (agent's auto_compact_done): the summary that replaced the
  // old history and how many messages it replaced.
  CompactSummary?: string
  OldMsgCount?: number
  // ToolAutoExpand: display hint from the backend for user-requested tool calls
  // (see Part.expand).
  ToolAutoExpand?: boolean
  // Title: for session_title — the name the model generated for this session. It is
  // persisted in the session meta, but the sidebar renders the list it fetched, so the
  // event is the only thing that can update the row while the session is open.
  Title?: string
}

// PermissionRequest is a turn parked on the user's decision: a bash command that
// matched a policy `ask` rule, or an MCP search whose prompt-cache cost exceeds
// the configured budget. It arrives as `agent:permission` while the turn waits,
// and is answered through AgentService.AnswerPermission with the SAME toolId —
// the backend refuses an answer that does not name the ask that is actually
// waiting.
//
// preview is the agent's own rendering of what is being asked (a command plus
// the matched rule, or a cost estimate) and is displayed verbatim: parsing it
// here would be a second definition of a format the backend already owns.
//
// kind is the backend's own name for WHICH of those two this is, and it exists so
// the static chrome around the preview (headline, sub-line, button hint) can be
// right for both without this component re-deriving it from the tool name —
// the tool name is already the backend's answer, and the headline about money
// must not read like a headline about a command.
export interface PermissionRequest {
  sessionId: string
  toolId: string
  toolName: string
  kind: PermissionKind
  preview: string
}

export type PermissionKind = 'bash' | 'mcp_search' | 'files' | 'computer'

// The three answers a permission card can send. The values are the wire contract
// with AnswerPermission (see desktop/permission.go): `allow_session` stops this
// session's ask rules from asking again (it is not a per-command memory).
export type PermissionDecision = 'allow_once' | 'allow_session' | 'deny'

// THINKING_LEVELS is the picker's list until the backend answers with the
// active provider's own set (GetProviderInfo's thinkingLevels). A provider
// declares what its endpoint accepts (config's thinking_efforts) because some
// endpoints reject a level the official API supports, and a rejected effort
// fails the whole request — so the picker must not offer one.
export const THINKING_LEVELS = ['default', 'none', 'low', 'medium', 'high', 'xhigh', 'max']
// How the picker DRAWS each level. The values above are what the backend and the API take; the
// reader sees Chinese words, because a bare `default` / `xhigh` next to a model name says nothing
// about what it is (the label in front of the select is the other half of that).
export const THINKING_LEVEL_LABEL: Record<string, string> = {
  default: '默认', none: '关', low: '低', medium: '中', high: '高', xhigh: '很高', max: '最高',
}
// PAGE_SIZE is the number of raw session messages loaded per "page" when
// switching to a session or scrolling up for older history.
export const PAGE_SIZE = 100

// @-file completion. AT_MAX_RESULTS caps the picker's list (matching the TUI's
// completion limit); AT_SEARCH_DEBOUNCE_MS coalesces keystrokes into one
// backend search.
export const AT_MAX_RESULTS = 20
export const AT_SEARCH_DEBOUNCE_MS = 120

export interface AtMatch {
  path: string
  isDir: boolean
  // ref is the reference the backend wants inserted (the mark included): a match under
  // the primary root is relative, one under an additional root is absolute — a
  // relative path there would resolve against the primary and point elsewhere.
  ref?: string
  // root labels the additional root a match came from ("" = primary), so two roots
  // holding the same path are tellable apart in the list.
  root?: string
  // kind marks which namespace a row came from — it is what the picker's header and its row tags
  // read, so the header cannot disagree with the rows. Files leave it unset.
  kind?: 'session' | 'agent' | 'tab' | 'prefix'
  // date is a session row's last update; a file row carries a path instead.
  date?: string
  // workingDir is the directory that conversation ran in — what tells two
  // sessions with the same title apart.
  workingDir?: string
  // idLabel and reach are a NODE row's identity and the last look's verdict, already worded by the
  // backend (agentref.IDLabel/ReachWord): the same fact in every frontend, so one window cannot say
  // "offline" while the other says "checking".
  idLabel?: string
  reach?: string
  // note is a row's one-line explanation: a node's own description, or what a '#' namespace names.
  note?: string
}

// AtPickerState is the composer's reference picker: the reference being typed
// (start index, the mark it opens with, query), the matches, the highlighted row and
// the number of references already present in the input. Every namespace shares it: the mark and
// the query's prefix decide which namespace the backend was asked about.
export interface AtPickerState {
  start: number
  mark: string
  query: string
  items: AtMatch[]
  idx: number
  loading: boolean
  count: number
}

export type { SessionMessage }
