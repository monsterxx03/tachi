import type { DiffHunk, FileDiff } from '../api/types';

export type DiffDisplayRow =
  | { kind: 'gap'; key: string }
  | {
      kind: 'line';
      key: string;
      lineKind: DiffHunk['kind'];
      lineNo: string;
      sign: '+' | '-' | ' ';
      text: string;
    };

/**
 * 把后端返回的 hunk 行列整理成适合手机窄屏展示的行：
 * - 行号只显示当前生效的那一侧（删除行用旧行号，新增/上下文行用新行号），省出横屏空间给代码；
 * - 相邻两行行号发生跳跃时插入一条 `···` 分隔行，一眼分清不同改动块。
 */
export function buildDiffDisplayRows(hunks: DiffHunk[]): DiffDisplayRow[] {
  const out: DiffDisplayRow[] = [];
  let prevOld = 0;
  let prevNew = 0;

  for (let i = 0; i < hunks.length; i++) {
    const h = hunks[i];
    const oldJump = prevOld > 0 && h.oldLine > 0 && h.oldLine > prevOld + 1;
    const newJump = prevNew > 0 && h.newLine > 0 && h.newLine > prevNew + 1;
    if (out.length > 0 && (oldJump || newJump)) {
      out.push({ kind: 'gap', key: `gap-${i}` });
    }
    const num = h.kind === 'del' ? h.oldLine : h.newLine || h.oldLine;
    const sign: '+' | '-' | ' ' = h.kind === 'add' ? '+' : h.kind === 'del' ? '-' : ' ';
    out.push({
      kind: 'line',
      key: `line-${i}`,
      lineKind: h.kind,
      lineNo: num > 0 ? String(num) : '',
      sign,
      text: h.text,
    });
    if (h.oldLine > 0) prevOld = h.oldLine;
    if (h.newLine > 0) prevNew = h.newLine;
  }

  return out;
}

export function diffFileStatus(f: FileDiff): { short: string; label: string; tone: 'green' | 'red' | 'amber' | 'accent' } {
  if (f.created) return { short: '新', label: '新增', tone: 'green' };
  if (f.deleted) return { short: '删', label: '已删除', tone: 'red' };
  if (f.oldPath) return { short: '名', label: '重命名', tone: 'amber' };
  return { short: '改', label: '已修改', tone: 'accent' };
}

export function diffAbsPath(f: FileDiff, fallbackRoot?: string): string {
  const base = (f.root || fallbackRoot || '').replace(/\/+$/, '');
  const rel = f.path.replace(/^\/+/, '');
  if (!base) return f.path;
  if (!rel) return base;
  return `${base}/${rel}`;
}

export function summarizeDiffFiles(files: FileDiff[]): { count: number; added: number; removed: number } {
  let added = 0;
  let removed = 0;
  for (const f of files) {
    added += f.added || 0;
    removed += f.removed || 0;
  }
  return { count: files.length, added, removed };
}
