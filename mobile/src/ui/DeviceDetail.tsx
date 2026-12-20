import { Feather } from '@expo/vector-icons';
import { useEffect, useState } from 'react';
import { Alert, Platform, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import Animated from 'react-native-reanimated';
import { defaultLabel, hostOf } from '../api/label';
import type { Device } from '../api/storage';
import { deviceKey } from '../api/storage';
import { addressList } from '../api/deviceUrls';
import type { AddressSaveResult } from '../state/mobile';
import type { AwakeState } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT } from '../theme/tokens';
import { machineColor } from './machineColor';
import { Switch } from './controls';
import { hapticSelect } from './haptics';
import { PairingQR } from './PairingQR';
import { EdgeBackZone, useEdgeBack } from './edgeBack';

/** 菜单/卡片上的时长选项。0 = 不自动关 —— 与桌面托盘里那组一致。 */
const AWAKE_DURATIONS = [30, 60, 180, 360, 480, 0];

/**
 * 一台电脑的每一条地址：在用的那条排第一。
 *
 * 走 `api/deviceUrls` 的 `addressList`：服务端报的、读者自己加的都在这份里，删掉的那些
 * 不会因为下一次 ping 又冒出来。列表永远不空 —— 最后一条删不掉。
 */
function addressLines(d: Device): string[] {
  // 地址簿要和连接逻辑看同一份：读者加的、改过的都在里面，删掉的不会被服务端 ping 带回来
  return addressList(d);
}

/** 这条地址是哪一类网络：读者要能一眼判断「出门之后它还通不通」 */
function kindOf(url: string): string {
  const host = hostOf(url).split(':')[0];
  if (/^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./.test(host)) return 'Tailscale';
  if (/^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(host)) return '局域网';
  if (host === 'localhost' || host.startsWith('127.')) return '本机';
  return '公网';
}

/** 分钟的读法：和桌面菜单里那行「唤醒时长」用同一套说法（两边看的是同一个值）。 */
function awakeDurationText(minutes: number): string {
  if (minutes === 0) return '不自动关';
  if (minutes % 60 === 0) return `${minutes / 60} 小时`;
  if (minutes > 60) return `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分`;
  return `${minutes} 分钟`;
}

/** 「到 18:20 自动关」里的那个时刻，按这台手机自己的时区。 */
function awakeUntilText(until: string): string {
  const t = new Date(until);
  if (Number.isNaN(t.getTime())) return until;
  return `${String(t.getHours()).padStart(2, '0')}:${String(t.getMinutes()).padStart(2, '0')}`;
}

/**
 * 一台电脑自己的那一页。
 *
 * 这里放的全是「这一台」的事：它在哪、现在通不通、叫什么、别睡、以及把它从这台手机上删掉。
 * 分机器之前这些和别的电脑挤在同一屏里（平铺），现在一屏只回答一台 —— 地址不用再藏进
 * 「用哪条地址」那个展开里，一列全摊开。
 */
export function DeviceDetail({
  device,
  online,
  conn,
  syncedAt,
  onBack,
  onRemove,
  onRename,
  onSelectAddress,
  onEditAddress,
  onAddAddress,
  onRemoveAddress,
  awake,
  onLoadAwake,
  onSetAwake,
}: {
  device: Device;
  /** 这一轮读到了没有（false 才是真的连不上） */
  online: boolean;
  /** 正在连的那一台才有 WebSocket 状态；别的那几台这里一定是空 */
  conn: string;
  /** 这台最后一次读到列表的时刻（毫秒，0 = 从没读到） */
  syncedAt: number;
  onBack: () => void;
  onRemove: () => void;
  /** 改这一台在手机上的显示名；只写本地，不通知那台机器 */
  onRename: (label: string) => void;
  /** 手动指定这台电脑走哪条地址；null = 交回自动 */
  onSelectAddress: (url: string | null) => void;
  /** 改这条地址（端口 / IP 变了）；null 那条是「加一条新的」 */
  onEditAddress: (oldUrl: string, next: string) => Promise<AddressSaveResult>;
  onAddAddress: (url: string) => Promise<AddressSaveResult>;
  onRemoveAddress: (url: string) => Promise<AddressSaveResult>;
  /** 这一台的「保持唤醒」；null = 还没读到（那台电脑是旧版本，或者请求还没回来） */
  awake: AwakeState | null;
  onLoadAwake: () => void;
  /** 开关 / 改时长。返回失败的那句话，成功返回 null。 */
  onSetAwake: (on: boolean, durationMin?: number) => Promise<string | null>;
}) {
  const { tokens: t, isDark } = useTheme();
  const back = useEdgeBack(onBack, { unmounts: true });
  const [editingName, setEditingName] = useState(false);
  const [draft, setDraft] = useState(device.label);
  const [showingQR, setShowingQR] = useState(false);
  /**
   * 正在编辑的地址：`old` 是它原来那条（null = 加一条新的），`draft` 是输入框里的字。
   * 编辑就在这一行里展开 —— 地址是跟着这一行走的，弹到别处会看不出改的是哪条。
   */
  const [addressEdit, setAddressEdit] = useState<{ old: string | null; draft: string } | null>(null);
  const [addressBusy, setAddressBusy] = useState(false);
  const [addressErr, setAddressErr] = useState<string | null>(null);
  const [addressNote, setAddressNote] = useState<string | null>(null);
  const [awakeCustom, setAwakeCustom] = useState('');
  const [awakeErr, setAwakeErr] = useState<string | null>(null);
  const [awakeBusy, setAwakeBusy] = useState(false);

  // 进这一页读一次：开关是一台机器的值，可能刚在桌面的托盘上被改过。
  useEffect(() => {
    onLoadAwake();
  }, [onLoadAwake]);

  // 服务端回来的时长就是输入框的初值（「不自动关」= 0 显示成空，让「什么都没填」和它一致）。
  useEffect(() => {
    if (awake) setAwakeCustom(awake.durationMin > 0 ? String(awake.durationMin) : '');
  }, [awake]);

  async function applyAwake(on: boolean, minutes?: number) {
    setAwakeBusy(true);
    setAwakeErr(await onSetAwake(on, minutes));
    setAwakeBusy(false);
  }

  async function applyCustomDuration() {
    const n = Number(awakeCustom.trim());
    if (!Number.isFinite(n) || n === 0) {
      // 空框 = 不自动关：那是时长的一种，不是错误。
      await applyAwake(awake?.on ?? false, 0);
      return;
    }
    await applyAwake(awake?.on ?? false, Math.round(n));
  }

  // 清空输入 = 回到默认名（那台机器自报的名字，或者地址）。这条规则让「忘了原来叫什么」
  // 有出路，也免得一个空名字在列表里留下一条看不见的条目。
  function commitName() {
    const wanted = draft.trim();
    onRename(wanted || defaultLabel(device));
    setEditingName(false);
  }

  function beginAddressEdit(old: string | null, value: string) {
    setAddressErr(null);
    setAddressNote(null);
    setAddressEdit({ old, draft: value });
  }

  /**
   * 保存一条地址。
   *
   * 成功才收起编辑框：失败的那句原因要留在原地，读者还得接着改。成功之后那句 note
   * （「记下了，但这条现在没应答」）落在卡片底部 —— 地址已经存下来了，只是这一刻连不上。
   */
  async function commitAddress() {
    if (!addressEdit || addressBusy) return;
    setAddressBusy(true);
    setAddressErr(null);
    setAddressNote(null);
    const r =
      addressEdit.old === null
        ? await onAddAddress(addressEdit.draft)
        : await onEditAddress(addressEdit.old, addressEdit.draft);
    setAddressBusy(false);
    if (r.error) {
      setAddressErr(r.error);
      return;
    }
    setAddressEdit(null);
    setAddressNote(r.note ?? null);
  }

  async function removeAddress(url: string) {
    if (addressBusy) return;
    setAddressBusy(true);
    setAddressErr(null);
    setAddressNote(null);
    const r = await onRemoveAddress(url);
    setAddressBusy(false);
    if (r.error) {
      setAddressErr(r.error);
      return;
    }
    setAddressEdit(null);
    setAddressNote(r.note ?? null);
  }

  function confirmRemoveAddress(url: string) {
    // react-native-web 的 Alert 是个空实现（`static alert() {}`）：浏览器里这一下会静默
    // 没反应，而浏览器是 agent 唯一能自己看见界面的那条路 —— 那里换成系统的确认框。
    if (Platform.OS === 'web') {
      if (typeof window !== 'undefined' && window.confirm(`删掉这条地址？\n\n${url}`)) void removeAddress(url);
      return;
    }
    Alert.alert('删掉这条地址？', url, [
      { text: '取消', style: 'cancel' },
      { text: '删除', style: 'destructive', onPress: () => void removeAddress(url) },
    ]);
  }

  /** 一条地址的编辑框：就长在那一行里，改的哪条、加在哪一目了然 */
  function renderAddressEditor(url: string | null) {
    return (
      <View style={{ flex: 1, minWidth: 0, paddingVertical: 4 }}>
        <TextInput
          value={addressEdit?.draft ?? ''}
          onChangeText={(v) => setAddressEdit((s) => (s ? { ...s, draft: v } : s))}
          autoFocus
          autoCapitalize="none"
          autoCorrect={false}
          keyboardType="url"
          returnKeyType="done"
          onSubmitEditing={() => void commitAddress()}
          placeholder="http://192.168.1.10:8787"
          placeholderTextColor={t.faint}
          style={[styles.nameInput, { marginTop: 0, color: t.text, borderColor: t.borderStrong, backgroundColor: t.bg }]}
        />
        {addressErr ? <Text style={{ color: t.red, fontSize: 11.5, marginTop: 6 }}>{addressErr}</Text> : null}
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 16, marginTop: 8 }}>
          <Pressable disabled={addressBusy} onPress={() => void commitAddress()}>
            <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '600' }}>
              {addressBusy ? '正在试…' : '保存'}
            </Text>
          </Pressable>
          <Pressable
            disabled={addressBusy}
            onPress={() => {
              setAddressEdit(null);
              setAddressErr(null);
            }}
          >
            <Text style={{ color: t.faint, fontSize: 12.5 }}>取消</Text>
          </Pressable>
          <View style={{ flex: 1 }} />
          {url ? (
            <Pressable disabled={addressBusy} onPress={() => confirmRemoveAddress(url)}>
              <Text style={{ color: t.red, fontSize: 12.5 }}>删除这条</Text>
            </Pressable>
          ) : null}
        </View>
      </View>
    );
  }

  const urls = addressLines(device);
  const auto = !device.pinned;
  // 「已连接」只对正在连的那一台有意义；别的机器在线就是「在线」，它此刻没有 socket 连着
  const status = !online
    ? syncedAt > 0
      ? `连不上 · ${lastSeen(syncedAt)}看过`
      : '连不上'
    : conn === 'open'
      ? '已连接'
      : '在线';

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable onPress={onBack} style={({ pressed }) => [styles.back, pressed && { backgroundColor: t.wash }]}>
          <Feather name="chevron-left" size={22} color={t.dim} />
        </Pressable>
        <View style={styles.headInfo}>
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 7 }}>
            {/* 和首页那一行同一个颜色：这台机器在哪儿都是这个色 */}
            <View style={{ width: 8, height: 8, borderRadius: 4, backgroundColor: machineColor(deviceKey(device), isDark) }} />
            <Text style={[styles.title, { color: t.title, flexShrink: 1 }]} numberOfLines={1}>
              {device.label}
            </Text>
          </View>
          <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 2 }} numberOfLines={1}>
            {status}
          </Text>
        </View>
      </View>

      <ScrollView contentContainerStyle={styles.body} keyboardShouldPersistTaps="handled">
        <Text style={[styles.section, { color: t.faint }]}>连接</Text>
        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          {/* 自动：交给它自己比。下面那几条是手动锁 —— 读者明确说过「就走这条」之后，
              自动切换不再动它（见 addresses.ts 的 pinned）。 */}
          <Pressable
            onPress={() => onSelectAddress(null)}
            style={[styles.addrRow, { borderBottomColor: t.border }]}
          >
            <View style={{ flex: 1, minWidth: 0 }}>
              <Text style={{ color: auto ? t.accent2 : t.text, fontSize: 13.5, fontWeight: auto ? '600' : '400' }}>
                自动
              </Text>
              <Text style={{ color: t.faint, fontSize: 11, marginTop: 3 }}>
                哪个通就用哪个，换网络也不用管
              </Text>
            </View>
            {auto ? <Feather name="check" size={15} color={t.accent2} /> : null}
          </Pressable>
          {urls.map((url) => {
            const on = device.pinned && url === device.baseUrl;
            return (
              <View key={url} style={[styles.addrRow, { borderBottomColor: t.border }]}>
                {addressEdit?.old === url ? (
                  renderAddressEditor(url)
                ) : (
                  <>
                    <Pressable
                      onPress={() => onSelectAddress(on ? null : url)}
                      style={{ flex: 1, minWidth: 0, flexDirection: 'row', alignItems: 'center', gap: 8 }}
                    >
                      <View style={{ flex: 1, minWidth: 0 }}>
                        <Text
                          style={{
                            color: on ? t.accent2 : t.text,
                            fontSize: 13,
                            fontFamily: MONO_FONT,
                            fontWeight: on ? '600' : '400',
                          }}
                          numberOfLines={1}
                        >
                          {hostOf(url)}
                        </Text>
                        <Text style={{ color: t.faint, fontSize: 11, marginTop: 3 }}>
                          {device.custom?.includes(url) ? `${kindOf(url)} · 自己加的` : kindOf(url)}
                        </Text>
                      </View>
                      {on ? <Feather name="check" size={15} color={t.accent2} /> : null}
                    </Pressable>
                    <Pressable
                      onPress={() => beginAddressEdit(url, url)}
                      hitSlop={12}
                      accessibilityRole="button"
                      accessibilityLabel={`编辑地址 ${hostOf(url)}`}
                      style={styles.pencil}
                    >
                      <Feather name="edit-2" size={14} color={t.faint} />
                    </Pressable>
                  </>
                )}
              </View>
            );
          })}

          {/* 加一条自己的地址（域名、DHCP 换了之后的新 IP）：列表永远以这一行结束 */}
          {addressEdit?.old === null ? (
            <View style={styles.addrRow}>{renderAddressEditor(null)}</View>
          ) : (
            <Pressable
              onPress={() => beginAddressEdit(null, '')}
              style={({ pressed }) => [
                styles.addrRow,
                { borderBottomWidth: 0, backgroundColor: pressed ? t.wash : 'transparent' },
              ]}
            >
              <Feather name="plus" size={14} color={t.accent2} />
              <Text style={{ color: t.accent2, fontSize: 13 }}>添加地址</Text>
            </Pressable>
          )}

          <Text style={{ color: t.faint, fontSize: 11, lineHeight: 17, paddingVertical: 9 }}>
            {device.pinned
              ? '现在锁在一条地址上，它不会被自动换掉。选「自动」交回给它自己判断。'
              : urls.length > 1
                ? '两条都通时用局域网；出门它会自己换到 Tailscale。'
                : '只有这一条地址。换了网络连不上时，回来这里核对一下。'}
            {'\n'}
            点地址右边的笔可以改它（端口、IP 变了）、删掉它，也可以自己加一条。
          </Text>
          {addressNote ? (
            <Text style={{ color: t.faint, fontSize: 11.5, lineHeight: 17, paddingBottom: 9 }}>{addressNote}</Text>
          ) : null}
        </View>

        <Pressable
          onPress={() => setShowingQR(true)}
          style={({ pressed }) => [
            styles.linkRow,
            { borderColor: t.border, backgroundColor: pressed ? t.wash : t.panel },
          ]}
        >
          <Feather name="grid" size={16} color={t.accent2} />
          <Text style={{ color: t.text, fontSize: 13.5, flex: 1 }}>出示配对码</Text>
          <Feather name="chevron-right" size={16} color={t.faint} />
        </Pressable>

        <Text style={[styles.section, { color: t.faint }]}>这台电脑</Text>
        <View style={[styles.card, styles.cardPad, { borderColor: t.border, backgroundColor: t.panel }]}>
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
            <View style={{ flex: 1, minWidth: 0 }}>
              <Text style={{ color: t.text, fontSize: 13.5 }}>保持唤醒</Text>
              <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 3, lineHeight: 17 }}>
                不让这台电脑因为闲置而睡。屏幕照常会黑，合上盖子也还是会睡。
              </Text>
            </View>
            {/* 关掉的时候开关就是关的：这个值属于那台机器，不在这里猜 */}
            <Switch
              on={awake?.on ?? false}
              disabled={awake == null || awakeBusy || !online}
              onPress={() => void applyAwake(!(awake?.on ?? false))}
              t={t}
            />
          </View>

          {awake == null ? (
            <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 10 }}>
              {online ? '这台电脑还没有这个开关，桌面端可能是旧版本' : '这台电脑现在连不上，读不到它的开关'}
            </Text>
          ) : (
            <>
              <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 14 }}>时长</Text>
              <View style={[styles.seg, { flexWrap: 'wrap', marginTop: 8 }]}>
                {AWAKE_DURATIONS.map((m) => {
                  const on = (awake.durationMin || 0) === m;
                  return (
                    <Pressable
                      key={m}
                      disabled={awakeBusy}
                      onPress={() => {
                        hapticSelect();
                        void applyAwake(awake.on, m);
                      }}
                      style={[
                        styles.segItem,
                        on && { backgroundColor: t.accentSoft, borderColor: t.accentLine },
                        { borderColor: on ? t.accentLine : t.border },
                      ]}
                    >
                      <Text style={{ color: on ? t.accent2 : t.dim, fontSize: 12.5 }}>
                        {awakeDurationText(m)}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8, marginTop: 10 }}>
                <Text style={{ color: t.faint, fontSize: 11.5 }}>自定义</Text>
                <TextInput
                  value={awakeCustom}
                  onChangeText={setAwakeCustom}
                  keyboardType="number-pad"
                  returnKeyType="done"
                  onSubmitEditing={() => void applyCustomDuration()}
                  placeholder="分钟，空 = 不自动关"
                  placeholderTextColor={t.faint}
                  style={[styles.nameInput, { marginTop: 0, width: 150, color: t.text, borderColor: t.borderStrong, backgroundColor: t.bg }]}
                />
                <Pressable
                  disabled={awakeBusy}
                  onPress={() => void applyCustomDuration()}
                  style={({ pressed }) => [
                    styles.segItem,
                    { borderColor: t.accentLine, backgroundColor: pressed ? t.wash : t.accentSoft },
                  ]}
                >
                  <Text style={{ color: t.accent2, fontSize: 12.5 }}>确定</Text>
                </Pressable>
              </View>
              <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 10, lineHeight: 17 }}>
                {awake.on
                  ? awake.until
                    ? `现在开着，${awakeUntilText(awake.until)} 自动关`
                    : '现在开着，不自动关'
                  : '现在关着：电脑按它自己的设置到点就睡'}
              </Text>
              {awakeErr ? <Text style={{ color: t.red, fontSize: 11.5, marginTop: 6 }}>{awakeErr}</Text> : null}
            </>
          )}
        </View>

        <Text style={[styles.section, { color: t.faint }]}>名字</Text>
        <View style={[styles.card, styles.cardPad, { borderColor: t.border, backgroundColor: t.panel }]}>
          {editingName ? (
            <TextInput
              value={draft}
              onChangeText={setDraft}
              autoFocus
              autoCorrect={false}
              autoCapitalize="none"
              returnKeyType="done"
              onSubmitEditing={commitName}
              onBlur={commitName}
              placeholder={defaultLabel(device)}
              placeholderTextColor={t.faint}
              style={[styles.nameInput, { color: t.text, borderColor: t.borderStrong, backgroundColor: t.bg }]}
            />
          ) : (
            <Pressable
              onPress={() => {
                setDraft(device.label);
                setEditingName(true);
              }}
              style={{ flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 4 }}
            >
              <Text style={{ color: t.text, fontSize: 13.5, flex: 1 }} numberOfLines={1}>
                {device.label}
              </Text>
              <Feather name="edit-2" size={14} color={t.faint} />
            </Pressable>
          )}
          <Text style={{ color: t.faint, fontSize: 11, marginTop: 8, lineHeight: 17 }}>
            只存在这台手机上。清空会回到它自报的名字（{defaultLabel(device)}）。
          </Text>
        </View>

        <Pressable
          onPress={() =>
            Alert.alert('删除这台电脑？', `${device.label}\n\n只是这台手机不再连它，电脑本身不受影响。`, [
              { text: '取消', style: 'cancel' },
              { text: '删除', style: 'destructive', onPress: onRemove },
            ])
          }
          style={({ pressed }) => [styles.danger, { borderColor: t.redLine, backgroundColor: pressed ? t.redWash : 'transparent' }]}
        >
          <Text style={{ color: t.red, fontSize: 13.5, fontWeight: '600' }}>删除这台电脑</Text>
        </Pressable>
      </ScrollView>

      <PairingQR
        pairing={showingQR ? device : null}
        onClose={() => setShowingQR(false)}
      />
      <EdgeBackZone gesture={back.gesture} />
    </Animated.View>
  );
}

/** 「4 小时前」——这台最后一次读到列表的时间，用来说「这些行可能多旧」 */
function lastSeen(at: number): string {
  const mins = Math.max(0, Math.round((Date.now() - at) / 60000));
  if (mins < 1) return '刚刚';
  if (mins < 60) return `${mins} 分钟前`;
  const hours = Math.round(mins / 60);
  if (hours < 24) return `${hours} 小时前`;
  return `${Math.round(hours / 24)} 天前`;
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
  headInfo: { flex: 1, minWidth: 0, paddingHorizontal: 4 },
  title: { fontSize: 15, fontWeight: '600' },
  body: { padding: 12, paddingBottom: 24 },
  section: { fontSize: 11.5, fontWeight: '600', paddingHorizontal: 6, paddingTop: 16, paddingBottom: 8, letterSpacing: 0.4 },
  card: { borderWidth: 1, borderRadius: 11, paddingHorizontal: 12, paddingVertical: 2 },
  cardPad: { paddingVertical: 12 },
  addrRow: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 11, borderBottomWidth: StyleSheet.hairlineWidth },
  pencil: { width: 30, height: 30, alignItems: 'center', justifyContent: 'center', marginRight: -6 },
  linkRow: { flexDirection: 'row', alignItems: 'center', gap: 10, borderWidth: 1, borderRadius: 11, paddingHorizontal: 13, paddingVertical: 14, marginTop: 10 },
  seg: { flexDirection: 'row', gap: 7 },
  segItem: { height: 30, borderWidth: 1, borderRadius: 15, paddingHorizontal: 11, alignItems: 'center', justifyContent: 'center' },
  nameInput: { borderWidth: 1, borderRadius: 7, paddingHorizontal: 12, paddingVertical: 9, fontSize: 13.5, marginTop: 8 },
  danger: {
    marginTop: 22,
    height: 44,
    borderWidth: 1,
    borderRadius: 11,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
