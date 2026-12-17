// model-command — `/model` 命令打开模型搜索弹窗快速切换模型。
//
// 验证整条键盘路径：
//   1. 输入 `/mo` 在命令提示里看到 `/model`，回车直接打开模型搜索弹窗并清空输入框；
//   2. 弹窗列出全部 provider、标出当前模型，支持按名字与 model 字符串过滤、↑↓ 选择与空态提示；
//   3. 回车切换模型、关闭弹窗、焦点回到输入框，且不在对话里留下气泡；
//   4. `/model` 回车再次打开时高亮落在当前模型上，Esc 关闭不改模型；
//   5. `/model <关键词>` 回车打开弹窗并预填搜索词，回车切到匹配项。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  const boxOpen = () => {
    const b = smoke.q('.palette-box')
    return !!b && b.getAttribute('aria-label') === '模型搜索'
  }
  const names = () => smoke.allText('.palette-name')
  const selected = () => smoke.text('.palette-row[aria-selected="true"] .palette-name')

  // ── 1. `/mo` 命中命令补全，回车直接打开模型弹窗 ─────────────────────────
  smoke.type('.composer-input', '/mo')
  const cmdListed = await smoke.waitFor(
    () => (smoke.allText('.at-picker-path').includes('/model') ? true : null),
    '输入 /mo 后命令面板列出 /model')
  smoke.check('输入 /mo 时命令面板列出 /model', !!cmdListed,
    smoke.allText('.at-picker-path').join(' / ') || '(空)')

  smoke.key('.composer-input', 'Enter')
  if (!(await smoke.waitFor(() => (boxOpen() ? true : null), '选中 /model 回车打开模型搜索弹窗'))) return smoke.finish()
  smoke.check('打开弹窗后输入框已清空', smoke.text('.composer-input') === '', smoke.text('.composer-input'))

  const all = names()
  smoke.check('弹窗列出配置里的全部 provider（9 个）', all.length === 9, all.join(' / ') || '(空)')
  smoke.check('当前在用的模型有「当前模型」标记且默认高亮',
    selected() === 'smoke' && smoke.text('.palette-here') === '当前模型',
    `selected=${selected()} here=${smoke.text('.palette-here')}`)

  // ── 2. 弹窗内搜索（名字 + model）、方向键移动、空态 ────────────────────
  smoke.type('.palette-input', 'pick')
  const narrowed = await smoke.waitFor(() => {
    const n = names()
    return n.length === 1 && n[0] === 'fixture-pick' ? n : null
  }, '搜索 "pick" 缩窄为 fixture-pick')
  smoke.check('按名字搜索会缩窄列表', !!narrowed, (narrowed || names()).join(' / '))

  smoke.type('.palette-input', 'fixture/')
  const byModel = await smoke.waitFor(() => {
    const n = names()
    return n.length === 8 ? n : null
  }, '按 model 搜索 "fixture/" 命中 8 条')
  smoke.check('按 model 字符串搜索也会命中', !!byModel, (byModel || names()).join(' / '))

  smoke.key('.palette-input', 'ArrowDown')
  const movedDown = await smoke.waitFor(() => (selected() === 'fixture-beta' ? true : null), '↓ 移动高亮')
  smoke.check('↓ 把高亮移到下一项', !!movedDown, selected() || '(无)')
  smoke.key('.palette-input', 'ArrowUp')
  const movedBack = await smoke.waitFor(() => (selected() === 'fixture-alpha' ? true : null), '↑ 移回上一项')
  smoke.check('↑ 把高亮移回上一项', !!movedBack, selected() || '(无)')

  smoke.type('.palette-input', 'zzz-没有这个模型')
  const empty = await smoke.waitFor(() => (smoke.q('.palette-empty') ? true : null), '无匹配提示')
  smoke.check('无匹配时显示提示文案', !!empty, smoke.text('.palette-empty') || '(空)')

  // ── 3. 回车切换模型并关闭弹窗，不污染会话全文 ──────────────────────────
  smoke.type('.palette-input', 'fixture-pick')
  if (!(await smoke.waitFor(() => (names().length === 1 && selected() === 'fixture-pick' ? true : null), '筛到 fixture-pick'))) {
    return smoke.finish()
  }
  smoke.key('.palette-input', 'Enter')
  const switched = await smoke.waitFor(
    () => (smoke.text('.provider-select') === 'fixture-pick' && !boxOpen() ? true : null),
    '回车切到 fixture-pick 并关闭弹窗')
  smoke.check('回车切到目标模型且弹窗关闭', !!switched, smoke.text('.provider-select'))
  smoke.check('切换模型不向对话插入气泡', smoke.qa('.chat .msg').length === 0,
    `${smoke.qa('.chat .msg').length} 条气泡`)
  smoke.check('关闭弹窗后焦点回到输入框', document.activeElement === smoke.q('.composer-input'),
    document.activeElement ? (document.activeElement.className || document.activeElement.tagName) : '(无)')

  // ── 4. 直接输入 `/model` 回车再开，高亮在当前模型上，Esc 取消 ──────────
  smoke.type('.composer-input', '/model')
  smoke.key('.composer-input', 'Enter')
  if (!(await smoke.waitFor(() => (boxOpen() ? true : null), '输入 /model 回车打开弹窗'))) return smoke.finish()
  smoke.check('再次打开时高亮落在当前模型 fixture-pick 上', selected() === 'fixture-pick', selected() || '(无)')
  smoke.key('.palette-input', 'Escape')
  const escClosed = await smoke.waitFor(() => (!boxOpen() ? true : null), 'Esc 关闭弹窗')
  smoke.check('Esc 关闭弹窗且不改变模型', !!escClosed && smoke.text('.provider-select') === 'fixture-pick',
    smoke.text('.provider-select'))

  // ── 5. `/model <关键词>` 预填搜索词 ───────────────────────────────────
  smoke.type('.composer-input', '/model beta')
  smoke.key('.composer-input', 'Enter')
  if (!(await smoke.waitFor(() => (boxOpen() ? true : null), '输入 /model beta 回车打开弹窗'))) return smoke.finish()
  const prefilled = await smoke.waitFor(
    () => (smoke.q('.palette-input').value === 'beta' && names().length === 1 && selected() === 'fixture-beta' ? true : null),
    '弹窗预填 "beta" 并命中 fixture-beta')
  smoke.check('/model beta 预填搜索词并筛出 fixture-beta', !!prefilled,
    `input=${smoke.q('.palette-input').value} rows=${names().join('/')}`)
  smoke.key('.palette-input', 'Enter')
  const switchedBeta = await smoke.waitFor(
    () => (smoke.text('.provider-select') === 'fixture-beta' && !boxOpen() ? true : null),
    '回车切到 fixture-beta')
  smoke.check('回车切到 fixture-beta', !!switchedBeta, smoke.text('.provider-select'))

  smoke.finish()
})()
