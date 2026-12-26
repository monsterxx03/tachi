import { Feather } from '@expo/vector-icons';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ActivityIndicator, Modal, Platform, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import type { BrowseDirResult } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT } from '../theme/tokens';
import { hapticLight, hapticSelect } from './haptics';

/**
 * 远程文件夹选择器：直接浏览电脑上的目录结构，点选后回填到输入框。
 */
export function DirPicker({
  visible,
  title = '选择文件夹',
  machineLabel,
  initialPath,
  allowWideRoot = false,
  browseDirs,
  onSelect,
  onClose,
}: {
  visible: boolean;
  title?: string;
  machineLabel?: string;
  initialPath?: string;
  /** 新建无项目会话的工作目录允许选主目录；新建项目按桌面规则不允许选根目录或整个主目录 */
  allowWideRoot?: boolean;
  browseDirs: (path?: string) => Promise<BrowseDirResult>;
  onSelect: (displayPath: string) => void;
  onClose: () => void;
}) {
  const { tokens: t } = useTheme();
  const [data, setData] = useState<BrowseDirResult | null>(null);
  const [loading, setLoading] = useState(false);
  const [showHidden, setShowHidden] = useState(false);
  const reqSeqRef = useRef(0);

  const load = useCallback(
    async (path?: string, fallbackToHome = false) => {
      const seq = ++reqSeqRef.current;
      setLoading(true);
      try {
        let res = await browseDirs(path);
        if (seq !== reqSeqRef.current) return;
        // 用户手填了一个尚不存在的新目录后点「浏览」：自动回退到电脑主目录，不直接卡报错
        if (fallbackToHome && path && res.error) {
          res = await browseDirs(undefined);
          if (seq !== reqSeqRef.current) return;
        }
        setData(res);
      } finally {
        if (seq === reqSeqRef.current) setLoading(false);
      }
    },
    [browseDirs],
  );

  useEffect(() => {
    if (!visible) return;
    setShowHidden(false);
    const start = initialPath?.trim() || undefined;
    void load(start, Boolean(start));
  }, [visible, initialPath, load]);

  const { visibleEntries, hiddenCount } = useMemo(() => {
    const all = data?.entries ?? [];
    let hidden = 0;
    const out = all.filter((e) => {
      if (e.hidden) {
        hidden += 1;
        return showHidden;
      }
      return true;
    });
    return { visibleEntries: out, hiddenCount: hidden };
  }, [data, showHidden]);

  const canPick = Boolean(
    data &&
      !data.error &&
      data.path &&
      (allowWideRoot || data.canSelect),
  );

  const pickCurrent = () => {
    if (!canPick || !data) return;
    hapticLight();
    onSelect(data.displayPath || data.path);
  };

  return (
    <Modal
      visible={visible}
      animationType="slide"
      presentationStyle={Platform.OS === 'ios' ? 'pageSheet' : 'fullScreen'}
      onRequestClose={onClose}
    >
      <SafeAreaView style={[styles.root, { backgroundColor: t.bg }]} edges={['top', 'bottom']}>
        <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
          <Pressable
            onPress={onClose}
            style={({ pressed }) => [styles.hdrTextBtn, pressed && { backgroundColor: t.wash }]}
          >
            <Text style={{ color: t.dim, fontSize: 14.5 }}>取消</Text>
          </Pressable>
          <View style={styles.headCenter}>
            <Text style={[styles.title, { color: t.title }]} numberOfLines={1}>
              {title}
            </Text>
            {machineLabel ? (
              <Text style={{ color: t.faint, fontSize: 11.5 }} numberOfLines={1}>
                {machineLabel}
              </Text>
            ) : null}
          </View>
          <Pressable
            onPress={() => {
              hapticSelect();
              void load(undefined, false);
            }}
            accessibilityLabel="回到主目录"
            style={({ pressed }) => [styles.hdrIconBtn, pressed && { backgroundColor: t.wash }]}
          >
            <Feather name="home" size={18} color={t.dim} />
          </Pressable>
        </View>

        <View style={[styles.pathBar, { borderBottomColor: t.border, backgroundColor: t.panel }]}>
          <Pressable
            disabled={!data?.parent || loading}
            onPress={() => {
              if (!data?.parent) return;
              hapticSelect();
              void load(data.parent, false);
            }}
            style={({ pressed }) => [
              styles.upBtn,
              {
                borderColor: t.border,
                backgroundColor: pressed ? t.wash : 'transparent',
                opacity: data?.parent && !loading ? 1 : 0.35,
              },
            ]}
          >
            <Feather name="arrow-up" size={14} color={t.dim} />
            <Text style={{ color: t.dim, fontSize: 12.5 }}>上一级</Text>
          </Pressable>
          <Text style={[styles.pathText, { color: t.text }]} numberOfLines={1} ellipsizeMode="head">
            {data?.displayPath || data?.path || '加载中…'}
          </Text>
          {hiddenCount > 0 || showHidden ? (
            <Pressable
              onPress={() => {
                hapticSelect();
                setShowHidden((v) => !v);
              }}
              style={[
                styles.hiddenBtn,
                {
                  borderColor: showHidden ? t.accentLine : t.border,
                  backgroundColor: showHidden ? t.accentSoft : 'transparent',
                },
              ]}
            >
              <Text style={{ color: showHidden ? t.accent2 : t.faint, fontSize: 11.5 }}>
                {showHidden ? '隐藏点目录' : `显示隐藏(${hiddenCount})`}
              </Text>
            </Pressable>
          ) : null}
        </View>

        <ScrollView contentContainerStyle={styles.list} keyboardShouldPersistTaps="handled">
          {loading ? (
            <View style={styles.center}>
              <ActivityIndicator size="small" color={t.faint} />
              <Text style={{ color: t.faint, fontSize: 12.5, marginTop: 8 }}>正在读取文件夹…</Text>
            </View>
          ) : data?.error ? (
            <View style={[styles.errBox, { borderColor: t.redLine, backgroundColor: t.redWash }]}>
              <Text style={{ color: t.red, fontSize: 13, lineHeight: 19 }}>{data.error}</Text>
              <Pressable
                onPress={() => void load(undefined, false)}
                style={({ pressed }) => [
                  styles.retryBtn,
                  { borderColor: t.redLine, opacity: pressed ? 0.65 : 1 },
                ]}
              >
                <Text style={{ color: t.red, fontSize: 13 }}>回到主目录</Text>
              </Pressable>
            </View>
          ) : visibleEntries.length === 0 ? (
            <View style={styles.center}>
              <Text style={{ color: t.faint, fontSize: 13 }}>这个目录里没有子文件夹</Text>
              {hiddenCount > 0 && !showHidden ? (
                <Text style={{ color: t.faint, fontSize: 12, marginTop: 4 }}>
                  还有 {hiddenCount} 个隐藏目录，点上方可展开查看
                </Text>
              ) : null}
            </View>
          ) : (
            visibleEntries.map((entry) => (
              <Pressable
                key={entry.path}
                onPress={() => {
                  hapticSelect();
                  void load(entry.path, false);
                }}
                style={({ pressed }) => [
                  styles.row,
                  { borderBottomColor: t.border },
                  pressed && { backgroundColor: t.wash },
                ]}
              >
                <Feather name="folder" size={18} color={entry.hidden ? t.faint : t.accent2} />
                <Text
                  style={[styles.rowName, { color: entry.hidden ? t.dim : t.text }]}
                  numberOfLines={1}
                >
                  {entry.name}
                </Text>
                <Feather name="chevron-right" size={16} color={t.faint} />
              </Pressable>
            ))
          )}
          {data?.truncated ? (
            <Text style={{ color: t.faint, fontSize: 11.5, textAlign: 'center', marginTop: 12 }}>
              目录项较多，仅展示前 {data.entries.length} 个子文件夹
            </Text>
          ) : null}
        </ScrollView>

        <View style={[styles.footer, { borderTopColor: t.border, backgroundColor: t.panel }]}>
          {!allowWideRoot && data && !data.error && !data.canSelect && data.cannotSelectReason ? (
            <Text style={{ color: t.amber, fontSize: 12, marginBottom: 8 }}>
              {data.cannotSelectReason}，请先点进子文件夹
            </Text>
          ) : null}
          <Pressable
            disabled={!canPick}
            onPress={pickCurrent}
            style={({ pressed }) => [
              styles.selectBtn,
              {
                backgroundColor: pressed ? t.accentHover : t.accentStrong,
                opacity: canPick ? 1 : 0.45,
              },
            ]}
          >
            <Text style={{ color: t.onAccent, fontSize: 14, fontWeight: '600' }} numberOfLines={1}>
              {canPick && data ? `选定 ${data.displayPath || data.path}` : '选定当前文件夹'}
            </Text>
          </Pressable>
        </View>
      </SafeAreaView>
    </Modal>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    height: 56,
    paddingHorizontal: 10,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  hdrTextBtn: { paddingHorizontal: 10, paddingVertical: 8, borderRadius: 8 },
  hdrIconBtn: { width: 38, height: 38, borderRadius: 8, alignItems: 'center', justifyContent: 'center' },
  headCenter: { flex: 1, alignItems: 'center', paddingHorizontal: 8 },
  title: { fontSize: 15, fontWeight: '600' },
  pathBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  upBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 7,
    paddingHorizontal: 9,
    paddingVertical: 6,
  },
  pathText: { flex: 1, fontSize: 12.5, fontFamily: MONO_FONT },
  hiddenBtn: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 7,
    paddingHorizontal: 8,
    paddingVertical: 5,
  },
  list: { paddingBottom: 24 },
  center: { alignItems: 'center', justifyContent: 'center', paddingVertical: 48, paddingHorizontal: 20 },
  errBox: {
    margin: 16,
    padding: 14,
    borderRadius: 10,
    borderWidth: 1,
    gap: 10,
    alignItems: 'flex-start',
  },
  retryBtn: { borderWidth: 1, borderRadius: 8, paddingHorizontal: 12, paddingVertical: 7 },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 16,
    paddingVertical: 13,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  rowName: { flex: 1, fontSize: 14.5 },
  footer: {
    paddingHorizontal: 16,
    paddingTop: 12,
    paddingBottom: 14,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  selectBtn: { borderRadius: 9, paddingVertical: 13, paddingHorizontal: 14, alignItems: 'center' },
});
