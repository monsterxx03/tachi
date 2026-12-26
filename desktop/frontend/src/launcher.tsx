import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Monitor, Search, TriangleAlert } from 'lucide-react'
import { Events } from '@wailsio/runtime'
import {
  LauncherService,
  type LauncherHotkeyVO,
  type LauncherItem,
} from '../bindings/github.com/monsterxx03/tachi/desktop'
import { Icon } from './icons'
import { copyText, imeActive, listNav, toLocalAsset, useFilterInput } from './lib'
import QuickChat from './launcherchat'

// The launcher panel — the page the second window loads (main.tsx picks it by its query string).
//
// It is a list, a box and three keys. The rules that make it feel like a launcher rather than a
// dialog live here, not in the styling:
//
//   - every open STARTS OVER: the panel is remounted (see Launcher below), so a query from last
//     time, a scroll position and a highlight cannot survive into the next press;
//   - the IME owns the keyboard while a composition is up — Enter that confirms a candidate must
//     never also open an app (the same guard the ⌘K palette uses, see palette.tsx);
//   - the list keeps its own selection: ↑↓ / Ctrl+N·P walk it, and the row the reader sees
//     highlighted is the row Enter acts on. The POINTER is a second, separate way in: it never
//     moves that highlight, and a click acts on the row it hit — see MOUSE_ARM_DELAY.

// Panel geometry, in the same numbers the CSS uses. The Go side clamps what it is given (see
// launcher.resize); these are what the page asks for.
const ROW_HEIGHT = 44
// PANEL_CHROME is everything in the window that is not a row: the input row (58) + the hint row (34)
// + the panel's own 1px border top and bottom. Every pixel here is `box-sizing: border-box`, so the
// border is NOT inside the two rows' heights — leave it out and the bottom row is clipped by 2px
// per border, which is exactly enough to slice its last letter.
const PANEL_CHROME = 58 + 34 + 2
// LIST_PADDING is `.launcher-list`'s own padding (6px top and bottom) — also part of the height the
// panel needs. Leaving it out made the list 12px taller than its window, so the LAST row was always
// clipped: a list of one showed a sliced row, and the ask-Tachi row was only half there.
const LIST_PADDING = 12
const MAX_VISIBLE_ROWS = 8
// MOUSE_ARM_DELAY is how long the rows ignore the mouse after the panel comes up.
//
// The panel is placed under the POINTER's constant rectangle (launcher.go's place), often landing
// right where the hand already is, and a trackpad's tap-to-click turns a resting palm into a real
// click. Without this wait, a tap meant for nothing — or for the window that was in front a
// moment ago — starts whichever row happened to be under the pointer. The cost is a couple of
// hundred milliseconds during which the pointer does nothing; the keyboard is unaffected (the box
// has the focus, and Enter/↑↓ work at once).
const MOUSE_ARM_DELAY = 200
// The two surfaces are different sizes (see launcher.go's constants — these must agree with them).
const APP_WIDTH = 660
const CHAT_WIDTH = 760
const CHAT_MIN_HEIGHT = 300

// What the panel is when nothing is typed yet: the rows a person reaches for most, which is what
// the catalog's own order is (usage first, then the alphabet).
export default function Launcher() {
  const [generation, setGeneration] = useState(0)

  useEffect(() => {
    const off = Events.On('launcher:open', () => setGeneration((n) => n + 1))
    return () => off()
  }, [])

  // The key forces a fresh box — and with it an empty query, a zeroed highlight and an input that
  // has just been focused.
  return <LauncherShell key={generation} />
}

// LauncherShell owns which of the two surfaces is showing and the window's size, because the size
// belongs to the MODE: the app list is 660 wide, a conversation 760, and only one of them is on
// screen at a time. Both children stay mounted once used, so each keeps its own draft — the design
// doc's "两边的草稿各自保留到本次呼出结束".
function LauncherShell() {
  const [mode, setMode] = useState<'apps' | 'chat'>('apps')
  const [chatMounted, setChatMounted] = useState(false)
  const [seed, setSeed] = useState('')
  const [seedNonce, setSeedNonce] = useState(0)
  const [appsHeight, setAppsHeight] = useState(PANEL_CHROME)
  const [chatHeight, setChatHeight] = useState(CHAT_MIN_HEIGHT)

  useEffect(() => {
    const width = mode === 'chat' ? CHAT_WIDTH : APP_WIDTH
    const height = mode === 'chat' ? chatHeight : appsHeight
    LauncherService.Resize(width, height).catch(() => {})
  }, [mode, appsHeight, chatHeight])

  const toChat = (text: string) => {
    setSeed(text)
    setSeedNonce((n) => n + 1)
    setChatMounted(true)
    setMode('chat')
  }

  return (
    <div className="launcher-shell">
      <div className="launcher-mode" data-active={mode === 'apps'}>
        <LauncherBox active={mode === 'apps'} onTab={toChat} onSize={setAppsHeight} />
      </div>
      {chatMounted ? (
        <div className="launcher-mode" data-active={mode === 'chat'}>
          <QuickChat
            seed={seed}
            seedNonce={seedNonce}
            active={mode === 'chat'}
            onBack={() => setMode('apps')}
            onSize={setChatHeight}
            onHide={() => { LauncherService.Hide().catch(() => {}) }}
          />
        </div>
      ) : null}
    </div>
  )
}

function LauncherBox({ active, onTab, onSize }: {
  active: boolean
  onTab: (text: string) => void
  onSize: (height: number) => void
}) {
  const filter = useFilterInput()
  const [items, setItems] = useState<LauncherItem[]>([])
  const [selected, setSelected] = useState(0)
  const [hotkey, setHotkey] = useState<LauncherHotkeyVO>({ shortcut: '' })
  // The catalog is refreshed in the background (see launcher.go's refreshAsync): icons get drawn,
  // an app installed a minute ago appears. A bump re-lists — without it a panel opened in the first
  // seconds of a run would keep its letter tiles, and a freshly installed app would be missing until
  // the next press.
  const [catalogVersion, setCatalogVersion] = useState(0)
  // What went wrong with the last Enter. It is the ONLY feedback a failed launch can give: the panel
  // stays open precisely so this line has somewhere to be said (see launcher.go's launch).
  const [error, setError] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  // Every query is answered asynchronously, and a fast typist can have three in flight: only the
  // newest answer may land, or the list would settle on a prefix of what the box says.
  const answeredRef = useRef(0)
  // armed is whether the rows may be clicked yet. It starts false on every mount — and a mount
  // IS an open (see Launcher's key) — so each press gets its own wait; see MOUSE_ARM_DELAY.
  const armedRef = useRef(false)

  useEffect(() => {
    const timer = window.setTimeout(() => {
      armedRef.current = true
    }, MOUSE_ARM_DELAY)
    return () => window.clearTimeout(timer)
  }, [])

  useEffect(() => {
    inputRef.current?.focus()
    LauncherService.Hotkey()
      .then(setHotkey)
      .catch(() => setHotkey({ shortcut: '' }))
    const off = Events.On('launcher:changed', () => setCatalogVersion((n) => n + 1))
    return () => off()
  }, [])

  // The panel is shown and hidden many times over one process's life, and the webview keeps its
  // focus state across that: when the window becomes key again the box must already own the
  // keyboard, or the first thing typed after a press goes to whatever was focused before.
  useEffect(() => {
    const refocus = () => { if (active) inputRef.current?.focus() }
    window.addEventListener('focus', refocus)
    return () => window.removeEventListener('focus', refocus)
  }, [active])

  // A new query starts at the top of the list; a re-list of the SAME query (icons arriving) must
  // not move the highlight out from under the reader's finger.
  const lastQueryRef = useRef(filter.committed)

  useEffect(() => {
    const asked = ++answeredRef.current
    const query = filter.committed
    LauncherService.List(query)
      .then((rows) => {
        if (asked !== answeredRef.current) return
        const next = rows ?? []
        setItems(next)
        if (query !== lastQueryRef.current) {
          lastQueryRef.current = query
          setSelected(0)
          // A fresh query is a fresh attempt: yesterday's failure is not about what is being typed.
          setError('')
        } else {
          setSelected((current) => Math.min(current, Math.max(0, next.length - 1)))
        }
      })
      .catch(() => {
        if (asked === answeredRef.current) setItems([])
      })
  }, [filter.committed, catalogVersion])

  // The window follows the list: a query that leaves two matches must not leave a tall empty
  // panel behind, and a full list must not be a window nobody can scroll. The shell applies it —
  // it is the one that knows which mode is on screen.
  useEffect(() => {
    // What is on screen is the rows, or — when the list is empty — the single fallback row the panel
    // draws instead (ask Tachi, or the no-apps line). That row is not in `items`, and leaving it out
    // sized the window for zero rows: the height came out under the shell's minimum, and the one row
    // that was there got sliced by the hint bar.
    const rows = items.length > 0 ? Math.min(items.length, MAX_VISIBLE_ROWS) : 1
    onSize(PANEL_CHROME + LIST_PADDING + rows * ROW_HEIGHT)
  }, [items.length, onSize])

  // Coming back from the conversation: the box must own the keyboard, or the first thing typed
  // goes to whatever the chat had focused.
  useEffect(() => {
    if (active) inputRef.current?.focus()
  }, [active])

  useEffect(() => {
    const row = listRef.current?.querySelector<HTMLElement>(`[data-index="${selected}"]`)
    row?.scrollIntoView({ block: 'nearest' })
  }, [selected])

  // enterComputer asks the backend for 「电脑模式」. The whole box goes over: the backend splits
  // 「电脑 ...」 into the keyword and its first sentence, and treats any other text (⌘↩) as the
  // sentence itself. On a refusal the panel stays open and the sentence lands in the hint row —
  // the same place a failed app launch reports.
  const enterComputer = useCallback((query: string) => {
    LauncherService.Computer(query)
      .then((res) => {
        if (!res?.ok) setError(res?.message || '没能进入电脑模式')
      })
      .catch((err: unknown) => setError(describeLaunchError(err)))
  }, [])

  const launch = useCallback((item: LauncherItem | undefined) => {
    if (!item) return
    // The computer row is not an application: Enter enters 「电脑模式」 (and sends what follows the
    // keyword). The backend closes the panel on success.
    if (item.kind === 'computer') {
      enterComputer(filter.value)
      return
    }
    // A calculator row is not an application: Enter copies the number and closes the panel, the
    // way a launcher answers "what is 12*8" — the value is wanted somewhere else, and the copy is
    // the whole point. An error row has nothing to copy (its name is a sentence), so Enter there
    // does nothing at all rather than putting an explanation on the clipboard.
    if (item.kind === 'calc') {
      copyText(item.name)
      LauncherService.Hide().catch(() => {})
      return
    }
    if (item.kind) return
    LauncherService.Launch(item.path).catch((err: unknown) => {
      // The backend starts the app and only then closes the panel, so a rejection means the panel
      // is still up and this is the moment to say why nothing happened.
      setError(describeLaunchError(err))
      // The row is probably gone (uninstalled/moved) — re-list so it stops offering itself.
      setCatalogVersion((n) => n + 1)
    })
  }, [enterComputer, filter.value])

  // What Enter acts on, resolved once: the highlight's row, or the first one when the highlight has
  // not moved (an empty list leaves it at 0).
  const chosen = items[selected] ?? items[0]

  const onKeyDown = (e: React.KeyboardEvent) => {
    // A composing IME owns these keys until its candidate list lands: Enter that picks 微 must not
    // also open the first row, and ↑↓ belong to the candidate list. Esc is deliberately left to it.
    if (filter.composing() || imeActive(e)) {
      if (e.key === 'Enter' || e.key === 'Tab' || e.key.startsWith('Arrow') || e.key === 'Home' || e.key === 'End') {
        e.preventDefault()
      }
      return
    }
    // Tab enters the conversation, carrying whatever is in the box as the question's draft. It
    // deliberately does NOT send: this box is an application matcher, and a half-typed word
    // becoming a prompt is how a launcher spends a turn on nothing (design doc §4.1).
    // ⌘↩ enters 「电脑模式」 whatever row the highlight is on; the box text is the first sentence
    // (empty = just enter).
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      enterComputer(filter.value)
      return
    }
    if (e.key === 'Tab') {
      e.preventDefault()
      onTab(filter.value)
      return
    }
    if (e.key === 'Escape') {
      e.preventDefault()
      LauncherService.Hide().catch(() => {})
      return
    }
    if (e.key === 'Enter') {
      e.preventDefault()
      if (items.length === 0 && filter.value.trim()) {
        onTab(filter.value)
        return
      }
      launch(chosen)
      return
    }
    const step = listNav(e)
    if (step !== 0) {
      e.preventDefault()
      setSelected((current) => {
        if (items.length === 0) return 0
        const next = current + step
        if (next < 0) return items.length - 1
        if (next >= items.length) return 0
        return next
      })
    }
  }

  // While the computer row is offering itself with a missing-grant reminder, the hint row says
  // what is missing instead of the key table.
  const computerNotice = items.find((i) => i.kind === 'computer')?.notice || ''

  // The bundle's location only earns its place when two rows share a name — otherwise every row
  // would carry 「/Applications」 as noise.
  const duplicatedNames = useMemo(() => {
    const seen = new Map<string, number>()
    for (const item of items) seen.set(item.name, (seen.get(item.name) ?? 0) + 1)
    return new Set([...seen].filter(([, n]) => n > 1).map(([name]) => name))
  }, [items])

  return (
    <div className="launcher-panel" onKeyDown={onKeyDown}>
      <div className="launcher-input-row">
        <span className="launcher-glyph" aria-hidden>
          <Icon as={Search} size={16} />
        </span>
        <input
          ref={inputRef}
          className="launcher-input"
          placeholder="启动应用"
          autoComplete="off"
          autoCorrect="off"
          autoCapitalize="off"
          {...filter.inputProps}
        />
      </div>

      <div
        className="launcher-list"
        ref={listRef}
        role="listbox"
        // Clicking the empty part of the list dismisses the panel, the same as clicking outside it
        // or pressing Esc: a launcher whose blank area swallows clicks feels stuck.
        onMouseDown={(e) => {
          if (!armedRef.current) return
          if (e.target === e.currentTarget) LauncherService.Hide().catch(() => {})
        }}
      >
        {items.map((item, index) => (
          <div
            key={item.path}
            data-index={index}
            role="option"
            aria-selected={index === selected}
            className="launcher-row"
            data-selected={index === selected}
            // No hover handler, on purpose: a pointer resting over a row must not become the row
            // Enter opens. The highlight belongs to ↑↓, the pointer acts only by clicking — and
            // the faint `:hover` tint shows which row that click would hit.
            onMouseDown={(e) => {
              // mousedown, not click: the panel hides on focus loss, and a click that starts a
              // focus change would take the row away before the click landed.
              e.preventDefault()
              if (!armedRef.current) return
              launch(item)
            }}
          >
            {item.kind === 'computer' ? (
              <ComputerTile warn={Boolean(item.notice)} />
            ) : item.kind ? (
              <CalcTile kind={item.kind} />
            ) : (
              <AppTile item={item} />
            )}
            <span className={`launcher-name${item.kind === 'calc' ? ' is-calc' : ''}`}>{item.name}</span>
            {(item.kind || duplicatedNames.has(item.name)) && item.detail && (
              <span className={`launcher-detail${item.kind === 'computer' && item.notice ? ' is-warn' : ''}`}>{item.detail}</span>
            )}
          </div>
        ))}
        {items.length === 0 && (
          filter.value.trim() ? (
            <div
              className="launcher-row"
              data-selected={true}
              role="option"
              aria-selected={true}
              onMouseDown={(e) => {
                e.preventDefault()
                if (!armedRef.current) return
                onTab(filter.value)
              }}
            >
              <span className="launcher-name">问 Tachi：「{filter.value.trim()}」</span>
              <span className="launcher-detail">⏎ 进入快捷对话</span>
            </div>
          ) : (
            <div className="launcher-empty">没有匹配的应用</div>
          )
        )}
      </div>

      <div className="launcher-hint">
        {error ? (
          <span className="launcher-error" role="status">
            {error}
          </span>
        ) : computerNotice ? (
          <span className="launcher-notice">{computerNotice}</span>
        ) : (
          <span>
            <kbd>↑</kbd>
            <kbd>↓</kbd> 选择 <kbd>⏎</kbd> {enterVerb(chosen)}{' '}<kbd>⇥</kbd> 问 Tachi <kbd>⌘⏎</kbd> 电脑模式 <kbd>esc</kbd> 关闭
          </span>
        )}
        <span className="launcher-hotkey">
          {hotkey.error ? `${hotkey.shortcut} 被占用` : hotkey.shortcut}
        </span>
      </div>
    </div>
  )
}

// describeLaunchError turns what the binding rejected with into the sentence the hint row shows.
// The backend's message is already a plain sentence (it knows the app's name); this only strips the
// wrapper the binding layer puts in front of it.
function describeLaunchError(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err ?? '')
  return raw.replace(/^Error:\s*/, '') || '这个应用没能启动'
}

// enterVerb is what the hint row says Enter does to the highlighted row — the word changes with the
// row's kind, so an answer that copies does not read as an app that launches, and an error row does
// not promise an action at all.
function enterVerb(item: LauncherItem | undefined): string {
  if (!item) return '打开'
  // The computer row's verb comes from the backend: it is the only kind that knows its own state
  // (进入 / 回到浮条 / 去系统设置).
  if (item.verb) return item.verb
  if (item.kind === 'calc') return '复制'
  if (item.kind === 'calc-error') return '不可计算'
  return '打开'
}

// CalcTile is the calculator row's mark — `=` for an answer, `!` for an expression that cannot be
// computed. Not an app, so no letter and no hue: the row has to read as a different KIND of answer
// at a glance, above the apps. It is its own component rather than a branch inside AppTile because
// AppTile holds state (a failed icon), and a kind that returns before a hook would break the hook
// order the moment a row changed kind.
function CalcTile({ kind }: { kind: string }) {
  return (
    <span className={`launcher-calc-tile${kind === 'calc-error' ? ' is-error' : ''}`} aria-hidden>
      {kind === 'calc' ? '=' : '!'}
    </span>
  )
}

// ComputerTile marks the row that enters 「电脑模式」: a monitor on the same quiet square the
// calculator's answer sits on, turned amber with a warning sign while a system grant is missing.
function ComputerTile({ warn }: { warn: boolean }) {
  return (
    <span className={`launcher-mark${warn ? ' is-warn' : ''}`} aria-hidden>
      <Icon as={warn ? TriangleAlert : Monitor} size={15} />
    </span>
  )
}

// AppTile is an app's picture — the bundle's real icon when the backend has drawn one, else a
// letter tile. The icon is a FILE the panel fetches over /local (see launcher.go's generateIcons),
// so it can fail for reasons the list cannot know; on failure the row keeps its letter rather than
// showing a broken image.
function AppTile({ item }: { item: LauncherItem }) {
  const [failed, setFailed] = useState(false)
  if (item.icon && !failed) {
    return (
      <img
        className="launcher-icon"
        src={toLocalAsset(item.icon, '')}
        alt=""
        draggable={false}
        onError={() => setFailed(true)}
      />
    )
  }
  return (
    <span className="launcher-tile" style={tileHue(item.name)} aria-hidden>
      {tileGlyph(item.name)}
    </span>
  )
}

// tileGlyph is the letter on an app's tile: its first character, upper-cased for the Latin ones.
// It is what a row draws until its icon exists (icons are drawn in the background, see
// launcher.go's generateIcons).
function tileGlyph(name: string): string {
  const first = Array.from(name.trim())[0] ?? '?'
  return /[a-z]/i.test(first) ? first.toUpperCase() : first
}

// tileHue gives every app a stable colour out of its own name — same row, same tint, every open.
function tileHue(name: string): React.CSSProperties {
  let hash = 0
  for (const ch of name) {
    hash = (hash * 31 + (ch.codePointAt(0) ?? 0)) % 360
  }
  return { ['--tile-hue' as string]: String(hash) } as React.CSSProperties
}
