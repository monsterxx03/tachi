// selection-ask — 选中文字 → 点「引用」直接以缩略块放入输入框，不跳焦点，支持整块删除与块间插话。
;(async () => {
  const LINE_A = '这段文字是拿来被选中提问的。'
  const LINE_B = '第二段也有它自己的问题。'
  const LINE_C = '第三段用自己写的问题。'
  const LINE_D = '第四段入队之后会被删掉。'
  const MID_TEXT = '对比一下'
  const END_TEXT = '请重点看第三段'
  const CHAT_LINE1 = '就这一段的回答。'
  const CHAT_LINE2 = '旁边这句也能选。'

  const selectIn = (el) => {
    const range = document.createRange()
    range.selectNodeContents(el)
    const sel = window.getSelection()
    sel.removeAllRanges()
    sel.addRange(range)
    el.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
  }
  const paraIn = (sel, line) => smoke.qa(sel).find((p) => smoke.text(p).indexOf(line) >= 0) || null
  const chips = () => smoke.qa('.composer-input .composer-quote')
  const chipMatching = (sub) => chips().find((c) => (c.getAttribute('title') || '').indexOf(sub) >= 0) || null
  const cardButton = (label) => smoke.qa('.file-card .file-btn').find((b) => b.textContent === label) || null
  const quoteIn = async (hostSel, line) => {
    const p = paraIn(hostSel, line)
    if (!p) return false
    selectIn(p)
    const menu = await smoke.waitFor('.sel-ask', '选中「' + line.slice(0, 6) + '…」浮出菜单', 3000)
    if (!menu) return false
    const btn = smoke.qa('.sel-ask .sel-ask-btn').find((b) => smoke.text(b) === '引用')
    if (!btn) return false
    smoke.click(btn)
    await smoke.waitFor(() => (!smoke.q('.sel-ask') ? true : null), '菜单收起', 2000)
    return true
  }

  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  // ── 宿主一：附件卡片点开之后在右边打开的预览 ───────────────────────────────
  smoke.type('.composer-input', '把 NOTE.md 发给我')
  smoke.click('.send-btn')
  if (!(await smoke.waitText('.msg-assistant', '已经把', 30000))) return smoke.finish()
  if (!(await smoke.waitFor('.msg-assistant .turn-files .file-card', '附件卡出现', 15000))) return smoke.finish()
  const preview = await smoke.waitFor(() => cardButton('预览'), '卡片上有「预览」', 8000)
  if (!preview) return smoke.finish()
  preview.click()
  if (!(await smoke.waitFor('.preview-panel .fileview-doc', '右侧预览打开', 8000))) return smoke.finish()

  const probe = paraIn('.preview-panel .fileview-doc p', LINE_A)
  if (!probe) return smoke.fail('右侧预览里有第一段', '(找不到那一段)')
  selectIn(probe)
  const menu = await smoke.waitFor('.sel-ask', '选中之后浮出菜单', 3000)
  smoke.check('选中一段文字就浮出菜单', !!menu, '')
  smoke.check('就一个菜单（最内层宿主负责）', smoke.qa('.sel-ask').length === 1, smoke.qa('.sel-ask').length + ' 个')
  smoke.check('菜单上就两项：复制、引用',
    smoke.allText('.sel-ask-btn').join('/') === '复制/引用', smoke.allText('.sel-ask-btn').join('/'))

  const qBtn = smoke.qa('.sel-ask .sel-ask-btn').find((b) => smoke.text(b) === '引用')
  smoke.click(qBtn)
  await smoke.waitFor(() => chips().length === 1, '点「引用」后输入框出现 1 个缩略块', 3000)
  smoke.check('输入框出现缩略块（不放完整全文）',
    chips().length === 1 && smoke.text(chips()[0]).indexOf(LINE_A) < 0 && smoke.text(chips()[0]).indexOf('NOTE.md') >= 0,
    chips()[0] ? smoke.text(chips()[0]) : '')
  smoke.check('点「引用」后焦点留在原处（不抢进输入框）',
    document.activeElement !== smoke.q('.composer-input'), '')

  // 整块删除（点击 ×）
  const delBtn = chips()[0].querySelector('.composer-quote-del')
  smoke.click(delBtn)
  const cleared = await smoke.waitFor(() => chips().length === 0, '点 × 整块删除', 3000)
  smoke.check('点击 × 可整块删除引用', !!cleared, chips().length + ' 块')

  // ── 宿主二：文件视图连选多段，返回会话后在块之间插话 ──────────────────────
  smoke.key(document.body, 'e', { metaKey: true })
  if (!(await smoke.waitFor('.filetree-panel', '文件树面板打开（⌘E）', 8000))) return smoke.finish()
  const row = await smoke.waitFor(
    () => smoke.qa('.filetree-row').find((r) => smoke.text(r.querySelector('.filetree-name')) === 'NOTE.md') || null,
    '树里有 NOTE.md 这一行', 8000)
  if (!row) return smoke.finish()
  row.click()
  if (!(await smoke.waitFor('.fileview-doc p', '进入文件视图', 8000))) return smoke.finish()

  await quoteIn('.fileview-doc p', LINE_A)
  await quoteIn('.fileview-doc p', LINE_B)
  await quoteIn('.fileview-doc p', LINE_C)
  await quoteIn('.fileview-doc p', LINE_D)
  smoke.check('连选 4 段时仍留在文件视图里', !!smoke.q('.file-view'), '')
  smoke.check('输入框里攒了 4 个缩略块', chips().length === 4, chips().length + ' 块')

  // 返回会话视图，4 个块都还在
  smoke.click('.fileview-back')
  if (!(await smoke.waitFor(() => (!smoke.q('.file-view') ? true : null), '返回会话视图', 4000))) return smoke.finish()
  smoke.check('返回会话后 4 个缩略块都在输入框里', chips().length === 4, chips().length + ' 块')

  // 点击缩略块可展开查看完整原文
  const chipAInspect = chipMatching(LINE_A)
  if (!chipAInspect) return smoke.fail('找到第 1 个块', '')
  smoke.click(chipAInspect)
  const pop = await smoke.waitFor('.composer-quote-popover', '点击缩略块弹出全文浮层', 3000)
  smoke.check('点击缩略块能看到完整原文', !!pop && smoke.text(pop).indexOf(LINE_A) >= 0, pop ? smoke.text(pop) : '')
  smoke.key(document.body, 'Escape')
  await smoke.waitFor(() => (!smoke.q('.composer-quote-popover') ? true : null), 'Esc 关闭引用全文浮层', 2000)

  // 用键盘 Backspace 整块删除第 4 块（LINE_D）
  const box = smoke.q('.composer-input')
  box.focus()
  const chipD = chipMatching(LINE_D)
  if (!chipD) return smoke.fail('找到第 4 个块', '')
  const rDel = document.createRange()
  rDel.setStartAfter(chipD)
  rDel.collapse(true)
  const sel = window.getSelection()
  sel.removeAllRanges()
  sel.addRange(rDel)
  smoke.key(box, 'Backspace')
  const droppedD = await smoke.waitFor(() => (chips().length === 3 && !chipMatching(LINE_D) ? true : null), 'Backspace 整块删掉第 4 块', 3000)
  smoke.check('Backspace 可整块删掉第 4 块', !!droppedD, chips().length + ' 块')

  // 在第 1 块和第 2 块之间插入文字
  const chipA = chipMatching(LINE_A)
  const chipB = chipMatching(LINE_B)
  const rMid = document.createRange()
  rMid.setStartAfter(chipA)
  rMid.collapse(true)
  sel.removeAllRanges()
  sel.addRange(rMid)
  document.execCommand('insertText', false, ' ' + MID_TEXT + ' ')
  box.dispatchEvent(new Event('input', { bubbles: true }))

  // 在第 3 块后面补充文字并发送
  const chipC = chipMatching(LINE_C)
  const rEnd = document.createRange()
  rEnd.setStartAfter(chipC)
  rEnd.collapse(true)
  sel.removeAllRanges()
  sel.addRange(rEnd)
  document.execCommand('insertText', false, ' ' + END_TEXT)
  box.dispatchEvent(new Event('input', { bubbles: true }))

  smoke.check('块之间插字后仍保留 3 个块且顺序正确',
    chips().length === 3 && !!chipB && box.textContent.indexOf(MID_TEXT) >= 0 && box.textContent.indexOf(END_TEXT) >= 0,
    box.textContent)

  smoke.click('.send-btn')
  if (!(await smoke.waitText('.msg-assistant', '一起问的那几条的回答', 15000))) return smoke.finish()
  smoke.check('发出去之后输入框清空', !smoke.q('.composer-input').value && chips().length === 0,
    JSON.stringify(smoke.q('.composer-input').value))

  // ── 宿主三：会话全文连选两句，不打字直接发送（兜底「解释一下？」） ──────────
  await quoteIn('.msg-assistant p', CHAT_LINE1)
  await quoteIn('.msg-assistant p', CHAT_LINE2)
  smoke.check('会话全文里连选两句后输入框有 2 个引用块', chips().length === 2, chips().length + ' 块')
  smoke.click('.send-btn')
  if (!(await smoke.waitText('.msg-assistant', '两句一起问的回答', 15000))) return smoke.finish()
  smoke.check('发送后输入框再度清空', chips().length === 0, '')

  smoke.finish()
})()
