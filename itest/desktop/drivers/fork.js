// fork — 在一条助手回答底部点 Fork 图标按钮：把截至这条回答（含本轮）的对话拷成一个新会话，
// 工作区、检查点与原会话一律不动；用户气泡右键菜单不再包含「从这里分支」。
//
// fixture 跑两轮（第一轮用 bash 写文件，第二轮纯文本），然后在第一条助手回答底部点 Fork：
//   * 用户气泡右键菜单里只留回退，不再出现「从这里分支」；
//   * 分支里**只有**第一轮的对话（第二轮的回答不在），且落在新会话上（`data-session-id` 换了、
//     标题行带着「· 分支」），输入框保持干净；
//   * 原会话**一点没动**：切回去，第二轮还在，且最新一条回答底部也有可用的 Fork 按钮；
//   * 工作区也没动 —— 由 Go 侧查（第一轮用 bash 写的文件仍在，messages.jsonl 为逐字节前缀）。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  const sessionId = () => smoke.q('.app').getAttribute('data-session-id')
  const bubbles = () => smoke.qa('.msg-user')
  const replies = () => smoke.qa('.chat-content > .msg-assistant')
  const assistantText = () => smoke.allText('.assistant-text').join(' | ')
  const sidebarTitles = () => smoke.allText('.session-title')
  const titlebar = () => smoke.text('.titlebar-title')
  const inputValue = () => (smoke.q('.composer-input') || {}).value || ''

  const runTurn = async (text, expect) => {
    smoke.type('.composer-input', text)
    smoke.click('.send-btn')
    if (!(await smoke.waitText('.msg-assistant', expect, 30000))) return false
    await smoke.waitFor(() => !smoke.q('.stop-btn'), '这一轮结算', 10000)
    await smoke.sleep(300)
    return true
  }

  if (!(await runTurn('用 bash 写文件', '写好了。'))) return smoke.finish()
  if (!(await runTurn('第二轮', '第二轮回复。'))) return smoke.finish()
  const src = sessionId()
  smoke.check('起手：两次对话都在屏幕上', bubbles().length === 2 && replies().length === 2,
    `user=${bubbles().length} assistant=${replies().length}`)

  // ── 右键用户消息：不再包含「从这里分支」 ───────────────────────────────────
  const second = bubbles()[1]
  second.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 80, clientY: 260 }))
  if (!(await smoke.waitFor('.ctx-menu', '气泡菜单出现', 5000))) return smoke.finish()
  const menuItems = smoke.allText('.ctx-menu .ctx-item')
  smoke.check('用户气泡右键菜单里不再有「从这里分支」',
    menuItems.some((t) => t.indexOf('回退到这里') >= 0) &&
    !menuItems.some((t) => t.indexOf('分支') >= 0),
    menuItems.join(' | '))
  smoke.key(document.body, 'Escape')
  if (!(await smoke.waitFor(() => !smoke.q('.ctx-menu'), '右键菜单关闭', 3000))) return smoke.finish()

  // ── 点第一条助手回答底部的 Fork 按钮：切口在第一轮之后 ─────────────────────
  const firstForkBtn = replies()[0] && replies()[0].querySelector('.msg-footer .footer-fork-btn')
  const lastForkBtn = replies()[1] && replies()[1].querySelector('.msg-footer .footer-fork-btn')
  smoke.check('第一条与最后一条助手回答底部都有可用的 Fork 图标按钮',
    !!firstForkBtn && !firstForkBtn.disabled && !!lastForkBtn && !lastForkBtn.disabled,
    `first=${!!firstForkBtn} last=${!!lastForkBtn}`)
  if (!firstForkBtn || firstForkBtn.disabled) return smoke.finish()
  firstForkBtn.click()

  // ── 落在新会话里，历史截止到第一轮结束 ────────────────────────────────────
  const switched = await smoke.waitFor(() => (sessionId() !== src ? true : null), '切到新分支的会话', 15000)
  smoke.check('分支创建之后落在新会话上（不是原地）', !!switched, sessionId() + ' vs ' + src)
  const listed = await smoke.waitFor(() => (sidebarTitles().some((t) => t.indexOf('· 分支') >= 0) ? true : null),
    '侧栏出现分支那一行', 8000)
  smoke.check('侧栏多出一行，标题带着「· 分支」（同一个工作区里两条同名的行分不开）',
    !!listed, sidebarTitles().join(' | '))
  smoke.check('工具栏标题也换成了分支的', titlebar().indexOf('· 分支') >= 0, titlebar())
  const shown = await smoke.waitFor(() => (assistantText().indexOf('写好了。') >= 0 ? true : null),
    '分支里能看到第一轮的回答', 8000)
  smoke.check('分支里带着分叉点那一轮的回答', !!shown, assistantText())
  smoke.check('分支里没有后续那一轮的回答（切口在第一轮之后）',
    assistantText().indexOf('第二轮回复。') < 0, assistantText())
  smoke.check('分支里只有一个用户气泡（第二次提问不在里面）', bubbles().length === 1, String(bubbles().length))
  smoke.check('输入框保持为空（从回答之后继续聊，不塞回旧提问）', inputValue() === '', inputValue())
  smoke.check('分支是空的新对话：没有在跑的一轮', !smoke.q('.stop-btn'), 'stop=' + !!smoke.q('.stop-btn'))

  // ── 原会话一点没动 ────────────────────────────────────────────────────────
  const back = sidebarTitles().indexOf('冒烟会话')
  smoke.check('分支这一行与原会话那一行并存（原会话没有被搬走）', back >= 0, sidebarTitles().join(' | '))
  const srcRow = smoke.qa('.session').find((s) => smoke.text(s.querySelector('.session-title')) === '冒烟会话')
  if (!srcRow) return smoke.fail('找到原会话那一行', sidebarTitles().join(' | '))
  smoke.click(srcRow)
  const returned = await smoke.waitFor(() => (sessionId() === src ? true : null), '切回原会话', 15000)
  smoke.check('切回原会话', !!returned, sessionId())
  smoke.check('原会话的对话完整（第二轮还在）', assistantText().indexOf('第二轮回复。') >= 0, assistantText())
  smoke.check('原会话仍是两个用户气泡', bubbles().length === 2, String(bubbles().length))

  smoke.finish()
})()
