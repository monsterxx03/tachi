import { Feather } from '@expo/vector-icons';
import { useEffect, useState } from 'react';
import { AppState, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import Animated from 'react-native-reanimated';
import { recentRequests, type ReqRecord } from '../api/client';
import { hostOf } from '../api/label';
import { type Device, deviceKey } from '../api/storage';
import type { TailnetApi } from '../state/tailnet';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT, type ThemeMode } from '../theme/tokens';
import { machineColor } from './machineColor';
import { Switch } from './controls';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { hapticSelect } from './haptics';

const MODES: { value: ThemeMode; label: string }[] = [
  { value: 'system', label: '跟随系统' },
  { value: 'light', label: '白天' },
  { value: 'dark', label: '黑夜' },
];

/**
 * 这台手机记住的电脑。
 *
 * 它以前是「设置」那一屏：电脑、添加、保持唤醒、外观、解除配对全平铺在一起。分机器之后
 * 每台都有自己的地址、开关和名字，所以上面那些「某一台的事」挪进了它自己的页面（见
 * DeviceDetail）；这一屏只回答「我配过哪些电脑、它们现在通不通」，外加只属于这台手机的
 * 外观。顶上的 + 就是原来那个「添加电脑」。
 */
export function Devices({
  devices,
  reachable,
  syncedAt,
  onAddDevice,
  onOpen,
  onBack,
  tailnet,
}: {
  devices: Device[];
  /** 这一轮读到没有（键是 deviceKey） */
  reachable: Record<string, boolean>;
  /** 这台最后一次读到列表的时刻（毫秒，0 = 从没读到） */
  syncedAt: (key: string) => number;
  onAddDevice: () => void;
  onOpen: (index: number) => void;
  onBack: () => void;
  tailnet: TailnetApi;
}) {
  const { tokens: t, isDark, mode, setMode } = useTheme();
  const back = useEdgeBack(onBack, { unmounts: true });
  const [keyDraft, setKeyDraft] = useState('');
  const [hostDraft, setHostDraft] = useState('');
  const [keyErr, setKeyErr] = useState<string | null>(null);
  // 诊断：最近几次请求的去向与结果。只在数据真的变化时才更新 state，避免停在这一页每秒空转重渲染。
  const [reqs, setReqs] = useState<ReqRecord[]>(() => recentRequests());
  useEffect(() => {
    let lastSig = '';
    const sync = () => {
      const next = recentRequests();
      const first = next[0];
      const sig = `${next.length}:${first?.at ?? 0}:${first?.path ?? ''}:${first?.outcome ?? ''}`;
      if (sig === lastSig) return;
      lastSig = sig;
      setReqs(next);
    };
    sync();
    const timer = setInterval(sync, 1500);
    return () => clearInterval(timer);
  }, []);

  useEffect(() => {
    if (!tailnet.keepAliveSupported) return;
    void tailnet.refreshBatteryStatus();
    const sub = AppState.addEventListener('change', (state) => {
      if (state === 'active') void tailnet.refreshBatteryStatus();
    });
    return () => sub.remove();
  }, [tailnet.keepAliveSupported, tailnet.refreshBatteryStatus]);

  const offline = devices.filter((d) => reachable[deviceKey(d)] === false).length;

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable onPress={onBack} style={({ pressed }) => [styles.back, pressed && { backgroundColor: t.wash }]}>
          <Feather name="chevron-left" size={22} color={t.dim} />
        </Pressable>
        <View style={styles.headInfo}>
          <Text style={[styles.title, { color: t.title }]}>电脑</Text>
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, marginTop: 3 }}>
            <View style={[styles.dot, { backgroundColor: offline > 0 ? t.amber : t.green }]} />
            <Text style={{ color: t.faint, fontSize: 11.5 }} numberOfLines={1}>
              {devices.length} 台 · {devices.length - offline} 台在线
            </Text>
          </View>
        </View>
        <Pressable
          onPress={onAddDevice}
          style={({ pressed }) => [styles.add, { backgroundColor: pressed ? t.wash : 'transparent' }]}
          accessibilityLabel="添加电脑"
        >
          <Feather name="plus" size={18} color={t.faint} />
        </Pressable>
      </View>

      <ScrollView contentContainerStyle={styles.body} keyboardShouldPersistTaps="handled">
        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          {devices.length === 0 ? (
            <Text style={{ color: t.faint, fontSize: 12.5, paddingVertical: 14 }}>还没配对过电脑</Text>
          ) : null}
          {devices.map((d, i) => {
            const key = deviceKey(d);
            const dead = reachable[key] === false;
            const seen = syncedAt(key);
            return (
              <Pressable
                key={key}
                onPress={() => onOpen(i)}
                style={({ pressed }) => [
                  styles.device,
                  { borderBottomColor: t.border },
                  i === devices.length - 1 && { borderBottomWidth: 0 },
                  pressed && { backgroundColor: t.wash },
                ]}
              >
                <View style={{ flex: 1, minWidth: 0 }}>
                  <Text
                    style={{ color: machineColor(key, isDark), fontSize: 13.5, fontWeight: '500' }}
                    numberOfLines={1}
                  >
                    {d.label || d.baseUrl}
                  </Text>
                  <Text
                    style={{ color: t.faint, fontSize: 11, marginTop: 3, fontFamily: MONO_FONT }}
                    numberOfLines={1}
                  >
                    {hostOf(d.baseUrl)}
                  </Text>
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, marginTop: 4 }}>
                    <View style={[styles.dot, { backgroundColor: dead ? 'transparent' : t.green, borderWidth: dead ? 1 : 0, borderColor: t.faint }]} />
                    <Text style={{ color: dead ? t.faint : t.dim, fontSize: 11 }}>
                      {dead ? (seen > 0 ? `连不上 · ${lastSeen(seen)}看过` : '连不上') : '在线'}
                    </Text>
                  </View>
                </View>
                <Feather name="chevron-right" size={16} color={t.faint} />
              </Pressable>
            );
          })}
        </View>
        <Text style={[styles.hint, { color: t.faint }]}>
          名字只存在这台手机上，改它不会动那台机器。点一台进去可以看地址、让它别睡，或者删掉它。
        </Text>

        <Text style={[styles.section, { color: t.faint }]}>这台手机</Text>
        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <View style={{ paddingVertical: 12 }}>
            <Text style={{ color: t.text, fontSize: 13.5 }}>外观</Text>
            <View style={[styles.seg, { marginTop: 10 }]}>
              {MODES.map((m) => {
                const on = mode === m.value;
                return (
                  <Pressable
                    key={m.value}
                    onPress={() => {
                      hapticSelect();
                      setMode(m.value);
                    }}
                    style={[
                      styles.segItem,
                      on && { backgroundColor: t.accentSoft, borderColor: t.accentLine },
                      { borderColor: on ? t.accentLine : t.border },
                    ]}
                  >
                    <Text style={{ color: on ? t.accent2 : t.dim, fontSize: 12.5 }}>{m.label}</Text>
                  </Pressable>
                );
              })}
            </View>
            <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 10 }}>
              只影响这台手机，和电脑上的那份设置无关。
            </Text>
          </View>
        </View>

        <Text style={[styles.section, { color: t.faint }]}>手机自己的 tailnet</Text>
        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          {tailnet.view.phase === 'unavailable' ? (
            <Text style={{ color: t.faint, fontSize: 12.5, lineHeight: 18, paddingVertical: 12 }}>
              这个版本没有内嵌 tailnet（网页预览，或者需要重新编译一次原生包）。
            </Text>
          ) : tailnet.view.phase === 'running' ? (
            <View style={{ paddingVertical: 12 }}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 7 }}>
                <View style={[styles.dot, { backgroundColor: t.green }]} />
                <Text style={{ color: t.text, fontSize: 13.5, flex: 1 }} numberOfLines={1}>
                  Tailnet 已连接 · {tailnet.view.hostname || 'tachi-phone'}
                </Text>
              </View>
              {tailnet.view.addresses.map((a) => (
                <Text
                  key={a}
                  style={{ color: t.dim, fontSize: 11.5, fontFamily: MONO_FONT, marginTop: 6 }}
                  selectable
                >
                  {a}
                </Text>
              ))}
              <Text style={{ color: t.faint, fontSize: 11.5, lineHeight: 17, marginTop: 8 }}>
                只有 Tachi 自己发往 tailnet 地址的请求会走这条路，不占系统 VPN，别的 App 不受影响。
                同一个 tailnet 里的 Tachi 会自动出现在上面的列表里。
              </Text>
              {tailnet.keepAliveSupported ? (
                <View style={{ marginTop: 12, paddingTop: 12, borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: t.border }}>
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
                    <View style={{ flex: 1 }}>
                      <Text style={{ color: t.text, fontSize: 13 }}>锁屏保持连接</Text>
                      <Text style={{ color: t.faint, fontSize: 11.5, lineHeight: 16, marginTop: 2 }}>
                        开启后会在通知栏挂一条常驻提示，锁屏时也一直保持连接不断。
                      </Text>
                    </View>
                    <Switch
                      on={tailnet.keepAlive}
                      onPress={() => {
                        hapticSelect();
                        void tailnet.setKeepAlive(!tailnet.keepAlive);
                      }}
                      t={t}
                    />
                  </View>
                  {tailnet.keepAlive && tailnet.batteryUnrestricted === false ? (
                    <View style={{ marginTop: 8 }}>
                      <Text style={{ color: t.amber, fontSize: 11.5, lineHeight: 16 }}>
                        系统目前仍开启着省电限制，锁屏久了可能会被自动关掉。
                      </Text>
                      <Pressable
                        onPress={() => {
                          hapticSelect();
                          void tailnet.requestBatteryUnrestricted();
                        }}
                        style={({ pressed }) => [
                          styles.tailnetBtn,
                          {
                            borderColor: t.borderStrong,
                            backgroundColor: pressed ? t.wash : 'transparent',
                            marginTop: 6,
                            alignSelf: 'flex-start',
                          },
                        ]}
                      >
                        <Text style={{ color: t.text, fontSize: 12 }}>去关闭省电限制</Text>
                      </Pressable>
                    </View>
                  ) : null}
                </View>
              ) : null}
              {tailnet.instances.length > 0 ? (
                <View style={{ marginTop: 12 }}>
                  <View style={{ flexDirection: 'row', alignItems: 'center', marginBottom: 4 }}>
                    <Text style={{ color: t.faint, fontSize: 11, flex: 1 }}>
                      可配对的 Tachi（{tailnet.instances.length}）
                    </Text>
                    <Pressable onPress={() => void tailnet.refreshInstances()} hitSlop={8}>
                      <Text style={{ color: t.accent2, fontSize: 11 }}>刷新</Text>
                    </Pressable>
                  </View>
                  {tailnet.instances.map((it) => (
                    <View key={`${it.url}-${it.name}`} style={{ marginTop: 7 }}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <View style={[styles.dot, { backgroundColor: t.green }]} />
                        <Text style={{ color: t.text, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                          {it.name}
                        </Text>
                        <Text
                          style={{
                            color: it.latencyMs ? t.dim : t.faint,
                            fontSize: 11,
                            fontFamily: MONO_FONT,
                          }}
                        >
                          {it.latencyMs ? `${Math.round(it.latencyMs)}ms` : '-'}
                        </Text>
                      </View>
                      <Text
                        style={{
                          color: t.faint,
                          fontSize: 10.5,
                          fontFamily: MONO_FONT,
                          marginLeft: 12,
                          marginTop: 2,
                        }}
                        numberOfLines={1}
                      >
                        {it.path || '在线'} · {it.url.replace(/^https?:\/\//, '')}
                      </Text>
                    </View>
                  ))}
                </View>
              ) : null}
              <Pressable
                onPress={() => void tailnet.stop()}
                style={({ pressed }) => [
                  styles.tailnetBtn,
                  { borderColor: t.borderStrong, backgroundColor: pressed ? t.wash : 'transparent', marginTop: 10, alignSelf: 'flex-start' },
                ]}
              >
                <Text style={{ color: t.dim, fontSize: 12.5 }}>断开</Text>
              </Pressable>
            </View>
          ) : (
            <View style={{ paddingVertical: 12 }}>
              <Text style={{ color: t.faint, fontSize: 11.5, lineHeight: 17 }}>
                在 App 里跑一个轻量的 tailnet 节点，人在外面也能直接连家里和公司的电脑。
                第一次要粘一个 Tailscale 授权 key，身份会留在手机上，以后打开 App 自动重连；
                开着时会在同一个 tailnet 里自动找到其它 Tachi 并加进上面的列表。
              </Text>
              <TextInput
                value={keyDraft}
                onChangeText={(v) => {
                  setKeyDraft(v);
                  setKeyErr(null);
                }}
                placeholder={tailnet.view.hasKey ? '授权 key 已保存（留空沿用）' : '粘贴授权 key（tskey-auth-…）'}
                placeholderTextColor={t.faint}
                autoCapitalize="none"
                autoCorrect={false}
                secureTextEntry
                editable={tailnet.view.phase !== 'starting'}
                style={[styles.tailnetInput, { color: t.text, backgroundColor: t.inputBg, borderColor: t.border }]}
              />
              <TextInput
                value={hostDraft}
                onChangeText={setHostDraft}
                placeholder={tailnet.view.savedHostname || '这台手机在 tailnet 里的名字（默认 tachi-phone）'}
                placeholderTextColor={t.faint}
                autoCapitalize="none"
                autoCorrect={false}
                editable={tailnet.view.phase !== 'starting'}
                style={[styles.tailnetInput, { color: t.text, backgroundColor: t.inputBg, borderColor: t.border }]}
              />
              {/* 上次/这次失败的原因：界面这里只放能看懂的那句 */}
              {keyErr || tailnet.view.error ? (
                <Text style={{ color: t.red, fontSize: 11.5, lineHeight: 17, marginTop: 8 }}>
                  {keyErr || tailnet.view.error}
                </Text>
              ) : null}
              <Pressable
                onPress={() => {
                  if (!keyDraft.trim() && !tailnet.view.hasKey) {
                    setKeyErr('先粘一个授权 key');
                    return;
                  }
                  hapticSelect();
                  void tailnet.start(keyDraft, hostDraft || tailnet.view.savedHostname || '');
                  setKeyDraft('');
                }}
                disabled={tailnet.view.phase === 'starting'}
                style={({ pressed }) => [
                  styles.tailnetBtn,
                  {
                    borderColor: t.accentLine,
                    backgroundColor: tailnet.view.phase === 'starting' ? t.accentSoft : pressed ? t.accentHover : t.accentStrong,
                    marginTop: 10,
                    alignSelf: 'flex-start',
                  },
                ]}
              >
                <Text style={{ color: tailnet.view.phase === 'starting' ? t.accent2 : t.onAccent, fontSize: 12.5 }}>
                  {tailnet.view.phase === 'starting'
                    ? '正在连接…'
                    : tailnet.view.phase === 'error'
                      ? '再试一次'
                      : '开启'}
                </Text>
              </Pressable>
            </View>
          )}
        </View>

        {reqs.length > 0 ? (
          <View style={{ marginTop: 14, gap: 2, paddingHorizontal: 4 }}>
            <Text style={{ color: t.faint, fontSize: 10.5 }}>最近的请求</Text>
            {reqs.map((q, i) => (
              <Text
                // 同一毫秒里可能连着两条同样的请求：只用 at+path 会撞 key，React 每次都警告
                key={`${i}-${q.at}-${q.path}`}
                style={{ color: q.outcome === 'ok' ? t.faint : t.red, fontSize: 10, fontFamily: MONO_FONT }}
                numberOfLines={1}
              >
                {q.path.replace('/v1', '')} · {q.base.replace(/^https?:\/\//, '')} · {q.outcome} · {q.ms}ms
              </Text>
            ))}
          </View>
        ) : null}
      </ScrollView>
      <EdgeBackZone gesture={back.gesture} />
    </Animated.View>
  );
}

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
  add: { width: 34, height: 34, borderRadius: 7, alignItems: 'center', justifyContent: 'center' },
  headInfo: { flex: 1, minWidth: 0, paddingHorizontal: 4 },
  title: { fontSize: 15, fontWeight: '600' },
  dot: { width: 6, height: 6, borderRadius: 3 },
  body: { padding: 12, paddingBottom: 24 },
  card: { borderWidth: 1, borderRadius: 11, paddingHorizontal: 12 },
  device: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingVertical: 13,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  hint: { fontSize: 11.5, lineHeight: 17, paddingHorizontal: 6, paddingTop: 10 },
  section: { fontSize: 11.5, fontWeight: '600', paddingHorizontal: 6, paddingTop: 18, paddingBottom: 8, letterSpacing: 0.4 },
  seg: { flexDirection: 'row', gap: 7, flexWrap: 'wrap' },
  segItem: { height: 30, borderWidth: 1, borderRadius: 15, paddingHorizontal: 12, alignItems: 'center', justifyContent: 'center' },
  tailnetInput: {
    height: 36,
    borderWidth: 1,
    borderRadius: 8,
    paddingHorizontal: 10,
    fontSize: 12.5,
    marginTop: 10,
  },
  tailnetBtn: {
    height: 32,
    borderWidth: 1,
    borderRadius: 16,
    paddingHorizontal: 16,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
