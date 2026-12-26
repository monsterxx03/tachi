import { Feather } from '@expo/vector-icons';
import { useState } from 'react';
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import Animated from 'react-native-reanimated';
import type { Device } from '../api/storage';
import { deviceKey } from '../api/storage';
import type { BrowseDirResult, ProjectRef } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { DirPicker } from './DirPicker';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { hapticLight, hapticSelect } from './haptics';
import { machineColor } from './machineColor';

/**
 * 在电脑上新建一个项目：填主目录（必填，支持 ~，不存在会由电脑建出来）、可选项目名和附加目录。
 */
export function NewProject({
  devices,
  initialDeviceKey,
  reachable,
  browseDirs,
  onClose,
  onCreate,
}: {
  devices: Device[];
  /** 当前已选中的电脑（deviceKey）；非空时默认选中，否则仅单台电脑时默认选中 */
  initialDeviceKey?: string | null;
  reachable: Record<string, boolean>;
  browseDirs?: (deviceIndex: number, path?: string) => Promise<BrowseDirResult>;
  onClose: () => void;
  onCreate: (
    deviceIndex: number,
    opts: { name?: string; primary: string; additional?: string[] },
  ) => Promise<{ project?: ProjectRef; error?: string }>;
}) {
  const { tokens: t, isDark } = useTheme();
  const back = useEdgeBack(onClose, { unmounts: true });
  const pinnedIndex = initialDeviceKey
    ? devices.findIndex((d) => deviceKey(d) === initialDeviceKey)
    : -1;
  const [deviceIndex, setDeviceIndex] = useState<number | null>(() =>
    pinnedIndex >= 0 ? pinnedIndex : devices.length === 1 ? 0 : null,
  );
  const [primary, setPrimary] = useState('');
  const [name, setName] = useState('');
  const [additional, setAdditional] = useState<string[]>([]);
  const [extraDraft, setExtraDraft] = useState('');
  const [showExtraInput, setShowExtraInput] = useState(false);
  const [browsing, setBrowsing] = useState<'primary' | 'extra' | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const addExtra = () => {
    const dir = extraDraft.trim();
    if (!dir) return;
    hapticSelect();
    setAdditional((prev) => (prev.includes(dir) ? prev : [...prev, dir]));
    setExtraDraft('');
    setShowExtraInput(false);
    setError(null);
  };

  const removeExtra = (dir: string) => {
    hapticSelect();
    setAdditional((prev) => prev.filter((x) => x !== dir));
    setError(null);
  };

  const submit = async () => {
    if (busy || deviceIndex == null) return;
    const trimmedPrimary = primary.trim();
    if (!trimmedPrimary) {
      setError('请填写主目录');
      return;
    }
    const extraList = extraDraft.trim()
      ? additional.includes(extraDraft.trim())
        ? additional
        : [...additional, extraDraft.trim()]
      : additional;

    hapticLight();
    setBusy(true);
    setError(null);
    try {
      const res = await onCreate(deviceIndex, {
        name: name.trim(),
        primary: trimmedPrimary,
        additional: extraList,
      });
      if (res.error) {
        setError(res.error);
      }
    } finally {
      setBusy(false);
    }
  };

  const canSubmit = !busy && deviceIndex != null && primary.trim().length > 0;

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable onPress={onClose} style={({ pressed }) => [styles.back, pressed && { backgroundColor: t.wash }]}>
          <Feather name="chevron-left" size={22} color={t.dim} />
        </Pressable>
        <Text style={[styles.title, { color: t.title }]}>新建项目</Text>
      </View>

      <ScrollView contentContainerStyle={styles.body} keyboardShouldPersistTaps="handled">
        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <Text style={[styles.cardTitle, { color: t.text }]}>建在哪台</Text>
          {devices.map((d, i) => {
            const dead = reachable[deviceKey(d)] === false;
            return (
              <Row
                key={deviceKey(d)}
                dot={machineColor(deviceKey(d), isDark)}
                label={d.label || d.baseUrl}
                hint={dead ? '现在连不上，建的时候要它在线' : d.baseUrl.replace(/^https?:\/\//, '')}
                on={deviceIndex === i}
                onPress={() => {
                  hapticSelect();
                  setDeviceIndex(i);
                  setError(null);
                }}
                t={t}
              />
            );
          })}
        </View>

        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <View style={styles.cardHeaderRow}>
            <Text style={[styles.cardTitle, { color: t.text }]}>主目录</Text>
            {browseDirs && deviceIndex != null ? (
              <Pressable
                onPress={() => {
                  hapticSelect();
                  setBrowsing('primary');
                }}
                style={({ pressed }) => [styles.smallAction, pressed && { backgroundColor: t.wash }]}
              >
                <Feather name="folder" size={13} color={t.accent2} />
                <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '500' }}>浏览文件夹</Text>
              </Pressable>
            ) : null}
          </View>
          <TextInput
            value={primary}
            onChangeText={(text) => {
              setPrimary(text);
              if (error) setError(null);
            }}
            autoCapitalize="none"
            autoCorrect={false}
            placeholder="~/repos/my-project"
            placeholderTextColor={t.faint}
            style={[styles.input, { backgroundColor: t.inputBg, borderColor: t.border, color: t.text }]}
          />
          <Text style={[styles.hint, { color: t.faint }]}>
            可直接点「浏览文件夹」挑选电脑上的目录，也可手输路径（目录不存在会自动建出来）。
          </Text>
        </View>

        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <Text style={[styles.cardTitle, { color: t.text }]}>项目名称（选填）</Text>
          <TextInput
            value={name}
            onChangeText={(text) => {
              setName(text);
              if (error) setError(null);
            }}
            autoCapitalize="none"
            autoCorrect={false}
            placeholder="留空则取主目录的名字"
            placeholderTextColor={t.faint}
            style={[styles.input, { backgroundColor: t.inputBg, borderColor: t.border, color: t.text }]}
          />
        </View>

        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <View style={styles.cardHeaderRow}>
            <Text style={[styles.cardTitle, { color: t.text }]}>附加目录（选填）</Text>
            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 4 }}>
              {browseDirs && deviceIndex != null ? (
                <Pressable
                  onPress={() => {
                    hapticSelect();
                    setBrowsing('extra');
                  }}
                  style={({ pressed }) => [styles.smallAction, pressed && { backgroundColor: t.wash }]}
                >
                  <Feather name="folder" size={13} color={t.accent2} />
                  <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '500' }}>浏览</Text>
                </Pressable>
              ) : null}
              {!showExtraInput ? (
                <Pressable
                  onPress={() => {
                    hapticSelect();
                    setShowExtraInput(true);
                  }}
                  style={({ pressed }) => [styles.smallAction, pressed && { backgroundColor: t.wash }]}
                >
                  <Feather name="plus" size={13} color={t.accent2} />
                  <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '500' }}>手输</Text>
                </Pressable>
              ) : null}
            </View>
          </View>
          {additional.map((dir) => (
            <View key={dir} style={[styles.extraRow, { borderColor: t.border }]}>
              <Text style={{ color: t.text, fontSize: 13, flex: 1 }} numberOfLines={1}>
                {dir}
              </Text>
              <Pressable
                onPress={() => removeExtra(dir)}
                hitSlop={6}
                accessibilityLabel={`移除 ${dir}`}
                style={({ pressed }) => [styles.extraRemove, pressed && { backgroundColor: t.wash }]}
              >
                <Feather name="x" size={14} color={t.dim} />
              </Pressable>
            </View>
          ))}
          {showExtraInput ? (
            <View style={styles.extraInputRow}>
              <TextInput
                value={extraDraft}
                onChangeText={(text) => {
                  setExtraDraft(text);
                  if (error) setError(null);
                }}
                onSubmitEditing={addExtra}
                returnKeyType="done"
                autoCapitalize="none"
                autoCorrect={false}
                autoFocus
                placeholder="~/repos/shared"
                placeholderTextColor={t.faint}
                style={[styles.input, styles.extraInput, { backgroundColor: t.inputBg, borderColor: t.border, color: t.text }]}
              />
              <Pressable
                onPress={addExtra}
                disabled={!extraDraft.trim()}
                style={({ pressed }) => [
                  styles.extraAddBtn,
                  {
                    backgroundColor: pressed ? t.washStrong : t.accentSoft,
                    borderColor: t.accentLine,
                    opacity: extraDraft.trim() ? 1 : 0.45,
                  },
                ]}
              >
                <Text style={{ color: t.accent2, fontSize: 13, fontWeight: '600' }}>添加</Text>
              </Pressable>
            </View>
          ) : null}
          <Text style={[styles.hint, { color: t.faint }]}>
            附加目录需要已在电脑上存在，新建会话时会随项目一起带入。
          </Text>
        </View>

        {error ? (
          <View style={[styles.errBox, { backgroundColor: t.redWash, borderColor: t.border }]}>
            <Text style={{ color: t.red, fontSize: 12.5, lineHeight: 18 }}>{error}</Text>
          </View>
        ) : null}

        <Pressable
          disabled={!canSubmit}
          onPress={() => void submit()}
          style={({ pressed }) => [
            styles.btn,
            {
              backgroundColor: pressed ? t.accentHover : t.accentStrong,
              opacity: canSubmit ? 1 : 0.5,
            },
          ]}
        >
          {busy ? (
            <ActivityIndicator color={t.onAccent} size="small" />
          ) : (
            <Text style={{ color: t.onAccent, fontSize: 14, fontWeight: '600' }}>创建</Text>
          )}
        </Pressable>

        <Text style={[styles.hint, { color: t.faint, textAlign: 'center' }]}>
          项目建在电脑上，电脑端侧栏也能看到它。
        </Text>
      </ScrollView>
      <EdgeBackZone gesture={back.gesture} />
      {browseDirs && deviceIndex != null ? (
        <DirPicker
          visible={browsing !== null}
          title={browsing === 'extra' ? '选择附加目录' : '选择项目主目录'}
          machineLabel={devices[deviceIndex]?.label || devices[deviceIndex]?.baseUrl}
          initialPath={browsing === 'primary' ? primary : primary || undefined}
          allowWideRoot={false}
          browseDirs={(path) => browseDirs(deviceIndex, path)}
          onClose={() => setBrowsing(null)}
          onSelect={(selected) => {
            if (browsing === 'extra') {
              setAdditional((prev) => (prev.includes(selected) ? prev : [...prev, selected]));
            } else {
              setPrimary(selected);
            }
            setError(null);
            setBrowsing(null);
          }}
        />
      ) : null}
    </Animated.View>
  );
}

function Row({
  label,
  hint,
  dot,
  on,
  onPress,
  t,
}: {
  label: string;
  hint?: string;
  dot?: string;
  on: boolean;
  onPress: () => void;
  t: ReturnType<typeof useTheme>['tokens'];
}) {
  return (
    <Pressable
      onPress={onPress}
      style={[
        styles.row,
        {
          borderColor: on ? t.accentLine : t.border,
          backgroundColor: on ? t.accentSoft : 'transparent',
        },
      ]}
    >
      <View style={{ flex: 1, minWidth: 0 }}>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
          {dot ? <View style={{ width: 7, height: 7, borderRadius: 3.5, backgroundColor: dot }} /> : null}
          <Text style={{ color: t.text, fontSize: 13.5 }}>{label}</Text>
        </View>
        {hint ? (
          <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 2 }} numberOfLines={1}>
            {hint}
          </Text>
        ) : null}
      </View>
      {on ? <Feather name="check" size={14} color={t.accent2} /> : null}
    </Pressable>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    height: 58,
    paddingHorizontal: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  back: { width: 34, height: 34, borderRadius: 7, alignItems: 'center', justifyContent: 'center' },
  title: { fontSize: 15, fontWeight: '600' },
  body: { padding: 16, gap: 12 },
  card: { borderWidth: 1, borderRadius: 11, padding: 13 },
  cardHeaderRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  cardTitle: { fontSize: 13.5, fontWeight: '600' },
  smallAction: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    borderWidth: 1,
    borderRadius: 7,
    paddingHorizontal: 12,
    paddingVertical: 11,
    marginTop: 8,
  },
  input: { borderWidth: 1, borderRadius: 7, paddingHorizontal: 12, paddingVertical: 11, fontSize: 14, marginTop: 10 },
  extraRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 7,
    paddingLeft: 10,
    paddingRight: 6,
    paddingVertical: 8,
    marginTop: 8,
  },
  extraRemove: { width: 26, height: 26, borderRadius: 6, alignItems: 'center', justifyContent: 'center' },
  extraInputRow: { flexDirection: 'row', alignItems: 'center', gap: 8, marginTop: 10 },
  extraInput: { flex: 1, marginTop: 0 },
  extraAddBtn: {
    borderWidth: 1,
    borderRadius: 7,
    paddingHorizontal: 12,
    height: 42,
    alignItems: 'center',
    justifyContent: 'center',
  },
  errBox: { borderWidth: 1, borderRadius: 9, paddingHorizontal: 12, paddingVertical: 10 },
  hint: { fontSize: 11.5, lineHeight: 17, marginTop: 8 },
  btn: { borderRadius: 9, paddingVertical: 14, alignItems: 'center' },
});
