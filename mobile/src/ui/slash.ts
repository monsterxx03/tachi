import type { CommandDef } from '../api/types';

/**
 * 手机端支持的内置斜杠命令兜底表。
 * 顺序与桌面端 `agent/commands` 注册表一致；连接旧版桌面端（还没有 /commands 端点）或
 * 尚未拉回列表时直接用它，确保输入 "/" 立刻有补全。
 */
export const FALLBACK_MOBILE_COMMANDS: CommandDef[] = [
  { name: 'model', description: '切换模型', inputHint: '[name]' },
  { name: 'commit', description: '总结当前改动并提交到 git', inputHint: '[工作区 | all]' },
  { name: 'compact', description: '压缩对话历史为摘要' },
  { name: 'trim', description: '裁剪旧的工具输出以释放上下文' },
  { name: 'skill', description: '列出、重载或激活技能', inputHint: 'list | reload | <name>' },
  { name: 'sh', description: '在会话工作目录执行 shell 命令并回显输出', inputHint: '<command>' },
  { name: 'btw', description: '顺便问一个旁注问题（不写入对话历史）', inputHint: '<question>' },
  { name: 'stopall', description: '停止本会话所有后台任务' },
];

export const SKILL_SUBCOMMANDS: CommandDef[] = [
  { name: 'skill list', description: '列出当前会话可用的技能' },
  { name: 'skill reload', description: '重新扫描技能目录' },
];

/** 与桌面端 `matchSlashCommands` 一致：前缀命中优先，其次子串命中，保持原有顺序。 */
export function matchSlashCommands(
  list: readonly CommandDef[],
  query: string,
  keyOf: (c: CommandDef) => string = (c) => c.name,
): CommandDef[] {
  const q = query.trim().toLowerCase();
  if (!q) return [...list];
  const prefix: CommandDef[] = [];
  const sub: CommandDef[] = [];
  for (const c of list) {
    const k = keyOf(c).toLowerCase();
    if (k.startsWith(q)) prefix.push(c);
    else if (k.includes(q)) sub.push(c);
  }
  return [...prefix, ...sub];
}

export interface SlashPickerResult {
  /** 当前的查询键（用于 dismiss 判断）；null 表示不展示命令面板 */
  query: string | null;
  /** 是否在 `/skill ` 二级子命令模式 */
  isSkillSub: boolean;
  items: CommandDef[];
}

/**
 * 根据输入框文本推导斜杠命令面板状态（与桌面 `composer.tsx` 同一套规则）：
 * - 顶层 `/<词>`：展示内置命令 + 会话启用的技能（按名称去重）
 * - `/skill <子命令或技能名>`：展示 `skill list`、`skill reload` 以及每个技能
 * - 精准打完一条命令名（不含末尾空格）时自动收起，继续输入参数时也收起
 */
export function slashPickerState(
  input: string,
  cmdList: readonly CommandDef[],
  skillCmdList: readonly CommandDef[],
): SlashPickerResult {
  if (!input.startsWith('/')) {
    return { query: null, isSkillSub: false, items: [] };
  }

  const skillPrefix = '/skill ';
  if (input.startsWith(skillPrefix) && !/\s/.test(input.slice(skillPrefix.length))) {
    const subQuery = input.slice(skillPrefix.length);
    const fullQuery = `skill ${subQuery}`;
    const skillSubList: CommandDef[] = [
      ...SKILL_SUBCOMMANDS,
      ...skillCmdList.map((s) => ({ name: `skill ${s.name}`, description: s.description, kind: 'skill' as const })),
    ];
    const exact = skillSubList.some((c) => c.name.toLowerCase() === fullQuery.toLowerCase());
    if (exact) return { query: null, isSkillSub: true, items: [] };
    return {
      query: fullQuery,
      isSkillSub: true,
      items: matchSlashCommands(skillSubList, subQuery, (c) => c.name.slice('skill '.length)),
    };
  }

  if (!/\s/.test(input.slice(1))) {
    const topQuery = input.slice(1);
    const seen = new Set(cmdList.map((c) => c.name.toLowerCase()));
    const all: CommandDef[] = [
      ...cmdList,
      ...skillCmdList.filter((s) => !seen.has(s.name.toLowerCase())),
    ];
    const exact = all.some((c) => c.name.toLowerCase() === topQuery.toLowerCase());
    if (exact) return { query: null, isSkillSub: false, items: [] };
    return {
      query: topQuery,
      isSkillSub: false,
      items: matchSlashCommands(all, topQuery),
    };
  }

  return { query: null, isSkillSub: false, items: [] };
}

/** `/model` 或 `/model <关键词>` → 返回搜索词；其它文本返回 null */
export function parseModelCommand(text: string): string | null {
  const trimmed = text.trim();
  if (trimmed === '/model') return '';
  if (trimmed.startsWith('/model ')) return trimmed.slice('/model '.length).trim();
  return null;
}

export function isBtwCommand(text: string): boolean {
  const trimmed = text.trim();
  return trimmed === '/btw' || trimmed.startsWith('/btw ');
}

export function isStopAllCommand(text: string): boolean {
  const trimmed = text.trim();
  return trimmed === '/stopall' || trimmed.startsWith('/stopall ');
}

export function isSkillReloadCommand(text: string): boolean {
  const trimmed = text.trim().toLowerCase();
  return trimmed === '/skill reload' || trimmed.startsWith('/skill reload ');
}

/** 这些命令的输出不会落成用户气泡记录，发送时不在本地回显一条假的用户气泡 */
export function skipsLocalEcho(text: string): boolean {
  const trimmed = text.trim();
  if (!trimmed.startsWith('/')) return false;
  const parts = trimmed.slice(1).trim().split(/\s+/);
  const cmd = (parts[0] ?? '').toLowerCase();
  if (cmd === 'btw' || cmd === 'stopall' || cmd === 'compact' || cmd === 'trim' || cmd === 'sh' || cmd === 'commit') {
    return true;
  }
  if (cmd === 'skill') {
    const sub = (parts[1] ?? '').toLowerCase();
    return sub === '' || sub === 'list' || sub === 'reload';
  }
  return false;
}

/** 提取命令头（"/sh ls" → "/sh"） */
export function commandTitle(text: string): string {
  const trimmed = text.trim();
  if (!trimmed.startsWith('/')) return '';
  const body = trimmed.slice(1).trim();
  const word = body.split(/\s+/, 1)[0] ?? '';
  return word ? `/${word}` : '';
}
