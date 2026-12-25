import { formatToolCardHeader, toolDisplayName } from './toolLabel';

describe('toolLabel', () => {
  it('translates computer tool names into natural Chinese', () => {
    expect(toolDisplayName('ComputerListWindows', 'list')).toBe('查看窗口列表');
    expect(toolDisplayName('ComputerSnapshot', 'window 42 (screenshot)')).toBe('截取窗口画面');
    expect(toolDisplayName('ComputerSnapshot', 'window 42 (tree)')).toBe('读取窗口结构');
    expect(toolDisplayName('ComputerLaunchApp', 'Google Chrome')).toBe('启动应用');
    expect(toolDisplayName('ComputerAct', 'click ×2')).toBe('操作窗口');
    expect(toolDisplayName('ComputerHandoff', '请扫码登录')).toBe('请求接管');
    expect(toolDisplayName('Bash', 'ls')).toBe('Bash');
  });

  it('formats ComputerAct args into concise Chinese action steps', () => {
    const args = JSON.stringify({
      window_id: 10,
      actions: [
        { type: 'click', x: 100, y: 200 },
        { type: 'type', text: 'about lai' },
        { type: 'key', key: 'Return' },
      ],
    });
    expect(formatToolCardHeader('ComputerAct', 'click ×3', args)).toEqual({
      displayName: '操作窗口',
      summary: '点击 → 输入「about lai」 → 按 Return',
    });

    // Fallback when args haven't arrived yet
    expect(formatToolCardHeader('ComputerAct', 'click ×3')).toEqual({
      displayName: '操作窗口',
      summary: '点击等 3 步',
    });

    // Snapshot & list summaries drop redundant English tokens
    expect(formatToolCardHeader('ComputerListWindows', 'list')).toEqual({
      displayName: '查看窗口列表',
      summary: '',
    });
    expect(formatToolCardHeader('ComputerSnapshot', 'window 108 (screenshot)')).toEqual({
      displayName: '截取窗口画面',
      summary: '窗口 #108',
    });
    expect(formatToolCardHeader('ComputerSnapshot', 'tree')).toEqual({
      displayName: '读取窗口结构',
      summary: '',
    });
  });
});
