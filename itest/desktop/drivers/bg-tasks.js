// bg-tasks — 状态栏的后台任务按钮与面板：空态、后台命令启动后经 agent:tasks_changed 实时亮起计数、
// 面板列出并单独停止，以及停完回到空态。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  // 1. 初始空态：按钮存在且没有计数，点开看到空态提示，按 Esc 关闭。
  const btn = smoke.q('.tasks-btn')
  smoke.check('状态栏存在后台任务按钮', !!btn, '')
  if (!btn) return smoke.finish()
  smoke.check('没有后台任务时不显示计数徽标', !smoke.q('.tasks-btn-count'), smoke.text('.tasks-btn'))

  smoke.click('.tasks-btn')
  if (!(await smoke.waitFor('.tasks-panel', '后台任务面板打开'))) return smoke.finish()
  smoke.check('空态文案正确', smoke.text('.tasks-panel').indexOf('当前没有在跑的后台任务') >= 0,
    smoke.text('.tasks-panel'))
  smoke.key(document.body, 'Escape')
  if (!(await smoke.waitFor(() => !smoke.q('.tasks-panel'), 'Esc 关掉后台任务面板', 3000))) return smoke.finish()

  // 2. 触发一轮启动一个后台命令（sleep 30，bg_name=bg-demo）。
  smoke.type('.composer-input', '后台跑一个任务')
  smoke.click('.send-btn')
  if (!(await smoke.waitFor('.msg-assistant', '回复出现', 30000))) return smoke.finish()
  await smoke.waitFor(() => !smoke.q('.stop-btn'), '这一轮结算', 10000)

  // 面板没打开时，按钮上的计数必须通过 agent:tasks_changed 自己亮起来。
  const badge = await smoke.waitFor(
    () => (smoke.text('.tasks-btn-count').indexOf('1') >= 0 ? true : null),
    '状态栏计数显示 1', 10000)
  smoke.check('后台任务启动后按钮计数自动变成 1（无需轮询或重开）', !!badge, smoke.text('.tasks-btn'))

  // 3. 打开面板：看到「命令」、bg-demo 和 sleep 30，并点击单独「停止」。
  smoke.click('.tasks-btn')
  if (!(await smoke.waitFor('.tasks-panel .tasks-row', '面板列出正在跑的任务', 5000))) return smoke.finish()
  const rowText = smoke.text('.tasks-panel .tasks-row')
  smoke.check('行里标明了类型、名字和命令',
    rowText.indexOf('命令') >= 0 && rowText.indexOf('bg-demo') >= 0 && rowText.indexOf('sleep 30') >= 0,
    rowText)

  smoke.click('.tasks-panel .tasks-stop')
  const cleared = await smoke.waitFor(
    () => (smoke.q('.tasks-panel .tasks-empty') && !smoke.q('.tasks-btn-count') ? true : null),
    '点停止后面板回到空态且徽标消失', 8000)
  smoke.check('单独停止后任务立刻从面板与徽标里消失', !!cleared, smoke.text('.tasks-panel'))

  smoke.finish()
})()
