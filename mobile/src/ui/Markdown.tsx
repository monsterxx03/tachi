import { Feather } from '@expo/vector-icons';
import MarkdownView, {
  createMarkdownIt,
  type MarkdownStyleMap,
  type RenderRules,
} from '@ronradtke/react-native-markdown-display';
import { Highlight, type PrismTheme } from 'prism-react-renderer';
import { createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { Pressable, ScrollView, StyleSheet, Text as RNText, View, type TextProps, type TextStyle } from 'react-native';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT, type ThemeTokens } from '../theme/tokens';
import { copyText } from './clipboard';
import { hapticSuccess } from './haptics';
import { splitMarkdownBlocks } from './markdownSplit';
import { Mermaid } from './Mermaid';

/**
 * 所有正文节点均支持原生选区（Android/iOS 可拖选择柄只复制局部）。
 */
function SelectableText(props: TextProps) {
  return <RNText selectable {...props} />;
}

/** 桌面的 `--syn-*` 暖色语法高亮，分类照着 `widgets.css` 的 `.hljs-*` 规则来。 */
function prismTheme(t: ThemeTokens): PrismTheme {
  return {
    plain: { color: t.text, backgroundColor: 'transparent' },
    styles: [
      { types: ['comment', 'prolog', 'cdata'], style: { color: t.synComment, fontStyle: 'italic' } },
      { types: ['doctype', 'punctuation', 'entity', 'operator', 'url'], style: { color: t.text } },
      { types: ['keyword', 'literal', 'builtin', 'type', 'tag', 'atrule', 'selector'], style: { color: t.synKw } },
      { types: ['string', 'char', 'attr-value', 'attr-name', 'regex', 'inserted'], style: { color: t.synStr } },
      { types: ['number', 'boolean', 'constant', 'symbol', 'property', 'variable'], style: { color: t.synNum } },
      { types: ['function', 'class-name', 'maybe-function', 'method'], style: { color: t.synFn } },
      { types: ['deleted'], style: { color: t.red } },
    ],
  };
}

/**
 * 围栏代码块：独立 memo 组件，带一键复制按钮与暖色语法高亮。
 * 只在 code / lang / theme 变化时重新高亮。
 */
const CodeBlock = memo(function CodeBlock({
  code,
  lang,
  t,
  theme,
  styles,
}: {
  code: string;
  lang: string;
  t: ThemeTokens;
  theme: PrismTheme;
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
      <ScrollView horizontal showsHorizontalScrollIndicator={false}>
        <Highlight theme={theme} code={code} language={lang || 'text'}>
          {({ tokens, getTokenProps }) => (
            <View style={styles._VIEW_SAFE_fence_code}>
              {tokens.map((line, lineIndex) => {
                const runs: {
                  text: string;
                  color?: string;
                  fontStyle?: TextStyle['fontStyle'];
                  fontWeight?: TextStyle['fontWeight'];
                }[] = [];
                for (const token of line) {
                  if (token.empty) continue;
                  const props = getTokenProps({ token });
                  const s = props.style ?? {};
                  const color = s.color != null ? String(s.color) : undefined;
                  const fontStyle = s.fontStyle != null ? (s.fontStyle as TextStyle['fontStyle']) : undefined;
                  const fontWeight =
                    s.fontWeight != null ? (String(s.fontWeight) as TextStyle['fontWeight']) : undefined;
                  const text = typeof props.children === 'string' ? props.children : String(props.children ?? '');
                  const last = runs[runs.length - 1];
                  if (last && last.color === color && last.fontStyle === fontStyle && last.fontWeight === fontWeight) {
                    last.text += text;
                  } else {
                    runs.push({ text, color, fontStyle, fontWeight });
                  }
                }
                return (
                  <View key={lineIndex} style={CODE_LINE}>
                    {runs.length === 0 ? (
                      <SelectableText style={styles.fence_token}>{' '}</SelectableText>
                    ) : (
                      <SelectableText style={styles.fence_token}>
                        {runs.map((r, tokenIndex) =>
                          r.color == null && r.fontStyle == null && r.fontWeight == null ? (
                            r.text
                          ) : (
                            <RNText
                              key={tokenIndex}
                              style={[
                                r.color != null ? { color: r.color } : null,
                                r.fontStyle != null ? { fontStyle: r.fontStyle } : null,
                                r.fontWeight != null ? { fontWeight: r.fontWeight } : null,
                              ]}
                            >
                              {r.text}
                            </RNText>
                          ),
                        )}
                      </SelectableText>
                    )}
                  </View>
                );
              })}
            </View>
          )}
        </Highlight>
      </ScrollView>
    </View>
  );
});

function rulesOf(t: ThemeTokens): RenderRules {
  const theme = prismTheme(t);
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
          theme={theme}
          styles={styles}
        />
      );
    },
  };
}

const CODE_LINE = { flexDirection: 'row' } as const;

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
    fence_code: { backgroundColor: 'transparent', padding: 12 },
    fence_token: { color: t.text, fontSize: 12.5, lineHeight: 19, ...mono },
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

// Allow file:// links to parse as normal clickable links instead of rendering raw markdown syntax.
const markdownIt = createMarkdownIt();
const defaultValidateLink = markdownIt.validateLink.bind(markdownIt);
markdownIt.validateLink = (url: string) => /^file:\/\//i.test(url) || defaultValidateLink(url);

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
      return true;
    },
    [onOpenFilePath],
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
