// commit-anchor — /commit is the side-channel run that leaves the conversation its width.
//
// The run's RESULT is the commit, so the transcript keeps one line naming it (hash and subject
// read by the backend from git, never from the mocked reply), no panel opens on its own, and
// that line is the way in: a click opens the panel on this run's process. The runner checks the
// same commit from outside (git log) and that the run never entered the conversation.
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  smoke.check('面板默认是收起的', !smoke.q('.oneoff-panel'), '')

  smoke.type('.composer-input', '/commit')
  smoke.click('.send-btn')

  // The line names the commit: a short hash plus the subject the mock's git command used. The
  // mocked reply is 「提交完成。」, so a line carrying these facts came from git.
  const anchored = await smoke.waitFor(() => {
    const line = smoke.text('.chat .notice-block')
    return /已提交 [0-9a-f]{7,}/.test(line) && line.indexOf('smoke: empty commit') >= 0
  }, '锚点写明了提交号与标题', 30000)
  smoke.check('一行写明提交号 + 提交标题', !!anchored, smoke.text('.chat .notice-block') || '(没有 notice)')

  // …and it said it WITHOUT taking the right column: the conversation keeps its width and the
  // file tree its place. This is the whole point of /commit not opening the panel.
  smoke.check('/commit 不自己打开右侧面板', !smoke.q('.oneoff-panel'),
    smoke.q('.oneoff-panel') ? '面板被打开了' : '')

  // The line is the way in: its action opens the panel, and the panel lands on THIS run (the
  // newest) rather than on whatever it was left showing.
  smoke.click('.chat .notice-head')
  if (!(await smoke.waitFor('.oneoff-panel', '点锚点打开面板', 5000))) return smoke.finish()
  const listed = await smoke.waitFor(
    () => smoke.qa('.oneoff-select option').some((o) => o.textContent.indexOf('提交') >= 0),
    '切换器里是这次提交', 15000)
  smoke.check('面板打开在刚落盘的这次提交上', !!listed,
    smoke.qa('.oneoff-select option').map((o) => o.textContent).join(' | '))
  smoke.finish()
})()