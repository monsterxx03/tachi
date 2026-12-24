// panel-width-keys — 右侧面板的宽度也能从键盘调（⌘[ 加宽 / ⌘] 缩窄）。
//
// 三件事：没开右侧面板时这两个键是空操作（不弹东西、不报错）；⌘E 打开文件树后 ⌘[ 加宽一步、
// ⌘] 缩窄一步 —— 步长 24px，与聚焦手柄上的 ← → 同一个 step；宽度走同一条 commit 落盘
// （desktop_ui.json 的 fileTreeWidth，Go 侧 after 读回文件）。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  // 没有任何右侧面板时，这两个键什么都不应该发生。
  smoke.key(document.body, '[', { metaKey: true })
  smoke.check('没开面板时 ⌘[ 不打开任何面板',
    !smoke.q('.filetree-panel') && !smoke.q('.terminal-panel') && !smoke.q('.preview-panel'), '')

  smoke.key(document.body, 'e', { metaKey: true })
  if (!(await smoke.waitFor('.filetree-panel', '文件树面板打开'))) return smoke.finish()

  const width = () => Math.round(smoke.q('.filetree-panel').getBoundingClientRect().width)
  const initial = width()
  smoke.check('文件树起始宽度是默认的 340px', initial === 340, initial + 'px')

  smoke.key(document.body, '[', { metaKey: true })
  const wider = await smoke.waitFor(() => (width() > initial ? width() : null), '⌘[ 加宽', 3000)
  smoke.check('⌘[ 加宽了一步（24px）', !!wider && wider === initial + 24, `${initial} → ${width()}`)

  smoke.key(document.body, ']', { metaKey: true })
  const back = await smoke.waitFor(() => (Math.abs(width() - initial) <= 1 ? width() : null), '⌘] 缩窄', 3000)
  smoke.check('⌘] 缩窄一步，回到起始宽度', !!back, `${wider} → ${width()}`)

  smoke.finish()
})()
