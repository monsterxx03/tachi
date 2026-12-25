/**
 * 把电脑操作相关的工具调用转换成移动端易读的中文名和一步说明。
 *
 * 桌面浮条（computerbar.tsx）用的就是同一套中文口径；非电脑工具保留原名，
 * 避免打乱习惯了 Bash / Read / Edit 等名字的开发者阅读体验。
 */

const ACT_VERBS: Record<string, string> = {
  click: '点击',
  press: '点击',
  type: '输入文字',
  paste: '粘贴文字',
  key: '按键',
  scroll: '滚动',
  drag: '拖拽',
  wait: '等待',
  activate: '切换窗口',
};

const SCROLL_DIR: Record<string, string> = {
  up: '向上滚动',
  down: '向下滚动',
  left: '向左滚动',
  right: '向右滚动',
};

function clip(s: string, max: number): string {
  const clean = s.replace(/\s+/g, ' ').trim();
  if (clean.length <= max) return clean;
  return `${clean.slice(0, max)}…`;
}

function describeAction(a: Record<string, unknown>): string {
  const type = typeof a.type === 'string' ? a.type.toLowerCase() : '';
  if (!type) return '';
  if (type === 'type' || type === 'paste') {
    const txt = typeof a.text === 'string' ? a.text.trim() : '';
    const verb = type === 'paste' ? '粘贴' : '输入';
    return txt ? `${verb}「${clip(txt, 14)}」` : ACT_VERBS[type];
  }
  if (type === 'key') {
    const k = typeof a.key === 'string' ? a.key.trim() : '';
    return k ? `按 ${k}` : '按键';
  }
  if (type === 'scroll') {
    const dir = typeof a.direction === 'string' ? a.direction.toLowerCase() : '';
    if (dir && SCROLL_DIR[dir]) return SCROLL_DIR[dir];
    const dy = typeof a.dy === 'number' ? a.dy : 0;
    if (dy > 0) return '向上滚动';
    if (dy < 0) return '向下滚动';
    return '滚动';
  }
  return ACT_VERBS[type] ?? type;
}

function summarizeComputerAct(title?: string, args?: string): string {
  if (args) {
    try {
      const parsed = JSON.parse(args) as { actions?: unknown };
      if (Array.isArray(parsed.actions) && parsed.actions.length > 0) {
        const steps: string[] = [];
        for (const raw of parsed.actions) {
          if (!raw || typeof raw !== 'object') continue;
          const desc = describeAction(raw as Record<string, unknown>);
          if (desc) steps.push(desc);
        }
        if (steps.length === 1) return steps[0];
        if (steps.length <= 3) return steps.join(' → ');
        if (steps.length > 3) return `${steps.slice(0, 2).join(' → ')} 等 ${steps.length} 步`;
      }
    } catch {
      // 参数不完整时走下面的标题兜底
    }
  }
  const clean = (title ?? '').trim();
  if (!clean) return '';
  // 后端 ToolArgsSummary 对 ComputerAct 生成的常见格式：`click ×3` / `2 actions`
  const mult = clean.match(/^([a-zA-Z]+)\s*[×x]\s*(\d+)$/);
  if (mult) {
    const verb = ACT_VERBS[mult[1].toLowerCase()] ?? mult[1];
    const count = Number(mult[2]);
    return count > 1 ? `${verb}等 ${count} 步` : verb;
  }
  const acts = clean.match(/^(\d+)\s+actions$/i);
  if (acts) return `共 ${acts[1]} 步操作`;
  return ACT_VERBS[clean.toLowerCase()] ?? clean;
}

function cleanSnapshotSummary(title?: string): string {
  const clean = (title ?? '').trim();
  if (!clean || clean === 'tree' || clean === 'screenshot') return '';
  const win = clean.match(/^window\s+(\d+)\s*\((tree|screenshot)\)$/i);
  if (win) return `窗口 #${win[1]}`;
  return clean.replace(/\s*\((tree|screenshot)\)\s*$/i, '').trim();
}

/** 折叠行（ProcessFold）里列出的简短中文工具名 */
export function toolDisplayName(name: string, title?: string): string {
  const cleanTitle = (title ?? '').trim();
  switch (name) {
    case 'ComputerListWindows':
      return '查看窗口列表';
    case 'ComputerSnapshot':
      return cleanTitle.toLowerCase().includes('screenshot') ? '截取窗口画面' : '读取窗口结构';
    case 'ComputerLaunchApp':
      return '启动应用';
    case 'ComputerAct':
      return '操作窗口';
    case 'ComputerHandoff':
      return '请求接管';
    case 'AskUserQuestion':
      return '向你提问';
    case 'NotifyUser':
      return '发送通知';
    default:
      return name;
  }
}

/** 单条工具卡片（ToolCard）用的展示名 + 中文摘要 */
export function formatToolCardHeader(
  name: string,
  title?: string,
  args?: string,
  fallbackSummary?: string,
): { displayName: string; summary: string } {
  const displayName = toolDisplayName(name, title);
  switch (name) {
    case 'ComputerListWindows':
      return { displayName, summary: '' };
    case 'ComputerSnapshot':
      return { displayName, summary: cleanSnapshotSummary(title) };
    case 'ComputerLaunchApp':
    case 'ComputerHandoff':
      return { displayName, summary: (title ?? '').trim() };
    case 'ComputerAct':
      return { displayName, summary: summarizeComputerAct(title, args) };
    default:
      return { displayName, summary: (title ?? '').trim() || fallbackSummary || '' };
  }
}
