import { Feather } from '@expo/vector-icons';
import MarkdownView, {
  createMarkdownIt,
  type MarkdownStyleMap,
  type RenderRules,
} from '@ronradtke/react-native-markdown-display';
import { createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { Pressable, StyleSheet, Text as RNText, View, type TextProps } from 'react-native';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT, type ThemeTokens } from '../theme/tokens';
import { copyText } from './clipboard';
import { HighlightedCode } from './CodeHighlight';
import { hapticSuccess } from './haptics';
import { splitMarkdownBlocks } from './markdownSplit';
import { refTokenAt } from './refs';
import { Mermaid } from './Mermaid';

/**
 * 所有正文节点均支持原生选区（Android/iOS 可拖选择柄只复制局部）。
 */
function SelectableText(props: TextProps) {
  return <RNText selectable {...props} />;
}

/**
 * 围栏代码块：独立 memo 组件，带一键复制按钮与暖色语法高亮。
 * 只在 code / lang / theme 变化时重新高亮。
 */
const CodeBlock = memo(function CodeBlock({
  code,
  lang,
  t,
  styles,
}: {
  code: string;
  lang: string;
  t: ThemeTokens;
  styles: Record<string, any>;
}) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, []);

  const onCopy = useCallback(() => {
    void copyText(code).then((ok) => {
      if (!ok) return;
      hapticSuccess();
      setCopied(true);
      if (timerRef.current) clearTimeout(timerRef.current);
      timerRef.current = setTimeout(() => setCopied(false), 1600);
    });
  }, [code]);

  return (
    <View style={styles._VIEW_SAFE_fence}>
      <View style={[styles._VIEW_SAFE_fence_header, codeStyles.headerRow]}>
        <RNText style={styles.fence_language_label} numberOfLines={1}>
          {lang || 'code'}
        </RNText>
        <Pressable
          onPress={onCopy}
          hitSlop={8}
          accessibilityRole="button"
          accessibilityLabel="复制代码"
          style={({ pressed }) => [
            codeStyles.copyBtn,
            pressed && { backgroundColor: t.washStrong },
          ]}
        >
          <Feather
            name={copied ? 'check' : 'copy'}
            size={12}
            color={copied ? t.green : t.faint}
          />
          <RNText style={[codeStyles.copyText, { color: copied ? t.green : t.faint }]}>
            {copied ? '已复制' : '复制'}
          </RNText>
        </Pressable>
      </View>
      <HighlightedCode code={code} lang={lang} t={t} />
    </View>
  );
});

function rulesOf(t: ThemeTokens): RenderRules {
  return {
    fence: (node, _children, _parent, styles) => {
      const lang =
        typeof node.sourceInfo === 'string' ? (node.sourceInfo.trim().split(/\s+/)[0] ?? '') : '';
      if (lang === 'mermaid') return <Mermaid key={node.key} source={node.content.trim()} />;
      const code = node.content.replace(/\n$/, '');
      return (
        <CodeBlock
          key={node.key}
          code={code}
          lang={lang}
          t={t}
          styles={styles}
        />
      );
    },
  };
}

const codeStyles = StyleSheet.create({
  headerRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
  },
  copyBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 6,
    paddingVertical: 2,
    borderRadius: 5,
  },
  copyText: { fontSize: 11 },
});

function styleOf(t: ThemeTokens, color: string, inUser?: boolean, wide?: boolean): MarkdownStyleMap {
  const mono = { fontFamily: MONO_FONT };
  const heading = (size: number) => ({
    color: t.title,
    fontSize: size,
    fontWeight: '700' as const,
    marginTop: 12,
    marginBottom: 5,
  });
  return {
    body: { color, fontSize: 15, lineHeight: 25 },
    text: { color },
    paragraph: {
      marginTop: 4,
      marginBottom: 4,
      flexWrap: 'wrap',
      flexDirection: 'row',
      alignItems: 'flex-start',
      width: inUser && !wide ? undefined : '100%',
      flexShrink: 1,
    },
    heading1: heading(19),
    heading2: heading(17.5),
    heading3: heading(16.5),
    heading4: heading(15.5),
    heading5: heading(15),
    heading6: heading(15),
    strong: { fontWeight: '700' },
    em: { fontStyle: 'italic' },
    s: { textDecorationLine: 'line-through' },
    link: { color: t.accent2, textDecorationLine: 'underline' },
    hr: { backgroundColor: t.borderStrong, height: StyleSheet.hairlineWidth, marginVertical: 12 },
    blockquote: {
      backgroundColor: t.accentSofter,
      borderColor: t.accentLine,
      borderLeftWidth: 2.5,
      borderRadius: 4,
      marginLeft: 0,
      paddingHorizontal: 12,
      paddingVertical: 8,
      marginVertical: 8,
    },
    bullet_list_icon: {
      color: t.accent,
      marginLeft: inUser ? 2 : 8,
      marginRight: inUser ? 6 : 8,
    },
    bullet_list_content: { flex: 1, minWidth: 0 },
    ordered_list_icon: {
      color: t.accent,
      marginLeft: inUser ? 2 : 8,
      marginRight: inUser ? 6 : 8,
    },
    ordered_list_content: { flex: 1, minWidth: 0 },
    code_inline: {
      color: inUser ? t.userInk : t.codeInk,
      backgroundColor: inUser ? t.washStrong : t.inputBg,
      paddingHorizontal: 5,
      paddingVertical: 1,
      borderRadius: 5,
      borderWidth: 0,
      ...mono,
    },
    fence: {
      borderColor: t.border,
      borderWidth: StyleSheet.hairlineWidth,
      borderRadius: 11,
      overflow: 'hidden',
      backgroundColor: t.codeBg,
      marginVertical: 8,
    },
    fence_header: {
      backgroundColor: t.codeHead,
      borderBottomColor: t.border,
      borderBottomWidth: StyleSheet.hairlineWidth,
      paddingHorizontal: 12,
      paddingVertical: 5,
    },
    fence_language_label: { color: t.faint, fontSize: 11, ...mono },
    fence_copy_text: { color: t.faint, fontSize: 11 },
    code_block: {
      color: t.text,
      backgroundColor: t.codeBg,
      borderColor: t.border,
      borderWidth: StyleSheet.hairlineWidth,
      borderRadius: 11,
      padding: 12,
      marginVertical: 8,
      ...mono,
    },
    table: {
      borderColor: t.border,
      borderWidth: StyleSheet.hairlineWidth,
      borderRadius: 8,
      overflow: 'hidden',
      marginVertical: 8,
    },
    tr: {
      borderBottomColor: t.border,
      borderBottomWidth: StyleSheet.hairlineWidth,
      flexDirection: 'row',
    },
    th: {
      flex: 1,
      paddingVertical: 6,
      paddingHorizontal: 10,
      borderRightColor: t.border,
      borderRightWidth: StyleSheet.hairlineWidth,
      backgroundColor: t.wash,
    },
    td: {
      flex: 1,
      paddingVertical: 6,
      paddingHorizontal: 10,
      borderRightColor: t.border,
      borderRightWidth: StyleSheet.hairlineWidth,
    },
  };
}

const rulesCache = new WeakMap<ThemeTokens, RenderRules>();
const styleCache = new WeakMap<ThemeTokens, Map<string, MarkdownStyleMap>>();

function cachedRules(t: ThemeTokens): RenderRules {
  let rules = rulesCache.get(t);
  if (!rules) {
    rules = rulesOf(t);
    rulesCache.set(t, rules);
  }
  return rules;
}

function cachedStyle(t: ThemeTokens, color: string, inUser: boolean, wide: boolean): MarkdownStyleMap {
  let byKey = styleCache.get(t);
  if (!byKey) {
    byKey = new Map();
    styleCache.set(t, byKey);
  }
  const key = `${color}|${inUser ? 1 : 0}|${wide ? 1 : 0}`;
  let style = byKey.get(key);
  if (!style) {
    style = styleOf(t, color, inUser, wide);
    byKey.set(key, style);
  }
  return style;
}

// Allow file:// links and our own tachi-ref: links to parse as normal clickable links instead of
// rendering raw markdown syntax.
const markdownIt = createMarkdownIt();
const defaultValidateLink = markdownIt.validateLink.bind(markdownIt);
markdownIt.validateLink = (url: string) =>
  /^file:\/\//i.test(url) || /^tachi-ref:/i.test(url) || defaultValidateLink(url);

// 正文里的 @session:<id> / @agent:<id> 是引用，不是普通文字：inline 规则把它们变成一条指向 tachi-ref: 的
// 链接（点击由 onLinkPress 接住），规则和真正做展开的 agent/atfile 同一条 —— 只有会被展开的
// 那些 token 才会被画成可点的（#include、C# 这些照旧是纯文本）。
function tachiRefInline(state: {
  src: string;
  pos: number;
  posMax: number;
  push: (type: string, tag: string, nesting: number) => { attrs: [string, string][] | null; content: string };
}, silent: boolean): boolean {
  const start = state.pos;
  const tok = refTokenAt(state.src, start);
  if (!tok || tok.end > state.posMax) return false;
  if (!silent) {
    const open = state.push('link_open', 'a', 1);
    open.attrs = [['href', `tachi-ref://${tok.kind}/${encodeURIComponent(tok.id)}`]];
    const text = state.push('text', '', 0);
    text.content = state.src.slice(start, tok.end);
    state.push('link_close', 'a', -1);
  }
  state.pos = tok.end;
  return true;
}
markdownIt.inline.ruler.push('tachi_ref', tachiRefInline);

export type RefLinkHandlers = {
  onOpenSession?: (id: string) => void;
  onOpenAgent?: (id: string) => void;
};

const RefLinkContext = createContext<RefLinkHandlers | null>(null);

export function RefLinkProvider({
  onOpenSession,
  onOpenAgent,
  children,
}: RefLinkHandlers & { children: React.ReactNode }) {
  const value = useMemo(() => ({ onOpenSession, onOpenAgent }), [onOpenSession, onOpenAgent]);
  return <RefLinkContext.Provider value={value}>{children}</RefLinkContext.Provider>;
}

const FileLinkContext = createContext<((path: string) => void) | null>(null);

export function FileLinkProvider({
  onOpenPath,
  children,
}: {
  onOpenPath: (path: string) => void;
  children: React.ReactNode;
}) {
  return <FileLinkContext.Provider value={onOpenPath}>{children}</FileLinkContext.Provider>;
}

function decodeFileLinkPath(url: string): string {
  const rawPath = url.replace(/^file:\/\//i, '').replace(/[?#].*$/, '');
  try {
    return decodeURIComponent(rawPath);
  } catch {
    return rawPath;
  }
}

export const Markdown = memo(function Markdown({
  text,
  ink,
  wide = true,
}: {
  text: string;
  ink?: string;
  wide?: boolean;
}) {
  const { tokens: t } = useTheme();
  const onOpenFilePath = useContext(FileLinkContext);
  const onOpenRef = useContext(RefLinkContext);
  const color = ink ?? t.text;
  const rules = cachedRules(t);
  const style = cachedStyle(t, color, ink != null, wide);

  const onLinkPress = useCallback(
    (url: string): boolean => {
      if (/^file:\/\//i.test(url)) {
        const decoded = decodeFileLinkPath(url);
        if (decoded) {
          if (onOpenFilePath) {
            onOpenFilePath(decoded);
          } else {
            void copyText(decoded).then((ok) => {
              if (ok) hapticSuccess();
            });
          }
        }
        return false;
      }
      if (/^tachi-ref:/i.test(url)) {
        const m = /^tachi-ref:\/\/(session|agent)\/(.*)$/i.exec(url);
        if (m) {
          let id = m[2];
          try {
            id = decodeURIComponent(id);
          } catch {
            /* 原样用 */
          }
          if (m[1].toLowerCase() === 'session') onOpenRef?.onOpenSession?.(id);
          else onOpenRef?.onOpenAgent?.(id);
        }
        return false;
      }
      return true;
    },
    [onOpenFilePath, onOpenRef],
  );

  return (
    <MarkdownView
      markdownit={markdownIt}
      onLinkPress={onLinkPress}
      style={style}
      rules={rules}
      textcomponent={SelectableText}
      mergeStyle
    >
      {text}
    </MarkdownView>
  );
});

/**
 * 流式回复专用：已写完的段落与代码块按块 memo 冻结，只实时解析正在写的最后一段。
 */
export const StreamingMarkdown = memo(function StreamingMarkdown({ text }: { text: string }) {
  const { stable, tail } = useMemo(() => splitMarkdownBlocks(text), [text]);
  return (
    <View>
      {stable.map((block, i) => (
        <Markdown key={i} text={block} />
      ))}
      {tail ? <Markdown text={tail} /> : null}
    </View>
  );
});
