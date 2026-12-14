// The harness every desktop-smoke driver runs on.
//
// The runner concatenates this file with a scenario driver and hands the result to the app
// via TACHI_DEMO_JS, which feeds it to the webview once React has mounted. So a driver
// works on the real DOM with the real event handlers — which is the whole point of driving
// the app instead of the code.
//
// Reporting: smoke.check(label, ok, detail) records an assertion and smoke.finish() posts
// the lot to the runner's loopback sink, where it becomes the run's exit code. The same
// lines are drawn as a banner, so a screenshot explains itself without the runner's output.
//
// Writing a driver: wait for what you need (never fixed sleeps — they are how a smoke test
// becomes flaky), assert, finish. If a wait fails, stop early: `finish()` still reports the
// failure, and the later assertions would only cascade.
const smoke = (() => {
  const SINK = '__SINK__'
  const SCENARIO = '__SCENARIO__'
  // The runner waits longer than this; the watchdog exists so a stuck driver REPORTS
  // (with whatever it managed to assert) instead of leaving a bare timeout behind.
  const BUDGET = 60000

  const lines = []
  const missing = []
  const started = Date.now()
  let error = ''
  let finished = false
  let done = false

  function banner() {
    let el = document.getElementById('smoke-result')
    if (!el) {
      el = document.createElement('div')
      el.id = 'smoke-result'
      el.style.cssText =
        'position:fixed;left:0;right:0;bottom:0;z-index:99999;background:#111;color:#0f0;' +
        'font:12px ui-monospace,SFMono-Regular,Menlo,monospace;padding:5px 9px;white-space:pre-wrap;' +
        'max-height:42%;overflow:auto;border-top:1px solid #333'
      document.body.appendChild(el)
    }
    const bad = lines.filter((l) => !l.ok).length
    const head = (bad === 0 ? '✓ PASS ' : '✗ FAIL ') + SCENARIO + '  (' + lines.length + ' 项)'
    el.textContent = [head].concat(lines.map((l) => (l.ok ? '✓ ' : '✗ ') + l.label + (l.detail ? '  — ' + l.detail : ''))).join('\n')
  }

  function record(label, ok, detail) {
    const line = { label: label, ok: !!ok, detail: detail == null ? '' : String(detail) }
    lines.push(line)
    banner()
    // Stream every line out as it happens: a driver that hangs (or a webview that dies)
    // still shows the runner how far it got, which is the whole diagnosis.
    try {
      fetch(SINK + '/line', { method: 'POST', body: JSON.stringify(line) }).catch(() => {})
    } catch (e) {}
    return !!ok
  }

  // consoleLines: everything the page logged, forwarded so a failure that never reached an
  // assertion is still visible in the run's output.
  const consoleLines = []
  const origError = console.error
  console.error = function () {
    consoleLines.push(Array.prototype.map.call(arguments, String).join(' '))
    origError.apply(console, arguments)
  }

  function post(body) {
    // The console rides in the SAME body: /result is what unblocks the runner, so a second
    // POST with the console lines would race it — and lose (see Result.Console on the Go side).
    body.console = consoleLines
    try {
      fetch(SINK + '/result', { method: 'POST', body: JSON.stringify(body) }).catch(() => {})
    } catch (e) {
      /* the runner will time out; the banner is still on screen */
    }
  }

  // underTypeFloor lists every piece of text on screen that the app set below 12px. The floor is
  // the app's own (--fs-micro is 12px for exactly this reason — see base.css), and this is what
  // keeps it one: a scenario that opens a panel or renders a card is the only thing that ever sees
  // that panel's or card's type, so the check belongs at the END of every scenario, not in the one
  // driver whose author remembered the rule.
  //
  // Chrome only. Text an embedded renderer drew itself (mermaid, KaTeX: SVG) is content, not the
  // app's type; the banner above is the harness's own; and a node with no box is not on screen
  // (a folded group, a closed panel, an <option>).
  function underTypeFloor() {
    const out = []
    const seen = new Set()
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      if (!n.textContent.trim()) continue
      const el = n.parentElement
      if (!el || seen.has(el) || el.closest('svg') || el.closest('#smoke-result')) continue
      seen.add(el)
      if (!el.getClientRects().length) continue
      const px = parseFloat(getComputedStyle(el).fontSize)
      if (px < 12) out.push(px.toFixed(1) + 'px «' + el.textContent.trim().slice(0, 16) + '»')
    }
    return out
  }

  function finish() {
    if (finished) return
    finished = true
    done = true
    const under = underTypeFloor()
    record('页面里没有小于 12px 的文字', under.length === 0, under.slice(0, 6).join(' / '))
    record('driver 跑到结尾', true, '')
    // The DOM as the verdict found it: the artifact that works everywhere (see the sink).
    try {
      fetch(SINK + '/dom', { method: 'POST', body: document.documentElement.outerHTML }).catch(() => {})
    } catch (e) {}
    post({ scenario: SCENARIO, lines: lines, error: error, done: true, ms: Date.now() - started, missing: missing })
  }

  function fail(label, detail) {
    record(label, false, detail)
    finish()
  }

  // ── DOM helpers ───────────────────────────────────────────────────────────
  const q = (sel, root) => (root || document).querySelector(sel)
  const qa = (sel, root) => Array.prototype.slice.call((root || document).querySelectorAll(sel))
  const text = (sel) => {
    const el = typeof sel === 'string' ? q(sel) : sel
    return el ? el.textContent.replace(/\s+/g, ' ').trim() : ''
  }
  const allText = (sel) => qa(sel).map((e) => e.textContent.replace(/\s+/g, ' ').trim())

  // React inputs ignore `el.value = …`: go through the native setter so onChange fires. The
  // prototype has to match the ELEMENT — a textarea's value setter called on an input throws
  // (WebIDL receivers are checked), and the composer was the only field this used to drive.
  function type(sel, value) {
    const el = typeof sel === 'string' ? q(sel) : sel
    if (!el) return false
    if (el.isContentEditable) {
      el.value = value
      el.dispatchEvent(new Event('input', { bubbles: true }))
      return true
    }
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
    Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, value)
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return true
  }

  function pick(sel, value) {
    const el = typeof sel === 'string' ? q(sel) : sel
    if (!el) return false
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(el, value)
    el.dispatchEvent(new Event('change', { bubbles: true }))
    return true
  }

  function click(sel) {
    const el = typeof sel === 'string' ? q(sel) : sel
    if (!el) return false
    if (el.scrollIntoView) el.scrollIntoView({ block: 'center' })
    el.click()
    return true
  }

  // ── A turn footer's ⋯ menu ─────────────────────────────────────────────────
  // The entries about a turn's WORK — 完整 diff, the two review scopes, the run's numbers — live
  // behind the footer's ⋯ trigger (App.tsx's TurnMenu): under every answer, a row of chips that
  // included two whole sentences about review scope is exactly the noise the menu removes. So a
  // driver that wants one opens the menu first — the same gesture the reader makes — and these two
  // helpers are that gesture written once.
  //
  // menuitems are the rows INSIDE it. `label()` is the TRIGGER's text, which is where a review's
  // state (评审中… / 已评审) is read while the menu is shut: the run was started from this footer,
  // and the entry that reports it is not on screen until the menu is open.
  //
  // turnMenu is SYNCHRONOUS — it returns what is there NOW, and opens the menu as a side effect,
  // so a `waitFor` predicate can call it (an async predicate would return a Promise, which is
  // always truthy, and the wait would end on the first poll). Read it through `waitFor`: the rows
  // are React state, so they arrive on the commit AFTER the click — the first poll clicks the
  // trigger and finds nothing, the next one finds the rows. A caller that reads it in the same
  // statement as the click gets an empty list (that is how multi-root and bash-diff failed once).
  const turnRoot = (bubble) => (typeof bubble === 'string' ? q(bubble) : bubble) || q('.chat .msg-assistant')
  const turnMenuLabel = (bubble) => {
    const root = turnRoot(bubble)
    const btn = root && root.querySelector('.turn-menu-btn')
    return btn ? text(btn) : ''
  }
  function turnMenu(bubble) {
    const root = turnRoot(bubble)
    if (!root) return []
    const btn = root.querySelector('.turn-menu-btn')
    if (!btn) return []
    if (!root.querySelector('.turn-menu')) click(btn)
    return qa('.turn-menu .ctx-item', root)
  }
  // menuItem finds one row by the label it carries — by NAME, never by position: the entries a turn
  // offers depend on what that turn did.
  const menuItem = (bubble, label) =>
    turnMenu(bubble).find((el) => el.textContent.indexOf(label) >= 0) || null

  // The platform's shortcut modifier as a KeyboardEvent field, and the ONE place in the driver
  // harness that fact is decided.
  //
  // Drivers write the GESTURE's name — `{metaKey: true}` for ⌘F / ⌘K / ⌘N — exactly as the app's
  // own source does (frontend/src/platform.ts spells out why: ⌘ is this codebase's word for the
  // gesture, not the key on the reader's keyboard). On macOS that IS the field a KeyboardEvent
  // carries; anywhere else the same gesture rides Ctrl, so the field has to change. A driver that
  // did not know that presses a key the app ignores — which is exactly how every ⌘-driven
  // scenario failed the first time this suite ran on Linux.
  //
  // The value is the one the page was GIVEN (data-platform, stamped by platform.ts from the
  // backend's GOOS), with the same user-agent fallback that file uses for a page with no runtime.
  //
  // A driver's REAL ctrlKey is left alone: the app binds ⌃U / ⌃D (and Ctrl+N/P inside a list) on
  // every platform, so translating those would break them on macOS.
  const PLATFORM = document.documentElement.dataset.platform ||
    (/mac/i.test(navigator.platform || navigator.userAgent || '') ? 'darwin' : '')
  const MAC = PLATFORM === 'darwin'

  function mod(opts) {
    const out = Object.assign({}, opts || {})
    if (out.metaKey && !MAC) {
      delete out.metaKey
      out.ctrlKey = true
    }
    return out
  }

  // MOD is how the modifier is PRINTED on this platform — what the app puts in its own keycaps
  // (frontend/src/platform.ts's MOD_KEY, from the same data-platform value). A driver that asserts
  // on screen text needs this one: "the sheet lists ⌘N" is true on macOS and false on Linux, where
  // the sheet says Ctrl N and would be right to.
  const MOD = MAC ? '⌘' : 'Ctrl'

  // keyEvent is for the drivers that build the event themselves (a target that is not an
  // element `key` could take, or a dispatch whose return value is the assertion). It is the same
  // event `key` sends.
  function keyEvent(k, opts) {
    return new KeyboardEvent('keydown', Object.assign({ key: k, bubbles: true, cancelable: true }, mod(opts)))
  }

  function key(sel, k, opts) {
    const el = (typeof sel === 'string' ? q(sel) : sel) || document.activeElement || document.body
    el.dispatchEvent(keyEvent(k, opts))
    return el
  }

  // waitForSession is the gate every driver starts with, and it exists because "the composer is on
  // screen" is NOT "the app can be driven": the shell renders an empty composer before the session
  // list has been read and the newest conversation opened, so for a few hundred milliseconds there
  // is an interactive-looking input that belongs to NO session. A send in that window is refused by
  // the backend ("no such session") and then wiped by the switch that follows — the click vanishes
  // with nothing on screen saying so, which is how every sending scenario failed the first time the
  // suite ran on Linux (macOS boots fast enough to hide the window from the injection).
  //
  // The session on screen is the app root's data-session-id (App.tsx): empty until one is open.
  async function waitForSession() {
    const sid = () => {
      const app = document.querySelector('.app')
      return app && app.dataset ? app.dataset.sessionId : ''
    }
    return waitFor(() => (sid() ? true : null), '会话已打开（应用可以驱动了）', 15000)
  }

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

  // waitFor polls until fn() is truthy. On timeout it records a failure and returns null —
  // drivers check for that and stop, so one missing element does not produce twenty
  // misleading follow-up failures.
  async function waitFor(fn, label, timeout) {
    const budget = timeout || 15000
    // Record that we are waiting: a trace of "what was it waiting for" is the first thing
    // a timed-out run needs, and it costs one line.
    record('等待：' + label, true, budget + 'ms')
    const deadline = Date.now() + budget
    while (Date.now() < deadline) {
      try {
        const v = typeof fn === 'function' ? fn() : q(fn)
        if (v) return v
      } catch (e) {
        /* keep polling */
      }
      await sleep(150)
    }
    missing.push(label)
    record(label, false, '等了 ' + budget + 'ms 没出现')
    return null
  }

  // waitText waits until an element matching sel contains sub.
  const waitText = (sel, sub, timeout) =>
    waitFor(
      () => {
        const hit = qa(sel).filter((e) => e.textContent.indexOf(sub) >= 0)
        return hit.length ? hit[hit.length - 1] : null
      },
      '出现「' + sub + '」',
      timeout
    )

  // waitGone waits until nothing matches sel (e.g. the stop button clearing).
  const waitGone = (sel, label, timeout) => waitFor(() => !q(sel), label || '元素消失 ' + sel, timeout)

  // ── Failure paths ─────────────────────────────────────────────────────────
  // A ResizeObserver loop report is the browser complaining about its own layout cycle, not a
  // script error: it arrives as an 'error' event with no filename and no exception object, and it
  // fires WHILE a layout is being adjusted — which in this suite is most of the time (every panel
  // width, every window that is resized under it). Counting it as the scenario's failure turns a
  // passing run red for a reason that names nothing the product did.
  const BENIGN = [/^ResizeObserver loop (limit exceeded|completed with undelivered notifications)\.?$/]
  window.addEventListener('error', (e) => {
    const msg = e.message || String(e.type)
    if (BENIGN.some((re) => re.test(msg))) return
    error = msg
  })
  window.addEventListener('unhandledrejection', (e) => {
    error = 'unhandled rejection: ' + ((e.reason && e.reason.message) || String(e.reason))
  })
  setTimeout(() => {
    if (finished) return
    record('driver 在预算内完成', false, BUDGET + 'ms 后仍在运行（watchdog）')
    finished = true // report what we have, marked as not-done
    post({ scenario: SCENARIO, lines: lines, error: error, done: false, ms: Date.now() - started, missing: missing })
  }, BUDGET)

  // Announce the load: if the runner never sees even this, the driver never ran (a bad
  // TACHI_DEMO_JS path, a stale instance) rather than failed.
  record('driver 载入', true, SCENARIO)

  // Demo mode lifts WebKit's occlusion throttling (see desktop/webview_awake_darwin.go):
  // a scripted run happens while the machine is in use, so its window WILL be covered, and
  // a covered window otherwise reads as a hidden page — frames stop, timers clamp to 1Hz —
  // which stretches every wait in this file ~10x. Asserted on every scenario so a run that
  // lost that switch fails on this one readable line (naming the cause the app reported)
  // instead of as a pile of timeouts.
  record(
    '页面节流已解除（窗口被盖住也能跑）',
    window.__tachiDemoUnthrottled === true,
    window.__tachiDemoUnthrottled
      ? ''
      : 'demo 模式没能关掉 WebKit 的遮挡节流：' + (window.__tachiDemoUnthrottleError || '原因未知')
  )

  return {
    check: record,
    log: (label, detail) => record(label, true, detail),
    eq: (label, got, want) => record(label, got === want, 'got ' + JSON.stringify(got) + ' want ' + JSON.stringify(want)),
    fail,
    finish,
    sleep,
    waitFor,
    waitForSession,
    waitText,
    waitGone,
    q,
    qa,
    text,
    allText,
    type,
    pick,
    click,
    key,
    keyEvent,
    MOD,
    turnMenu,
    turnMenuLabel,
    menuItem,
  }
})()
