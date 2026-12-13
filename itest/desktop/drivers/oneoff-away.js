// oneoff-away — 一次旁路运行（/review）在读者看别处的时候跑完，对话里那个占位气泡也必须收掉。
//
// 这条场景存在，是因为旁路运行的结束只有一条**实时**事件（`agent:oneoff` 的 end），而前端只把
// 「屏幕上那个会话」的运行接在自己身上（agentEvents.ts 的 useOneOffStream，按 currentId 过滤）。
// /commit / /review 动辄一两分钟，读者切走是常态 —— 那条事件就被丢掉，占位气泡停在「正在思考…」。
// 而切回来时用的是缓存的对话（App.tsx 的 `if (!msgCache[id])`），没有一次重载会替换它，于是它就
// 那样留着，切走再切回来也还在。
//
// 收尾的事实由后端无条件给出：`agent:idle` 带会话，不管屏幕上是哪一个。这条场景钉的是它 ——
// 读者走开、运行在别处结束、回来时那一轮只剩一行锚点，而不是一个还在转的「正在思考…」。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  const rowByTitle = (title) =>
    smoke.qa('.session').find((r) => smoke.text(r.querySelector('.session-title')) === title)

  const sid = () => { const el = smoke.q('.app'); return (el && el.getAttribute('data-session-id')) || '' }

  // 评审的第一轮调用是一条慢命令（沙箱里 sleep 4），所以从发起到结束有几秒钟，够驱动切走。
  smoke.type('.composer-input', '/review')
  smoke.click('.send-btn')
  if (!(await smoke.waitFor('.oneoff-panel', '这次评审起来了（面板自动打开）', 8000))) return smoke.finish()
  const fixtureId = sid()
  // 走开的那一刻运行必须还没收尾，否则这条场景什么都没测到（那 4 秒就是为它留的）。
  smoke.check('走的时候评审还没结束（对话里还没有它的锚点）',
    smoke.text('.chat').indexOf('评审') < 0, smoke.text('.chat .notice-block') || '(没有 notice)')

  // ── 走开 ────────────────────────────────────────────────────────────────
  if (!(await smoke.waitFor('.new-chat', '侧栏的「新会话」按钮'))) return smoke.finish()
  smoke.click('.new-chat')
  if (!(await smoke.waitFor(() => smoke.qa('.session').length >= 2, '切到一个新会话', 10000))) return smoke.finish()
  if (!(await smoke.waitFor(() => sid() && sid() !== fixtureId, '屏幕上的会话换成了新的', 10000))) return smoke.finish()

  // 「在别处跑完」的判据：那一行亮起来（`agent:idle` 带 current=false 留下的事实）**而且转圈没了**
  // —— 只看到高亮是不够的：一个正在跑的会话本来就被画成 `.is-unseen`（App 的
  // `runningSet.has(s.id) || unseen[s.id]`），只看高亮会在它还在跑的时候就往下走，于是这条场景
  // 会悄悄变成「读者一直在看」，什么都测不到。
  const away = await smoke.waitFor(
    () => {
      const row = rowByTitle('冒烟会话')
      return !!row && row.classList.contains('is-unseen') && !row.querySelector('.spin-dot')
    },
    '评审在读者看别处的时候跑完了', 60000)
  if (!away) return smoke.finish()
  // …而且那一刻屏幕上仍然不是它：否则这条场景测的是「读者一直在看」，是另一件事。
  smoke.check('评审结束的那一刻，读者还在别处', !!sid() && sid() !== fixtureId, sid())

  // ── 回去 ────────────────────────────────────────────────────────────────
  const back = rowByTitle('冒烟会话')
  if (!back) return smoke.fail('回到原会话', smoke.allText('.session-title').join(' | '))
  smoke.click(back)
  if (!(await smoke.waitFor(() => !!smoke.q('.chat .msg-user'), '回到原会话（那个 /review 的用户气泡还在）', 10000))) {
    return smoke.fail('回到原会话', smoke.text('.chat').slice(0, 120))
  }

  const anchored = await smoke.waitFor(
    () => smoke.text('.chat .notice-block').indexOf('评审') >= 0, '那一轮只剩一行锚点', 10000)
  smoke.check('占位气泡收成了一行锚点（不是一直「正在思考…」）', !!anchored,
    smoke.text('.chat .notice-block') || '(没有 notice)')
  smoke.check('对话里没有还在跑的回合（过程条不是 live）', !smoke.q('.chat .process-head.live'),
    smoke.qa('.chat .process-head').map((e) => e.className).join(' | '))
  smoke.check('页面上没有「正在思考」', smoke.text('.chat').indexOf('正在思考') < 0, '')

  smoke.finish()
})()
