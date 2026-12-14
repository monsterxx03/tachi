// plan-writeback — the plan panel follows a plan whose STEP STATUSES advanced, and the
// transcript drops the card once every step is done.
//
// The mock saves the same plan_id three times (all pending → one done, one in progress →
// all done), so this asserts the panel shows the same document moving 0/3 → 1/3, that the
// chip is the way back in when the finished plan's inline card leaves the transcript, and
// that the disk holds one file. The runner checks the same things from outside (the saved
// JSON, and the reminder in the second turn's prompt).
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  smoke.type('.composer-input', '按计划来')
  smoke.click('.send-btn')
  const chip = await smoke.waitFor('.plan-chip', '计划 chip 出现', 30000)
  if (!chip) return smoke.finish()
  const first = smoke.text('.plan-chip')
  smoke.check('首次保存后 chip 显示 0/3', first.indexOf('0/3') >= 0, first)
  // The card and the footer chip are two views of the same plan: both on screen now, and
  // `.plan-step` lives in BOTH, so every panel query below is scoped to `.plan-panel`.
  smoke.check('对话流里出现了这张计划卡片', smoke.qa('.plan-inline').length === 1, `${smoke.qa('.plan-inline').length} 张`)
  // The card's own progress: the hairline under its bar is the count's other half, and it has to
  // say the same thing the chip says (a bar that filled on its own would be a second ledger).
  const bar = smoke.q('.plan-inline-progress')
  smoke.check('卡片上的进度条与 chip 同数（0/3）',
    !!bar && bar.getAttribute('aria-valuenow') === '0' && bar.getAttribute('aria-valuemax') === '3',
    bar ? `${bar.getAttribute('aria-valuenow')}/${bar.getAttribute('aria-valuemax')}` : '（没有进度条）')

  smoke.click('.plan-chip')
  if (!(await smoke.waitFor('.plan-panel', '计划面板打开'))) return smoke.finish()
  const steps0 = smoke.qa('.plan-panel .plan-step').map((s) => s.className.indexOf('is-pending') >= 0)
  smoke.check('面板里三个步骤都是待办', steps0.length === 3 && steps0.every(Boolean), smoke.text('.plan-steps').slice(0, 40))
  smoke.key(document.body, 'Escape')
  await smoke.waitFor(() => !smoke.q('.plan-panel'), 'Esc 关闭面板')

  // Second turn: same plan_id, statuses advanced.
  smoke.type('.composer-input', '继续')
  smoke.click('.send-btn')
  const advanced = await smoke.waitFor(() => smoke.text('.plan-chip').indexOf('1/3') >= 0, 'chip 走到 1/3', 30000)
  smoke.check('状态回写推进了 chip（0/3 → 1/3）', !!advanced, smoke.text('.plan-chip'))
  const bar1 = smoke.q('.plan-inline-progress')
  smoke.check('卡片的进度条跟着走（1/3）',
    !!bar1 && bar1.getAttribute('aria-valuenow') === '1' && bar1.getAttribute('aria-valuemax') === '3',
    bar1 ? `${bar1.getAttribute('aria-valuenow')}/${bar1.getAttribute('aria-valuemax')}` : '（没有进度条）')

  smoke.click('.plan-chip')
  if (!(await smoke.waitFor('.plan-panel', '面板再次打开'))) return smoke.finish()
  const cls = smoke.qa('.plan-panel .plan-step').map((s) => s.className.replace('plan-step is-', ''))
  smoke.check('第一步已完成、第二步进行中、第三步待办',
    cls.join(',') === 'completed,in_progress,pending', cls.join(','))
  smoke.check('面板标题还是同一份计划', smoke.text('.plan-title') === '冒烟计划', smoke.text('.plan-title'))
  smoke.key(document.body, 'Escape')
  await smoke.waitFor(() => !smoke.q('.plan-panel'), 'Esc 关闭面板')

  // Third turn: the remaining steps finish. A finished plan takes its card out of the
  // transcript — every snapshot of it, not just the last — and the chip is what still
  // opens it. Both halves are asserted: the card gone, the chip at 3/3.
  smoke.type('.composer-input', '收尾')
  smoke.click('.send-btn')
  const cleared = await smoke.waitFor(
    () => smoke.text('.plan-chip').indexOf('3/3') >= 0 && smoke.qa('.plan-inline').length === 0,
    'chip 走到 3/3 且对话流里的计划卡片消失', 30000)
  smoke.check('完成的计划不再占用对话流（chip 仍是入口）', !!cleared,
    `chip=${smoke.text('.plan-chip')} cards=${smoke.qa('.plan-inline').length}`)
  smoke.finish()
})()
