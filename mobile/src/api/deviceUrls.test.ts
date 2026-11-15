import {
  addressList,
  addAddress,
  editAddress,
  mergeServerUrls,
  parseManualAddress,
  removeAddress,
  type AddressBook,
} from './deviceUrls';

/** 一台电脑的典型地址簿：局域网 + Tailscale，和配对时那台机器报的一样 */
const book = (): AddressBook => ({
  baseUrl: 'http://192.168.1.5:8787',
  urls: ['http://192.168.1.5:8787', 'http://100.64.1.2:8787'],
});

describe('parseManualAddress —— 手输的地址整理成能照着试的形状', () => {
  it('没写 scheme 就补 http://', () => {
    expect(parseManualAddress(' 192.168.1.6:8787 ')).toBe('http://192.168.1.6:8787');
  });

  it('去掉尾部斜杠，https 原样留着', () => {
    expect(parseManualAddress('http://nas.local:8787//')).toBe('http://nas.local:8787');
    expect(parseManualAddress('https://x.example:8443')).toBe('https://x.example:8443');
  });

  it('带路径、空串、怪 scheme 都不收', () => {
    expect(parseManualAddress('http://a:1/v1')).toBeNull();
    expect(parseManualAddress('   ')).toBeNull();
    expect(parseManualAddress('ftp://a')).toBeNull();
  });
});

describe('addressList —— 读者看到的就是连接逻辑要试的', () => {
  it('老数据只有 baseUrl 时也有一条', () => {
    expect(addressList({ baseUrl: 'http://a:1' })).toEqual(['http://a:1']);
  });

  it('在用的那条排第一，自己加的也算进来', () => {
    const b = { ...book(), baseUrl: 'http://100.64.1.2:8787', custom: ['http://nas.example:8787'] };
    expect(addressList(b)).toEqual([
      'http://100.64.1.2:8787',
      'http://192.168.1.5:8787',
      'http://nas.example:8787',
    ]);
  });

  it('删掉的地址不再出现，但在用的那条永远留着', () => {
    const b = { ...book(), hidden: ['http://100.64.1.2:8787', 'http://192.168.1.5:8787'] };
    expect(addressList(b)).toEqual(['http://192.168.1.5:8787']);
  });
});

describe('addAddress', () => {
  it('记进 custom，并给出要试的那条', () => {
    const r = addAddress(book(), 'nas.example:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.custom).toEqual(['http://nas.example:8787']);
    expect(r.probe).toBe('http://nas.example:8787');
  });

  it('已经有了就不重复加', () => {
    expect(addAddress(book(), 'http://192.168.1.5:8787')).toHaveProperty('error');
  });

  it('之前删过、现在又加回来：撤回那条「别再列出来」的记录', () => {
    const b = { ...book(), hidden: ['http://nas.example:8787'] };
    const r = addAddress(b, 'nas.example:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.hidden).toBeUndefined();
    expect(addressList(r.book)).toContain('http://nas.example:8787');
  });

  it('形状不对时说一句，而不是存下一条永远连不上的地址', () => {
    expect(addAddress(book(), 'a/b')).toHaveProperty('error');
  });

  it('合并结果写回 urls —— 连接那一路只看这个字段', () => {
    const r = addAddress(book(), 'nas.example:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.urls).toContain('http://nas.example:8787');
  });
});

describe('editAddress', () => {
  it('改服务端报的那条：新地址记进 custom，旧的藏起来', () => {
    const r = editAddress(book(), 'http://192.168.1.5:8787', '192.168.1.6:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.custom).toEqual(['http://192.168.1.6:8787']);
    expect(r.book.hidden).toEqual(['http://192.168.1.5:8787']);
    expect(r.probe).toBe('http://192.168.1.6:8787');
    // 旧的不该再出现在「照着试」的那份里，新的必须在
    expect(r.book.urls).toContain('http://192.168.1.6:8787');
    expect(r.book.urls).not.toContain('http://192.168.1.5:8787');
  });

  it('改自己加的那条：原地替换，旧的不需要藏（它本来就不在服务端那份里）', () => {
    const b = { ...book(), custom: ['http://nas.example:8787'] };
    const r = editAddress(b, 'http://nas.example:8787', 'http://nas2.example:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.custom).toEqual(['http://nas2.example:8787']);
    expect(r.book.hidden ?? []).not.toContain('http://nas.example:8787');
  });

  it('改的正好是在用的那条：baseUrl 跟着换（否则这台电脑就没有入口了）', () => {
    const r = editAddress(book(), 'http://192.168.1.5:8787', 'http://192.168.1.6:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.baseUrl).toBe('http://192.168.1.6:8787');
  });

  it('改成列表里已有的那条：不认', () => {
    expect(editAddress(book(), 'http://192.168.1.5:8787', 'http://100.64.1.2:8787')).toHaveProperty('error');
  });

  it('没改（同一串）什么都不发生，也不再探测', () => {
    const r = editAddress(book(), 'http://192.168.1.5:8787', 'http://192.168.1.5:8787/');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.custom).toBeUndefined();
    expect(r.probe).toBeUndefined();
  });
});

describe('removeAddress', () => {
  it('删掉之后不会再被服务端 ping 带回来', () => {
    const r = removeAddress(book(), 'http://100.64.1.2:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.hidden).toContain('http://100.64.1.2:8787');
    expect(addressList(r.book)).toEqual(['http://192.168.1.5:8787']);
  });

  it('删的正好是在用的那条：换到剩下的一条', () => {
    const r = removeAddress(book(), 'http://192.168.1.5:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.baseUrl).toBe('http://100.64.1.2:8787');
  });

  it('最后一条不能删', () => {
    const one = { baseUrl: 'http://a:1', urls: ['http://a:1'] };
    expect(removeAddress(one, 'http://a:1')).toHaveProperty('error');
  });

  it('删自己加的那条：从 custom 里拿掉', () => {
    const b = { ...book(), custom: ['http://nas.example:8787'] };
    const r = removeAddress(b, 'http://nas.example:8787');
    if ('error' in r) throw new Error(r.error);
    expect(r.book.custom).toBeUndefined();
  });
});

describe('mergeServerUrls —— 服务端重报地址表时，手改的那几条不能被冲掉', () => {
  it('服务端那份 + 自己加的，并且在用的那条排第一', () => {
    const b = { ...book(), custom: ['http://nas.example:8787'], hidden: ['http://100.64.1.2:8787'] };
    const merged = mergeServerUrls(b, ['http://192.168.1.9:8787', 'http://100.64.1.2:8787', 'http://192.168.1.5:8787']);
    expect(addressList(merged)).toEqual([
      'http://192.168.1.5:8787',
      'http://192.168.1.9:8787',
      'http://nas.example:8787',
    ]);
    // 记忆本身要留着，下一次 ping 还要用它
    expect(merged.custom).toEqual(['http://nas.example:8787']);
    expect(merged.hidden).toEqual(['http://100.64.1.2:8787']);
  });
});
