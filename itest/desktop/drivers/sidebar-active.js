// sidebar-active — 侧栏顶部的「进行中」分组：跨项目把在跑 / 在等你 / 跑完没看的会话聚在一处。
//
// 这条 driver 钉的是「找得到」这件事，而不是某一行长什么样：
//   * 成员与顺序：等你 → 在跑 → 没看；当前会话只要也在跑或在等，同样显示在里面；
//   * 每一行带着它属于哪个项目 —— 行标题自己说不出来，而这一组的行来自所有项目；
//   * 折叠时组头自己说里面有什么（与其它折叠组相同的三枚标记），展开时那些话由行自己说；
//   * 点一行切过去，它还在跑/在等就继续留在这一组里，等它结束才离开；看过最后一个，整个分组消失。
//
// 「在等你」那一行来自一次真的授权：切走之后那个会话仍然停在那里（sidebar-wait 钉的是标记
// 本身，这里钉的是它出现在这一组里、并且排在在跑的那一行前面）。项目里那一轮由 mock 的 pause
// 撑着，长到够 driver 把上面这些都做完 —— 它跑完的那一刻读者在别处，于是它成了「还没看」。
;(async () => {
  const PROJECT = 'smoke-active'
  if (!(await smoke.waitForSession())) return smoke.finish()

  const sessionId = () => { const el = smoke.q('.app'); return (el && el.getAttribute('data-session-id')) || '' }
  const busyHead = () => smoke.q('.proj-head.is-busy')
  const busyRows = () => smoke.qa('.proj-rows.is-busy .session')
  const sidOf = (row) => (row && row.getAttribute('data-sid')) || ''
  const heads = () => smoke.allText('.proj-head').join(' | ')
  const rowDump = () => busyRows().map((r) => sidOf(r) + ':' + smoke.text(r)).join(' | ')

  // ── 0. 启动时没有会话在进行中，所以没有这一组 ───────────────────────────────
  smoke.check('启动时没有「进行中」分组（没有会话在跑、在等或没看）', !busyHead(), heads())

  // ── 1. 项目里的会话跑一轮长的，当前会话在跑时也立即出现在「进行中」 ───────────
  const s1 = sessionId()
  smoke.type('.composer-input', '跑一轮长一点的')
  smoke.click('.send-btn')
  if (!(await smoke.waitFor('.session.active .spin-dot', '在跑的会话那一行出现转圈', 30000))) return smoke.finish()
  const curBusyRow = await smoke.waitFor(
    () => busyRows().find((r) => sidOf(r) === s1 && r.classList.contains('active')),
    '当前会话在跑时也显示在「进行中」分组里', 5000)
  if (!curBusyRow) return smoke.finish()
  smoke.check('当前在跑的会话在「进行中」里带选中态和转圈',
    !!curBusyRow.querySelector('.spin-dot') && smoke.text(busyHead().querySelector('.proj-count')) === '(1)',
    rowDump())

  if (!smoke.click('.proj-head.is-loose .proj-add')) return smoke.fail('新建会话', '无项目桶的 ＋ 找不到')
  if (!(await smoke.waitFor(() => sessionId() !== s1, '切到新会话', 10000))) return smoke.finish()
  const s2 = sessionId()

  // ── 2. 这个新会话停在一次授权上；再切走，它就成了「在别处等你」的那个 ───────
  smoke.type('.composer-input', '回显一段标记')
  smoke.click('.send-btn')
  if (!(await smoke.waitFor('.perm-form', '权限确认卡出现', 30000))) return smoke.finish()
  if (!smoke.click('.proj-head.is-loose .proj-add')) return smoke.fail('再新建一个会话', '无项目桶的 ＋ 找不到')
  if (!(await smoke.waitFor(() => sessionId() !== s2, '切到第三个会话', 10000))) return smoke.finish()
  const s3 = sessionId()

  // ── 3. 两行：先「在等你」，后「在跑」；每行带着项目名 ───────────────────────
  const head = await smoke.waitFor(() => busyHead(), '侧栏顶部出现「进行中」分组', 5000)
  if (!head) return smoke.finish()
  const rows = await smoke.waitFor(() => (busyRows().length === 2 ? busyRows() : null), '分组里出现两行', 5000)
  if (!rows) return smoke.finish()
  const [first, second] = rows
  smoke.check('它在列表最上面（排在所有项目组之前）',
    smoke.qa('.session-list > .proj-head')[0] === busyHead(), heads())
  smoke.check('组头写着「进行中」和数量 (2)',
    smoke.text(busyHead().querySelector('.proj-name')) === '进行中'
      && smoke.text(busyHead().querySelector('.proj-count')) === '(2)',
    smoke.text(busyHead()))
  smoke.check('第一行是停在授权上的那个（琥珀点），第二行是只在跑的那个（只有转圈）',
    sidOf(first) === s2 && !!first.querySelector('.wait-dot')
      && sidOf(second) === s1 && !second.querySelector('.wait-dot') && !!second.querySelector('.spin-dot'),
    rowDump())
  smoke.check('每行带着它属于哪个项目（无项目 / 项目名）',
    smoke.text(first.querySelector('.session-where')) === '无项目'
      && smoke.text(second.querySelector('.session-where')) === PROJECT,
    busyRows().map((r) => smoke.text(r.querySelector('.session-where'))).join(' | '))
  smoke.check('空闲的当前会话不在这一组里',
    busyRows().every((r) => sidOf(r) !== s3) && !smoke.q('.proj-rows.is-busy .session.active'),
    rowDump() + ' · 当前 ' + s3)
  smoke.check('项目组自己照旧在组头上说「在运行」（这一组没有取代它）',
    !!smoke.q('.proj-head:not(.is-busy) .proj-run'), heads())

  // ── 3b. 折叠侧栏：列表和「进行中」分组都藏起来，入口栏自己报数 ─────────────
  const railBtn = (cls) => smoke.q('.sidebar-rail .rail-busy-btn.' + cls)
  const railTitle = (cls) => { const b = railBtn(cls); return (b && b.getAttribute('title')) || '' }
  if (!smoke.click('.titlebar .sidebar-toggle')) return smoke.fail('折叠侧栏', '标题栏里的折叠按钮找不到')
  if (!(await smoke.waitFor('.sidebar.collapsed', '侧栏折起来', 4000))) return smoke.finish()
  if (!(await smoke.waitFor(() => (railBtn('is-run') && railBtn('is-wait') ? true : null),
    '入口栏出现「在跑」与「在等你」的计数', 4000))) return smoke.finish()
  smoke.check('入口栏报在跑的数量为 1', smoke.text(railBtn('is-run')) === '1', smoke.text(railBtn('is-run')))
  smoke.check('入口栏报在等的数量为 1，且没有「还没看」那枚',
    smoke.text(railBtn('is-wait')) === '1' && !railBtn('is-unseen'),
    smoke.text(railBtn('is-wait')) + ' / unseen=' + !!railBtn('is-unseen'))
  smoke.check('入口栏的两枚计数各自点出是哪个会话、在等什么',
    railTitle('is-run').indexOf('冒烟会话') >= 0 && railTitle('is-wait').indexOf('等待你的授权') >= 0,
    railTitle('is-run') + ' | ' + railTitle('is-wait'))
  const railBox = railBtn('is-run').getBoundingClientRect()
  smoke.check('入口栏的计数真的画出来了（在 44px 的入口栏内）',
    railBox.width > 0 && railBox.height > 0 && railBox.left >= 0 && railBox.right <= 44,
    `${railBox.width.toFixed(1)}×${railBox.height.toFixed(1)} left=${railBox.left.toFixed(1)} right=${railBox.right.toFixed(1)}`)
  if (!smoke.click('.sidebar-rail .rail-expand')) return smoke.fail('展开侧栏', '入口栏的展开按钮找不到')
  if (!(await smoke.waitFor(() => !smoke.q('.sidebar.collapsed'), '侧栏展开回去', 4000))) return smoke.finish()

  // ── 4. 这一行不承载重命名（标题编辑器只属于它自己项目组里的那一行）───────────
  second.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 60, clientY: 200 }))
  const items = await smoke.waitFor(() => (smoke.q('.ctx-menu') ? smoke.allText('.ctx-item') : null), '概览行的右键菜单出现', 5000)
  if (!items) return smoke.finish()
  smoke.check('菜单里没有「重命名」，其余项照旧',
    !items.some((t) => t.indexOf('重命名') >= 0) && items.some((t) => t.indexOf('置顶') >= 0), items.join(' / '))
  document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
  if (!(await smoke.waitFor(() => !smoke.q('.ctx-menu'), '点别处菜单关掉', 5000))) return smoke.finish()
  first.querySelector('.session-title').dispatchEvent(new MouseEvent('dblclick', { bubbles: true, cancelable: true }))
  smoke.check('双击概览行的标题不会冒出重命名框', !smoke.q('.session-rename'), smoke.text('.session-list').slice(0, 80))

  // ── 5. 折起来：行离开 DOM，组头自己说里面有什么 ───────────────────────────
  if (!smoke.click(busyHead())) return smoke.fail('点「进行中」的组头', '组头找不到')
  if (!(await smoke.waitFor(() => busyRows().length === 0, '折叠后行离开 DOM', 5000))) return smoke.finish()
  const folded = busyHead()
  smoke.check('折叠的组头带着与其它折叠组相同的标记（在等你 1 枚、在跑一只转圈）',
    smoke.text(folded.querySelector('.proj-wait')) === '1' && !!folded.querySelector('.proj-run .spin-dot')
      && !folded.querySelector('.proj-unseen'),
    smoke.text(folded))
  if (!smoke.click(busyHead())) return smoke.fail('再点「进行中」的组头', '组头找不到')
  if (!(await smoke.waitFor(() => busyRows().length === 2, '展开后两行回来', 5000))) return smoke.finish()
  smoke.check('展开时那些话由行自己说（组头不再重复）',
    !busyHead().querySelector('.proj-wait') && !busyHead().querySelector('.proj-run'), smoke.text(busyHead()))

  // ── 6. 点其中一行：切过去，它还在等确认，所以继续留在这一组里并高亮选中 ───────
  const waitRow = busyRows().find((r) => sidOf(r) === s2)
  if (!waitRow || !smoke.click(waitRow)) return smoke.fail('点「进行中」里在等你的那一行', rowDump())
  if (!(await smoke.waitFor(() => sessionId() === s2, '切到那个会话', 10000))) return smoke.finish()
  const activeWait = await smoke.waitFor(() => {
    const r = busyRows().find((x) => sidOf(x) === s2)
    return r && r.classList.contains('active') ? r : null
  }, '切过去后它仍在「进行中」里且变为选中态', 5000)
  if (!activeWait) return smoke.finish()
  smoke.check('切过去后在等确认的当前会话仍留在「进行中」且数量保持 (2)',
    busyRows().length === 2 && smoke.text(busyHead().querySelector('.proj-count')) === '(2)',
    rowDump())

  // ── 7. 答复它：这一轮跑完，它离开这一组；项目里那一轮也跑完了，而你在别处 → 留着 ──
  const allow = smoke.qa('.perm-form .btn').find((b) => b.textContent.trim().indexOf('允许一次') === 0)
  if (!allow) return smoke.fail('点「允许一次」', '按钮找不到')
  smoke.click(allow)
  if (!(await smoke.waitGone('.perm-form', '答复后确认卡消失', 30000))) return smoke.finish()
  // 它就在屏幕上，所以它跑完也不算「还没看」—— 跑完后离开「进行中」。
  if (!(await smoke.waitGone('.stop-btn', '这个会话的一轮跑完', 30000))) return smoke.finish()
  const left = await smoke.waitFor(() => {
    const r = busyRows()
    return r.length === 1 && sidOf(r[0]) === s1 ? r[0] : null
  }, '跑完后当前会话离开「进行中」，只剩项目里那一轮', 5000)
  if (!left) return smoke.finish()

  const unseenRow = await smoke.waitFor(() => {
    const r = busyRows().find((x) => sidOf(x) === s1)
    return r && !r.querySelector('.spin-dot') ? r : null
  }, '项目里那一轮跑完：转圈没了，那一行还留在这一组里（还没看）', 60000)
  if (!unseenRow) return smoke.finish()
  smoke.check('跑完没看的那一行留着高亮、不再有转圈',
    unseenRow.classList.contains('is-unseen') && !unseenRow.querySelector('.spin-dot'), unseenRow.className)
  smoke.check('此时这一组里只剩它一行',
    busyRows().length === 1 && smoke.text(busyHead().querySelector('.proj-count')) === '(1)', rowDump())

  // ── 7b. 折叠侧栏：那一行是「还没看」，入口栏也只报这一枚 ─────────────────
  if (!smoke.click('.titlebar .sidebar-toggle')) return smoke.fail('折叠侧栏', '标题栏里的折叠按钮找不到')
  if (!(await smoke.waitFor('.sidebar.collapsed', '侧栏折起来', 4000))) return smoke.finish()
  if (!(await smoke.waitFor(() => smoke.q('.sidebar-rail .rail-busy-btn.is-unseen'),
    '入口栏出现「还没看」的计数', 4000))) return smoke.finish()
  const unseenChip = smoke.q('.sidebar-rail .rail-busy-btn.is-unseen')
  smoke.check('入口栏报「还没看」为 1，且在跑 / 在等两枚都没了',
    smoke.text(unseenChip) === '1' && !smoke.q('.sidebar-rail .rail-busy-btn.is-run')
      && !smoke.q('.sidebar-rail .rail-busy-btn.is-wait'), smoke.text(unseenChip))
  smoke.check('入口栏的「还没看」点出是哪个会话',
    (unseenChip.getAttribute('title') || '').indexOf('冒烟会话') >= 0,
    unseenChip.getAttribute('title') || '')
  if (!smoke.click('.sidebar-rail .rail-expand')) return smoke.fail('展开侧栏', '入口栏的展开按钮找不到')
  if (!(await smoke.waitFor(() => !smoke.q('.sidebar.collapsed'), '侧栏展开回去', 4000))) return smoke.finish()

  // ── 8. 看它：清零，而这一组里再没有别人 → 整个分组消失 ─────────────────────
  const lastRow = busyRows().find((r) => sidOf(r) === s1)
  if (!lastRow || !smoke.click(lastRow)) return smoke.fail('点「进行中」里跑完没看的那一行', rowDump())
  if (!(await smoke.waitFor(() => sessionId() === s1, '切到那个会话', 10000))) return smoke.finish()
  const gone = await smoke.waitFor(() => !busyHead(), '没有会话在进行中时整个分组消失', 5000)
  smoke.check('看过之后「进行中」里空了，这一组整个消失', !!gone, heads())

  smoke.finish()
})()
