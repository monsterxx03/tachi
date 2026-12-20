import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Command } from 'cmdk'
import { AgentService, type FileMatchVO, type GitStatusVO, type ProjectVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { fmtTime, imeActive, latestSessionOf, looseMatches, looseMembers, newestOf, projectMatches, providerMatches, sessionChoices, sessionMatches, useFilterInput, LOOSE_LABEL, LOOSE_LABEL_HINT, LOOSE_GROUP_KEY, type ProviderChoice } from './lib'
import type { SessionItem } from './types'

// ProjectChoice is one ⌘P row: a project, or the project-less bucket (无项目). The bucket is a row
// because it is a GROUP on the other side of the same gesture — the sidebar keeps it at the foot of
// its list, and it is where a session no live project owns lives (⌘⇧N and the sidebar's own ＋ make
// those), so a palette that could only name projects would be unable to take the reader back to one.
//
// The bucket is not a ProjectVO on purpose: it has no id, no name of its own to rename and no
// directory to drive, and a fake one would be a row the project machinery could be handed.
export type ProjectChoice = { kind: 'project'; project: ProjectVO } | { kind: 'loose' }

// The keys cmdk's root handler consumes. They matter only while an IME owns the keyboard, where a
// synthetic composition carries neither of cmdk's own guards (`isComposing`, `keyCode === 229`) —
// see paletteKeys.
const CMDK_CONSUMED = new Set(['ArrowDown', 'ArrowUp', 'Home', 'End', 'Enter'])

// paletteKeys is the half of the keyboard cmdk does NOT own: Esc closes, Ctrl+N / Ctrl+P walk the
// list.
//
// The other half is deliberately handed over: ↑↓, Home/End, Enter, keeping the selected row in
// view, and the listbox/option roles all come from cmdk. Its handler sits on its ROOT element and
// runs OURS first, then skips anything `defaultPrevented` — which is what lets the two halves share
// one keystroke without fighting.
//
// `vimBindings={false}` is not an oversight: cmdk's ctrl+n/j/p/k pair also claims Ctrl+J and Ctrl+K,
// and Ctrl+K in a text field is 「删到行尾」 (macOS's emacs bindings). A list that eats it makes the
// caret unable to delete. tachi's keymap is n/p only (readline's next/previous, the TUI's own pair),
// so those two are re-implemented here — the price of not taking the other two with them.
function paletteKeys({ keys, value, setValue, onClose, onEnter, composingRef }: {
  /** Every row's key, in list order — what next/previous walks. */
  keys: string[]
  /** The row cmdk has selected; the step is taken from here, not from a local index. */
  value: string
  setValue: React.Dispatch<React.SetStateAction<string>>
  onClose: () => void
  /** Enter acts on a ROW KEY, resolved here rather than by cmdk (see below). */
  onEnter: (key: string, shift: boolean) => void
  composingRef: React.MutableRefObject<boolean>
}) {
  return (e: React.KeyboardEvent) => {
    // A composing IME owns these keys first: Esc cancels its candidate, and ↑↓ / Ctrl+N·P walk the
    // candidate list rather than ours (see useFilterInput). cmdk has its own guard, but a synthetic
    // composition (what the smoke driver builds) reports neither `isComposing` nor keyCode 229, and
    // the Enter that confirms a candidate would then be read as 「打开这一行」. Marking those keys
    // handled is what keeps cmdk off them; Esc is left alone so the IME still sees it.
    if (composingRef.current || imeActive(e)) {
      if (CMDK_CONSUMED.has(e.key)) e.preventDefault()
      return
    }
    if (e.key === 'Escape') {
      e.preventDefault()
      onClose()
      return
    }
    // Enter is resolved HERE, from the same `keys`/`value` the arrows move, and never left to cmdk:
    // cmdk reads the highlighted row out of the DOM, and a highlight that was re-seated a moment
    // ago (a query dropped every old row — the one-shot assignment a paste or an IME's
    // compositionend makes) has not been painted yet. The press would then land on nothing at all.
    // Keys that are gone fall back to the head of the list, which is the row the reader sees
    // highlighted once that paint happens.
    if (e.key === 'Enter') {
      e.preventDefault()
      const at = keys.indexOf(value)
      const key = keys[at < 0 ? 0 : at]
      if (key !== undefined) onEnter(key, e.shiftKey)
      return
    }
    // Cmd+N is 「新建会话」 and must reach the app; only the plain Ctrl pair switches rows.
    if (!e.ctrlKey || e.metaKey || e.altKey) return
    const k = e.key.toLowerCase()
    if (k !== 'n' && k !== 'p') return
    e.preventDefault()
    if (keys.length === 0) return
    const step = k === 'n' ? 1 : -1
    // A FUNCTIONAL update: a held key (or two keydowns in the same tick, which is how the smoke
    // driver walks two rows) must advance twice, and a closed-over `value` would advance once.
    setValue((cur) => {
      const at = keys.indexOf(cur)
      return keys[at < 0 ? 0 : (at + step + keys.length) % keys.length]
    })
  }
}

// useKeepSelectionInView scrolls the highlighted row into the list's own box whenever `value` moves.
//
// cmdk does scroll — but only for the moves IT makes: its key handler and its item registration go
// through `setState`, which schedules `scrollIntoView` for the selected item. A CONTROLLED `value`
// (which is exactly what lets Ctrl+N / Ctrl+P walk the list) is written straight into its store by a
// layout effect and never reaches that path. Without this, a list longer than its 48vh box keeps its
// highlight below the fold: the reader presses Ctrl+N, the selection moves, and nothing on screen
// moves with it.
//
// The row is found by cmdk's own `data-value`, never by `aria-selected`: the store publishes the aria
// state one commit AFTER this prop arrives (store → useSyncExternalStore), so at this point the DOM
// still marks the row the reader just left — scrolling by it would follow the wrong one. `data-value`
// is written when the row mounts and does not move with the selection.
function useKeepSelectionInView(listRef: React.RefObject<HTMLDivElement>, value: string) {
  useLayoutEffect(() => {
    const list = listRef.current
    if (!list || !value) return
    for (const el of list.querySelectorAll('[cmdk-item]')) {
      if (el.getAttribute('data-value') === value) {
        // `nearest`, the same block cmdk uses: a row already on screen must not move a pixel.
        el.scrollIntoView({ block: 'nearest' })
        return
      }
    }
  }, [listRef, value])
}

/** 统一搜索框的四个分组 tab：全部 / 会话 / 项目 / 文件。 */
export type SearchTab = 'all' | 'sessions' | 'projects' | 'files'

// FILE_PALETTE_LIMIT is how many matches a keystroke asks for: one screenful of rows the reader can
// walk with ↑↓. The backend caps a root's share of it, so a big root cannot crowd the others out.
const FILE_PALETTE_LIMIT = 50

// FILE_PALETTE_DEBOUNCE_MS is how long typing settles before the search runs. The index is cached
// (fileindex), but a keystroke is still a round trip — and the typing that follows one is what the
// reader is actually spending it on.
const FILE_PALETTE_DEBOUNCE_MS = 120

const SEARCH_TABS: SearchTab[] = ['all', 'sessions', 'projects', 'files']
const SEARCH_TAB_LABEL: Record<SearchTab, string> = {
  all: '全部', sessions: '会话', projects: '项目', files: '文件',
}
// The dialog's aria-label names the view on screen: the scoped ones keep the old palette labels,
// so "which panel is open" is still answerable from the DOM.
const SEARCH_TAB_ARIA: Record<SearchTab, string> = {
  all: '搜索', sessions: '会话搜索', projects: '项目搜索', files: '文件搜索',
}
const SEARCH_TAB_PLACEHOLDER: Record<SearchTab, string> = {
  all: '搜索会话、项目或文件',
  sessions: '搜索会话标题、项目名或分支',
  projects: '搜索项目（名字或目录）',
  files: '搜索工作区的文件（名字或路径）',
}

type SearchRow =
  | { kind: 'session'; key: string; session: SessionItem }
  | { kind: 'project'; key: string; choice: ProjectChoice }
  | { kind: 'file'; key: string; file: FileMatchVO }

// SearchPalette is THE search box: ⌘K opens it on 全部, ⌘P on 项目, ⌘O on 文件 (the same box, the
// same keyboard, just a different starting tab). Rows are grouped into 会话 / 项目 / 文件, with a
// horizontal tab strip to narrow to one group; typing filters every group at once.
//
// Each group keeps the rules it had in its own palette:
//   • 会话 — one row per conversation (`sessionChoices`: a compaction chain folds under its newest
//     link), working / parked-on-you conversations lifted to the head, matched against title,
//     project name and worktree branch.
//   • 项目 — projects + the 无项目 bucket (last, reached by its own name only), each row saying what
//     Enter will do; a project that cannot be opened into anything returns its reason and is shown
//     in place instead of closing the box.
//   • 文件 — from the BACKEND (SearchFiles): the fuzzy index over every root of the session, only
//     when there is a query, DEBOUNCED and sequence-guarded so a slow answer for an earlier query
//     never replaces a later one. Only files are rows (a directory has nothing to open).
//
// Keyboard: ↑↓ / Home/End (cmdk), Ctrl+N·P and Enter/Esc (paletteKeys), Tab / Shift+Tab cycles the
// tabs (ignored while an IME is composing). Enter acts on the selected row's kind; Shift+Enter is
// 新建会话 on a project and 看未提交改动 on a file.
export function SearchPalette({
  initialTab = 'all', sessions, projects, activeId, waitingOf, running, sessionId, gitStatus,
  onPickSession, onPickProject, onPickFile, onClose,
}: {
  initialTab?: SearchTab
  sessions: SessionItem[]
  projects: ProjectVO[]
  activeId: string
  // waitingOf answers WHO is parked on the reader and WHAT for — the same source the sidebar reads.
  waitingOf: (id: string) => string
  // running is the sidebar's own running set (the session's turn is in flight in this process).
  running: Set<string>
  // The session whose workspace 文件 searches — the one on screen.
  sessionId: string
  // Optional git status map keyed by absolute path to show modified badges on matching rows.
  gitStatus?: Record<string, GitStatusVO>
  onPickSession: (s: SessionItem) => void
  // Returns "" when it acted, or the reason to show IN PLACE of closing (a project refusal).
  onPickProject: (c: ProjectChoice, forceNew?: boolean) => string
  onPickFile: (f: FileMatchVO, mode?: 'preview' | 'diff') => void
  onClose: () => void
}) {
  // The list filters by the COMMITTED query, exactly as the palettes always did: an IME's candidate
  // keys must not re-search (and re-order) the list under the reader.
  const { committed: query, composingRef, inputProps } = useFilterInput()
  const [tab, setTab] = useState<SearchTab>(initialTab)
  const [notice, setNotice] = useState('')
  const [value, setValue] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  useKeepSelectionInView(listRef, value)

  useEffect(() => { inputRef.current?.focus() }, [])
  useEffect(() => { setNotice('') }, [query])

  // ── 会话 ──────────────────────────────────────────────────────────────────
  const projectById = useMemo(() => {
    const m = new Map<string, ProjectVO>()
    for (const p of projects) m.set(p.id, p)
    return m
  }, [projects])

  const projectNameById = useMemo(() => {
    const m = new Map<string, string>()
    for (const p of projects) m.set(p.id, p.name.toLowerCase())
    return m
  }, [projects])

  const sessionRows = useMemo<SearchRow[]>(() => {
    const q = query.trim().toLowerCase()
    const rows = sessionChoices(sessions, (id) => running.has(id) || !!waitingOf(id)).filter((s) => {
      if (!q || sessionMatches(s, query)) return true
      const pname = s.projectId ? projectNameById.get(s.projectId) : ''
      if (pname && pname.includes(q)) return true
      if (s.worktreeBranch && s.worktreeBranch.toLowerCase().includes(q)) return true
      return false
    })
    return rows.map((s) => ({ kind: 'session' as const, key: `s:${s.id}`, session: s }))
  }, [sessions, running, waitingOf, query, projectNameById])

  // ── 项目 ──────────────────────────────────────────────────────────────────
  // The bucket's members, by the SIDEBAR's own membership rule (looseMembers): the row shows how
  // many there are and which one Enter opens, so the two surfaces cannot disagree about it.
  const loose = useMemo(() => looseMembers(sessions, projects), [sessions, projects])

  const projectRows = useMemo<SearchRow[]>(() => {
    const out: SearchRow[] = projects
      .filter((p) => projectMatches(p, query))
      .map((p) => ({ kind: 'project' as const, key: `p:${p.id}`, choice: { kind: 'project' as const, project: p } }))
    if (looseMatches(query)) out.push({ kind: 'project', key: `p:${LOOSE_GROUP_KEY}`, choice: { kind: 'loose' } })
    return out
  }, [projects, query])

  // facts is what a row SHOWS and what Enter will DO, derived per row because both kinds answer in
  // one shape (same table the ⌘P palette always had).
  const facts = (c: ProjectChoice) => {
    const p = c.kind === 'project' ? c.project : null
    const members = p ? sessions.filter((s) => s.projectId === p.id) : loose
    const latest = p ? latestSessionOf(sessions, p.id) : newestOf(loose)
    const blocked = !latest && !!p && !p.rootsUsable
    const action = latest ? `→ ${latest.title || '未命名会话'}`
      : blocked ? '主目录不可用，无法新建会话'
        : '→ 新建会话'
    return {
      key: c.kind === 'project' ? c.project.id : LOOSE_GROUP_KEY,
      name: p ? p.name : LOOSE_LABEL,
      where: p ? p.workingDir : LOOSE_LABEL_HINT,
      whereTitle: p ? p.workingDir : `不属于任何项目：${LOOSE_LABEL_HINT}`,
      count: members.length,
      action,
      blocked,
    }
  }

  // ── 文件 ──────────────────────────────────────────────────────────────────
  // Only searched once there is a query (an empty query lists a root's immediate entries, which is
  // not a search result) and only while 全部 / 文件 is on screen — the other tabs never show them.
  const wantsFiles = (tab === 'all' || tab === 'files') && query.trim() !== ''
  const [files, setFiles] = useState<FileMatchVO[]>([])
  const [filesLoading, setFilesLoading] = useState(false)
  const seq = useRef(0)

  useEffect(() => {
    if (!wantsFiles || !sessionId) {
      seq.current++
      setFiles([])
      setFilesLoading(false)
      return
    }
    const mine = ++seq.current
    setFilesLoading(true)
    const timer = window.setTimeout(() => {
      let call: Promise<FileMatchVO[] | null>
      try {
        call = AgentService.SearchFiles(sessionId, query, FILE_PALETTE_LIMIT)
      } catch {
        // A backend that cannot answer at all still has to clear the spinner: a box stuck on
        // 「搜索中…」 reads as a hang, not as "no workspace".
        setFiles([]); setFilesLoading(false)
        return
      }
      call
        .then((res) => {
          if (mine !== seq.current) return // superseded by a newer query
          setFiles((res || []).filter((m) => !m.isDir))
          setFilesLoading(false)
        })
        .catch(() => {
          if (mine !== seq.current) return
          setFiles([]); setFilesLoading(false)
        })
    }, FILE_PALETTE_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [sessionId, query, wantsFiles])

  const fileRows = useMemo<SearchRow[]>(
    () => files.map((f) => ({ kind: 'file' as const, key: `f:${f.absPath}`, file: f })),
    [files],
  )

  // ── 画什么 ─────────────────────────────────────────────────────────────────
  const hasQuery = query.trim() !== ''
  const rows = useMemo<SearchRow[]>(() => {
    if (tab === 'sessions') return sessionRows
    if (tab === 'projects') return projectRows
    if (tab === 'files') return fileRows
    return [...sessionRows, ...projectRows, ...(hasQuery ? fileRows : [])]
  }, [tab, sessionRows, projectRows, fileRows, hasQuery])

  // Selection: start on the first row and re-seat whenever the visible rows change (a re-filter or
  // a tab switch drops the old row). LAYOUT effect — the highlight has to be in the DOM before the
  // browser paints, or the very next Enter would be aimed at nothing.
  const keys = useMemo(() => rows.map((r) => r.key), [rows])
  useLayoutEffect(() => {
    if (value && keys.includes(value)) return
    setValue(keys[0] ?? '')
  }, [keys, value])

  const projectTag = (s: SessionItem) => {
    const p = s.projectId ? projectById.get(s.projectId) : undefined
    return p
      ? <span className="palette-proj" title={`项目：${p.name}`}>{p.name}</span>
      : <span className="palette-loose" title="不属于任何项目：它用自己的工作区快照">{LOOSE_LABEL}</span>
  }

  const pickProject = (c: ProjectChoice, forceNew = false) => {
    const reason = onPickProject(c, forceNew)
    if (reason) setNotice(reason)
    else onClose()
  }

  const renderRow = (r: SearchRow) => {
    if (r.kind === 'session') {
      const s = r.session
      return (
        <Command.Item key={r.key} value={r.key} className="palette-row palette-row-session"
          onSelect={() => { onPickSession(s); onClose() }}>
          <div className="palette-main">
            <div className="palette-name">{s.title || '未命名会话'}</div>
            <div className="palette-sub">
              {waitingOf(s.id)
                ? <span className="wait-dot" role="img" aria-label={waitingOf(s.id)} title={waitingOf(s.id)} />
                : null}
              {running.has(s.id) ? <span className="spin-dot" title="运行中" /> : null}
              {projectTag(s)}
            </div>
          </div>
          <div className="palette-side">
            <div className="palette-meta">{fmtTime(s.updatedAt)}</div>
            {s.id === activeId ? <div className="palette-here">当前会话</div> : null}
          </div>
        </Command.Item>
      )
    }
    if (r.kind === 'project') {
      const f = facts(r.choice)
      return (
        <Command.Item key={r.key} value={r.key} className="palette-row palette-row-project"
          onSelect={() => pickProject(r.choice)}>
          <div className="palette-main">
            <div className="palette-name">{f.name}</div>
            <div className="palette-path" title={f.whereTitle}>{f.where}</div>
          </div>
          <div className="palette-side">
            <div className="palette-meta">{f.count > 0 ? `${f.count} 个会话` : '还没有会话'}</div>
            <div className={`palette-action${f.blocked ? ' is-blocked' : ''}`}>{f.action}</div>
          </div>
        </Command.Item>
      )
    }
    const f = r.file
    const git = gitStatus?.[f.absPath]
    const where = f.root ? `${f.root}/${f.path}` : f.path
    const name = f.path.split('/').pop() || f.absPath
    return (
      <Command.Item key={r.key} value={r.key} className="palette-row palette-row-file"
        onSelect={() => { onPickFile(f, 'preview'); onClose() }}>
        <div className="palette-main">
          <div className="palette-name">{name}</div>
          <div className="palette-path" title={f.absPath}>{where}</div>
        </div>
        {git ? (
          <div className="palette-side">
            <span className="palette-proj" title={`未提交改动：${git.label}`}>{git.code}</span>
          </div>
        ) : null}
      </Command.Item>
    )
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    // Tab / Shift+Tab cycle the group tabs — but never while an IME owns the keyboard.
    if (e.key === 'Tab' && !composingRef.current && !imeActive(e)) {
      e.preventDefault()
      const at = SEARCH_TABS.indexOf(tab)
      setTab(SEARCH_TABS[(at + (e.shiftKey ? SEARCH_TABS.length - 1 : 1)) % SEARCH_TABS.length])
      return
    }
    paletteKeys({
      keys, value, setValue, onClose, composingRef,
      onEnter: (key, shift) => {
        const r = rows.find((x) => x.key === key)
        if (!r) return
        if (r.kind === 'session') { onPickSession(r.session); onClose() }
        else if (r.kind === 'project') pickProject(r.choice, shift)
        else { onPickFile(r.file, shift ? 'diff' : 'preview'); onClose() }
      },
    })(e)
  }

  const fileHint = !hasQuery ? '输入文件名或路径开始搜索' : filesLoading && files.length === 0 ? '搜索中…' : '没有匹配的文件'
  const totalCount = sessionRows.length + projectRows.length + (hasQuery ? files.length : 0)
  const tabCount = (t: SearchTab): number => {
    if (t === 'all') return totalCount
    if (t === 'sessions') return sessionRows.length
    if (t === 'projects') return projectRows.length
    return hasQuery ? files.length : 0
  }
  const hint = tab === 'sessions'
    ? '↑↓ 选择 · Tab 切换分组 · Enter 打开 · Esc 关闭'
    : tab === 'projects'
      ? '↑↓ 选择 · Tab 切换分组 · Enter 打开（没有就新建）· Shift+Enter 新建会话 · Esc 关闭'
      : tab === 'files'
        ? '↑↓ 选择 · Tab 切换分组 · Enter 打开预览 · Shift+Enter 看改动 · Esc 关闭'
        : '↑↓ 选择 · Tab 切换分组 · Enter 打开 · Shift+Enter 新建会话 / 看改动 · Esc 关闭'

  const groups: { key: SearchTab; label: string; rows: SearchRow[] }[] = tab === 'all'
    ? [
        { key: 'sessions', label: '会话', rows: sessionRows },
        { key: 'projects', label: '项目', rows: projectRows },
        { key: 'files', label: '文件', rows: hasQuery ? fileRows : [] },
      ]
    : [{ key: tab, label: '', rows }]

  const emptyText = filesLoading && hasQuery && (tab === 'files' || tab === 'all')
    ? '搜索中…'
    : tab === 'sessions' ? '没有匹配的会话'
      : tab === 'projects' ? '没有匹配的项目'
        : tab === 'files' ? fileHint
          : '没有匹配的内容'

  return (
    <div className="palette-overlay" onClick={onClose}>
      <div className="palette-box" role="dialog" aria-label={SEARCH_TAB_ARIA[tab]} onClick={(e) => e.stopPropagation()}>
        {/* shouldFilter={false}: every group already decided which rows exist and in what order
            (chains folded, working/waiting lifted, backend-ranked files). */}
        <Command loop shouldFilter={false} vimBindings={false}
          value={value} onValueChange={setValue} onKeyDown={onKeyDown}>
          <input ref={inputRef} className="palette-input" {...inputProps}
            placeholder={SEARCH_TAB_PLACEHOLDER[tab]} />
          <div className="palette-tabs" role="tablist" aria-label="搜索分组">
            {SEARCH_TABS.map((t) => {
              const n = tabCount(t)
              return (
                <button key={t} type="button" role="tab" aria-selected={tab === t}
                  className={`palette-tab${tab === t ? ' is-on' : ''}`}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => setTab(t)}>
                  {SEARCH_TAB_LABEL[t]}{n > 0 ? <span className="palette-tab-count">{n}</span> : null}
                </button>
              )
            })}
          </div>
          <Command.List ref={listRef} className="palette-list" aria-label={SEARCH_TAB_LABEL[tab]}>
            {rows.length === 0 ? (
              <div className="palette-empty">{emptyText}</div>
            ) : (
              groups.map((g) => {
                if (g.rows.length === 0 && !(g.key === 'files' && !hasQuery)) return null
                return (
                  <div key={g.key} className="palette-group">
                    {tab === 'all' ? (
                      <div className="palette-section">{g.label}<span className="palette-section-line" /></div>
                    ) : null}
                    {g.key === 'files' && !hasQuery
                      ? <div className="palette-hintrow">输入文件名或路径开始搜索</div>
                      : g.rows.map(renderRow)}
                    {g.key === 'files' && hasQuery && filesLoading && g.rows.length === 0 ? (
                      <div className="palette-hintrow">搜索中…</div>
                    ) : null}
                  </div>
                )
              })
            )}
          </Command.List>
        </Command>
        {notice ? <div className="palette-notice">{notice}</div> : null}
        <div className="palette-hint">{hint}</div>
      </div>
    </div>
  )
}

// ModelPalette is `/model`: a searchable modal over the configured providers, sharing the same
// box, IME-safe filter input (useFilterInput), and ↑↓ / Ctrl+N·P / Enter / Esc keyboard contract
// as ⌘P / ⌘K / ⌘O.
//
// Two small rules that match ProviderPicker:
//   • filtering checks both the provider's config NAME and its API MODEL string (providerMatches);
//   • opening without a query highlights the currently active model so you can see where you are,
//     while typing a query jumps the highlight to the first match so Enter picks the top hit.
export function ModelPalette({ providers, activeProvider, initialQuery = '', onPick, onClose }: {
  providers: ProviderChoice[]
  activeProvider: string
  initialQuery?: string
  // onPick switches the session's model. Returns "" on success (close modal) or a refusal message
  // to show in place.
  onPick: (name: string) => Promise<string> | string
  onClose: () => void
}) {
  const { committed: query, composingRef, inputProps } = useFilterInput(initialQuery)

  const rows = useMemo(
    () => providers.filter((p) => providerMatches(p, query)),
    [providers, query],
  )

  const [value, setValue] = useState(() => {
    if (!initialQuery.trim() && activeProvider && rows.some((p) => p.name === activeProvider)) {
      return activeProvider
    }
    return rows[0]?.name || ''
  })
  const [notice, setNotice] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const pickingRef = useRef(false)
  const prevQueryRef = useRef(query)
  useKeepSelectionInView(listRef, value)

  useLayoutEffect(() => {
    const queryChanged = prevQueryRef.current !== query
    prevQueryRef.current = query
    if (!queryChanged && value && rows.some((p) => (p.name || '') === value)) return
    if (!query.trim() && !value && activeProvider && rows.some((p) => p.name === activeProvider)) {
      setValue(activeProvider)
      return
    }
    setValue(rows[0]?.name || '')
  }, [rows, query, value, activeProvider])

  useEffect(() => {
    const el = inputRef.current
    if (!el) return
    el.focus()
    const len = el.value.length
    if (len > 0) el.setSelectionRange(len, len)
  }, [])

  useEffect(() => { setNotice('') }, [query])

  const pick = async (name: string) => {
    if (!name || pickingRef.current) return
    pickingRef.current = true
    try {
      const reason = await onPick(name)
      if (reason) setNotice(reason)
      else onClose()
    } finally {
      pickingRef.current = false
    }
  }

  const keys = useMemo(() => rows.map((p) => p.name || ''), [rows])
  const onKeyDown = paletteKeys({
    keys, value, setValue, onClose, composingRef,
    onEnter: (key) => { void pick(key) },
  })

  return (
    <div className="palette-overlay" onClick={onClose}>
      <div className="palette-box" role="dialog" aria-label="模型搜索" onClick={(e) => e.stopPropagation()}>
        <Command loop shouldFilter={false} vimBindings={false}
          value={value} onValueChange={setValue} onKeyDown={onKeyDown}>
          <input ref={inputRef} className="palette-input" {...inputProps}
            placeholder="搜索模型（名字或 model）" />
          <Command.List ref={listRef} className="palette-list" aria-label="模型">
            {rows.length === 0 ? (
              <div className="palette-empty">{providers.length === 0 ? '还没有配置任何模型' : '没有匹配的模型'}</div>
            ) : rows.map((p) => {
              const name = p.name || ''
              const hasDistinctModel = !!p.model && p.model !== name
              const sub = hasDistinctModel ? p.model! : (p.type || '')
              const isCurrent = name === activeProvider
              return (
                <Command.Item key={name} value={name} className="palette-row"
                  onSelect={() => { void pick(name) }}>
                  <div className="palette-main">
                    <div className="palette-name">{name}</div>
                    {sub ? <div className="palette-path" title={p.model || name}>{sub}</div> : null}
                  </div>
                  <div className="palette-side">
                    {hasDistinctModel && p.type ? <div className="palette-meta">{p.type}</div> : null}
                    {isCurrent ? <div className="palette-here">当前模型</div> : null}
                  </div>
                </Command.Item>
              )
            })}
          </Command.List>
        </Command>
        {notice ? <div className="palette-notice">{notice}</div> : null}
        <div className="palette-hint">↑↓ 选择 · Enter 切换 · Esc 关闭</div>
      </div>
    </div>
  )
}
