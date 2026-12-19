/**
 * 把正在流式生成的 Markdown 拆成「已定稿的块」与「正在写的尾巴」。
 *
 * 只有顶层空行之外的安全边界才切分：
 * - 未闭合的代码围栏（``` / ~~~）内绝不切分
 * - 列表延续（有序列表 / 无序列表 / 缩进子项）合并在同一块内，避免编号重排
 * - 这样每来新字时，前面已经写完的段落与代码块引用不变，跳过重复解析与语法高亮
 */
export function splitMarkdownBlocks(text: string): { stable: string[]; tail: string } {
  if (!text) return { stable: [], tail: '' };
  const lines = text.split('\n');
  const blocks: string[] = [];
  let buf: string[] = [];
  let fenceChar = '';
  let fenceLen = 0;

  const isContinuation = (line: string) =>
    /^(\s{2,}|\t)/.test(line) || /^\s*(\d+[.)]|[-*+])\s/.test(line);

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();

    if (!fenceChar) {
      const m = trimmed.match(/^(`{3,}|~{3,})/);
      if (m) {
        fenceChar = m[1][0];
        fenceLen = m[1].length;
      }
    } else {
      const closeRe = fenceChar === '`' ? /^`{3,}\s*$/ : /^~{3,}\s*$/;
      if (closeRe.test(trimmed) && trimmed.replace(/\s+$/, '').length >= fenceLen) {
        fenceChar = '';
        fenceLen = 0;
      }
    }

    if (!fenceChar && trimmed === '') {
      // 往前看下一个非空行：如果是列表延续或缩进内容，保留在同一块
      let nextIdx = i + 1;
      while (nextIdx < lines.length && lines[nextIdx].trim() === '') nextIdx++;
      const hasMore = nextIdx < lines.length;
      if (hasMore && buf.length > 0 && !isContinuation(lines[nextIdx])) {
        const joined = buf.join('\n').trim();
        if (joined) blocks.push(joined);
        buf = [];
        continue;
      }
    }

    buf.push(line);
  }

  const tail = buf.join('\n');
  return { stable: blocks, tail };
}

/**
 * 判断文本是否包含块级 Markdown（列表 / 代码块 / 引用 / 表格 / 标题 / 分隔线）。
 *
 * 在 React Native (Yoga) 里，靠右自适应宽度的用户气泡（`alignSelf: 'flex-end'` + `maxWidth`）
 * 遇到内部含 `flex: 1`（如列表项正文、表格列）或横向滚动的代码块时，会先把气泡压窄到
 * 首行普通段落的宽度，再把列表内容挤成竖条并溢出底边。含块级 Markdown 时直接给气泡
 * 固定最大宽（`width: '82%'`），让 Yoga 像助手消息一样按确定宽度正确换行与算高。
 */
const BLOCK_MD_RE =
  /^\s*(?:[-*+]\s+|\d+[.)]\s+|(?:`{3,}|~{3,})|>|#{1,6}\s+|(?:[-*_]\s*){3,}$|\|?[\s:-]+\|[\s|:-]*$)|^(?: {4}|\t)\S/m;

export function hasBlockMarkdown(text: string): boolean {
  return BLOCK_MD_RE.test(text);
}
