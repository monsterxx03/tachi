import type { ProjectRef, SessionSummary } from '../api/types';
import type { OverviewRow } from '../state/overview';
import {
  buildProjectItems,
  matchesProjectFilter,
  NO_PROJECT_LABEL,
  projectFilterEqual,
  projectFilterLabel,
} from './projectFilter';

function makeRow(id: string, overrides: Partial<SessionSummary> = {}): OverviewRow {
  return {
    key: 'dev-1',
    device: 0,
    machine: 'MacBook',
    stale: false,
    session: {
      id,
      title: `Session ${id}`,
      updatedAt: '2026-12-25T10:00:00Z',
      running: false,
      waiting: '',
      readOnly: false,
      heldByTask: false,
      ...overrides,
    },
  };
}

describe('projectFilter', () => {
  it('groups rows by projectName, prioritizes waiting/running/recency, and puts 无项目 last', () => {
    const rows: OverviewRow[] = [
      makeRow('1', { projectName: 'alpha', updatedAt: '2026-12-25T12:00:00Z' }),
      makeRow('2', { projectName: 'beta', running: true, updatedAt: '2026-12-25T08:00:00Z' }),
      makeRow('3', { projectName: 'gamma', waiting: '等待你的回答', updatedAt: '2026-12-24T08:00:00Z' }),
      makeRow('4', { projectName: 'alpha', updatedAt: '2026-12-25T13:00:00Z' }),
      makeRow('5', { projectName: '', updatedAt: '2026-12-25T14:00:00Z' }),
    ];

    const extra: ProjectRef[] = [
      { id: 'p-empty', name: 'empty-proj', primary: '/tmp/empty', runnable: true },
      { id: 'p-alpha', name: 'alpha', primary: '/tmp/alpha', runnable: true },
    ];

    const items = buildProjectItems(rows, extra);
    expect(items.map((x) => x.name)).toEqual(['gamma', 'beta', 'alpha', 'empty-proj', NO_PROJECT_LABEL]);
    expect(items[0]).toMatchObject({ count: 1, waiting: 1 });
    expect(items[1]).toMatchObject({ count: 1, running: 1 });
    expect(items[2]).toMatchObject({ count: 2, waiting: 0, running: 0 });
    expect(items[3]).toMatchObject({ count: 0 });
    expect(items[4]).toMatchObject({ filter: { kind: 'none' }, count: 1 });
  });

  it('matches rows accurately for null, named project, and none filters', () => {
    const a = makeRow('1', { projectName: 'tachi' });
    const b = makeRow('2', { projectName: '' });

    expect(matchesProjectFilter(a, null)).toBe(true);
    expect(matchesProjectFilter(b, null)).toBe(true);

    expect(matchesProjectFilter(a, { kind: 'project', name: 'tachi' })).toBe(true);
    expect(matchesProjectFilter(b, { kind: 'project', name: 'tachi' })).toBe(false);

    expect(matchesProjectFilter(a, { kind: 'none' })).toBe(false);
    expect(matchesProjectFilter(b, { kind: 'none' })).toBe(true);
  });

  it('compares filters and formats labels', () => {
    expect(projectFilterEqual(null, null)).toBe(true);
    expect(projectFilterEqual({ kind: 'none' }, { kind: 'none' })).toBe(true);
    expect(projectFilterEqual({ kind: 'project', name: 'tachi' }, { kind: 'project', name: 'tachi' })).toBe(true);
    expect(projectFilterEqual({ kind: 'project', name: 'a' }, { kind: 'project', name: 'b' })).toBe(false);
    expect(projectFilterEqual({ kind: 'none' }, null)).toBe(false);

    expect(projectFilterLabel(null)).toBe('');
    expect(projectFilterLabel({ kind: 'none' })).toBe(NO_PROJECT_LABEL);
    expect(projectFilterLabel({ kind: 'project', name: 'tachi' })).toBe('tachi');
  });
});
