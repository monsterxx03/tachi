import type { ProjectRef, SessionSummary } from '../api/types';
import type { OverviewRow } from '../state/overview';
import {
  buildProjectItems,
  matchesProjectFilter,
  NO_PROJECT_LABEL,
  projectFilterEqual,
  projectFilterLabel,
  resolveInitialNewSessionDevice,
  resolveProjectIdForList,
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

  it('resolves initial device key for new session from filterKey or unique project owner', () => {
    const overview: OverviewRow[] = [
      { ...makeRow('1', { projectName: 'tachi' }), key: 'dev-1', device: 0 },
      { ...makeRow('2', { projectName: 'notes' }), key: 'dev-2', device: 1 },
      { ...makeRow('3', { projectName: 'shared' }), key: 'dev-1', device: 0 },
      { ...makeRow('4', { projectName: 'shared' }), key: 'dev-2', device: 1 },
    ];
    const activeProjects: ProjectRef[] = [
      { id: 'p-empty', name: 'empty-proj', primary: '/tmp/empty', runnable: true },
    ];

    // 显式选中机器 tab 时优先沿用
    expect(
      resolveInitialNewSessionDevice({
        deviceKeys: ['dev-1', 'dev-2'],
        filterKey: 'dev-2',
        projectFilter: { kind: 'project', name: 'tachi' },
        overview,
        activeDeviceKey: 'dev-1',
        activeDeviceProjects: activeProjects,
      }),
    ).toBe('dev-2');

    // 未选机器 tab，但项目仅归属某一台机器时自动锁定那台
    expect(
      resolveInitialNewSessionDevice({
        deviceKeys: ['dev-1', 'dev-2'],
        filterKey: null,
        projectFilter: { kind: 'project', name: 'notes' },
        overview,
        activeDeviceKey: 'dev-1',
        activeDeviceProjects: activeProjects,
      }),
    ).toBe('dev-2');

    // 尚无会话但存在于某台机器项目列表中的项目，锁定该机器
    expect(
      resolveInitialNewSessionDevice({
        deviceKeys: ['dev-1', 'dev-2'],
        filterKey: null,
        projectFilter: { kind: 'project', name: 'empty-proj' },
        overview,
        activeDeviceKey: 'dev-1',
        activeDeviceProjects: activeProjects,
      }),
    ).toBe('dev-1');
    expect(
      resolveInitialNewSessionDevice({
        deviceKeys: ['dev-1', 'dev-2'],
        filterKey: null,
        projectFilter: { kind: 'project', name: 'dev2-only' },
        overview,
        activeDeviceKey: 'dev-1',
        projectsByKey: {
          'dev-1': activeProjects,
          'dev-2': [{ id: 'p-d2', name: 'dev2-only', primary: '/tmp/d2', runnable: true }],
        },
      }),
    ).toBe('dev-2');

    // 多台机器都有同名项目时不强行选定某一台
    expect(
      resolveInitialNewSessionDevice({
        deviceKeys: ['dev-1', 'dev-2'],
        filterKey: null,
        projectFilter: { kind: 'project', name: 'shared' },
        overview,
        activeDeviceKey: 'dev-1',
        activeDeviceProjects: activeProjects,
      }),
    ).toBeNull();

    // 「无项目」或未筛选时不自动锁定机器
    expect(
      resolveInitialNewSessionDevice({
        deviceKeys: ['dev-1', 'dev-2'],
        filterKey: null,
        projectFilter: { kind: 'none' },
        overview,
        activeDeviceKey: 'dev-1',
        activeDeviceProjects: activeProjects,
      }),
    ).toBeNull();
  });

  it('resolves projectId prioritizing initialProject over saved preference', () => {
    const list: ProjectRef[] = [
      { id: 'p-1', name: 'tachi', primary: '/repos/tachi', runnable: true },
      { id: 'p-2', name: 'notes', primary: '/notes', runnable: true },
      { id: 'p-3', name: 'broken', primary: '/missing', runnable: false },
    ];
    const restore = { device: 'dev-1', projectId: 'p-2' };

    // 选中了具体项目：优先匹配该项目，不被上次记忆 p-2 覆盖
    expect(resolveProjectIdForList(list, 'dev-1', { kind: 'project', name: 'tachi' }, restore)).toBe('p-1');

    // 选中的项目在这台机器上不可用或不存在：停在「无项目」，不回退到上次记忆
    expect(resolveProjectIdForList(list, 'dev-1', { kind: 'project', name: 'broken' }, restore)).toBe('');
    expect(resolveProjectIdForList(list, 'dev-1', { kind: 'project', name: 'other' }, restore)).toBe('');

    // 选中了「无项目」：停在 ''，不回退到上次记忆
    expect(resolveProjectIdForList(list, 'dev-1', { kind: 'none' }, restore)).toBe('');

    // 未选中项目筛选：恢复同一台机器的上次记忆
    expect(resolveProjectIdForList(list, 'dev-1', null, restore)).toBe('p-2');
    expect(resolveProjectIdForList(list, 'dev-2', null, restore)).toBe('');
    expect(resolveProjectIdForList(list, 'dev-1', null, { device: 'dev-1', projectId: 'p-3' })).toBe('');
  });
});
