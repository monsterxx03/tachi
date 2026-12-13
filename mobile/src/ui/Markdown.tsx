import MarkdownView, {
  type MarkdownStyleMap,
  type RenderRules,
} from '@ronradtke/react-native-markdown-display';
import { Highlight, type PrismTheme } from 'prism-react-renderer';
import { memo } from 'react';
import { ScrollView, StyleSheet, Text as RNText, View, type TextProps, type TextStyle } from 'react-native';
import { useTheme } from '../theme/ThemeContext';
import type { ThemeTokens } from '../theme/tokens';
import { Mermaid } from './Mermaid';

/**
 * 正文的 markdown 交给成熟库渲染（markdown-it 解析，表格 / 列表 / 代码块都是它自己的规则），
 * 我们自己补三件事：
 *
 *   1. 围栏里的 `mermaid` 换成 WebView 那张图。
 *   2. 围栏代码块整个自己画（见 `fence`）：库自带的那一套用的是 Prism 的 oneLight / oneDark，
 *      冷色、和暖纸不搭，而且它的 token 颜色**盖在**我们的 `fence_token` 之上 —— 我们写什么
 *      颜色都不算。桌面的代码块是暖色语法高亮（`widgets.css` 的 `.hljs-*` + `--syn-*`），这里
 *      用同一份色、同一种分类。
 *   3. 所有文字都能长按选中 —— 手机上没有别的办法复制 agent 的输出。
 */
function SelectableText(props: TextProps) {
  return <RNText selectable {...props} />;
}

/** 桌面的 `--syn-*` 那一套，分类照着 `widgets.css` 的 `.hljs-*` 规则来。 */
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

function rulesOf(t: ThemeTokens): RenderRules {
  const theme = prismTheme(t);
  return {
    fence: (node, _children, _parent, styles) => {
      const lang =
        typeof node.sourceInfo === 'string' ? (node.sourceInfo.trim().split(/\s+/)[0] ?? '') : '';
      if (lang === 'mermaid') return <Mermaid key={node.key} source={node.content.trim()} />;
      // 围栏的最后一行是空的（``` 前面那个换行），去掉它代码块才不多一个空行
      const code = node.content.replace(/\n$/, '');
      return (
        <View key={node.key} style={styles._VIEW_SAFE_fence}>
          {lang ? (
            <View style={styles._VIEW_SAFE_fence_header}>
              <SelectableText style={styles.fence_language_label}>{lang}</SelectableText>
            </View>
          ) : null}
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
                          // 空行在 Prism 里只有一个 empty token；直接滤掉会让整行高度塌成 0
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
    },
  };
}

/** 一行代码：token 横着排（库自带那份也是这么画的） */
const CODE_LINE = { flexDirection: 'row' } as const;

function styleOf(t: ThemeTokens, color: string, inUser?: boolean): MarkdownStyleMap {
  const mono = { fontFamily: 'monospace' };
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
      width: '100%',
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
    // 引用块：桌面 `.assistant-text blockquote` —— 左边一条强调色的线 + 最淡的强调色底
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
    bullet_list_icon: { color: t.accent, marginLeft: 8, marginRight: 8 },
    ordered_list_icon: { color: t.accent, marginLeft: 8, marginRight: 8 },
    code_inline: {
      // 用户气泡里按桌面 `--user-code-bg / --user-code-ink`：气泡本身已是暖亚麻底，
      // 再用 --panel-2 会和气泡底几乎同色，改用 washStrong 才看得出边界。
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
    // 头和代码是同一块（桌面 `.code-head`：--code-head 的底、11px 的上圆角）
    fence_header: {
      backgroundColor: t.codeHead,
      borderBottomColor: t.border,
      borderBottomWidth: StyleSheet.hairlineWidth,
      paddingHorizontal: 12,
      paddingVertical: 5,
    },
    fence_language_label: { color: t.faint, fontSize: 11, ...mono },
    fence_copy_text: { color: t.faint, fontSize: 11 },
    // 底色只画在 fence 这一层。库把代码放进一个横向 ScrollView，里面那层 fence_code 的宽度
    // 跟着内容走 —— 两层都涂 codeBg 的话，右半边就只剩一层，看起来是一道竖着的浅色缝（缝的
    // 位置随最长那行漂）。半透明的 codeBg 叠两次只会更深，不会看不出来。
    //
    // 必须显式写 transparent：外层 MarkdownView 开了 mergeStyle，样式是「库默认 + 我们的」
    // 合并出来的 —— 这个键不写，落回来的不是「不上色」，而是库默认的 #f5f5f5，缝一样在。
    fence_code: { backgroundColor: 'transparent', padding: 12 },
    // 颜色由主题的 token 逐个给（见 prismTheme）；这里只是字号与等宽
    fence_token: { color: t.text, fontSize: 12.5, lineHeight: 19, ...mono },
    // 缩进式代码块（四个空格）走的是另一条规则，样式表里没有它就落回库的默认浅灰 + 冷色边框，
    // 和围栏站在一起是两种灰。给它同一套：一种底色、一条边框、圆角、等宽。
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
    // 表格：等宽的列 + 细网格。默认样式没有竖线，窄屏上两列会黏在一起。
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

function cachedStyle(t: ThemeTokens, color: string, inUser: boolean): MarkdownStyleMap {
  let byKey = styleCache.get(t);
  if (!byKey) {
    byKey = new Map();
    styleCache.set(t, byKey);
  }
  const key = `${color}|${inUser ? 1 : 0}`;
  let style = byKey.get(key);
  if (!style) {
    style = styleOf(t, color, inUser);
    byKey.set(key, style);
  }
  return style;
}

export const Markdown = memo(function Markdown({ text, ink }: { text: string; ink?: string }) {
  const { tokens: t } = useTheme();
  const color = ink ?? t.text;
  const rules = cachedRules(t);
  const style = cachedStyle(t, color, ink != null);

  return (
    <MarkdownView style={style} rules={rules} textcomponent={SelectableText} mergeStyle>
      {text}
    </MarkdownView>
  );
});
