import { Feather } from '@expo/vector-icons';
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  FlatList,
  Platform,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  useWindowDimensions,
  View,
} from 'react-native';
import { Gesture, GestureDetector } from 'react-native-gesture-handler';
import Animated, {
  Easing,
  FadeIn,
  interpolate,
  runOnJS,
  type SharedValue,
  useAnimatedReaction,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from 'react-native-reanimated';
import type { Device } from '../api/storage';
import { deviceKey } from '../api/storage';
import type { ProjectRef, SessionSummary } from '../api/types';
import { type OverviewRow, type Section, sectionOf } from '../state/overview';
import { useTheme } from '../theme/ThemeContext';
import { TABULAR_NUMS, type ThemeTokens } from '../theme/tokens';
import { PulseDot } from './controls';
import { hapticLight, hapticSelect } from './haptics';
import { machineColor } from './machineColor';
import {
  buildProjectItems,
  matchesProjectFilter,
  type ProjectFilter,
  projectFilterEqual,
  projectFilterLabel,
} from './projectFilter';
import { formatNextWake, formatUpdatedAt } from './time';
import { RenameDialog } from './RenameDialog';

/** 一行右边的标记：只读 > 等你授权 > 等你回答 > 在跑（与侧栏同一套先后） */
function badgeOf(s: SessionSummary): { text: string; tone: 'mute' | 'amber' | 'live' } | null {
  if (s.readOnly) return { text: '只读', tone: 'mute' };
  if (s.waiting === '等待你的授权') return { text: '等你授权', tone: 'amber' };
  if (s.waiting === '等待你的回答') return { text: '等你回答', tone: 'amber' };
  if (s.running) return { text: '在跑', tone: 'live' };
  return null;
}

function Badge({ text, tone, t }: { text: string; tone: 'mute' | 'amber' | 'live'; t: ThemeTokens }) {
  const toneStyle =
    tone === 'amber'
      ? { color: t.amber, borderColor: t.amberLine, backgroundColor: t.amberWash }
      : tone === 'live'
        ? { color: t.accent2, borderColor: t.accentLine, backgroundColor: t.accentSoft }
        : { color: t.faint, opacity: 0.8 };
  return (
    <View style={[styles.pill, toneStyle]}>
      {tone === 'live' ? <PulseDot color={t.accent} size={5} active /> : null}
      <Text style={[styles.pillText, { color: toneStyle.color }]}>{text}</Text>
    </View>
  );
}

function CronPill({ cron, next, t }: { cron: number; next?: string; t: ThemeTokens }) {
  const when = formatNextWake(next);
  const text = !when ? (cron > 1 ? String(cron) : '') : cron > 1 ? `${when} ×${cron}` : when;
  const jobs = cron === 1 ? '有 1 个定时任务' : `有 ${cron} 个定时任务`;
  return (
    <View
      style={[styles.sourcePill, styles.cronPill, { borderColor: t.border }]}
      accessibilityLabel={when ? `${jobs}，下次 ${when} 运行` : jobs}
    >
      <Feather name="clock" size={11} color={t.faint} />
      {text ? <Text style={[styles.sourcePillText, { color: t.faint }]}>{text}</Text> : null}
    </View>
  );
}

/** 左滑露出来的那一截：每个动作一个按钮的宽度 */
const ACTION_WIDTH = 82;

const SECTION_LABEL: Record<Section, string> = {
  waiting: '等待',
  running: '正在跑',
  rest: '其余',
};

export interface SwipeAction {
  label: string;
  icon: 'bookmark' | 'trash-2';
  tone: 'accent' | 'red';
  onPress: () => void;
}

/**
 * 一行可以左滑露出动作（置顶 / 删除）。
 *
 * - 关闭状态只认左滑（activeOffsetX(-10) + failOffsetX(12)），右滑立即让给整页「右滑进电脑列表」
 * - 展开状态允许右滑顺手关回，同时支持快甩（速度阈值）
 * - 通过共享值 activeSwipeKey 在 UI 线程互斥：滑开另一行或滚动列表时自动收起，零 React 重渲染
 */
function SwipeRow({
  rowKey,
  activeSwipeKey,
  children,
  actions,
  onRevealedChange,
}: {
  rowKey: string;
  activeSwipeKey: SharedValue<string>;
  children: React.ReactNode;
  actions: SwipeAction[];
  onRevealedChange?: (open: boolean) => void;
}) {
  const { tokens: t } = useTheme();
  const reveal = actions.length * ACTION_WIDTH;
  const tx = useSharedValue(0);
  const opened = useSharedValue(false);
  const crossed = useSharedValue(false);
  const [revealed, setRevealed] = useState(false);

  const syncRevealed = useCallback(
    (open: boolean) => {
      setRevealed(open);
      onRevealedChange?.(open);
    },
    [onRevealedChange],
  );

  // 别的行滑开或列表开始滚动时，在 UI 线程自动收起这一行
  useAnimatedReaction(
    () => activeSwipeKey.value,
    (active) => {
      if (opened.value && active !== rowKey) {
        opened.value = false;
        tx.value = withTiming(0, { duration: 150, easing: Easing.out(Easing.cubic) });
        runOnJS(syncRevealed)(false);
      }
    },
    [rowKey],
  );

  const pan = useMemo(() => {
    const g = Gesture.Pan();
    if (revealed) {
      // 已展开时左右都可拖，方便右滑直接关上
      g.activeOffsetX([-10, 10]);
    } else {
      // 未展开时严格只认左滑，右滑立刻 fail 交还给整页右滑手势
      g.activeOffsetX(-10).failOffsetX(12);
    }
    return g
      .failOffsetY([-22, 22])
      .onBegin(() => {
        crossed.value = false;
      })
      .onStart(() => {
        if (activeSwipeKey.value !== rowKey) {
          activeSwipeKey.value = rowKey;
        }
      })
      .onUpdate((e) => {
        const base = opened.value ? -reveal : 0;
        const next = Math.max(-reveal, Math.min(0, base + e.translationX));
        tx.value = next;
        const over = next < -reveal * 0.35;
        if (!opened.value && over !== crossed.value) {
          crossed.value = over;
          if (over) runOnJS(hapticLight)();
        }
      })
      .onEnd((e) => {
        const open = opened.value
          ? !(tx.value > -reveal * 0.65 || e.velocityX > 420)
          : tx.value < -reveal * 0.35 || e.velocityX < -420;
        if (open && !opened.value && !crossed.value) {
          runOnJS(hapticLight)();
        }
        opened.value = open;
        if (open) {
          activeSwipeKey.value = rowKey;
        } else if (activeSwipeKey.value === rowKey) {
          activeSwipeKey.value = '';
        }
        const remaining = Math.min(1, Math.abs((open ? -reveal : 0) - tx.value) / reveal);
        tx.value = withTiming(open ? -reveal : 0, {
          duration: 100 + Math.round(110 * remaining),
          easing: Easing.out(Easing.cubic),
        });
        runOnJS(syncRevealed)(open);
      })
      .onFinalize((_e, success) => {
        crossed.value = false;
        if (success) return;
        const target = opened.value ? -reveal : 0;
        tx.value = withTiming(target, { duration: 130, easing: Easing.out(Easing.cubic) });
      });
  }, [activeSwipeKey, crossed, opened, reveal, revealed, rowKey, syncRevealed, tx]);

  const style = useAnimatedStyle(() => ({ transform: [{ translateX: tx.value }] }));

  const close = useCallback(() => {
    opened.value = false;
    if (activeSwipeKey.value === rowKey) activeSwipeKey.value = '';
    tx.value = withTiming(0, { duration: 130, easing: Easing.out(Easing.cubic) });
    syncRevealed(false);
  }, [activeSwipeKey, opened, rowKey, syncRevealed, tx]);

  return (
    <View style={styles.swipeWrap}>
      <View
        style={[styles.actionLayer, { width: reveal, backgroundColor: t.wash }]}
        importantForAccessibility={revealed ? 'auto' : 'no-hide-descendants'}
        accessibilityElementsHidden={!revealed}
      >
        {actions.map((a) => {
          const color = a.tone === 'red' ? t.red : t.accent2;
          return (
            <Pressable
              key={a.label}
              onPress={() => {
                hapticLight();
                close();
                a.onPress();
              }}
              style={({ pressed }) => [
                styles.actionBtn,
                {
                  backgroundColor: a.tone === 'red' ? t.redWash : t.accentSoft,
                  opacity: pressed ? 0.75 : 1,
                },
              ]}
            >
              <Feather name={a.icon} size={16} color={color} />
              <Text style={{ color, fontSize: 11, marginTop: 3, fontWeight: '500' }}>{a.label}</Text>
            </Pressable>
          );
        })}
      </View>
      <GestureDetector gesture={pan}>
        <Animated.View style={[{ backgroundColor: t.sid }, style]}>{children}</Animated.View>
      </GestureDetector>
    </View>
  );
}

/** 列表里的一项：分段标题，或者一行对话 */
type Item =
  | { kind: 'section'; section: Section; count: number }
  | { kind: 'row'; row: OverviewRow };

export const SessionList = memo(function SessionList({
  rows,
  devices,
  reachable,
  currentId,
  conn,
  filterKey,
  onFilter,
  projects,
  projectFilter,
  onProjectFilter,
  drawerOpen: controlledDrawerOpen,
  onDrawerOpenChange,
  onOpen,
  onSettings,
  onNew,
  onNewProject,
  onEditProject,
  onRefresh,
  error,
  onDelete,
  onPin,
  onRename,
  reconnecting,
}: {
  rows: OverviewRow[];
  /** tailnet 节点正在重连（启动 / 重启中）：机器标签上亮一个呼吸点 */
  reconnecting?: boolean;
  devices: Device[];
  reachable: Record<string, boolean>;
  currentId: string | null;
  conn: string;
  filterKey: string | null;
  onFilter: (key: string | null) => void;
  /** 当前机器上的已知项目（可选，用于把尚无会话的项目也展示在左侧项目抽屉里） */
  projects?: ProjectRef[];
  projectFilter: ProjectFilter;
  onProjectFilter: (filter: ProjectFilter) => void;
  drawerOpen?: boolean;
  onDrawerOpenChange?: (open: boolean) => void;
  onOpen: (deviceIndex: number, id: string) => void;
  onSettings: () => void;
  onNew: () => void;
  onNewProject?: () => void;
  onEditProject?: (projectName: string) => void;
  onRefresh: () => void;
  error?: string | null;
  onDelete: (deviceIndex: number, id: string) => void;
  onPin: (deviceIndex: number, id: string, pinned: boolean) => void;
  onRename: (deviceIndex: number, id: string, title: string) => void;
}) {
  const { tokens: t, isDark } = useTheme();
  const { width: winWidth } = useWindowDimensions();
  const [containerW, setContainerW] = useState(0);
  const [refreshing, setRefreshing] = useState(false);
  const [renaming, setRenaming] = useState<OverviewRow | null>(null);
  const [searching, setSearching] = useState(false);
  const [query, setQuery] = useState('');
  const [localDrawerOpen, setLocalDrawerOpen] = useState(false);
  const drawerOpen = controlledDrawerOpen ?? localDrawerOpen;
  // 当前唯一展开左滑菜单的行 key（UI 线程互斥）
  const activeSwipeKey = useSharedValue('');
  const filter = filterKey && devices.some((d) => deviceKey(d) === filterKey) ? filterKey : null;

  // 左侧项目抽屉宽度：占当前列表宽度的 ~74%（上限 280dp），会话列表往右挪开后右边仍露出一截
  const effectiveW = containerW > 0 ? containerW : winWidth;
  const drawerW = Math.min(280, Math.round(Math.max(200, effectiveW * 0.74)));
  const drawerTx = useSharedValue(0);
  const drawerCrossed = useSharedValue(false);

  const setDrawerState = useCallback(
    (open: boolean) => {
      setLocalDrawerOpen(open);
      onDrawerOpenChange?.(open);
    },
    [onDrawerOpenChange],
  );

  const openDrawer = useCallback(() => {
    activeSwipeKey.value = '';
    setDrawerState(true);
    drawerTx.value = withTiming(drawerW, { duration: 220, easing: Easing.out(Easing.cubic) });
  }, [activeSwipeKey, drawerTx, drawerW, setDrawerState]);

  const closeDrawer = useCallback(() => {
    setDrawerState(false);
    drawerTx.value = withTiming(0, { duration: 190, easing: Easing.out(Easing.cubic) });
  }, [drawerTx, setDrawerState]);

  // 外部（如 Android 返回键或切进会话）关掉抽屉时同步把会话列表滑回原位
  useEffect(() => {
    if (controlledDrawerOpen === undefined) return;
    drawerTx.value = withTiming(controlledDrawerOpen ? drawerW : 0, {
      duration: controlledDrawerOpen ? 220 : 190,
      easing: Easing.out(Easing.cubic),
    });
  }, [controlledDrawerOpen, drawerTx, drawerW]);

  // 会话列表区右滑 = 把会话列表往右推开，露出左侧项目列表（严格只认右滑，不抢左滑置顶/删除和纵滚）
  const openDrawerGesture = useMemo(
    () =>
      Gesture.Pan()
        .enabled(!drawerOpen)
        .activeOffsetX(16)
        .failOffsetX(-10)
        .failOffsetY([-24, 24])
        .onBegin(() => {
          drawerCrossed.value = false;
        })
        .onStart(() => {
          activeSwipeKey.value = '';
        })
        .onUpdate((e) => {
          const next = Math.max(0, Math.min(drawerW, e.translationX));
          drawerTx.value = next;
          const over = next > drawerW * 0.35;
          if (over !== drawerCrossed.value) {
            drawerCrossed.value = over;
            if (over) runOnJS(hapticLight)();
          }
        })
        .onEnd((e) => {
          const open = drawerTx.value > drawerW * 0.35 || e.velocityX > 450;
          if (open && !drawerCrossed.value) runOnJS(hapticLight)();
          drawerTx.value = withTiming(open ? drawerW : 0, {
            duration: open ? 200 : 170,
            easing: Easing.out(Easing.cubic),
          });
          runOnJS(setDrawerState)(open);
        })
        .onFinalize((_e, success) => {
          drawerCrossed.value = false;
          if (success) return;
          drawerTx.value = withTiming(0, { duration: 160, easing: Easing.out(Easing.cubic) });
          runOnJS(setDrawerState)(false);
        }),
    [activeSwipeKey, drawerCrossed, drawerOpen, drawerTx, drawerW, setDrawerState],
  );

  // 抽屉展开时左滑任意位置 = 把会话列表滑回原位收起项目抽屉
  const closeDrawerGesture = useMemo(
    () =>
      Gesture.Pan()
        .enabled(drawerOpen)
        .activeOffsetX(-12)
        .failOffsetY([-24, 24])
        .onUpdate((e) => {
          const next = Math.max(0, Math.min(drawerW, drawerW + e.translationX));
          drawerTx.value = next;
        })
        .onEnd((e) => {
          const keepOpen = drawerTx.value > drawerW * 0.65 && e.velocityX > -450;
          drawerTx.value = withTiming(keepOpen ? drawerW : 0, {
            duration: 180,
            easing: Easing.out(Easing.cubic),
          });
          if (!keepOpen) runOnJS(setDrawerState)(false);
        })
        .onFinalize((_e, success) => {
          if (success) return;
          drawerTx.value = withTiming(drawerOpen ? drawerW : 0, {
            duration: 160,
            easing: Easing.out(Easing.cubic),
          });
        }),
    [drawerOpen, drawerTx, drawerW, setDrawerState],
  );

  const sheetStyle = useAnimatedStyle(() => {
    const r = interpolate(drawerTx.value, [0, drawerW], [0, 14]);
    return {
      transform: [{ translateX: drawerTx.value }],
      borderTopLeftRadius: r,
      borderBottomLeftRadius: r,
      shadowOpacity: interpolate(drawerTx.value, [0, drawerW], [0, 0.16]),
    };
  });

  const drawerStyle = useAnimatedStyle(() => ({
    transform: [{ translateX: interpolate(drawerTx.value, [0, drawerW], [-28, 0]) }],
    opacity: interpolate(drawerTx.value, [0, drawerW * 0.35, drawerW], [0.35, 0.85, 1]),
  }));

  const scrimStyle = useAnimatedStyle(() => ({
    opacity: interpolate(drawerTx.value, [0, drawerW], [0, 0.18]),
  }));

  const { waitingByKey, runningByKey, allWaiting, allRunning } = useMemo(() => {
    const waiting: Record<string, number> = {};
    const running: Record<string, number> = {};
    let totalW = 0;
    let totalR = 0;
    for (const r of rows) {
      const sec = sectionOf(r.session);
      if (sec === 'waiting') {
        waiting[r.key] = (waiting[r.key] ?? 0) + 1;
        totalW += 1;
      } else if (sec === 'running') {
        running[r.key] = (running[r.key] ?? 0) + 1;
        totalR += 1;
      }
    }
    return { waitingByKey: waiting, runningByKey: running, allWaiting: totalW, allRunning: totalR };
  }, [rows]);

  const chipDevices = useMemo(() => {
    const rank = (key: string) => {
      if (reachable[key] === false) return 3;
      if ((waitingByKey[key] ?? 0) > 0) return 0;
      if ((runningByKey[key] ?? 0) > 0) return 1;
      return 2;
    };
    return devices
      .map((d, index) => {
        const key = deviceKey(d);
        return {
          d,
          index,
          key,
          waiting: waitingByKey[key] ?? 0,
          running: runningByKey[key] ?? 0,
        };
      })
      .map((x) => ({ ...x, rank: rank(x.key) }))
      .sort((a, b) => a.rank - b.rank);
  }, [devices, waitingByKey, runningByKey, reachable]);

  // 当前机器筛选下的会话（左侧项目列表按它汇总，确保看到的数字与当前机器一致）
  const machineRows = useMemo(
    () => (filter ? rows.filter((r) => r.key === filter) : rows),
    [rows, filter],
  );

  const projectItems = useMemo(
    () => buildProjectItems(machineRows, projects),
    [machineRows, projects],
  );

  const totalWaiting = useMemo(
    () => machineRows.reduce((n, r) => n + (r.session.waiting ? 1 : 0), 0),
    [machineRows],
  );

  const { items, shownCount } = useMemo<{ items: Item[]; shownCount: number }>(() => {
    const q = query.trim().toLowerCase();
    let shown = projectFilter
      ? machineRows.filter((r) => matchesProjectFilter(r, projectFilter))
      : machineRows;
    if (q) {
      shown = shown.filter(
        (r) =>
          r.session.title.toLowerCase().includes(q) ||
          (r.session.projectName ?? '').toLowerCase().includes(q) ||
          r.machine.toLowerCase().includes(q),
      );
    }
    const out: Item[] = [];
    let last: Section | null = null;
    let lastIndex = -1;
    for (const row of shown) {
      const sec = sectionOf(row.session);
      if (sec !== last) {
        out.push({ kind: 'section', section: sec, count: 1 });
        last = sec;
        lastIndex = out.length - 1;
      } else {
        const head = out[lastIndex];
        if (head.kind === 'section') head.count++;
      }
      out.push({ kind: 'row', row });
    }
    return { items: out, shownCount: shown.length };
  }, [machineRows, projectFilter, query]);

  const offline = devices.filter((d) => reachable[deviceKey(d)] === false).length;
  const filtered = devices.find((d) => deviceKey(d) === filter);

  const askRename = useCallback((row: OverviewRow) => {
    hapticLight();
    setRenaming(row);
  }, []);

  const confirmDelete = useCallback(
    (row: OverviewRow) => {
      if (row.stale) {
        Alert.alert('这台电脑现在连不上', `${row.machine} 现在连不上，删除要等它回来。`);
        return;
      }
      const s = row.session;
      Alert.alert(
        '删除这段对话？',
        (s.cron ?? 0) > 0
          ? `${s.title}\n\n这个会话的 ${s.cron} 个定时任务也会一并删除。`
          : s.title,
        [
          { text: '取消', style: 'cancel' },
          { text: '删除', style: 'destructive', onPress: () => onDelete(row.device, s.id) },
        ],
      );
    },
    [onDelete],
  );

  const togglePin = useCallback(
    (row: OverviewRow) => {
      if (row.stale) {
        Alert.alert('这台电脑现在连不上', `${row.machine} 现在连不上，置顶要等它回来。`);
        return;
      }
      onPin(row.device, row.session.id, !row.session.pinned);
    },
    [onPin],
  );

  const closeSwipes = useCallback(() => {
    activeSwipeKey.value = '';
  }, [activeSwipeKey]);

  const toggleSearch = useCallback(() => {
    hapticSelect();
    setSearching((v) => {
      if (v) setQuery('');
      return !v;
    });
  }, []);

  const keyExtractor = useCallback(
    (it: Item) => (it.kind === 'section' ? `s:${it.section}` : `${it.row.key}:${it.row.session.id}`),
    [],
  );
  const showMachine = filter === null;
  const renderItem = useCallback(
    ({ item }: { item: Item }) =>
      item.kind === 'section' ? (
        <View style={styles.sect}>
          <Text style={[styles.sectText, { color: item.section === 'waiting' ? t.amber : t.faint }]}>
            {SECTION_LABEL[item.section]}
          </Text>
          <Text style={[styles.sectCount, { color: item.section === 'waiting' ? t.amber : t.faint }]}>
            {item.count}
          </Text>
        </View>
      ) : (
        <SessionRow
          rowKey={`${item.row.key}:${item.row.session.id}`}
          activeSwipeKey={activeSwipeKey}
          row={item.row}
          selected={item.row.session.id === currentId}
          machine={showMachine}
          reconnecting={!!reconnecting}
          onOpen={onOpen}
          onDeleteRow={confirmDelete}
          onPinRow={togglePin}
          onRename={askRename}
        />
      ),
    [t.amber, t.faint, activeSwipeKey, currentId, showMachine, reconnecting, onOpen, confirmDelete, togglePin, askRename],
  );

  const listEmpty = useMemo(
    () => (
      <View style={styles.empty}>
        <Text style={{ color: t.faint, fontSize: 13 }}>
          {query.trim()
            ? '没有找到匹配的对话'
            : projectFilter
              ? '这个项目下还没有对话'
              : filter
                ? '这台电脑上还没有对话'
                : '还没有对话'}
        </Text>
      </View>
    ),
    [filter, projectFilter, query, t.faint],
  );

  const pickProject = useCallback(
    (next: ProjectFilter) => {
      hapticSelect();
      onProjectFilter(next);
      closeDrawer();
    },
    [closeDrawer, onProjectFilter],
  );

  const activeProjectTitle = projectFilterLabel(projectFilter);

  return (
    <GestureDetector gesture={closeDrawerGesture}>
      <View
        style={[styles.root, styles.drawerHost, { backgroundColor: t.bg }]}
        onLayout={(e) => {
          const w = e.nativeEvent.layout.width;
          if (w > 0 && Math.abs(w - containerW) > 1) setContainerW(w);
        }}
      >
        {/* 左侧项目抽屉：平铺在会话列表下方，会话列表往右挪开时露出来，可直接点选 */}
        <Animated.View
          style={[
            styles.drawer,
            { width: drawerW, backgroundColor: t.bg, borderRightColor: t.border },
            drawerStyle,
          ]}
          pointerEvents={drawerOpen ? 'auto' : 'none'}
        >
          <View style={[styles.drawerHead, { borderBottomColor: t.border }]}>
            <Text style={[styles.drawerTitle, { color: t.title }]}>项目</Text>
            <Text style={[styles.drawerSub, { color: t.faint }]} numberOfLines={1}>
              {filtered ? filtered.label || filtered.baseUrl : `${projectItems.length} 组`}
            </Text>
          </View>
          <ScrollView contentContainerStyle={styles.drawerList} keyboardShouldPersistTaps="handled">
            <Pressable
              onPress={() => pickProject(null)}
              style={({ pressed }) => [
                styles.drawerRow,
                projectFilter === null && {
                  backgroundColor: t.activeRow,
                  borderColor: t.border,
                },
                projectFilter !== null && pressed && { backgroundColor: t.wash },
              ]}
            >
              <Feather
                name="layers"
                size={15}
                color={projectFilter === null ? t.accent2 : t.faint}
              />
              <Text
                style={[
                  styles.drawerRowName,
                  { color: projectFilter === null ? t.accent2 : t.text },
                  projectFilter === null && styles.drawerRowNameOn,
                ]}
                numberOfLines={1}
              >
                全部项目
              </Text>
              {totalWaiting > 0 ? (
                <View style={[styles.drawerWaitPill, { backgroundColor: t.amberWash, borderColor: t.amberLine }]}>
                  <Text style={[styles.drawerWaitText, { color: t.amber }]}>{totalWaiting}</Text>
                </View>
              ) : null}
              <Text style={[styles.drawerCount, { color: t.faint }]}>{machineRows.length}</Text>
            </Pressable>

            {projectItems.map((item) => {
              const on = projectFilterEqual(projectFilter, item.filter);
              const isNamed = item.filter.kind === 'project';
              const icon = isNamed ? 'folder' : 'inbox';
              return (
                <Pressable
                  key={item.key}
                  onPress={() => pickProject(item.filter)}
                  onLongPress={
                    isNamed && onEditProject
                      ? () => {
                          hapticLight();
                          closeDrawer();
                          onEditProject(item.name);
                        }
                      : undefined
                  }
                  delayLongPress={380}
                  style={({ pressed }) => [
                    styles.drawerRow,
                    on && {
                      backgroundColor: t.activeRow,
                      borderColor: t.border,
                    },
                    !on && pressed && { backgroundColor: t.wash },
                  ]}
                >
                  <Feather name={icon} size={15} color={on ? t.accent2 : t.faint} />
                  <Text
                    style={[
                      styles.drawerRowName,
                      { color: on ? t.accent2 : t.text },
                      on && styles.drawerRowNameOn,
                    ]}
                    numberOfLines={1}
                  >
                    {item.name}
                  </Text>
                  {item.waiting > 0 ? (
                    <View style={[styles.drawerWaitPill, { backgroundColor: t.amberWash, borderColor: t.amberLine }]}>
                      <Text style={[styles.drawerWaitText, { color: t.amber }]}>{item.waiting}</Text>
                    </View>
                  ) : item.running > 0 ? (
                    <PulseDot color={t.accent} size={6} active />
                  ) : null}
                  <Text style={[styles.drawerCount, { color: t.faint }]}>{item.count}</Text>
                  {isNamed && onEditProject ? (
                    <Pressable
                      onPress={(e) => {
                        e.stopPropagation();
                        hapticLight();
                        closeDrawer();
                        onEditProject(item.name);
                      }}
                      hitSlop={6}
                      accessibilityLabel={`编辑项目 ${item.name}`}
                      style={({ pressed }) => [
                        styles.drawerEditBtn,
                        pressed && { backgroundColor: t.washStrong },
                      ]}
                    >
                      <Feather name="edit-2" size={13} color={t.faint} />
                    </Pressable>
                  ) : null}
                </Pressable>
              );
            })}
          </ScrollView>
          {onNewProject ? (
            <View style={[styles.drawerFoot, { borderTopColor: t.border }]}>
              <Pressable
                onPress={() => {
                  hapticLight();
                  closeDrawer();
                  onNewProject();
                }}
                accessibilityLabel="新建项目"
                style={({ pressed }) => [
                  styles.drawerNewBtn,
                  {
                    backgroundColor: pressed ? t.washStrong : t.wash,
                    borderColor: t.border,
                  },
                ]}
              >
                <Feather name="plus" size={15} color={t.accent2} />
                <Text style={[styles.drawerNewText, { color: t.accent2 }]}>新建项目</Text>
              </Pressable>
            </View>
          ) : null}
        </Animated.View>

        {/* 上层会话列表：右滑时整体往右移出一截，露出左边项目列表，右边仍可见 */}
        <Animated.View
          style={[
            styles.sheet,
            { backgroundColor: t.sid, shadowColor: t.shadow, borderLeftColor: t.border },
            drawerOpen && styles.sheetBorder,
            sheetStyle,
          ]}
        >
          <View style={styles.head}>
            <Pressable
              onPress={() => {
                hapticLight();
                if (drawerOpen) closeDrawer();
                else openDrawer();
              }}
              accessibilityLabel="切换项目"
              style={({ pressed }) => [
                styles.drawerBtn,
                { backgroundColor: projectFilter ? t.accentSoft : pressed ? t.wash : 'transparent' },
              ]}
            >
              <Feather name="folder" size={19} color={projectFilter ? t.accent2 : t.faint} />
            </Pressable>
            <View style={styles.headText}>
              <View style={styles.brandRow}>
                <Text style={[styles.brand, { color: t.title }]} numberOfLines={1}>
                  {activeProjectTitle || '所有对话'}
                </Text>
                {projectFilter ? (
                  <Pressable
                    onPress={() => {
                      hapticSelect();
                      onProjectFilter(null);
                    }}
                    hitSlop={6}
                    accessibilityLabel="清除项目筛选"
                    style={({ pressed }) => [
                      styles.clearProj,
                      { backgroundColor: pressed ? t.washStrong : t.wash, borderColor: t.border },
                    ]}
                  >
                    <Feather name="x" size={12} color={t.dim} />
                  </Pressable>
                ) : null}
              </View>
              <View style={styles.subRow}>
                <View style={[styles.onlineDot, { backgroundColor: offline > 0 ? t.amber : t.green }]} />
                <Text style={[styles.sub, { color: t.faint }]} numberOfLines={1}>
                  {filtered
                    ? `${filtered.label || filtered.baseUrl} · ${shownCount} 段对话${
                        reachable[deviceKey(filtered)] === false ? ' · 连不上' : ''
                      }`
                    : projectFilter
                      ? `${shownCount} 段对话 · ${devices.length} 台电脑`
                      : `${devices.length} 台电脑 · ${devices.length - offline} 台在线`}
                  {reconnecting ? ' · tailnet 重连中' : ''}
                </Text>
              </View>
              {error ? (
                <Pressable
                  onPress={onRefresh}
                  style={({ pressed }) => [styles.errLine, { backgroundColor: pressed ? t.redWash : 'transparent' }]}
                >
                  <Text style={{ color: t.red, fontSize: 11.5 }} numberOfLines={2}>
                    {error} · 点这里重试
                  </Text>
                </Pressable>
              ) : null}
            </View>
            <Pressable
              onPress={toggleSearch}
              accessibilityLabel="搜索对话"
              style={({ pressed }) => [
                styles.gear,
                { backgroundColor: searching ? t.accentSoft : pressed ? t.wash : 'transparent' },
              ]}
            >
              <Feather name="search" size={20} color={searching ? t.accent2 : t.faint} />
            </Pressable>
            <Pressable
              onPress={onSettings}
              accessibilityLabel="电脑与设置"
              style={({ pressed }) => [styles.gear, { backgroundColor: pressed ? t.wash : 'transparent' }]}
            >
              <Feather name="settings" size={20} color={t.faint} />
            </Pressable>
          </View>

          {searching ? (
            <Animated.View entering={FadeIn.duration(140)} style={styles.searchWrap}>
              <View style={[styles.searchBox, { backgroundColor: t.panel, borderColor: t.border }]}>
                <Feather name="search" size={14} color={t.faint} />
                <TextInput
                  value={query}
                  onChangeText={setQuery}
                  autoFocus
                  placeholder="搜标题、项目或电脑…"
                  placeholderTextColor={t.faint}
                  returnKeyType="search"
                  style={[styles.searchInput, { color: t.text }]}
                />
                {query ? (
                  <Pressable onPress={() => setQuery('')} hitSlop={8} accessibilityLabel="清空搜索">
                    <Feather name="x-circle" size={14} color={t.faint} />
                  </Pressable>
                ) : null}
              </View>
            </Animated.View>
          ) : null}

          {/* 顶部机器筛选栏放在右滑手势外，横向滑动筛选永远不会误触发抽屉 */}
          <View style={styles.chipsRow}>
            <Pressable
              onPress={() => {
                hapticSelect();
                onFilter(null);
              }}
              style={[
                styles.chip,
                { borderColor: 'transparent' },
                filter === null && { backgroundColor: t.accentSoft, borderColor: t.accentLine },
                filter !== null &&
                  allWaiting > 0 && { backgroundColor: t.amberWash, borderColor: t.amberLine },
                filter !== null &&
                  allWaiting === 0 &&
                  allRunning > 0 && { borderColor: t.accentLineSoft },
              ]}
            >
              <Text style={[styles.chipText, { color: filter === null ? t.accent2 : t.dim }]}>全部</Text>
              {allWaiting > 0 ? (
                <View style={[styles.chipBadge, { backgroundColor: t.amberWash, borderColor: t.amberLine }]}>
                  <PulseDot color={t.amber} size={5} active />
                  <Text style={[styles.chipBadgeText, { color: t.amber }, TABULAR_NUMS]}>{allWaiting}</Text>
                </View>
              ) : null}
              {allRunning > 0 ? (
                <View style={[styles.chipBadge, { backgroundColor: t.accentSoft, borderColor: t.accentLine }]}>
                  <PulseDot color={t.accent} size={5} active />
                  <Text style={[styles.chipBadgeText, { color: t.accent2 }, TABULAR_NUMS]}>{allRunning}</Text>
                </View>
              ) : null}
            </Pressable>
            <ScrollView
              horizontal
              showsHorizontalScrollIndicator={false}
              style={styles.chips}
              contentContainerStyle={styles.chipsInner}
            >
              {chipDevices.map(({ d, key, waiting, running }) => {
                const on = filter === key;
                const dead = reachable[key] === false;
                const label = d.label || d.baseUrl.replace(/^https?:\/\//, '');
                const a11yParts = [label];
                if (waiting > 0) a11yParts.push(`${waiting} 个等待操作`);
                if (running > 0) a11yParts.push(`${running} 个正在运行`);
                if (dead) a11yParts.push('连不上');
                return (
                  <Pressable
                    key={key}
                    onPress={() => {
                      hapticSelect();
                      onFilter(on ? null : key);
                    }}
                    accessibilityLabel={a11yParts.join('，')}
                    style={[
                      styles.chip,
                      { borderColor: t.border },
                      !on && !dead && waiting > 0 && { backgroundColor: t.amberWash, borderColor: t.amberLine },
                      !on && !dead && waiting === 0 && running > 0 && { borderColor: t.accentLineSoft },
                      on && { backgroundColor: t.accentSoft, borderColor: t.accentLine },
                      dead && { opacity: 0.45 },
                    ]}
                  >
                    {reconnecting && waiting === 0 && running === 0 ? (
                      <PulseDot color={t.amber} size={5} active />
                    ) : null}
                    <Text
                      style={[styles.chipText, { color: machineColor(key, isDark) }]}
                      numberOfLines={1}
                    >
                      {label}
                    </Text>
                    {waiting > 0 ? (
                      <View style={[styles.chipBadge, { backgroundColor: t.amberWash, borderColor: t.amberLine }]}>
                        <PulseDot color={t.amber} size={5} active />
                        <Text style={[styles.chipBadgeText, { color: t.amber }, TABULAR_NUMS]}>{waiting}</Text>
                      </View>
                    ) : null}
                    {running > 0 ? (
                      <View style={[styles.chipBadge, { backgroundColor: t.accentSoft, borderColor: t.accentLine }]}>
                        <PulseDot color={t.accent} size={5} active />
                        <Text style={[styles.chipBadgeText, { color: t.accent2 }, TABULAR_NUMS]}>{running}</Text>
                      </View>
                    ) : null}
                  </Pressable>
                );
              })}
            </ScrollView>
          </View>

          <GestureDetector gesture={openDrawerGesture}>
            <View style={styles.root}>
              <FlatList
                data={items}
                keyExtractor={keyExtractor}
                contentContainerStyle={styles.listContent}
                initialNumToRender={16}
                maxToRenderPerBatch={10}
                windowSize={9}
                removeClippedSubviews={Platform.OS === 'android'}
                keyboardDismissMode="on-drag"
                keyboardShouldPersistTaps="handled"
                onScrollBeginDrag={closeSwipes}
                refreshControl={
                  <RefreshControl
                    refreshing={refreshing}
                    onRefresh={() => {
                      setRefreshing(true);
                      onRefresh();
                      setTimeout(() => setRefreshing(false), 600);
                    }}
                    tintColor={t.faint}
                  />
                }
                ListEmptyComponent={listEmpty}
                renderItem={renderItem}
              />
              {!drawerOpen ? (
                <Pressable
                  onPress={() => {
                    hapticLight();
                    onNew();
                  }}
                  accessibilityRole="button"
                  accessibilityLabel="新建对话"
                  style={({ pressed }) => [
                    styles.fab,
                    {
                      backgroundColor: pressed ? t.accentHover : t.accentStrong,
                      shadowColor: t.shadow,
                    },
                  ]}
                >
                  <Feather name="plus" size={24} color={t.onAccent} />
                </Pressable>
              ) : null}
            </View>
          </GestureDetector>

          {/* 抽屉打开时盖在右侧露出的会话列表上：淡淡一层压暗，点一下顺手收起 */}
          <Animated.View
            style={[styles.scrim, { backgroundColor: t.scrim }, scrimStyle]}
            pointerEvents={drawerOpen ? 'auto' : 'none'}
          >
            <Pressable
              style={StyleSheet.absoluteFill}
              onPress={closeDrawer}
              accessibilityRole="button"
              accessibilityLabel="收起项目列表"
            />
          </Animated.View>

          {renaming ? (
            <RenameDialog
              initial={renaming.session.title}
              onCancel={() => setRenaming(null)}
              onSave={(title) => {
                const row = renaming;
                setRenaming(null);
                onRename(row.device, row.session.id, title);
              }}
            />
          ) : null}
        </Animated.View>
      </View>
    </GestureDetector>
  );
});

const SessionRow = memo(function SessionRow({
  rowKey,
  activeSwipeKey,
  row,
  selected,
  machine,
  reconnecting,
  onOpen,
  onDeleteRow,
  onPinRow,
  onRename,
}: {
  rowKey: string;
  activeSwipeKey: SharedValue<string>;
  row: OverviewRow;
  selected: boolean;
  machine: boolean;
  reconnecting?: boolean;
  onOpen: (deviceIndex: number, id: string) => void;
  onDeleteRow: (row: OverviewRow) => void;
  onPinRow: (row: OverviewRow) => void;
  onRename: (row: OverviewRow) => void;
}) {
  const { tokens: t, isDark } = useTheme();
  const s = row.session;
  const badge = badgeOf(s);
  const revealedRef = useRef(false);

  const handlePin = useCallback(() => onPinRow(row), [onPinRow, row]);
  const handleDelete = useCallback(() => onDeleteRow(row), [onDeleteRow, row]);
  const handleRevealed = useCallback((open: boolean) => {
    revealedRef.current = open;
  }, []);

  const handlePress = useCallback(() => {
    // 这一行正敞开着左滑按钮时，点行本身先收起，不误进对话
    if (revealedRef.current) {
      activeSwipeKey.value = '';
      return;
    }
    onOpen(row.device, s.id);
  }, [activeSwipeKey, onOpen, row.device, s.id]);

  const handleLongPress = useCallback(() => {
    if (revealedRef.current) return;
    onRename(row);
  }, [onRename, row]);

  const actions = useMemo<SwipeAction[]>(
    () => [
      {
        label: s.pinned ? '取消置顶' : '置顶',
        icon: 'bookmark',
        tone: 'accent',
        onPress: handlePin,
      },
      {
        label: '删除',
        icon: 'trash-2',
        tone: 'red',
        onPress: handleDelete,
      },
    ],
    [s.pinned, handlePin, handleDelete],
  );

  return (
    <SwipeRow
      rowKey={rowKey}
      activeSwipeKey={activeSwipeKey}
      actions={actions}
      onRevealedChange={handleRevealed}
    >
      <Pressable
        onPress={handlePress}
        onLongPress={handleLongPress}
        delayLongPress={400}
        style={({ pressed }) => [
          styles.row,
          selected && {
            backgroundColor: t.activeRow,
            borderColor: t.border,
            shadowColor: t.shadow,
            shadowOpacity: 0.08,
            shadowRadius: 3,
            shadowOffset: { width: 0, height: 1 },
          },
          !selected && pressed && { backgroundColor: t.wash },
        ]}
      >
        <View style={row.stale ? styles.stale : undefined}>
          {/* 第一行只留置顶图标 + 标题 + 核心状态徽章，保证标题在窄屏上也有足够阅读宽度 */}
          <View style={styles.rowTop}>
            {s.pinned ? <Feather name="bookmark" size={12} color={t.accent2} style={{ marginTop: 1 }} /> : null}
            <Text style={[styles.rowTitle, { color: t.title }]} numberOfLines={1}>
              {s.title}
            </Text>
            {badge ? <Badge {...badge} t={t} /> : null}
          </View>
          {/* 第二行放机器名、项目/时间以及次要元信息（渠道 / 定时闹钟） */}
          <View style={styles.rowSubRow}>
            {machine ? (
              <>
                {reconnecting ? <PulseDot color={t.amber} size={5} active /> : null}
                <Text
                  style={[styles.rowMachine, { color: machineColor(row.key, isDark) }]}
                  numberOfLines={1}
                >
                  {row.machine}
                </Text>
                <Text style={[styles.rowSub, { color: t.faint }]}>·</Text>
              </>
            ) : null}
            <Text style={[styles.rowSub, styles.rowSubFlex, { color: t.faint }]} numberOfLines={1}>
              {s.projectName ? `${s.projectName} · ` : ''}
              {formatUpdatedAt(s.updatedAt)}
              {row.stale ? ' · 连不上' : ''}
            </Text>
            {s.computerMode ? (
              <View style={[styles.sourcePill, { borderColor: t.accentLine, backgroundColor: t.accentSoft }]}>
                <Text style={[styles.sourcePillText, { color: t.accent2 }]} numberOfLines={1}>
                  电脑
                </Text>
              </View>
            ) : null}
            {s.channelSession ? (
              <View style={[styles.sourcePill, { borderColor: t.border }]}>
                <Text style={[styles.sourcePillText, { color: t.faint }]} numberOfLines={1}>
                  {s.channelName || '渠道'}
                </Text>
              </View>
            ) : null}
            {(s.cron ?? 0) > 0 ? <CronPill cron={s.cron ?? 0} next={s.cronNext} t={t} /> : null}
          </View>
        </View>
      </Pressable>
    </SwipeRow>
  );
});

const styles = StyleSheet.create({
  root: { flex: 1 },
  drawerHost: { overflow: 'hidden' },
  drawer: {
    position: 'absolute',
    left: 0,
    top: 0,
    bottom: 0,
    borderRightWidth: StyleSheet.hairlineWidth,
  },
  drawerHead: {
    flexDirection: 'row',
    alignItems: 'baseline',
    justifyContent: 'space-between',
    gap: 8,
    paddingTop: 18,
    paddingHorizontal: 16,
    paddingBottom: 12,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  drawerTitle: { fontSize: 18, fontWeight: '700', letterSpacing: -0.3 },
  drawerSub: { fontSize: 12, flexShrink: 1 },
  drawerList: { paddingHorizontal: 10, paddingVertical: 10, gap: 3 },
  drawerRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    minHeight: 42,
    paddingHorizontal: 11,
    paddingVertical: 8,
    borderRadius: 10,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'transparent',
  },
  drawerRowName: { flex: 1, fontSize: 14.5 },
  drawerRowNameOn: { fontWeight: '600' },
  drawerWaitPill: {
    paddingHorizontal: 6,
    paddingVertical: 1,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  drawerWaitText: { fontSize: 11, fontWeight: '600' },
  drawerCount: { fontSize: 12, minWidth: 18, textAlign: 'right' },
  drawerEditBtn: {
    width: 26,
    height: 26,
    borderRadius: 7,
    alignItems: 'center',
    justifyContent: 'center',
    marginRight: -4,
  },
  drawerFoot: {
    paddingHorizontal: 10,
    paddingVertical: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  drawerNewBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
    height: 40,
    borderRadius: 10,
    borderWidth: StyleSheet.hairlineWidth,
  },
  drawerNewText: { fontSize: 13.5, fontWeight: '600' },
  sheet: {
    flex: 1,
    shadowRadius: 14,
    shadowOffset: { width: -4, height: 0 },
    elevation: 6,
  },
  sheetBorder: {
    borderLeftWidth: StyleSheet.hairlineWidth,
  },
  scrim: {
    position: 'absolute',
    left: 0,
    right: 0,
    top: 0,
    bottom: 0,
    zIndex: 20,
  },
  head: { flexDirection: 'row', alignItems: 'flex-start', gap: 4, paddingTop: 14, paddingHorizontal: 12, paddingBottom: 8 },
  drawerBtn: { width: 40, height: 44, borderRadius: 12, alignItems: 'center', justifyContent: 'center' },
  headText: { flex: 1, minWidth: 0, paddingLeft: 2 },
  brandRow: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  brand: { fontSize: 22, fontWeight: '700', letterSpacing: -0.4, flexShrink: 1 },
  clearProj: {
    width: 22,
    height: 22,
    borderRadius: 11,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  subRow: { flexDirection: 'row', alignItems: 'center', gap: 6, marginTop: 4 },
  onlineDot: { width: 6, height: 6, borderRadius: 3 },
  sub: { fontSize: 13, flexShrink: 1 },
  errLine: { paddingHorizontal: 14, paddingVertical: 8, borderRadius: 8, marginTop: 6 },
  gear: { width: 42, height: 44, borderRadius: 12, alignItems: 'center', justifyContent: 'center', marginTop: 0 },

  searchWrap: { paddingHorizontal: 16, paddingBottom: 8 },
  searchBox: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    height: 44,
    borderRadius: 12,
    borderWidth: 1,
    paddingHorizontal: 12,
  },
  searchInput: { flex: 1, fontSize: 15, padding: 0 },

  chipsRow: { flexDirection: 'row', alignItems: 'center', gap: 7, paddingLeft: 16, paddingBottom: 8 },
  chips: { flexGrow: 0, flexShrink: 1 },
  chipsInner: { gap: 7, alignItems: 'center', paddingRight: 16 },
  chip: {
    height: 38,
    borderRadius: 19,
    paddingHorizontal: 13,
    borderWidth: 1,
    borderColor: 'transparent',
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    maxWidth: 240,
  },
  chipText: { fontSize: 13.5, flexShrink: 1 },
  chipBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 6,
    paddingVertical: 2,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
    flexShrink: 0,
  },
  chipBadgeText: { fontSize: 11.5, fontWeight: '600' },

  listContent: { paddingHorizontal: 8, paddingTop: 2, paddingBottom: 88 },
  fab: {
    position: 'absolute',
    right: 18,
    bottom: 18,
    width: 54,
    height: 54,
    borderRadius: 27,
    alignItems: 'center',
    justifyContent: 'center',
    shadowOpacity: 0.22,
    shadowRadius: 10,
    shadowOffset: { width: 0, height: 4 },
    elevation: 6,
  },
  empty: { alignItems: 'center', paddingTop: 48 },
  sect: { flexDirection: 'row', alignItems: 'baseline', gap: 7, paddingTop: 16, paddingHorizontal: 10, paddingBottom: 6 },
  sectText: { fontSize: 12.5, fontWeight: '600', letterSpacing: 0.4 },
  sectCount: { fontSize: 12, opacity: 0.75 },

  swipeWrap: { borderRadius: 10, overflow: 'hidden', marginVertical: 2 },
  actionLayer: { position: 'absolute', right: 0, top: 0, bottom: 0, flexDirection: 'row' },
  actionBtn: { width: ACTION_WIDTH, alignItems: 'center', justifyContent: 'center' },
  row: { borderRadius: 12, borderWidth: 1, borderColor: 'transparent', paddingTop: 14, paddingHorizontal: 12, paddingBottom: 14 },
  rowTop: { flexDirection: 'row', alignItems: 'center', gap: 7 },
  rowTitle: { flex: 1, minWidth: 0, fontSize: 16, fontWeight: '600' },
  rowSubRow: { flexDirection: 'row', alignItems: 'center', gap: 5, marginTop: 6 },
  rowMachine: { fontSize: 13, fontWeight: '500', maxWidth: 120 },
  rowSub: { fontSize: 13 },
  rowSubFlex: { flex: 1, minWidth: 0 },
  stale: { opacity: 0.5 },
  sourcePill: { borderWidth: 1, borderRadius: 20, paddingHorizontal: 8, paddingVertical: 3, maxWidth: 90 },
  cronPill: { flexDirection: 'row', alignItems: 'center', gap: 3, paddingHorizontal: 5, maxWidth: undefined },
  sourcePillText: { fontSize: 11.5 },

  pill: { flexDirection: 'row', alignItems: 'center', gap: 5, borderWidth: 1, borderColor: 'transparent', borderRadius: 20, paddingHorizontal: 9, paddingVertical: 4 },
  pillText: { fontSize: 12 },
});
