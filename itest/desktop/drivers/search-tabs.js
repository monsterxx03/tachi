// search-tabs — 统一搜索框（⌘K / ⌘P / ⌘O 是同一只框的三扇门）的横向分组 tab。
//
// 要钉的是真窗口里才看得见的三件事：
//   1. ⌘K 打开「全部」：会话 / 项目分组都在一个列表里，各自带小标题；
//   2. Tab / Shift+Tab 或点击 tab 切分组，**焦点留在输入框里**（否则接着敲字哪儿都不去），
//      而切 tab 不丢已经输入过的查询；
//   3. ⌘P / ⌘O 直接落在「项目」/「文件」分组，同一个键再按一次把框关掉。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  const boxLabel = () => {
    const b = smoke.q('.palette-box')
    return b ? b.getAttribute('aria-label') : ''
  }
  const activeTab = () => smoke.text('.palette-tab.is-on')
  const tabCount = () => smoke.qa('.palette-tab').length
  const focusInInput = () => document.activeElement === smoke.q('.palette-input')
  const rowKinds = () => ({
    session: smoke.qa('.palette-row-session').length,
    project: smoke.qa('.palette-row-project').length,
    file: smoke.qa('.palette-row-file').length,
  })
  const allRowsHaveKind = () =>
    smoke.qa('.palette-row').length ===
    smoke.qa('.palette-row-session, .palette-row-project, .palette-row-file').length

  // ── 1. ⌘K 打开「全部」：四条 tab，会话 + 项目分组都在一个列表里 ─────────────
  smoke.key(document.body, 'k', { metaKey: true })
  if (!(await smoke.waitFor(() => (boxLabel() === '搜索' ? true : null), '⌘K 打开统一搜索框', 6000))) return smoke.finish()
  smoke.check('⌘K 落在「全部」分组', activeTab().indexOf('全部') === 0, activeTab())
  smoke.check('顶上四条分组 tab（全部 / 会话 / 项目 / 文件）', tabCount() === 4, 'tab 数 ' + tabCount())
  const k0 = rowKinds()
  smoke.check('「全部」里会话组有行', k0.session >= 1, JSON.stringify(k0))
  smoke.check('「全部」里项目组有行（无项目桶）', k0.project >= 1, JSON.stringify(k0))
  smoke.check('「全部」里有分组小标题', smoke.qa('.palette-section').length >= 1,
    smoke.allText('.palette-section').join(' | '))

  // ── 2. Tab 切分组，焦点留在输入框里 ─────────────────────────────────────────
  smoke.key('.palette-input', 'Tab')
  const toSessions = await smoke.waitFor(() => (boxLabel() === '会话搜索' ? true : null), 'Tab 切到「会话」', 4000)
  const k1 = rowKinds()
  smoke.check('Tab → 会话：只剩会话行',
    !!toSessions && activeTab().indexOf('会话') === 0 && k1.project === 0 && k1.file === 0 && k1.session >= 1,
    activeTab() + ' ' + JSON.stringify(k1))
  smoke.check('按 Tab 之后焦点还在输入框里', focusInInput(),
    document.activeElement ? document.activeElement.tagName : '(无焦点)')

  smoke.key('.palette-input', 'Tab')
  const toProjects = await smoke.waitFor(() => (boxLabel() === '项目搜索' ? true : null), 'Tab 切到「项目」', 4000)
  const k2 = rowKinds()
  smoke.check('Tab → 项目：只剩项目行',
    !!toProjects && activeTab().indexOf('项目') === 0 && k2.session === 0 && k2.file === 0 && k2.project >= 1,
    activeTab() + ' ' + JSON.stringify(k2))

  smoke.key('.palette-input', 'Tab')
  const toFiles = await smoke.waitFor(() => (boxLabel() === '文件搜索' ? true : null), 'Tab 切到「文件」', 4000)
  const fileHint = await smoke.waitFor('.palette-empty', '文件分组空查询给提示', 4000)
  smoke.check('Tab → 文件：空查询给提示，不列文件',
    !!toFiles && activeTab().indexOf('文件') === 0 && !!fileHint
      && smoke.text('.palette-empty').indexOf('输入文件名') >= 0,
    smoke.text('.palette-empty'))

  // ── 3. Shift+Tab 往回走；环回「全部」后输入，查询跨 tab 保留 ────────────────
  smoke.key('.palette-input', 'Tab', { shiftKey: true })
  const backToProjects = await smoke.waitFor(() => (boxLabel() === '项目搜索' ? true : null), 'Shift+Tab 回到「项目」', 4000)
  smoke.check('Shift+Tab → 项目', !!backToProjects && activeTab().indexOf('项目') === 0, activeTab())

  // 两次 Tab 之间要等它真的换过去：按键处理器闭包里的 tab 是上一次渲染的那个。
  smoke.key('.palette-input', 'Tab')
  if (!(await smoke.waitFor(() => (boxLabel() === '文件搜索' ? true : null), 'Tab 走到「文件」', 4000))) return smoke.finish()
  smoke.key('.palette-input', 'Tab')
  const backToAll = await smoke.waitFor(() => (boxLabel() === '搜索' ? true : null), 'Tab 环回「全部」', 4000)
  if (!backToAll) return smoke.finish()

  smoke.type('.palette-input', 'notes')
  const fileHit = await smoke.waitFor(
    () => (smoke.qa('.palette-row-file').length >= 1 ? true : null), '输入后文件分组出现 notes.md', 8000)
  if (!fileHit) return smoke.finish()
  smoke.check('「全部」里输入词命中文件分组', smoke.allText('.palette-row-file .palette-name').includes('notes.md'),
    smoke.allText('.palette-row-file .palette-name').join(' | '))
  smoke.check('每一行都有分组类名（会话 / 项目 / 文件）', allRowsHaveKind(), JSON.stringify(rowKinds()))

  smoke.key('.palette-input', 'Tab') // 全部 → 会话
  const switched = await smoke.waitFor(() => (boxLabel() === '会话搜索' ? true : null), '带着查询切到「会话」', 4000)
  smoke.check('切 tab 不丢查询（输入框还留着 notes）',
    !!switched && smoke.q('.palette-input').value === 'notes', smoke.q('.palette-input').value)

  // ── 4. 点击 tab 也能切（不用键盘）───────────────────────────────────────────
  const allTab = smoke.qa('.palette-tab').find((b) => (b.textContent || '').trim().indexOf('全部') === 0)
  if (!allTab) return smoke.fail('找得到「全部」那个 tab', '')
  smoke.click(allTab)
  const clicked = await smoke.waitFor(() => (boxLabel() === '搜索' ? true : null), '点击「全部」切分组', 4000)
  smoke.check('点 tab 也切分组，查询还在',
    !!clicked && smoke.q('.palette-input').value === 'notes', boxLabel())

  // ── 5. 三个快捷键落在各自的分组上；同一个键再按关掉 ──────────────────────────
  smoke.key('.palette-input', 'Escape')
  if (!(await smoke.waitGone('.palette-box', 'Esc 关掉搜索框', 4000))) return smoke.finish()

  smoke.key(document.body, 'p', { metaKey: true })
  if (!(await smoke.waitFor(() => (boxLabel() === '项目搜索' ? true : null), '⌘P 直接落在「项目」', 6000))) return smoke.finish()
  smoke.check('⌘P 落在「项目」分组', activeTab().indexOf('项目') === 0, activeTab())
  smoke.key('.palette-input', 'p', { metaKey: true })
  const closedByP = await smoke.waitGone('.palette-box', '再按 ⌘P 关掉', 4000)
  smoke.check('再按 ⌘P 把框关掉', !!closedByP, boxLabel())

  smoke.key(document.body, 'o', { metaKey: true })
  if (!(await smoke.waitFor(() => (boxLabel() === '文件搜索' ? true : null), '⌘O 直接落在「文件」', 6000))) return smoke.finish()
  smoke.check('⌘O 落在「文件」分组', activeTab().indexOf('文件') === 0, activeTab())

  smoke.finish()
})()
