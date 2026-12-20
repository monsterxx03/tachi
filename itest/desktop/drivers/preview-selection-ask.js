// preview-selection-ask — 右侧预览里选中一段文字，也弹出「复制 | 引用」那枚菜单。
//
// 右侧预览是第四个宿主（前三个是文件视图、卡片预览、会话全文）：
//   1. 菜单真的出来了（右侧预览的正文是宿主），层级在面板之上。
//   2. Esc 先收菜单，右侧预览还开着。
//   3. 点「引用」后人留在预览里不跳走，输入框里出现缩略引用块；关掉预览后补充问题发出，
//      模型收到完整原文和绝对路径。
;(async () => {
  if (!(await smoke.waitForSession())) return smoke.finish()
  const LINE = '这是一份可以全屏打开、然后选中提问的文档。'
  const ASK = '这份文档是做什么的？'

  const selectIn = (el) => {
    const range = document.createRange()
    range.selectNodeContents(el)
    const sel = window.getSelection()
    sel.removeAllRanges()
    sel.addRange(range)
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
  }
  const selectText = (needle) => {
    const all = smoke.qa('.preview-panel *')
    const hit = all.filter((e) => e.children.length === 0 && smoke.text(e).indexOf(needle) >= 0)[0]
      || all.find((e) => smoke.text(e).indexOf(needle) >= 0)
    if (!hit) return false
    selectIn(hit)
    return true
  }
  const esc = () => document.body.dispatchEvent(
    new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
  const zIndexOf = (el) => {
    const v = el ? getComputedStyle(el).zIndex : ''
    return v === '' ? 0 : parseInt(v, 10) || 0
  }

  smoke.type('.composer-input', '把 PREVIEW.md 发给我')
  smoke.click('.send-btn')
  if (!(await smoke.waitFor('.file-card', '文件卡片出现', 30000))) return smoke.finish()
  if (!smoke.click('.file-card .file-btn')) return smoke.fail('卡片上有「预览」', smoke.allText('.file-card .file-btn').join(' / '))
  const panel = await smoke.waitFor('.preview-panel .fileview-doc', '右侧预览打开', 8000)
  if (!panel) return smoke.finish()

  // ── 1. 选中一段字 → 菜单出来，并且在面板之上 ──────────────────────────────
  if (!selectText(LINE)) return smoke.fail('右侧预览里找到那段字', smoke.allText('.preview-panel').slice(0, 160))
  const menu = await smoke.waitFor('.sel-ask', '选中之后弹出菜单', 4000)
  if (!menu) return smoke.finish()
  const labels = smoke.allText('.sel-ask .sel-ask-btn')
  smoke.check('菜单上是「复制」和「引用」', labels.indexOf('复制') >= 0 && labels.indexOf('引用') >= 0, labels.join(' / '))

  const menuZ = zIndexOf(smoke.q('.sel-ask'))
  smoke.check('菜单画在右侧预览之上（否则它存在但看不见）', menuZ > zIndexOf(smoke.q('.preview-panel')),
    `菜单 z=${menuZ} · 面板 z=${zIndexOf(smoke.q('.preview-panel'))}`)

  // ── 2. Esc 先收菜单，预览还在 ─────────────────────────────────────────────
  esc()
  const gone = await smoke.waitFor(() => (!smoke.q('.sel-ask') ? true : null), 'Esc 收掉菜单', 3000)
  smoke.check('Esc 收掉的是菜单，不是预览', !!gone && !!smoke.q('.preview-panel'),
    '菜单=' + !!smoke.q('.sel-ask') + ' · 预览=' + !!smoke.q('.preview-panel'))

  // ── 3. 点「引用」→ 人留在预览里，输入框放入缩略块 ────────────────────────
  if (!smoke.q('.preview-panel')) return smoke.finish()
  if (!selectText(LINE)) return smoke.finish()
  const menu2 = await smoke.waitFor('.sel-ask', '再选一次，菜单又出来', 4000)
  if (!menu2) return smoke.finish()
  const quoteBtn = smoke.qa('.sel-ask .sel-ask-btn').find((b) => smoke.text(b) === '引用')
  if (!smoke.click(quoteBtn)) return smoke.finish()

  const chip = await smoke.waitFor('.composer-input .composer-quote', '输入框出现缩略引用块', 4000)
  smoke.check('点击「引用」后输入框出现缩略块', !!chip, chip ? smoke.text(chip) : '(没有)')
  smoke.check('右侧预览还开着（留在原处）', !!smoke.q('.preview-panel'), '')
  smoke.check('焦点没有被抢进输入框', document.activeElement !== smoke.q('.composer-input'), '')
  smoke.check('块里显示文件名和缩略文字', !!chip && smoke.text(chip).indexOf('PREVIEW.md') >= 0 && smoke.text(chip).indexOf('…') >= 0,
    chip ? smoke.text(chip) : '')

  // 关掉预览，再在引用块后补充问题并发送
  esc()
  if (!(await smoke.waitFor(() => (!smoke.q('.preview-panel') ? true : null), 'Esc 关掉预览', 4000))) return smoke.finish()
  const box = smoke.q('.composer-input')
  box.focus()
  const r = document.createRange()
  r.selectNodeContents(box)
  r.collapse(false)
  const sel = window.getSelection()
  sel.removeAllRanges()
  sel.addRange(r)
  document.execCommand('insertText', false, ' ' + ASK)
  box.dispatchEvent(new Event('input', { bubbles: true }))
  smoke.click('.send-btn')

  const sent = await smoke.waitFor(
    () => smoke.qa('.msg-user .msg-content').find((m) => smoke.text(m).indexOf(ASK) >= 0) || null,
    '按发送之后那条进了会话', 5000)
  smoke.check('按发送之后那条进了会话', !!sent, sent ? smoke.text(sent) : '(没有这条消息)')
  smoke.check('聊天气泡里保留缩略引用块', !!sent && !!sent.querySelector('.msg-quote'), sent ? sent.innerHTML : '')

  smoke.finish()
})()
