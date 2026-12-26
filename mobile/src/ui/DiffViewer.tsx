import { Feather } from '@expo/vector-icons';
import { useMemo } from 'react';
import { Pressable, ScrollView, StyleSheet, Text, useWindowDimensions, View } from 'react-native';
import Animated from 'react-native-reanimated';
import type { FileDiff } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT, TABULAR_NUMS } from '../theme/tokens';
import { buildDiffDisplayRows, diffFileStatus } from './diffRows';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { hapticSelect } from './haptics';

/**
 * 单文件改动对比页：红绿行级 diff，支持横向滚动阅读长代码行，并可一键跳去「全文」预览。
 */
export function DiffViewer({
  file,
  onClose,
  onOpenFull,
}: {
  file: FileDiff;
  onClose: () => void;
  onOpenFull?: () => void;
}) {
  const { tokens: t } = useTheme();
  const { width: winWidth } = useWindowDimensions();
  const back = useEdgeBack(onClose, { unmounts: true });
  const rows = useMemo(() => buildDiffDisplayRows(file.hunks ?? []), [file.hunks]);
  const status = diffFileStatus(file);
  const fileName = file.path.split('/').pop() || file.path;

  const badgeStyle =
    status.tone === 'green'
      ? { bg: t.greenWash, fg: t.green }
      : status.tone === 'red'
        ? { bg: t.redWash, fg: t.red }
        : status.tone === 'amber'
          ? { bg: t.amberWash, fg: t.amber }
          : { bg: t.accentSoft, fg: t.accent2 };

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable
          onPress={onClose}
          accessibilityRole="button"
          accessibilityLabel="返回改动列表"
          style={({ pressed }) => [styles.hdrBtn, pressed && { backgroundColor: t.wash }]}
        >
          <Feather name="chevron-left" size={24} color={t.dim} />
        </Pressable>
        <View style={styles.headInfo}>
          <Text style={[styles.title, { color: t.title }]} numberOfLines={1}>
            {fileName}
          </Text>
          <Text style={{ color: t.faint, fontSize: 12 }} numberOfLines={1} ellipsizeMode="head">
            {file.rootLabel ? `${file.rootLabel} · ` : ''}
            {file.oldPath ? `${file.oldPath} → ${file.path}` : file.path}
          </Text>
        </View>
        {!file.deleted && onOpenFull ? (
          <Pressable
            onPress={() => {
              hapticSelect();
              onOpenFull();
            }}
            accessibilityRole="button"
            accessibilityLabel="查看完整文件"
            style={({ pressed }) => [
              styles.fullBtn,
              { borderColor: t.border, backgroundColor: pressed ? t.wash : 'transparent' },
            ]}
          >
            <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '500' }}>全文</Text>
          </Pressable>
        ) : null}
      </View>

      <View style={[styles.metaBar, { borderBottomColor: t.border, backgroundColor: t.panel }]}>
        <View style={[styles.statusPill, { backgroundColor: badgeStyle.bg }]}>
          <Text style={{ color: badgeStyle.fg, fontSize: 11.5, fontWeight: '600' }}>{status.label}</Text>
        </View>
        {file.binary ? (
          <Text style={{ color: t.faint, fontSize: 12 }}>二进制文件</Text>
        ) : (
          <View style={styles.statRow}>
            {file.added > 0 ? (
              <Text style={[{ color: t.green, fontSize: 12.5, fontWeight: '600' }, TABULAR_NUMS]}>
                +{file.added}
              </Text>
            ) : null}
            {file.removed > 0 ? (
              <Text style={[{ color: t.red, fontSize: 12.5, fontWeight: '600' }, TABULAR_NUMS]}>
                -{file.removed}
              </Text>
            ) : null}
          </View>
        )}
      </View>

      {file.binary ? (
        <View style={styles.center}>
          <Text style={{ color: t.faint, fontSize: 13.5 }}>二进制文件，暂不支持逐行对比</Text>
        </View>
      ) : rows.length === 0 ? (
        <View style={styles.center}>
          <Text style={{ color: t.faint, fontSize: 13.5 }}>没有可展示的文本行改动</Text>
        </View>
      ) : (
        <ScrollView style={styles.root} contentContainerStyle={styles.scrollBody}>
          <ScrollView horizontal showsHorizontalScrollIndicator>
            <View style={{ minWidth: winWidth }}>
              {rows.map((row) => {
                if (row.kind === 'gap') {
                  return (
                    <View
                      key={row.key}
                      style={[
                        styles.gapRow,
                        { backgroundColor: t.wash, borderColor: t.border },
                      ]}
                    >
                      <Text style={{ color: t.faint, fontSize: 11, fontFamily: MONO_FONT }}>···</Text>
                    </View>
                  );
                }
                const bg =
                  row.lineKind === 'add'
                    ? t.greenWash
                    : row.lineKind === 'del'
                      ? t.redWash
                      : 'transparent';
                const signColor =
                  row.lineKind === 'add'
                    ? t.green
                    : row.lineKind === 'del'
                      ? t.red
                      : t.faint;
                return (
                  <View key={row.key} style={[styles.diffLine, { backgroundColor: bg }]}>
                    <Text style={[styles.lineNo, { color: t.faint }, TABULAR_NUMS]}>
                      {row.lineNo}
                    </Text>
                    <Text style={[styles.sign, { color: signColor }]}>{row.sign}</Text>
                    <Text
                      selectable
                      style={[
                        styles.code,
                        { color: row.lineKind === 'context' ? t.dim : t.text },
                      ]}
                    >
                      {row.text || ' '}
                    </Text>
                  </View>
                );
              })}
            </View>
          </ScrollView>
        </ScrollView>
      )}
      <EdgeBackZone gesture={back.gesture} />
    </Animated.View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    height: 62,
    paddingHorizontal: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  hdrBtn: { width: 44, height: 44, borderRadius: 12, alignItems: 'center', justifyContent: 'center' },
  headInfo: { flex: 1, minWidth: 0, paddingHorizontal: 4 },
  title: { fontSize: 15.5, fontWeight: '600' },
  fullBtn: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    paddingHorizontal: 11,
    paddingVertical: 7,
    marginRight: 4,
  },
  metaBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 14,
    paddingVertical: 9,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  statusPill: { borderRadius: 6, paddingHorizontal: 8, paddingVertical: 3 },
  statRow: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', padding: 24 },
  scrollBody: { paddingVertical: 6 },
  gapRow: {
    paddingHorizontal: 14,
    paddingVertical: 3,
    borderTopWidth: StyleSheet.hairlineWidth,
    borderBottomWidth: StyleSheet.hairlineWidth,
    marginVertical: 2,
  },
  diffLine: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    paddingRight: 14,
    paddingVertical: 1.5,
  },
  lineNo: {
    width: 40,
    textAlign: 'right',
    paddingRight: 8,
    fontSize: 11,
    lineHeight: 19,
    fontFamily: MONO_FONT,
  },
  sign: {
    width: 14,
    fontSize: 12,
    lineHeight: 19,
    fontFamily: MONO_FONT,
    fontWeight: '600',
  },
  code: {
    fontSize: 12,
    lineHeight: 19,
    fontFamily: MONO_FONT,
  },
});
