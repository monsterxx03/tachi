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
