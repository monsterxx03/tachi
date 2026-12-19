import type { PlanVO, SessionMessage, Snapshot } from '../api/types';
import type { Live } from '../state/chat';

export type PlanStepStatus = 'completed' | 'in_progress' | 'pending' | string;

export interface PlanStep {
  content: string;
  status: PlanStepStatus;
}

export interface PlanData {
  key: string;
  title: string;
  steps: PlanStep[];
  content?: string;
}

export function formatPlanTitle(raw?: string): string {
  const t = (raw ?? '').trim();
  if (!t || t === 'Plan') return '执行计划';
  return t;
}

export function parsePlanArgs(args?: string): PlanData | null {
  if (!args) return null;
  try {
    const p = JSON.parse(args) as {
      title?: string;
      content?: string;
      plan_id?: string;
      steps?: { content?: string; status?: string }[];
    };
    if (!Array.isArray(p?.steps) || p.steps.length === 0) return null;
    const steps: PlanStep[] = [];
    for (const s of p.steps) {
      const content = typeof s?.content === 'string' ? s.content.trim() : '';
      if (!content) continue;
      steps.push({
        content,
        status: typeof s?.status === 'string' && s.status.trim() ? s.status.trim() : 'pending',
      });
    }
    if (steps.length === 0) return null;
    const rawTitle = typeof p.title === 'string' ? p.title.trim() : '';
    const rawId = typeof p.plan_id === 'string' ? p.plan_id.trim() : '';
    const key = rawId || rawTitle || 'default';
    const content = typeof p.content === 'string' && p.content.trim() ? p.content : undefined;
    return { key, title: formatPlanTitle(rawTitle), steps, content };
  } catch {
    return null;
  }
}

export function planProgress(steps: readonly PlanStep[]): { done: number; total: number } {
  let done = 0;
  for (const s of steps) {
    if (s.status === 'completed') done++;
  }
  return { done, total: steps.length };
}

export function planAllDone(steps: readonly PlanStep[]): boolean {
  if (steps.length === 0) return false;
  return steps.every((s) => s.status === 'completed');
}

export function planFromVO(vo?: PlanVO | null): PlanData | null {
  if (!vo || !Array.isArray(vo.steps) || vo.steps.length === 0) return null;
  const steps: PlanStep[] = [];
  for (const s of vo.steps) {
    const content = typeof s?.content === 'string' ? s.content.trim() : '';
    if (!content) continue;
    steps.push({
      content,
      status: typeof s?.status === 'string' && s.status.trim() ? s.status.trim() : 'pending',
    });
  }
  if (steps.length === 0) return null;
  const rawTitle = typeof vo.title === 'string' ? vo.title.trim() : '';
  const key = (vo.path && vo.path.trim()) || rawTitle || 'disk-plan';
  const content = typeof vo.content === 'string' && vo.content.trim() ? vo.content : undefined;
  return { key, title: formatPlanTitle(rawTitle), steps, content };
}

/**
 * 从历史快照和实时流里归并出当前仍未完成的 SavePlan 卡片列表：
 * - 按 plan_id / title 就地更新，保留最新状态
 * - 忽略执行失败的 SavePlan 调用（不会错误覆盖或关闭进行中的计划）
 * - 全部步骤 completed 后自动移出列表，不再占位
 */
export function activePlansFrom(snapshot: Snapshot, live: Live): PlanData[] {
  const results = new Map<string, SessionMessage>();
  for (const m of snapshot.messages) {
    if (m.role === 'tool_result' && m.toolCallId) {
      results.set(m.toolCallId, m);
    }
  }

  const byKey = new Map<string, PlanData>();
  const apply = (plan: PlanData, isSettledSuccess: boolean) => {
    if (isSettledSuccess && planAllDone(plan.steps)) {
      byKey.delete(plan.key);
      return;
    }
    // 保留旧条目在 Map 中的位置，仅更新内容
    byKey.set(plan.key, plan);
  };

  for (const m of snapshot.messages) {
    if (m.role !== 'tool_call' || m.toolName !== 'SavePlan') continue;
    const res = m.toolCallId ? results.get(m.toolCallId) : undefined;
    if (res?.isError) continue;
    const plan = parsePlanArgs(m.args);
    if (!plan) continue;
    // 历史记录里没有 tool_result 的情况通常是旧数据或已中断，只把已确认完成且全部勾完的移除
    apply(plan, res !== undefined);
  }

  for (const p of live.parts) {
    if (p.type !== 'tool' || p.tool.name !== 'SavePlan') continue;
    if (p.tool.isError) continue;
    const plan = parsePlanArgs(p.tool.args);
    if (!plan) continue;
    // 实时流里只有收到成功的 result 才自动收起；进行中的预览保持展示
    apply(plan, p.tool.result !== undefined);
  }

  if (live.acpPlanArgs) {
    const acpPlan = parsePlanArgs(live.acpPlanArgs);
    if (acpPlan) apply(acpPlan, true);
  }

  return Array.from(byKey.values()).filter((p) => !planAllDone(p.steps));
}

function hasAnyPlanInMemory(snapshot: Snapshot, live: Live): boolean {
  if (live.acpPlanArgs) return true;
  if (live.parts.some((p) => p.type === 'tool' && p.tool.name === 'SavePlan' && !p.tool.isError)) {
    return true;
  }
  return snapshot.messages.some((m) => m.role === 'tool_call' && m.toolName === 'SavePlan');
}

/**
 * 合并内存里的计划状态与磁盘兜底计划：
 * 只要当前已加载记录或实时流里已经见过计划（例如刚刚全部勾完），就以内存结果为准，
 * 避免刚完成时旧的磁盘快照闪回；只有在翻页截断或重连尚未收到实时事件时才用磁盘兜底。
 */
export function resolveActivePlans(
  snapshot: Snapshot,
  live: Live,
  fallbackPlan?: PlanData | null,
): PlanData[] {
  const derived = activePlansFrom(snapshot, live);
  if (derived.length > 0) return derived;
  if (hasAnyPlanInMemory(snapshot, live)) return derived;
  if (fallbackPlan && !planAllDone(fallbackPlan.steps)) return [fallbackPlan];
  return derived;
}
