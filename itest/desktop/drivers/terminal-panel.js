// terminal-panel — 右侧终端面板端到端冒烟与真窗口打字延迟实测：
// ⌘J 自动起辅助终端、300 行彩色回滚下实测逐字到 DOM 回显延迟、确认未改动行 DOM 节点复用、
// Ctrl+C/Ctrl+L 清屏、以及「发给 AI」按需拉纯文本。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  // 1. ⌘J 打开终端面板，自动新建辅助终端并收到首帧渲染。
  smoke.key(document.body, 'j', { metaKey: true })
  if (!(await smoke.waitFor('.terminal-panel', '终端面板打开', 5000))) return smoke.finish()
  const firstRows = await smoke.waitFor(() => {
    const rows = smoke.qa('.terminal-html .terminal-row')
    return rows.length > 0 ? rows : null
  }, '终端首帧渲染出行节点', 8000)
  smoke.check('自动启动辅助终端并渲染出画面行', !!firstRows && firstRows.length > 0, String(firstRows ? firstRows.length : 0))
  if (!firstRows) return smoke.finish()

  const capture = await smoke.waitFor('.terminal-capture', '终端输入捕获框就绪', 5000)
  if (!capture) return smoke.finish()

  // 2. 先打 300 行彩色输出制造真实历史长度。
  smoke.type('.terminal-capture', "for i in $(seq 1 300); do printf '\\033[32mrow-%03d\\033[0m\\n' $i; done; echo READY_300")
  smoke.key(capture, 'Enter')
  const saw300 = await smoke.waitFor(
    () => (smoke.text('.terminal-html').indexOf('READY_300') >= 0 ? true : null),
    '300 行彩色输出渲染完成', 10000)
  smoke.check('300 行彩色输出正常渲染', !!saw300, String(smoke.qa('.terminal-html .terminal-row').length) + ' 行')
  const termStyleEl = smoke.q('.terminal-canvas style')
  const coloredEl = smoke.qa('.terminal-html .terminal-row div').find((s) => (s.textContent || '').indexOf('row-300') >= 0)
  const baseColor = getComputedStyle(smoke.q('.terminal-html')).color
  const elColor = coloredEl ? getComputedStyle(coloredEl).color : ''
  smoke.check(
    '彩色样式表与 ANSI 颜色正确生效',
    !!(termStyleEl && termStyleEl.textContent && termStyleEl.textContent.indexOf('--vt-palette-') >= 0 && coloredEl && elColor && elColor !== baseColor),
    'base=' + baseColor + ' green=' + elColor,
  )
  await smoke.sleep(200)

  // 3. 在 300 行回滚下实测 10 次单字按键到 DOM 回显的真实延迟，同时校验第 0 行 DOM 节点不被替换。
  const host = smoke.q('.terminal-html')
  const row0Before = smoke.qa('.terminal-html .terminal-row')[0]
  const chars = 'abcdefghij'
  const latencies = []

  const waitCharInDOM = (needle, timeoutMs) => new Promise((resolve) => {
    const has = () => {
      const rows = smoke.qa('.terminal-html .terminal-row')
      const last = rows.length > 0 ? (rows[rows.length - 1].textContent || '') : ''
      return last.indexOf(needle) >= 0
    }
    if (has()) return resolve(performance.now())
    const obs = new MutationObserver(() => {
      if (has()) {
        obs.disconnect()
        clearTimeout(t)
        resolve(performance.now())
      }
    })
    obs.observe(host, { childList: true, subtree: true, characterData: true })
    const t = setTimeout(() => {
      obs.disconnect()
      resolve(-1)
    }, timeoutMs)
  })

  for (let i = 0; i < chars.length; i++) {
    const prefix = chars.slice(0, i + 1)
    const t0 = performance.now()
    const p = waitCharInDOM(prefix, 3000)
    smoke.type('.terminal-capture', chars[i])
    const t1 = await p
    if (t1 < 0) {
      smoke.check('单字回显未超时 (' + prefix + ')', false, 'timeout')
      return smoke.finish()
    }
    latencies.push(t1 - t0)
    await smoke.sleep(50)
  }
  latencies.sort((a, b) => a - b)
  const p50 = latencies[Math.floor(latencies.length / 2)]
  const max = latencies[latencies.length - 1]
  smoke.check(
    '300 行历史下真窗口单字到 DOM 回显延迟低',
    p50 < 40,
    'p50=' + p50.toFixed(1) + 'ms max=' + max.toFixed(1) + 'ms samples=[' + latencies.map((v) => v.toFixed(1)).join(',') + ']',
  )
  const row0After = smoke.qa('.terminal-html .terminal-row')[0]
  smoke.check('增量更新保留未改动行的 DOM 节点引用', !!row0Before && row0Before === row0After, '')

  // 4. 发送 Ctrl+C 取消当前行，再跑一条带标记的命令，验证「发给 AI」按需拉取纯文本。
  smoke.key(capture, 'c', { ctrlKey: true })
  await smoke.sleep(100)
  smoke.type('.terminal-capture', 'echo PLAIN_FETCH_OK')
  smoke.key(capture, 'Enter')
  const sawPlain = await smoke.waitFor(
    () => (smoke.text('.terminal-html').indexOf('PLAIN_FETCH_OK') >= 0 ? true : null),
    '命令输出到达画面', 8000)
  smoke.check('命令回显正常', !!sawPlain, '')

  const sendBtn = await smoke.waitFor('button[aria-label="发给 AI"]:not(:disabled)', '发给 AI 按钮可点', 5000)
  smoke.check('终端有输出后发给 AI 按钮可用', !!sendBtn, '')
  if (sendBtn) {
    smoke.click('button[aria-label="发给 AI"]')
    const quoted = await smoke.waitFor(() => {
      const chip = smoke.qa('.composer-input .composer-quote').find((c) => (c.getAttribute('title') || '').indexOf('PLAIN_FETCH_OK') >= 0)
      return chip ? (chip.getAttribute('title') || '') : null
    }, '按需拉取纯文本并引用进输入框', 5000)
    smoke.check('发给 AI 按需拉取到纯文本内容', !!quoted, quoted ? quoted.slice(0, 120) : '')
  }

  // 5. 关闭终端面板。
  smoke.key(document.body, 'j', { metaKey: true })
  const closed = await smoke.waitFor(() => !smoke.q('.terminal-panel'), '⌘J 关闭终端面板', 3000)
  smoke.check('⌘J 干净关闭终端面板', !!closed, '')

  smoke.finish()
})()
