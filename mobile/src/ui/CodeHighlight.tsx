import './prismExtra';
import { Highlight, type PrismTheme } from 'prism-react-renderer';
import { memo, useMemo } from 'react';
import {
  StyleSheet,
  Text as RNText,
  View,
  type TextProps,
  type TextStyle,
} from 'react-native';
import { ScrollView } from 'react-native-gesture-handler';
import { MONO_FONT, type ThemeTokens } from '../theme/tokens';

/**
 * 超过这个大小就不上色了（和桌面 `codeview.tsx` 的 `TEXT_HIGHLIGHT_MAX` 同值）：高亮是线性的
 * 但不成全，几千行的文件一次切成带颜色的片段，在手机上一次画出来会卡。超了按纯文本显示。
 */
export const TEXT_HIGHLIGHT_MAX = 256 * 1024;

/** 桌面的 `--syn-*` 暖色语法高亮，分类照着 `widgets.css` 的 `.hljs-*` 规则来。 */
export function prismTheme(t: ThemeTokens): PrismTheme {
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

/** 所有正文节点均支持原生选区（Android/iOS 可拖选择柄只复制局部）。 */
function SelectableText(props: TextProps) {
  return <RNText selectable {...props} />;
}

const LINE = { flexDirection: 'row' } as const;

/**
 * 带语法高亮的代码正文：只管正文本身（横向滚动 + 逐行带颜色的片段），不带外框、标题和复制按钮。
 * 回复里的围栏代码块（Markdown）和文件阅读器（FileViewer）共用这一份，两边高亮长得一样。
 *
 * `lang` 不认识的交给 Highlight 就会按纯文本出 token，不会报错；空串同理。
 */
export const HighlightedCode = memo(function HighlightedCode({
  code,
  lang,
  t,
}: {
  code: string;
  lang: string;
  t: ThemeTokens;
}) {
  const theme = useMemo(() => prismTheme(t), [t]);
  // CRLF / 单独 CR 先归一：下面按行切，行尾多出来的 \r 会变成看得见的字符
  const source = useMemo(() => code.replace(/\r\n?/g, '\n').replace(/\n$/, ''), [code]);
  const tokenStyle = useMemo(
    () => ({ color: t.text, fontSize: 12.5, lineHeight: 19, fontFamily: MONO_FONT }),
    [t],
  );
  return (
    <ScrollView horizontal showsHorizontalScrollIndicator={false}>
      <Highlight theme={theme} code={source} language={lang || 'text'}>
        {({ tokens, getTokenProps }) => (
          <View style={styles.block}>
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
                <View key={lineIndex} style={LINE}>
                  {runs.length === 0 ? (
                    <SelectableText style={tokenStyle}>{' '}</SelectableText>
                  ) : (
                    <SelectableText style={tokenStyle}>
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
  );
});

const styles = StyleSheet.create({
  block: { padding: 12 },
});
