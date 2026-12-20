/**
 * 文件名 → 语法高亮的语言名（prism 用的那种：`go`、`tsx`、`yaml` …）。
 *
 * 认不出的后缀返回空串，调用方按纯文本显示（不高亮，也不会报错）。
 * 和 `fileKind.ts` 的 `previewMimeType` 不冲突：那边决定「怎么显示」（图片 / markdown /
 * 文本 / 手机打不开），这边只决定「文本要不要上色、按哪种语言上色」。
 */
const LANG_BY_EXT: Record<string, string> = {
  '.go': 'go',
  '.ts': 'typescript',
  '.mts': 'typescript',
  '.cts': 'typescript',
  '.d.ts': 'typescript',
  '.tsx': 'tsx',
  '.js': 'javascript',
  '.mjs': 'javascript',
  '.cjs': 'javascript',
  '.jsx': 'jsx',
  '.json': 'json',
  '.jsonc': 'json',
  '.yml': 'yaml',
  '.yaml': 'yaml',
  '.toml': 'toml',
  '.sh': 'bash',
  '.bash': 'bash',
  '.zsh': 'bash',
  '.py': 'python',
  '.rs': 'rust',
  '.java': 'java',
  '.kt': 'kotlin',
  '.kts': 'kotlin',
  '.swift': 'swift',
  '.c': 'c',
  '.h': 'c',
  '.cc': 'cpp',
  '.cpp': 'cpp',
  '.cxx': 'cpp',
  '.hpp': 'cpp',
  '.rb': 'ruby',
  '.php': 'php',
  '.css': 'css',
  '.scss': 'css',
  '.html': 'markup',
  '.htm': 'markup',
  '.xml': 'markup',
  '.svg': 'markup',
  '.sql': 'sql',
  '.graphql': 'graphql',
  '.gql': 'graphql',
  '.md': 'markdown',
  '.markdown': 'markdown',
  '.diff': 'diff',
  '.patch': 'diff',
  '.ini': 'ini',
  '.conf': 'ini',
  '.cfg': 'ini',
  '.mk': 'makefile',
  '.dockerfile': 'docker',
};

/** 没有后缀、但整份文件就是一种语言的常见名字 */
const LANG_BY_NAME: Record<string, string> = {
  dockerfile: 'docker',
  makefile: 'makefile',
  gnumakefile: 'makefile',
  'cmakelists.txt': 'makefile',
};

export function codeLanguage(name: string): string {
  const lower = name.toLowerCase();
  const base = lower.slice(lower.lastIndexOf('/') + 1);
  if (LANG_BY_NAME[base]) return LANG_BY_NAME[base];
  const dot = base.lastIndexOf('.');
  if (dot <= 0) return '';
  return LANG_BY_EXT[base.slice(dot)] ?? '';
}
