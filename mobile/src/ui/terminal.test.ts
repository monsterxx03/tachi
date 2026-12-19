import {
  INPUT_SENTINEL,
  MAX_AI_QUOTE_CHARS,
  MAX_AI_QUOTE_LINES,
  clampTerminalFontSize,
  diffTerminalInput,
  terminalTabLabel,
  trimTerminalQuote,
} from './terminal';

describe('diffTerminalInput', () => {
  it('appends characters without duplication when buffer grows', () => {
    expect(diffTerminalInput(INPUT_SENTINEL, `${INPUT_SENTINEL}p`)).toEqual({
      backspaces: 0,
      inserted: 'p',
      needsReset: false,
    });
    expect(diffTerminalInput(`${INPUT_SENTINEL}p`, `${INPUT_SENTINEL}pw`)).toEqual({
      backspaces: 0,
      inserted: 'w',
      needsReset: false,
    });
    expect(diffTerminalInput(`${INPUT_SENTINEL}pw`, `${INPUT_SENTINEL}pwd`)).toEqual({
      backspaces: 0,
      inserted: 'd',
      needsReset: false,
    });
  });

  it('sends single backspace when deleting from non-empty buffer', () => {
    expect(diffTerminalInput(`${INPUT_SENTINEL}pwd`, `${INPUT_SENTINEL}pw`)).toEqual({
      backspaces: 1,
      inserted: '',
      needsReset: false,
    });
  });

  it('sends single backspace and requests reset when sentinel is deleted', () => {
    expect(diffTerminalInput(INPUT_SENTINEL, '')).toEqual({
      backspaces: 1,
      inserted: '',
      needsReset: true,
    });
  });

  it('deletes only real characters when clearing full buffer', () => {
    expect(diffTerminalInput(`${INPUT_SENTINEL}pwd`, '')).toEqual({
      backspaces: 3,
      inserted: '',
      needsReset: true,
    });
  });

  it('handles IME/autocorrect replacements via common prefix', () => {
    expect(diffTerminalInput(`${INPUT_SENTINEL}teh`, `${INPUT_SENTINEL}the`)).toEqual({
      backspaces: 2,
      inserted: 'he',
      needsReset: false,
    });
  });

  it('counts unicode code points correctly for emoji', () => {
    expect(diffTerminalInput(`${INPUT_SENTINEL}a😀`, `${INPUT_SENTINEL}a`)).toEqual({
      backspaces: 1,
      inserted: '',
      needsReset: false,
    });
  });

  it('treats sentinel restore echo as a no-op', () => {
    expect(diffTerminalInput('', INPUT_SENTINEL)).toEqual({
      backspaces: 0,
      inserted: '',
      needsReset: false,
    });
  });
});

describe('terminalTabLabel', () => {
  it('shows shell name when idle or running a shell process', () => {
    expect(
      terminalTabLabel({ name: 'shell-1', kind: 'shell', running: true, foreground: '-zsh', command: 'zsh' }),
    ).toBe('shell-1');
  });

  it('shows foreground process or title when running non-shell in shell tab', () => {
    expect(
      terminalTabLabel({ name: 'shell-1', kind: 'shell', running: true, foreground: 'vim', command: 'zsh' }),
    ).toBe('vim');
    expect(
      terminalTabLabel({
        name: 'shell-1',
        kind: 'shell',
        running: true,
        foreground: 'node',
        title: 'vite dev',
        command: 'zsh',
      }),
    ).toBe('vite dev');
  });

  it('shortens auto-generated bash task names', () => {
    expect(
      terminalTabLabel({
        name: 'bash-12',
        kind: 'task',
        running: false,
        command: 'pnpm --filter desktop run build-something-long\necho done',
      }),
    ).toBe('pnpm --filter deskt…');
  });
});

describe('trimTerminalQuote', () => {
  it('trims trailing whitespace and limits line count and chars', () => {
    expect(trimTerminalQuote('  \n\n')).toBe('');
    const manyLines = Array.from({ length: MAX_AI_QUOTE_LINES + 25 }, (_, i) => `line-${i}`).join('\n');
    const trimmed = trimTerminalQuote(manyLines);
    expect(trimmed.split('\n')).toHaveLength(MAX_AI_QUOTE_LINES);
    expect(trimmed.startsWith('line-25')).toBe(true);

    const huge = 'x'.repeat(MAX_AI_QUOTE_CHARS + 100);
    expect(trimTerminalQuote(huge)).toHaveLength(MAX_AI_QUOTE_CHARS);
  });
});

describe('clampTerminalFontSize', () => {
  it('clamps out-of-range and invalid sizes', () => {
    expect(clampTerminalFontSize(4)).toBe(9);
    expect(clampTerminalFontSize(30)).toBe(18);
    expect(clampTerminalFontSize(NaN)).toBe(12);
    expect(clampTerminalFontSize(13.6)).toBe(14);
  });
});
