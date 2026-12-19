import type { SessionMessage, Snapshot } from '../api/types';
import { emptyLive, type Live } from '../state/chat';
import { activePlansFrom, parsePlanArgs, planAllDone, planFromVO, planProgress, resolveActivePlans } from './plan';

function snap(messages: SessionMessage[]): Snapshot {
  return {
    session: { id: 's1', title: 't', updatedAt: '', running: false, waiting: '', readOnly: false, heldByTask: false },
    messages,
    hasMore: false,
    state: { status: 'idle', label: '', detail: '', waiting: '' },
    asks: [],
    model: 'm',
    skipApproval: false,
    notifyOff: false,
    workspace: { primary: '/w', additional: [] },
    usage: { cost: 0 },
    context: { estimate: 0, window: 100, parts: [] },
    attachments: [],
  };
}

function planCall(idx: number, id: string, args: object): SessionMessage {
  return {
    index: idx,
    role: 'tool_call',
    content: '',
    toolName: 'SavePlan',
    toolCallId: id,
    args: JSON.stringify(args),
  };
}

function planRes(idx: number, id: string, isError = false): SessionMessage {
  return {
    index: idx,
    role: 'tool_result',
    content: '',
    toolCallId: id,
    toolResult: isError ? 'boom' : 'saved',
    isError,
  };
}

describe('SavePlan helpers', () => {
  it('parses valid args, filters empty steps, and formats default title', () => {
    const p = parsePlanArgs(
      JSON.stringify({
        title: 'Plan',
        content: 'details',
        steps: [
          { content: ' step 1 ', status: 'completed' },
          { content: '   ', status: 'pending' },
          { content: 'step 2' },
        ],
      }),
    );
    expect(p).toEqual({
      key: 'Plan',
      title: '执行计划',
      content: 'details',
      steps: [
        { content: 'step 1', status: 'completed' },
        { content: 'step 2', status: 'pending' },
      ],
    });
    expect(planProgress(p!.steps)).toEqual({ done: 1, total: 2 });
    expect(planAllDone(p!.steps)).toBe(false);
    expect(parsePlanArgs('not json')).toBeNull();
    expect(parsePlanArgs(JSON.stringify({ title: 'empty', steps: [] }))).toBeNull();
  });

  it('updates a plan in place, ignores errors, and hides once all steps complete', () => {
    const s = snap([
      planCall(0, 'p1', {
        title: '上线清单',
        steps: [
          { content: '跑测试', status: 'in_progress' },
          { content: '发版', status: 'pending' },
        ],
      }),
      planRes(1, 'p1'),
      // 失败的 SavePlan 不能误关或覆盖当前计划
      planCall(2, 'p2', {
        title: '上线清单',
        steps: [
          { content: '跑测试', status: 'completed' },
          { content: '发版', status: 'completed' },
        ],
      }),
      planRes(3, 'p2', true),
    ]);
    const active = activePlansFrom(s, emptyLive);
    expect(active).toHaveLength(1);
    expect(planProgress(active[0].steps)).toEqual({ done: 0, total: 2 });

    // 实时流里全部完成且收到成功结果后自动收起
    const liveDone: Live = {
      active: true,
      parts: [
        {
          type: 'tool',
          tool: {
            id: 'p3',
            name: 'SavePlan',
            title: '上线清单',
            args: JSON.stringify({
              title: '上线清单',
              steps: [
                { content: '跑测试', status: 'completed' },
                { content: '发版', status: 'completed' },
              ],
            }),
            result: 'saved',
            isError: false,
          },
        },
      ],
    };
    expect(activePlansFrom(s, liveDone)).toEqual([]);
  });

  it('tracks multiple concurrent plans independently by plan_id', () => {
    const s = snap([
      planCall(0, 'a1', { plan_id: 'a', title: '计划 A', steps: [{ content: 'A1', status: 'in_progress' }] }),
      planRes(1, 'a1'),
      planCall(2, 'b1', { plan_id: 'b', title: '计划 B', steps: [{ content: 'B1', status: 'pending' }] }),
      planRes(3, 'b1'),
      planCall(4, 'a2', { plan_id: 'a', title: '计划 A', steps: [{ content: 'A1', status: 'completed' }] }),
      planRes(5, 'a2'),
    ]);
    const active = activePlansFrom(s, emptyLive);
    expect(active.map((p) => p.title)).toEqual(['计划 B']);
  });

  it('shows live ACP plan updates and hides them when all steps complete', () => {
    const s = snap([]);
    const liveAcp: Live = {
      active: true,
      parts: [],
      acpPlanArgs: JSON.stringify({
        plan_id: 'acp-plan',
        title: 'Plan',
        steps: [
          { content: '读代码', status: 'completed' },
          { content: '改实现', status: 'in_progress' },
        ],
      }),
    };
    const active = activePlansFrom(s, liveAcp);
    expect(active).toHaveLength(1);
    expect(active[0].title).toBe('执行计划');
    expect(planProgress(active[0].steps)).toEqual({ done: 1, total: 2 });

    const liveAcpDone: Live = {
      active: true,
      parts: [],
      acpPlanArgs: JSON.stringify({
        plan_id: 'acp-plan',
        title: 'Plan',
        steps: [
          { content: '读代码', status: 'completed' },
          { content: '改实现', status: 'completed' },
        ],
      }),
    };
    expect(activePlansFrom(s, liveAcpDone)).toEqual([]);
  });

  it('converts server PlanVO to PlanData for paginated fallback', () => {
    expect(planFromVO({ title: 'Plan', steps: [] })).toBeNull();
    const p = planFromVO({
      title: 'Plan',
      path: '/w/.tachi/plans/a.json',
      content: '说明',
      steps: [
        { content: '第一步', status: 'completed' },
        { content: '第二步', status: 'pending' },
      ],
    });
    expect(p).toEqual({
      key: '/w/.tachi/plans/a.json',
      title: '执行计划',
      content: '说明',
      steps: [
        { content: '第一步', status: 'completed' },
        { content: '第二步', status: 'pending' },
      ],
    });
  });

  it('uses fallbackPlan only when memory has no plan (avoids flicker on completion)', () => {
    const diskInProgress = planFromVO({
      title: 'Plan',
      path: '/w/.tachi/plans/a.json',
      steps: [{ content: '第一步', status: 'in_progress' }],
    });
    // 重连/翻页后内存里没有计划记录 → 用磁盘兜底展示
    expect(resolveActivePlans(snap([]), emptyLive, diskInProgress)).toEqual([diskInProgress]);
    // 实时 ACP 刚把计划全部勾完 → 以内存为准，不闪回旧的磁盘快照
    const liveAcpDone: Live = {
      active: true,
      parts: [],
      acpPlanArgs: JSON.stringify({
        plan_id: 'acp-plan',
        title: 'Plan',
        steps: [{ content: '第一步', status: 'completed' }],
      }),
    };
    expect(resolveActivePlans(snap([]), liveAcpDone, diskInProgress)).toEqual([]);
  });
});
