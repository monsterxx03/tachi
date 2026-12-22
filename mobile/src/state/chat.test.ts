import { Platform } from 'react-native';
import { ApiError, normalizeSnapshot } from '../api/client';
import type { Snapshot } from '../api/types';
import { applyEvent, emptyChat, messageOfError, type ChatState } from './chat';

/** 一份最小的快照；要什么字段就在参数里覆盖 */
function snap(partial: Partial<Snapshot> = {}): Snapshot {
  return {
    session: {
      id: 's1',
      title: '清理构建目录',
      updatedAt: '刚刚',
      running: false,
      waiting: '',
      readOnly: false,
      heldByTask: false,
    },
    messages: [],
    hasMore: false,
    state: { status: 'idle', label: '空闲', detail: '', waiting: '' },
    asks: [],
    model: 'Alpha 4.5',
    skipApproval: false,
    notifyOff: false,
    workspace: { primary: '~/repos/tachi', additional: [] },
    usage: { cost: 0.12 },
    context: { estimate: 100, window: 1000, parts: [] },
    attachments: [],
    ...partial,
  };
}

function withSnapshot(partial: Partial<Snapshot> = {}): ChatState {
  return { snapshot: snap(partial), live: emptyChat.live, btw: [], notices: [], terminalVersion: 0 };
}

describe('applyEvent —— 增量怎么落到界面上', () => {
  it('text 是一段段接起来的，不是替换；同类合并成一段', () => {
    let st = withSnapshot();
    st = applyEvent(st, { type: 'text', text: '你' }, 'mobile').state;
    st = applyEvent(st, { type: 'text', text: '好' }, 'mobile').state;
    expect(st.live.parts).toEqual([{ type: 'text', text: '你好' }]);
    expect(st.live.active).toBe(true);
  });

  // /btw 旁注：一条自己的流。它不进 live、不进 snapshot，而且在切会话后就消失
  // （桌面什么都不写 —— 那就是便签的意思）。
  it('/btw 旁注自己汇总成一条，不碰这一轮和对话', () => {
    let st = withSnapshot();
    st = applyEvent(st, { type: 'btw', btwId: 7, kind: 'start', question: '为什么这样写？' }, 'mobile').state;
    st = applyEvent(st, { type: 'btw', btwId: 7, kind: 'tool', line: 'ReadFile a.go' }, 'mobile').state;
    st = applyEvent(st, { type: 'btw', btwId: 7, kind: 'text', text: '因为锁' }, 'mobile').state;
    st = applyEvent(st, { type: 'btw', btwId: 7, kind: 'text', text: '要一起拿。' }, 'mobile').state;
    st = applyEvent(st, { type: 'btw', btwId: 7, kind: 'done' }, 'mobile').state;

    expect(st.btw).toEqual([
      { btwId: 7, question: '为什么这样写？', text: '因为锁要一起拿。', tools: ['ReadFile a.go'], running: false },
    ]);
    expect(st.live.parts).toEqual([]);
    expect(st.snapshot?.messages.length).toBe(0);
  });

  it('换一段会话，旁注跟着没了', () => {
    let st = withSnapshot({ session: { ...snap().session, id: 's1' } });
    st = applyEvent(st, { type: 'btw', btwId: 1, kind: 'start', question: 'q' }, 'mobile').state;
    st = applyEvent(st, { type: 'snapshot', snapshot: snap({ session: { ...snap().session, id: 's2' } }) }, 'mobile').state;
    expect(st.btw).toEqual([]);
  });

  it('一轮里写一段、调工具、再写一段：三段各自留在自己的位置上', () => {
    let st = withSnapshot();
    st = applyEvent(st, { type: 'text', text: '我先看看' }, 'mobile').state;
    st = applyEvent(st, { type: 'tool_start', toolId: 't1', toolName: 'Read', title: 'a.go' }, 'mobile').state;
    st = applyEvent(st, { type: 'tool_result', toolId: 't1', isError: false, result: 'ok', truncated: false }, 'mobile').state;
    st = applyEvent(st, { type: 'text', text: '看完了' }, 'mobile').state;

    // 顺序就是发生的顺序：文字没有全被并成一段，工具（含它的结果）夹在中间
    expect(st.live.parts.map((p) => p.type)).toEqual(['text', 'tool', 'text']);
    const tool = st.live.parts[1];
    expect(tool.type === 'tool' && tool.tool.result).toBe('ok');
  });

  it('snapshot 一来就换掉整份，并把活气泡清空', () => {
    const st = applyEvent(
      { ...withSnapshot(), live: { active: true, parts: [{ type: 'text', text: '半句话' }] } },
      { type: 'snapshot', snapshot: snap({ messages: [{ index: 0, role: 'user', content: '喂' }] }) },
      'mobile',
    ).state;
    expect(st.snapshot?.messages).toHaveLength(1);
    expect(st.live.parts).toEqual([]);
    expect(st.live.active).toBe(false);
  });

  it('一轮结束、出错、跟不上，都要重读快照（记录才是权威）', () => {
    for (const ev of [
      { type: 'turn', end: 'complete', durationMs: 1, iterations: 1 },
      { type: 'error', message: 'boom', interrupted: false },
      { type: 'idle', end: 'complete' },
      { type: 'lagged' },
    ] as const) {
      const { needsReload } = applyEvent(withSnapshot(), ev, 'mobile');
      expect(needsReload).toBe(true);
    }
  });

  it('待答项出现或消失，也要重读快照（它带着 asks）', () => {
    const ask = {
      type: 'ask' as const,
      ask: { kind: 'permission' as const, toolId: 't1', toolName: 'Bash', permissionKind: 'bash' as const, preview: '$ rm -rf x' },
    };
    expect(applyEvent(withSnapshot(), ask, 'mobile').needsReload).toBe(true);
    expect(applyEvent(withSnapshot(), { type: 'ask_answered', toolId: 't1' }, 'mobile').needsReload).toBe(true);
  });

  it('自己发的那条不重复画，另一块屏发的要画出来', () => {
    const mine = applyEvent(
      withSnapshot(),
      { type: 'user_message', text: '我说的', steer: false, origin: 'mobile' },
      'mobile',
    ).state;
    expect(mine.snapshot?.messages).toHaveLength(0);

    const other = applyEvent(
      withSnapshot(),
      { type: 'user_message', text: '桌面说的', steer: false, origin: 'desktop' },
      'mobile',
    ).state;
    expect(other.snapshot?.messages).toHaveLength(1);
    expect(other.snapshot?.messages[0].content).toBe('桌面说的');
  });

  it('两个会话开关被另一块屏改了，这边立刻跟着变（不用等重读）', () => {
    const st = applyEvent(
      withSnapshot(),
      { type: 'session_prefs', provider: 'smoke-alt', skipApproval: true, notifyOff: false },
      'mobile',
    ).state;
    expect(st.snapshot?.model).toBe('smoke-alt');
    expect(st.snapshot?.skipApproval).toBe(true);
  });

  it('工具结果补在它自己的那条调用上，不会新起一条', () => {
    let st = withSnapshot();
    st = applyEvent(st, { type: 'tool_start', toolId: 't1', toolName: 'Bash', title: 'du -sh build' }, 'mobile').state;
    st = applyEvent(st, { type: 'tool_start', toolId: 't2', toolName: 'Grep', title: 'login' }, 'mobile').state;
    st = applyEvent(st, { type: 'tool_result', toolId: 't1', isError: false, result: '328M', truncated: false }, 'mobile').state;

    const tools = st.live.parts.flatMap((p) => (p.type === 'tool' ? [p.tool] : []));
    expect(tools).toHaveLength(2);
    expect(tools[0].result).toBe('328M');
    expect(tools[1].result).toBeUndefined();
  });

  it('state 事件决定那句「在跑」是亮还是灭', () => {
    const working = applyEvent(
      withSnapshot(),
      { type: 'state', state: { status: 'working', label: '在跑', detail: '', waiting: '' } },
      'mobile',
    ).state;
    expect(working.snapshot?.session.running).toBe(true);

    // 等着你回答 = 没在跑，但确实停在那里
    const waiting = applyEvent(
      withSnapshot(),
      { type: 'state', state: { status: 'waiting', label: '等你回答', detail: '', waiting: '等待你的回答' } },
      'mobile',
    ).state;
    expect(waiting.snapshot?.session.running).toBe(false);
    expect(waiting.snapshot?.session.waiting).toBe('等待你的回答');
  });

  it('还没打开任何会话时收到事件，不会把界面弄崩', () => {
    const { state } = applyEvent(emptyChat, { type: 'text', text: '喂' }, 'mobile');
    expect(state.snapshot).toBeNull();
  });
});

describe('messageOfError —— 服务端拒绝的原因要原样变成人话', () => {
  it('协议里那几句各自有对应', () => {
    expect(messageOfError(new ApiError(401, 'unauthorized'))).toBe('令牌已失效，请在电脑上重新配对');
    expect(messageOfError(new ApiError(404, 'no_session'))).toBe('这段对话已经不在了');
    expect(messageOfError(new ApiError(409, 'turn_running'))).toBe('它正在跑；插话或打断？');
    expect(messageOfError(new ApiError(409, 'no_such_pending_request'))).toBe('已经在别处回答过了');
    expect(messageOfError(new ApiError(409, 'agent_unavailable'))).toBe('这台电脑还没配好模型，先在电脑上配置');
    expect(messageOfError(new ApiError(409, 'read_only'))).toBe('这段对话由别的任务占用');
    // 手机发命令这条路（issue #87）：不认识的命令、只在电脑上有输出的命令、起不来的命令
    expect(messageOfError(new ApiError(400, 'unknown_command'))).toBe('没有这个命令');
    expect(messageOfError(new ApiError(409, 'command_desktop_only'))).toBe('这类命令要在电脑上运行');
    expect(messageOfError(new ApiError(409, 'command_refused'))).toBe('这条命令没能执行，在电脑上试试');
  });

  it('没见过的码也要说得出话，不能是空白', () => {
    expect(messageOfError(new ApiError(500, 'weird'))).toContain('weird');
  });

  it('连不上和上面那些不是一回事', () => {
    const text = messageOfError(new TypeError('Network request failed'));
    expect(text.startsWith('连不上电脑')).toBe(true);
    // iOS 多一种「看起来一样」的原因：本地网络权限被拒。那句话必须把它说出来，
    // 否则读者只会去检查 Wi-Fi 和那台电脑。
    if (Platform.OS === 'ios') expect(text).toContain('本地网络权限');
  });
});

describe('normalizeSnapshot —— 空数组不能变 null', () => {
  it('null 收成空数组（服务端少写一次初始化，崩的是这里）', () => {
    const raw = {
      ...snap(),
      messages: null,
      asks: null,
      attachments: null,
      workspace: { primary: '~', additional: null },
      context: { estimate: 1, window: 2, parts: null },
    } as unknown as Snapshot;

    const fixed = normalizeSnapshot(raw);
    expect(fixed.messages).toEqual([]);
    expect(fixed.asks).toEqual([]);
    expect(fixed.attachments).toEqual([]);
    expect(fixed.workspace.additional).toEqual([]);
    expect(fixed.context.parts).toEqual([]);
  });
});

describe('applyEvent —— 即时命令输出不因快照重读而消失', () => {
  it('未落盘的纯文本命令输出（如 /skill list）在同会话快照刷新后保留为便签，切换会话时清空', () => {
    let st = applyEvent(emptyChat, { type: 'snapshot', snapshot: snap({ state: { status: 'busy', label: '执行', detail: '/skill', waiting: '' } }) }, 'mobile').state;
    st = applyEvent(st, { type: 'text', text: '可用技能：pdf-reader' }, 'mobile').state;
    // 同会话重读快照，磁盘消息里没有这段输出 -> 保留为便签
    st = applyEvent(st, { type: 'snapshot', snapshot: snap() }, 'mobile').state;
    expect(st.notices).toHaveLength(1);
    expect(st.notices[0].title).toBe('/skill');
    expect(st.notices[0].text).toBe('可用技能：pdf-reader');

    // 切换到另一段会话 -> 清空便签
    const other = snap();
    other.session = { ...other.session, id: 's2' };
    st = applyEvent(st, { type: 'snapshot', snapshot: other }, 'mobile').state;
    expect(st.notices).toHaveLength(0);
  });

  it('正在写的回复碰上中途快照（解锁 / 重连重读）不当命令输出，实时内容留着', () => {
    const liveSession = { ...snap().session, running: true };
    let st = applyEvent(emptyChat, { type: 'snapshot', snapshot: snap({ session: liveSession }) }, 'mobile').state;
    st = applyEvent(st, { type: 'text', text: '第一段，还在写' }, 'mobile').state;
    // 这一轮还没写完，快照里只有历史 —— 实时内容不丢，也不挂便签
    st = applyEvent(st, { type: 'snapshot', snapshot: snap({ session: liveSession }) }, 'mobile').state;
    expect(st.notices).toHaveLength(0);
    expect(st.live.parts).toEqual([{ type: 'text', text: '第一段，还在写' }]);
    // 写完落盘：快照里有了同一段话，实时内容清掉，仍然没有便签
    const done = snap({ messages: [{ index: 1, role: 'assistant', content: '第一段，还在写' }] });
    st = applyEvent(st, { type: 'snapshot', snapshot: done }, 'mobile').state;
    expect(st.notices).toHaveLength(0);
    expect(st.live.parts).toEqual([]);
  });

  it('流式文字和落盘内容只差空白时算同一段，不挂便签', () => {
    const liveSession = { ...snap().session, running: true };
    let st = applyEvent(emptyChat, { type: 'snapshot', snapshot: snap({ session: liveSession }) }, 'mobile').state;
    st = applyEvent(st, { type: 'text', text: '第一行\n\n第二行' }, 'mobile').state;
    const done = snap({ messages: [{ index: 1, role: 'assistant', content: '第一行\n第二行' }] });
    st = applyEvent(st, { type: 'snapshot', snapshot: done }, 'mobile').state;
    expect(st.notices).toHaveLength(0);
  });

  it('oneoff /commit 结束事件会显示结果便签（忽略 start）', () => {
    let st = applyEvent(emptyChat, { type: 'snapshot', snapshot: snap() }, 'mobile').state;
    st = applyEvent(st, { type: 'oneoff', kind: 'commit', phase: 'start' }, 'mobile').state;
    expect(st.notices).toHaveLength(0);

    st = applyEvent(st, {
      type: 'oneoff',
      kind: 'commit',
      phase: 'end',
      commit: { committed: true, hash: 'abc1234', subject: 'fix: mobile commit' },
    }, 'mobile').state;
    expect(st.notices).toHaveLength(1);
    expect(st.notices[0].title).toBe('/commit');
    expect(st.notices[0].text).toBe('已提交 abc1234 · fix: mobile commit');

    st = applyEvent(st, {
      type: 'oneoff',
      kind: 'commit',
      phase: 'end',
      commit: { committed: false },
    }, 'mobile').state;
    expect(st.notices[1].text).toContain('没有产生新提交');

    st = applyEvent(st, {
      type: 'oneoff',
      kind: 'commit',
      phase: 'error',
      interrupted: true,
    }, 'mobile').state;
    expect(st.notices[2].text).toBe('提交已停止');
  });

  it('terminals_changed 会递增 terminalVersion，切会话归零', () => {
    let st = applyEvent(emptyChat, { type: 'snapshot', snapshot: snap() }, 'mobile').state;
    expect(st.terminalVersion).toBe(0);
    st = applyEvent(st, { type: 'terminals_changed', name: 'dev-server' }, 'mobile').state;
    expect(st.terminalVersion).toBe(1);
    st = applyEvent(st, { type: 'snapshot', snapshot: snap() }, 'mobile').state;
    expect(st.terminalVersion).toBe(1);

    const other = snap();
    other.session = { ...other.session, id: 's2' };
    st = applyEvent(st, { type: 'snapshot', snapshot: other }, 'mobile').state;
    expect(st.terminalVersion).toBe(0);
  });
});
