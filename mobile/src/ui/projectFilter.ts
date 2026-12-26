import type { ProjectRef } from '../api/types';
import type { OverviewRow } from '../state/overview';

/** 左侧抽屉里的项目筛选：null = 全部项目，project = 某个项目，none = 无项目 */
export type ProjectFilter = null | { kind: 'project'; name: string } | { kind: 'none' };

export interface ProjectItem {
  key: string;
  filter: Exclude<ProjectFilter, null>;
  name: string;
  count: number;
  waiting: number;
  running: number;
  latestAt: number;
}

export const NO_PROJECT_LABEL = '无项目';

export function projectFilterEqual(a: ProjectFilter, b: ProjectFilter): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  if (a.kind !== b.kind) return false;
  return a.kind === 'none' || (b.kind === 'project' && a.name === b.name);
}

export function projectFilterLabel(filter: ProjectFilter): string {
  if (!filter) return '';
  return filter.kind === 'none' ? NO_PROJECT_LABEL : filter.name;
}

export function matchesProjectFilter(row: OverviewRow, filter: ProjectFilter): boolean {
  if (!filter) return true;
  const name = (row.session.projectName ?? '').trim();
  if (filter.kind === 'none') return name === '';
  return name === filter.name;
}

/**
 * 从当前可见（已按机器筛选）的会话里汇总项目列表，并可选合并当前机器上尚无会话的项目。
 *
 * 排序与会话列表保持同一优先级：有等待的在前 > 有在跑的在前 > 最近有更新的在前 > 名称字母序；
 * 「无项目」固定放在最后，只有确实存在无项目会话时才出现。
 */
export function buildProjectItems(rows: OverviewRow[], extraProjects?: ProjectRef[]): ProjectItem[] {
  const byName = new Map<string, ProjectItem>();
  let loose: ProjectItem | null = null;

  for (const row of rows) {
    const name = (row.session.projectName ?? '').trim();
    const ts = Date.parse(row.session.updatedAt);
    const updatedAt = Number.isNaN(ts) ? 0 : ts;
    const isWaiting = Boolean(row.session.waiting);
    const isRunning = Boolean(row.session.running);

    if (!name) {
      if (!loose) {
        loose = {
          key: '__none__',
          filter: { kind: 'none' },
          name: NO_PROJECT_LABEL,
          count: 0,
          waiting: 0,
          running: 0,
          latestAt: 0,
        };
      }
      loose.count += 1;
      if (isWaiting) loose.waiting += 1;
      if (isRunning) loose.running += 1;
      if (updatedAt > loose.latestAt) loose.latestAt = updatedAt;
      continue;
    }

    let item = byName.get(name);
    if (!item) {
      item = {
        key: `p:${name}`,
        filter: { kind: 'project', name },
        name,
        count: 0,
        waiting: 0,
        running: 0,
        latestAt: 0,
      };
      byName.set(name, item);
    }
    item.count += 1;
    if (isWaiting) item.waiting += 1;
    if (isRunning) item.running += 1;
    if (updatedAt > item.latestAt) item.latestAt = updatedAt;
  }

  if (extraProjects) {
    for (const p of extraProjects) {
      const name = p.name.trim();
      if (!name || byName.has(name)) continue;
      byName.set(name, {
        key: `p:${name}`,
        filter: { kind: 'project', name },
        name,
        count: 0,
        waiting: 0,
        running: 0,
        latestAt: 0,
      });
    }
  }

  const named = Array.from(byName.values()).sort((a, b) => {
    const aw = a.waiting > 0 ? 1 : 0;
    const bw = b.waiting > 0 ? 1 : 0;
    if (aw !== bw) return bw - aw;
    const ar = a.running > 0 ? 1 : 0;
    const br = b.running > 0 ? 1 : 0;
    if (ar !== br) return br - ar;
    if (a.latestAt !== b.latestAt) return b.latestAt - a.latestAt;
    return a.name.localeCompare(b.name);
  });

  if (loose) named.push(loose);
  return named;
}

/**
 * 新建会话时默认应该预选哪台电脑：
 * - 若会话列表已经按某台机器筛选，优先沿用它；
 * - 否则若当前选中了某个具体项目，且该项目在可见会话 / 活跃机器项目列表中仅归属唯一一台在线配置机器，
 *   则直接预选那台机器，让新建页打开后就能同时带出对应项目。
 */
export function resolveInitialNewSessionDevice({
  deviceKeys,
  filterKey,
  projectFilter,
  overview,
  activeDeviceKey,
  activeDeviceProjects,
  projectsByKey,
}: {
  deviceKeys: string[];
  filterKey: string | null;
  projectFilter: ProjectFilter;
  overview: OverviewRow[];
  activeDeviceKey: string | null;
  activeDeviceProjects?: ProjectRef[];
  projectsByKey?: Record<string, ProjectRef[]>;
}): string | null {
  const known = new Set(deviceKeys);
  if (filterKey && known.has(filterKey)) return filterKey;
  if (!projectFilter || projectFilter.kind !== 'project') return null;

  const target = projectFilter.name.trim();
  if (!target) return null;

  const candidates = new Set<string>();
  for (const row of overview) {
    if ((row.session.projectName ?? '').trim() === target && known.has(row.key)) {
      candidates.add(row.key);
    }
  }
  if (projectsByKey) {
    for (const [key, list] of Object.entries(projectsByKey)) {
      if (known.has(key) && list.some((p) => p.name.trim() === target)) {
        candidates.add(key);
      }
    }
  } else if (
    activeDeviceKey &&
    known.has(activeDeviceKey) &&
    activeDeviceProjects?.some((p) => p.name.trim() === target)
  ) {
    candidates.add(activeDeviceKey);
  }

  return candidates.size === 1 ? Array.from(candidates)[0] : null;
}

/**
 * 在某台机器的项目列表中决定新建会话应选中的 projectId（'' 表示「无项目」）：
 * 1. 若会话列表当前选中了某个具体项目，优先按名称匹配该机器上的可用项目（不回退到上次记忆）；
 * 2. 若会话列表当前选中了「无项目」，直接停在 ''（不回退到上次记忆）；
 * 3. 若未筛选项目，再尝试恢复上次在该机器上建会话时的记忆项目。
 */
export function resolveProjectIdForList(
  projects: ProjectRef[],
  devKey: string,
  initialProject?: ProjectFilter,
  restore?: { device: string; projectId: string } | null,
): string {
  if (initialProject) {
    if (initialProject.kind === 'none') return '';
    const target = initialProject.name.trim();
    if (!target) return '';
    const hit = projects.find((p) => p.name.trim() === target && p.runnable);
    return hit ? hit.id : '';
  }
  if (restore && restore.device === devKey) {
    const hit = projects.find((p) => p.id === restore.projectId && p.runnable);
    return hit ? hit.id : '';
  }
  return '';
}
