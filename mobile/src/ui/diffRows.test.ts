import type { DiffHunk, FileDiff } from '../api/types';
import { buildDiffDisplayRows, diffAbsPath, diffFileStatus, summarizeDiffFiles } from './diffRows';

describe('diffRows', () => {
  it('inserts gap rows when hunk line numbers jump and picks compact line numbers', () => {
    const hunks: DiffHunk[] = [
      { kind: 'context', oldLine: 10, newLine: 10, text: 'const a = 1;' },
      { kind: 'del', oldLine: 11, newLine: 0, text: 'const b = 2;' },
      { kind: 'add', oldLine: 0, newLine: 11, text: 'const b = 3;' },
      { kind: 'add', oldLine: 0, newLine: 12, text: 'const c = 4;' },
      { kind: 'context', oldLine: 40, newLine: 41, text: 'return a + b;' },
    ];

    const rows = buildDiffDisplayRows(hunks);
    expect(rows).toHaveLength(6);
    expect(rows[0]).toMatchObject({ kind: 'line', lineKind: 'context', lineNo: '10', sign: ' ' });
    expect(rows[1]).toMatchObject({ kind: 'line', lineKind: 'del', lineNo: '11', sign: '-' });
    expect(rows[2]).toMatchObject({ kind: 'line', lineKind: 'add', lineNo: '11', sign: '+' });
    expect(rows[3]).toMatchObject({ kind: 'line', lineKind: 'add', lineNo: '12', sign: '+' });
    expect(rows[4]).toMatchObject({ kind: 'gap' });
    expect(rows[5]).toMatchObject({ kind: 'line', lineKind: 'context', lineNo: '41', sign: ' ' });
  });

  it('classifies file status, joins absolute paths, and sums totals', () => {
    const created: FileDiff = { path: 'a.ts', created: true, added: 10, removed: 0, hunks: [] };
    const deleted: FileDiff = { path: 'b.ts', deleted: true, added: 0, removed: 5, hunks: [] };
    const renamed: FileDiff = { path: 'c2.ts', oldPath: 'c1.ts', added: 2, removed: 1, hunks: [], root: '/repo/sub/' };
    const modified: FileDiff = { path: 'd.ts', added: 4, removed: 3, hunks: [] };

    expect(diffFileStatus(created)).toEqual({ short: '新', label: '新增', tone: 'green' });
    expect(diffFileStatus(deleted)).toEqual({ short: '删', label: '已删除', tone: 'red' });
    expect(diffFileStatus(renamed)).toEqual({ short: '名', label: '重命名', tone: 'amber' });
    expect(diffFileStatus(modified)).toEqual({ short: '改', label: '已修改', tone: 'accent' });

    expect(diffAbsPath(renamed, '/repo')).toBe('/repo/sub/c2.ts');
    expect(diffAbsPath(modified, '/repo/')).toBe('/repo/d.ts');
    expect(summarizeDiffFiles([created, deleted, renamed, modified])).toEqual({
      count: 4,
      added: 16,
      removed: 9,
    });
  });
});
