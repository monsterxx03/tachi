// preview-panel — 附件卡片的「预览」第一次点击就在右侧那一列打开，不用先在卡片里展开。
//
// 右侧那一列只有一格（文件树 / 终端 / 旁路面板 / 预览），预览打开时原来那块让开、关掉预览它
// 回来。也钉住两件不再发生的事：卡片里没有就地展开的预览，点下去也不再弹全屏浮层。
;(async () => {
  if (!(await smoke.waitForSession())) return smoke.finish()
  const LINE = '这是一份可以全屏打开、然后选中提问的文档。'

  smoke.type('.composer-input', '把 PREVIEW.md 发给我')
  smoke.click('.send-btn')
  if (!(await smoke.waitFor('.file-card', '文件卡片出现', 30000))) return smoke.finish()
  const previewBtn = await smoke.waitFor(
    () => smoke.qa('.file-card .file-btn').find((b) => b.textContent === '预览') || null,
    '卡片上有「预览」', 8000)
  if (!previewBtn) return smoke.finish()

  // 文件树先开着：预览打开时它让出这一格，关掉预览它回来。
  smoke.key(document.body, 'e', { metaKey: true })
  if (!(await smoke.waitFor('.filetree-panel', '文件树面板打开（⌘E）', 8000))) return smoke.finish()

  smoke.click(previewBtn)
  if (!(await smoke.waitFor('.preview-panel .fileview-doc', '第一次点击就在右边打开预览', 8000))) return smoke.finish()
  const shown = smoke.text('.preview-panel')
  smoke.check('右边装的是那份文件的内容', shown.indexOf(LINE) >= 0, shown.slice(0, 140))
  smoke.check('卡片里不再有就地展开的预览', !smoke.q('.file-preview-body'), '')
  smoke.check('没有弹全屏浮层', !smoke.q('.viewer-overlay'), '')
  smoke.check('预览占的是右侧那一格（文件树让开）', !smoke.q('.filetree-panel'), '')

  // 关掉预览 → 文件树回到原样。
  const closeBtn = smoke.q('.preview-head .viewer-btn')
  if (!smoke.click(closeBtn)) return smoke.finish()
  if (!(await smoke.waitFor(() => !smoke.q('.preview-panel'), '点 × 关掉预览', 3000))) return smoke.finish()
  const back = await smoke.waitFor('.filetree-panel', '关掉预览后文件树回到这一格', 4000)
  smoke.check('关掉预览后右侧回到原来的文件树', !!back, '')

  // 点卡片本身也在右边打开预览；Esc 关掉它，文件树又回来。
  smoke.click('.file-card .file-head')
  if (!(await smoke.waitFor('.preview-panel .fileview-doc', '点卡片本身也在右边打开预览', 8000))) return smoke.finish()
  smoke.key(document.body, 'Escape')
  if (!(await smoke.waitFor(() => !smoke.q('.preview-panel'), 'Esc 关掉预览', 3000))) return smoke.finish()
  const back2 = await smoke.waitFor('.filetree-panel', 'Esc 关掉预览后文件树回来', 4000)
  smoke.check('Esc 关掉预览后文件树回来', !!back2, '')

  smoke.finish()
})()
