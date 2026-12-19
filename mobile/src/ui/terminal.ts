import type { TerminalEntry } from '../api/types';

const SHELL_NAMES = new Set([
  'zsh', 'bash', 'sh', 'fish', 'dash', 'csh', 'tcsh', 'ksh', 'nu', 'login',
]);
const AUTO_BASH_NAME_RE = /^bash-\d+$/;

export const MAX_AI_QUOTE_LINES = 100;
export const MAX_AI_QUOTE_CHARS = 6000;
export const MIN_TERM_FONT_SIZE = 9;
export const MAX_TERM_FONT_SIZE = 18;
export const DEFAULT_TERM_FONT_SIZE = 12;

// Zero-width space kept inside the hidden TextInput so Backspace always fires
// onChangeText('') on both iOS and Android even when the field looks empty.
export const INPUT_SENTINEL = '\u200b';

export const QUICK_KEYS: { label: string; seq?: string; ctrlToggle?: boolean }[] = [
  { label: 'Esc', seq: '\x1b' },
  { label: 'Tab', seq: '\t' },
  { label: 'Ctrl', ctrlToggle: true },
  { label: '↑', seq: '\x1b[A' },
  { label: '↓', seq: '\x1b[B' },
  { label: '←', seq: '\x1b[D' },
  { label: '→', seq: '\x1b[C' },
  { label: '^C', seq: '\x03' },
  { label: '^D', seq: '\x04' },
  { label: '^L', seq: '\x0c' },
];

export function clampTerminalFontSize(size: number): number {
  if (!Number.isFinite(size)) return DEFAULT_TERM_FONT_SIZE;
  return Math.max(MIN_TERM_FONT_SIZE, Math.min(MAX_TERM_FONT_SIZE, Math.round(size)));
}

export function diffTerminalInput(
  prev: string,
  next: string,
): { backspaces: number; inserted: string; needsReset: boolean } {
  if (next.length === 0) {
    const realPrev = Array.from(prev.split(INPUT_SENTINEL).join(''));
    return {
      backspaces: realPrev.length > 0 ? realPrev.length : 1,
      inserted: '',
      needsReset: true,
    };
  }
  const cleanPrev = Array.from(prev.split(INPUT_SENTINEL).join(''));
  const cleanNext = Array.from(next.split(INPUT_SENTINEL).join(''));
  let i = 0;
  const minLen = Math.min(cleanPrev.length, cleanNext.length);
  while (i < minLen && cleanPrev[i] === cleanNext[i]) i += 1;
  return {
    backspaces: cleanPrev.length - i,
    inserted: cleanNext.slice(i).join(''),
    needsReset: false,
  };
}

function isShellProcess(name: string): boolean {
  const clean = name.trim().replace(/^-/, '').toLowerCase();
  return !clean || SHELL_NAMES.has(clean);
}

export function terminalTabLabel(
  entry: Pick<TerminalEntry, 'name' | 'kind' | 'running' | 'foreground' | 'title' | 'command'>,
): string {
  const fg = (entry.foreground || '').trim();
  const title = (entry.title || '').trim();
  if (entry.kind === 'shell') {
    if (entry.running && fg && !isShellProcess(fg)) return title || fg;
    return entry.name;
  }
  if (AUTO_BASH_NAME_RE.test(entry.name)) {
    if (entry.running && fg && !isShellProcess(fg)) return title || fg;
    const short = (entry.command || '').trim().split('\n', 1)[0]?.trim() || '';
    return title || (short.length > 20 ? `${short.slice(0, 19)}…` : short) || entry.name;
  }
  return entry.name;
}

export function trimTerminalQuote(plain: string): string {
  const trimmed = plain.replace(/\s+$/, '');
  if (!trimmed) return '';
  const lines = trimmed.split('\n');
  let out = lines.length > MAX_AI_QUOTE_LINES ? lines.slice(-MAX_AI_QUOTE_LINES).join('\n') : trimmed;
  if (out.length > MAX_AI_QUOTE_CHARS) out = out.slice(-MAX_AI_QUOTE_CHARS);
  return out;
}
