// skill-command — `/` 命令面板补全并执行项目级 skill（直接 `/<skill>` 与 `/skill list`）。
//
// 验证整条端到端路径：
//   1. 输入 `/smoke-s` 在命令面板里列出项目级 skill（带 `skill` 标记），回车补全 `/smoke-skill `；
//   2. 发送 `/smoke-skill 检查登录逻辑`：用户气泡只显示输入文本（不把 SKILL.md 原文灌进气泡），
//      模型收到完整技能正文 + 附加参数并正常流式回复；
//   3. 同会话再次调用 `/smoke-skill 再看下测试`：模型只收到简短指令，不再重复灌技能正文；
//   4. `/skill ` 补全出 `list`/`reload`/`smoke-skill`，发送 `/skill list` 不调模型、直接列出技能。
;(async () => {
  if (!(await smoke.waitFor('.composer-input', 'app 挂载（编辑器出现）'))) return smoke.finish()
  if (!(await smoke.waitForSession())) return smoke.finish()

  // ── 1. `/` 补全列出项目级 skill（带 skill 标签） ─────────────────────────
  smoke.type('.composer-input', '/smoke-s')
  const listed = await smoke.waitFor(
    () => (smoke.allText('.at-picker-path').includes('/smoke-skill') ? true : null),
    '输入 /smoke-s 后命令面板列出 /smoke-skill')
  smoke.check('命令面板列出项目级 skill', !!listed,
    smoke.allText('.at-picker-path').join(' / ') || '(空)')
  smoke.check('skill 条目带有 skill 标记',
    smoke.allText('.at-picker-tag').includes('skill'),
    smoke.allText('.at-picker-tag').join(' / ') || '(空)')

  // 回车补全为 "/smoke-skill "
  smoke.key('.composer-input', 'Enter')
  const completed = await smoke.waitFor(
    () => (smoke.text('.composer-input') === '/smoke-skill' ? true : null),
    '回车补全 /smoke-skill')
  smoke.check('回车补全技能命令名', !!completed, smoke.text('.composer-input'))

  // ── 2. 首次执行 `/smoke-skill 检查登录逻辑` ────────────────────────────────
  smoke.type('.composer-input', '/smoke-skill 检查登录逻辑')
  smoke.key('.composer-input', 'Enter')

  const reply1 = await smoke.waitFor(
    () => (smoke.allText('.chat .msg-assistant').some((t) => t.includes('技能已生效')) && !smoke.q('.stop-btn') ? true : null),
    '首次执行 /smoke-skill 收到模型回复并结算', 20000)
  smoke.check('首次执行 /smoke-skill 正常收到回复', !!reply1,
    smoke.allText('.chat .msg-assistant').join(' | ') || '(无回复)')

  const userBubbles1 = smoke.allText('.chat .msg-user')
  smoke.check('用户气泡保留原输入（不显示 SKILL.md 正文）',
    userBubbles1.some((t) => t.startsWith('/smoke-skill 检查登录逻辑')) &&
      !userBubbles1.some((t) => t.includes('SKILL-BODY-SENTINEL')),
    userBubbles1.join(' | '))

  // ── 3. 同会话再次调用 `/smoke-skill 再看下测试` ────────────────────────────
  smoke.type('.composer-input', '/smoke-skill 再看下测试')
  smoke.key('.composer-input', 'Enter')

  const reply2 = await smoke.waitFor(
    () => (smoke.allText('.chat .msg-assistant').some((t) => t.includes('收到补充指令')) && !smoke.q('.stop-btn') ? true : null),
    '再次调用 /smoke-skill 收到回复并结算', 20000)
  smoke.check('再次调用 /smoke-skill 正常收到回复', !!reply2,
    smoke.allText('.chat .msg-assistant').join(' | ') || '(无回复)')

  // ── 4. `/skill ` 子命令补全 + `/skill list` 无 LLM 输出 ───────────────────
  smoke.type('.composer-input', '/skill ')
  const subListed = await smoke.waitFor(
    () => {
      const p = smoke.allText('.at-picker-path')
      return p.includes('/skill list') && p.includes('/skill smoke-skill') ? p : null
    },
    '输入 /skill 空格后列出子命令与技能')
  smoke.check('/skill 补全列出 list 与项目级技能', !!subListed,
    (subListed || smoke.allText('.at-picker-path')).join(' / ') || '(空)')

  smoke.type('.composer-input', '/skill list')
  smoke.key('.composer-input', 'Enter')
  const listOut = await smoke.waitFor(
    () => (smoke.allText('.chat .msg-assistant').some((t) => t.includes('smoke-skill')) ? true : null),
    '/skill list 在对话里列出 smoke-skill', 10000)
  smoke.check('/skill list 在对话里回显可用技能', !!listOut,
    smoke.allText('.chat .msg-assistant').slice(-1)[0] || '(空)')

  // ── 5. Esc 关掉面板后，清空再输入 `/` 面板还能再打开 ────────────────────
  // 按 Esc 的关闭只对当时那个查询有效：原先它一直记着（最明显的是只敲 `/` 时的空查询），
  // 清空后重新输入 `/` 面板再也不弹。
  smoke.type('.composer-input', '/')
  const palFirst = await smoke.waitFor(() => (smoke.q('.at-picker') ? true : null), '输入 / 打开命令面板')
  smoke.check('输入 / 打开命令面板', !!palFirst, smoke.text('.at-picker-head'))
  smoke.key('.composer-input', 'Escape')
  const palShut = await smoke.waitFor(() => (!smoke.q('.at-picker') ? true : null), 'Esc 关闭命令面板')
  smoke.check('Esc 关闭命令面板', !!palShut, palShut ? '(无面板)' : smoke.text('.at-picker-head'))
  smoke.type('.composer-input', '')
  smoke.type('.composer-input', '/')
  const palAgain = await smoke.waitFor(() => (smoke.q('.at-picker') ? true : null), '清空后重新输入 / 再次打开命令面板')
  smoke.check('Esc 关掉后清空再输入 / 面板仍会打开', !!palAgain,
    palAgain ? smoke.text('.at-picker-head') : '(面板没出现)')
  smoke.type('.composer-input', '')

  smoke.finish()
})()
