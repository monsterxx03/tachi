import type { SessionSummary } from '../api/types';
import type { AgentPanelRow } from '../api/types';
import { agentRef, candidateNamespaces, matchAgents, matchSessions, queryRef, refAt, refTokenAt, sessionRef, spliceRef } from './refs';

function session(id: string, title: string): SessionSummary {
  return { id, title, updatedAt: '刚刚', running: false, waiting: '', readOnly: false, heldByTask: false };
}

describe('refAt', () => {
  it('finds the reference the caret sits in', () => {
    expect(refAt('看看 @session:abc', 15)).toEqual({ start: 3, query: 'session:abc' });
  });

  it('starts at the beginning of the text too', () => {
    expect(refAt('@session:', 9)).toEqual({ start: 0, query: 'session:' });
  });

  it('reads only up to the caret, not the whole text', () => {
    // caret 是字符之间的位置：5 落在 "sess" 后面，后面的 "ion:abcd" 不算
    expect(refAt('@session:abcd', 5)).toEqual({ start: 0, query: 'sess' });
  });

  it('is null once the caret leaves the reference behind a space', () => {
    expect(refAt('@session:ab tail', 13)).toBeNull();
  });

  it('does not treat an @ glued to a word as a reference', () => {
    // 邮箱里的 @ 不是引用的开头
    expect(refAt('mail a@b.com', 12)).toBeNull();
    expect(refAt('a@b', 2)).toBeNull();
  });

  it('is null when there is no @ at all', () => {
    expect(refAt('普通的一句话', 5)).toBeNull();
    expect(refAt('#session:ab', 11)).toBeNull();
    expect(refAt('', 0)).toBeNull();
  });
});

describe('queryRef', () => {
  it('opens the session list for the session prefix', () => {
    expect(queryRef('session:')).toEqual({ kind: 'sessions', rest: '' });
    expect(queryRef('session:清理')).toEqual({ kind: 'sessions', rest: '清理' });
  });

  it('treats a bare @ and the prefix being typed as candidates', () => {
    expect(queryRef('')).toEqual({ kind: 'candidates' });
    expect(queryRef('s')).toEqual({ kind: 'candidates' });
    expect(queryRef('ag')).toEqual({ kind: 'candidates' });
  });

  it('narrows which groups a half-typed prefix can open', () => {
    // `@` 两组都列；`@a` 只列节点、`@s` 只列会话 —— 打了 `@a` 弹会话列表是错的
    expect(candidateNamespaces('')).toEqual({ sessions: true, agents: true });
    expect(candidateNamespaces('a')).toEqual({ sessions: false, agents: true });
    expect(candidateNamespaces('s')).toEqual({ sessions: true, agents: false });
  });

  it('leaves everything else alone', () => {
    // 手机没有文件搜索：@ 后面不是命名空间的文本不开候选面板
    for (const q of ['include', '123', 'x', 'S:', 'a:', 'agents:nas']) {
      expect(queryRef(q)).toEqual({ kind: 'none' });
    }
  });
});

describe('matchSessions', () => {
  const rows = [session('s1', '清理构建目录'), session('s2', 'Mobile refs'), session('s3', '')];

  it('lists every other conversation for an empty query', () => {
    expect(matchSessions(rows, '', 's9', 10).map((s) => s.id)).toEqual(['s1', 's2', 's3']);
  });

  it('filters by title, case-insensitively, and by id prefix', () => {
    expect(matchSessions(rows, 'MOBILE', 's9', 10).map((s) => s.id)).toEqual(['s2']);
    expect(matchSessions(rows, '清理', 's9', 10).map((s) => s.id)).toEqual(['s1']);
    expect(matchSessions(rows, 's3', 's9', 10).map((s) => s.id)).toEqual(['s3']);
  });

  it('never offers the conversation being written in', () => {
    expect(matchSessions(rows, '', 's1', 10).map((s) => s.id)).toEqual(['s2', 's3']);
  });

  it('stops at the limit', () => {
    expect(matchSessions(rows, '', 's9', 2).map((s) => s.id)).toEqual(['s1', 's2']);
  });
});

describe('refTokenAt', () => {
  it('finds a session or agent reference in running text', () => {
    expect(refTokenAt('看看 @session:abc123 吧', 3)).toEqual({ kind: 'session', id: 'abc123', end: 18 });
    expect(refTokenAt('@agent:9e47c7a3', 0)).toEqual({ kind: 'agent', id: '9e47c7a3', end: 15 });
  });

  it('follows the same boundary rule as the expander', () => {
    expect(refTokenAt('C@session:abc', 1)).toBeNull();
    expect(refTokenAt('foo@agent:abc', 3)).toBeNull();
  });

  it('only recognises the two prefixes with a non-empty id', () => {
    expect(refTokenAt('@include', 0)).toBeNull();
    expect(refTokenAt('@session:', 0)).toBeNull();
    expect(refTokenAt('@agent:', 0)).toBeNull();
    // 旧的 # 写法不再是引用
    expect(refTokenAt('#session:abc', 0)).toBeNull();
  });
});

describe('spliceRef', () => {
  it('replaces what was typed after the mark and leaves the caret after the ref', () => {
    const out = spliceRef('看看 @session:ab 吧', 3, 14, sessionRef('s1'));
    expect(out.value).toBe('看看 @session:s1 吧');
    expect(out.caret).toBe(14);
  });

  it('adds the separating space when text follows immediately', () => {
    const out = spliceRef('@session:ab后面还有字', 0, 11, sessionRef('s1'));
    expect(out.value).toBe('@session:s1 后面还有字');
    expect(out.caret).toBe(12);
  });

  it('adds the trailing space at the end of the text too, so the picker closes', () => {
    const out = spliceRef('@session:', 0, 9, sessionRef('s1'));
    expect(out.value).toBe('@session:s1 ');
    expect(out.caret).toBe(12);
  });
});

describe('queryRef 的 agent: 命名空间', () => {
  it('opens the node list for the agent prefix', () => {
    expect(queryRef('agent:')).toEqual({ kind: 'agents', rest: '' })
    expect(queryRef('agent:9e47')).toEqual({ kind: 'agents', rest: '9e47' })
  })

  it('still opens the session list for session:', () => {
    expect(queryRef('session:清理')).toEqual({ kind: 'sessions', rest: '清理' })
  })
});

describe('matchAgents', () => {
  const row = (id: string, label: string): AgentPanelRow => ({
    name: label || id,
    label,
    id,
    url: 'http://x:8790',
    note: '',
    reach: '可达',
    skills: [],
    err: '',
  });
  const rows = [row('9e47c7a3aaaa', 'nas'), row('db0906d1bbbb', ''), row('', 'unpinned')]

  it('never offers a row this machine holds no identity for', () => {
    // 空的 @agent: 看着像引用、插进去解析不了：宁可没有这一行
    expect(matchAgents(rows, '', 10).map((r) => r.id)).toEqual(['9e47c7a3aaaa', 'db0906d1bbbb'])
  })

  it('filters by label or by identity prefix', () => {
    expect(matchAgents(rows, 'NAS', 10).map((r) => r.id)).toEqual(['9e47c7a3aaaa'])
    expect(matchAgents(rows, 'db09', 10).map((r) => r.id)).toEqual(['db0906d1bbbb'])
  })

  it('renders the reference with the identity, which is what agentref resolves', () => {
    expect(agentRef('9e47c7a3aaaa')).toBe('@agent:9e47c7a3aaaa')
  })
});
