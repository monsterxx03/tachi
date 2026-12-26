import { Feather } from '@expo/vector-icons';
import { memo, useCallback, useEffect, useMemo, useRef, useState, type ComponentRef } from 'react';
import {
  ActivityIndicator,
  FlatList,
  type NativeScrollEvent,
  type NativeSyntheticEvent,
  Modal,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import type { FileSource } from '../api/client';
import { pickDocument, pickPhoto, type PickedFile } from '../api/pick';
import type {
  AgentPanelRow,
  AttachmentRef,
  BtwNote,
  CommandDef,
  CommandNotice,
  ComputerControlAction,
  ComputerState,
  PendingAsk,
  PendingMessage,
  PermissionDecision,
  SendMode,
  SessionMessage,
  SessionSummary,
  Snapshot,
  UploadedFile,
} from '../api/types';
import type { Live } from '../state/mobile';
import { type OverviewRow, sectionOf } from '../state/overview';
import { buildAskItems, buildItems, buildLiveTail, type Item, type ProcessStep } from '../state/items';
import { agentRef, candidateNamespaces, matchAgents, matchSessions, queryRef, refAt, sessionRef, spliceRef } from './refs';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import Animated, {
  Easing,
  FadeInDown,
  FadeOutDown,
  interpolate,
  runOnJS,
  useAnimatedStyle,
  useSharedValue,
  withRepeat,
  withTiming,
} from 'react-native-reanimated';
import { Gesture, GestureDetector } from 'react-native-gesture-handler';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT, TABULAR_NUMS, type ThemeTokens } from '../theme/tokens';
import { PulseDot, ThinkingDots } from './controls';
import { hapticLight, hapticMedium, hapticSelect } from './haptics';
import { machineColor as colorForMachine } from './machineColor';
import { MessageView, Thinking, ToolCard } from './Message';
import { Markdown, StreamingMarkdown } from './Markdown';
import { ModelPicker } from './ModelPicker';
import { resolveActivePlans, type PlanData } from './plan';
import { PlanDock } from './PlanCard';
import { RenameDialog } from './RenameDialog';
import { toolDisplayName } from './toolLabel';
import {
  FALLBACK_MOBILE_COMMANDS,
  isSkillReloadCommand,
  isStopAllCommand,
  parseModelCommand,
  slashPickerState,
} from './slash';

/**
 * 离底部多远才算「滚上去读历史了」。一屏的一半上下：比这更近时往回滑两下就到底了，
 * 浮出胶囊反而挡消息。
 */
const STAY_AWAY = 320;
/**
 * 「贴着底」的容差（倒序坐标里 contentOffset.y 离 0 多近还算在看最新处）。
 * 只给手滑留一点余量：读者有意往上翻了几十像素，就不该再被输出拽回底部。
 */
const FOLLOW_NEAR_BOTTOM = 24;
/**
 * 倒序列表的「钉住可见内容」：流式文字是挂在列表头部的，新来的历史插在数据开头，
 * 二者都长在倒序坐标的起点（视觉底部）—— 不锚住的话 contentOffset 不变，画面里换成
 * 更靠新的那一截，往上翻着读的历史就被一路往下拉。native 按最靠底的可见单元算位移补偿；
 * 只有本来就贴着底（到 0 的距离在容差内）才继续跟到 0。
 */
const KEEP_VISIBLE_POSITION: { minIndexForVisible: number; autoscrollToTopThreshold: number } = {
  minIndexForVisible: 0,
  autoscrollToTopThreshold: FOLLOW_NEAR_BOTTOM,
};
/** 两次点击间隔在这以内算双击（回到底部） */
const DOUBLE_TAP = 300;

/**
 * 停止按钮：和桌面那个一模一样 —— 一圈红色在转，中间一个小方块。
 *
 * 桌面把「正在生成、点这里停」做成了一个转动的圆环（`chat.css` 的 `.stop-btn`），因为一个静止的
 * 方块读起来像「发一条」；手机这里跟着同一个形状，就不必再写一行「打断」的文字去解释它。
 * 环转在 UI 线程上（reanimated 的共享值），JS 线程正被这一轮的事件占着也照样匀速。
 */
function StopRing({ t }: { t: ThemeTokens }) {
  const spin = useSharedValue(0);
  useEffect(() => {
    spin.value = withRepeat(withTiming(360, { duration: 800, easing: Easing.linear }), -1, false);
  }, [spin]);
  const ring = useAnimatedStyle(() => ({ transform: [{ rotate: `${spin.value}deg` }] }));
  return (
    <View
      style={[
        styles.stopBtn,
        { borderColor: t.redLine, backgroundColor: t.panel, shadowColor: t.shadow },
      ]}
    >
      <Animated.View
        style={[styles.stopRing, { borderTopColor: t.red, borderRightColor: t.redLine }, ring]}
      />
      <View style={[styles.stopSquare, { backgroundColor: t.red }]} />
    </View>
  );
}

/** 输入框里挂着的一个待发文件：传完的带 file，正在传的没有，失败的那条带 error。 */
type Attach = { key: string; name: string; size?: number; file?: UploadedFile; error?: string };

/** 待发送那一条：往上划够这么远 = 现在就发，往下划够这么远 = 删掉 */
const PENDING_SWIPE = 26;

/** `@session:` 候选最多列几行：手机屏幕就那么大，够不着的那几条不如让读者多打一个字。 */
const REF_PICK_LIMIT = 6;

/**
 * 待发送队列里的一条。**上滑 = 现在就发这一条**（正在跑就先停这一轮，见 state 的
 * `sendPending`），**下滑 = 从队列里删掉**。右边那个 × 留着：手势要有人解释，它不用。
 *
 * 跟手时整行换底色（上 = 发出去，下 = 删掉），松手前就知道会发生什么；松手过了阈值就顺着
 * 那个方向滑出去再落地，没过就弹回来。
 */
const PendingRow = memo(function PendingRow({
  text,
  onSendNow,
  onDrop,
}: {
  text: string;
  onSendNow: () => void;
  onDrop: () => void;
}) {
  const { tokens: t } = useTheme();
  const ty = useSharedValue(0);
  // -1 = 往上是「发」，1 = 往下是「删」，0 = 没动
  const dir = useSharedValue(0);
  const crossed = useSharedValue(false);

  const pan = useMemo(
    () =>
      Gesture.Pan()
        // 竖着 10px 才认领；横着先动 16px 就放弃（这里没有横向的事要做）
        .activeOffsetY([-10, 10])
        .failOffsetX([-16, 16])
        .onBegin(() => {
          crossed.value = false;
        })
        .onUpdate((e) => {
          ty.value = e.translationY;
          dir.value = e.translationY < 0 ? -1 : 1;
          const over = Math.abs(e.translationY) > PENDING_SWIPE;
          if (over !== crossed.value) {
            crossed.value = over;
            if (over) runOnJS(hapticLight)();
          }
        })
        .onEnd((e) => {
          const send = ty.value < -PENDING_SWIPE || e.velocityY < -700;
          const drop = ty.value > PENDING_SWIPE || e.velocityY > 700;
          if (send) {
            if (!crossed.value) runOnJS(hapticMedium)();
            ty.value = withTiming(-64, { duration: 150, easing: Easing.out(Easing.quad) }, () => {
              runOnJS(onSendNow)();
            });
            return;
          }
          if (drop) {
            if (!crossed.value) runOnJS(hapticLight)();
            ty.value = withTiming(64, { duration: 150, easing: Easing.out(Easing.quad) }, () => {
              runOnJS(onDrop)();
            });
            return;
          }
          ty.value = withTiming(0, { duration: 140, easing: Easing.out(Easing.cubic) });
          dir.value = 0;
        })
        // 被别处接管：归位，别停在半路
        .onFinalize((_e, success) => {
          crossed.value = false;
          if (success) return;
          ty.value = withTiming(0, { duration: 120, easing: Easing.out(Easing.cubic) });
          dir.value = 0;
        }),
    [crossed, dir, onDrop, onSendNow, ty],
  );

  const style = useAnimatedStyle(() => ({
    transform: [{ translateY: ty.value }],
    opacity: 1 - Math.min(1, Math.abs(ty.value) / 70),
    backgroundColor: dir.value === 0 ? 'transparent' : dir.value < 0 ? t.accentSoft : t.redWash,
  }));

  return (
    <GestureDetector gesture={pan}>
      <Animated.View
        style={[styles.pendingItem, styles.pendingRow, style]}
        accessibilityHint="上滑立即发送，下滑删掉"
      >
        <Text style={{ color: t.dim, fontSize: 12.5, flex: 1 }} numberOfLines={2}>
          {text}
        </Text>
        <Pressable onPress={onDrop} hitSlop={8}>
          <Feather name="x" size={13} color={t.faint} />
        </Pressable>
      </Animated.View>
    </GestureDetector>
  );
});

/** 回形针展开的三个入口之一。 */
function AttachItem({ icon, label, onPress }: { icon: keyof typeof Feather.glyphMap; label: string; onPress: () => void }) {
  const { tokens: t } = useTheme();
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      accessibilityLabel={label}
      style={({ pressed }) => [styles.attachItem, pressed && { backgroundColor: t.wash }]}
    >
      <Feather name={icon} size={15} color={t.dim} />
      <Text style={{ color: t.dim, fontSize: 12.5 }}>{label}</Text>
    </Pressable>
  );
}

/**
 * 底部：正在跑的时候多一行状态，发出去的话先进「待发送队列」（桌面的 pending 的手机版）。
 *
 * 运行中直接把这句发出去是错的：它会被当成插话立刻塞进正在流的这一轮，读者看到的是
 * 「已经发出去了」，而桌面那边是排队、在本轮工具调用结束后再插入。所以这里只有两件事：
 * 运行中发送 = 排队；「立即发送 · 打断」= 先停这一轮，等它真的结束了再把队列发出去。
 */
// 草稿按会话存着（文字 + 还没发出去的附件）：草稿属于这一段对话的界面状态，但手机端切到终端页 /
// 文件预览 / 会话信息 / 列表 / 新建或设置页时 Chat 会整个卸载，Composer 自己的 state 跟着就没了；
// 换个会话再回来也一样。按 session id 存在模块级 Map 里，切回来时原样装回。
type Draft = { text: string; files: Attach[] };
const draftStore = new Map<string, Draft>();

const Composer = memo(function Composer({
  running,
  waiting,
  pending,
  onSend,
  onUpload,
  onQueue,
  onDropPending,
  onSendPending,
  onClearPending,
  onSendPendingNow,
  onStop,
  sessions,
  currentId,
  loadAgents,
  loadCommands,
  providers,
  onPickModel,
  onOpenModelPicker,
  draftInsert,
  onDraftInserted,
  projectName,
  otherWaiting,
  otherRunning,
  onNewSession,
  onOpenSwitcher,
}: {
  running: boolean;
  waiting: string;
  pending: PendingMessage[];
  onSend: (text: string, mode: SendMode, files?: UploadedFile[]) => Promise<boolean>;
  onUpload: (f: PickedFile) => Promise<{ file?: UploadedFile; error?: string }>;
  onQueue: (text: string, files?: UploadedFile[]) => void;
  onDropPending: (index: number) => void;
  /** 队列里的一条「现在就发」（上滑） */
  onSendPending: (index: number) => void;
  onClearPending: () => void;
  onSendPendingNow: () => void;
  onStop: () => void;
  /** `@session:` 的候选：所有对话 */
  sessions: SessionSummary[];
  /** 正在写的这一段：引用自己不会展开出任何有用的东西，所以它不出现在候选里 */
  currentId: string;
  /** `@agent:` 的候选：向那台电脑要一次节点面板（每个会话取一次，失败可重试） */
  loadAgents: () => Promise<AgentPanelRow[]>;
  /** `/` 命令面板的候选：内置命令 + 当前会话启用的技能 */
  loadCommands: () => Promise<{ commands: CommandDef[]; skills: CommandDef[] }>;
  providers: string[];
  onPickModel: (name: string) => void;
  onOpenModelPicker: (initialQuery: string) => void;
  /** 从终端「发给 AI」带回来的引用文本 */
  draftInsert?: { seq: number; text: string } | null;
  onDraftInserted?: () => void;
  projectName?: string;
  otherWaiting?: number;
  otherRunning?: number;
  onNewSession?: () => void;
  onOpenSwitcher?: () => void;
}) {
  const { tokens: t } = useTheme();
  const insets = useSafeAreaInsets();
  const [draftSid, setDraftSid] = useState(currentId);
  const [text, setText] = useState(() => draftStore.get(currentId)?.text ?? '');
  // 输入岛聚焦时换成赤陶的边（桌面 `.composer-box:focus-within` 那圈 --shadow-dock-focus）
  const [focused, setFocused] = useState(false);
  // 光标所在的那个 `#` 查询；null = 没有候选面板。起止点都记下来：插入时要把
  // `@session:abc` 整段换掉，而不只是接在后面。
  const [refPick, setRefPick] = useState<{ start: number; end: number; query: string } | null>(null);
  const caretRef = useRef(0);
  // 文本的镜像：onSelectionChange 里的闭包可能是上一个 render 的，读 state 会晚一拍。
  const textRef = useRef(text);
  // 待发的文件：传完的带 file，正在传的没有，失败的那条带 error（读者可以删掉它再来一次）
  const [files, setFiles] = useState<Attach[]>(() => draftStore.get(currentId)?.files ?? []);
  // 换会话时（宽屏下 Composer 不卸载）先把上一位的草稿写回，再把这一位的装进来。在 render 里
  // 同步，免得新会话的第一帧还挂着上一段对话的字。
  // 传完的（file）和失败的（error）才进草稿：正在上传的那一条不进 —— 人走了之后那次上传的
  // 回调已经无人接收，存进去就永远是个转圈的上传中。
  const savableFiles = (list: Attach[]) => list.filter((f) => f.file || f.error);
  if (draftSid !== currentId) {
    const keep = savableFiles(files);
    if (text || keep.length > 0) draftStore.set(draftSid, { text, files: keep });
    else draftStore.delete(draftSid);
    const saved = draftStore.get(currentId);
    setDraftSid(currentId);
    setText(saved?.text ?? '');
    setFiles(saved?.files ?? []);
    textRef.current = saved?.text ?? '';
    caretRef.current = (saved?.text ?? '').length;
  }
  // 每次输入 / 改动附件都落进草稿；清空就把这一条删掉，不让空草稿一直挂着。
  useEffect(() => {
    if (!currentId || draftSid !== currentId) return;
    const keep = files.filter((f) => f.file || f.error);
    if (text || keep.length > 0) draftStore.set(currentId, { text, files: keep });
    else draftStore.delete(currentId);
  }, [currentId, draftSid, text, files]);
  const [menu, setMenu] = useState(false);
  const inputRef = useRef<ComponentRef<typeof TextInput>>(null);
  // 已经为「字还没提交」重试过一次；防止真的空着也反复失焦
  const retried = useRef(false);
  const submitRef = useRef<() => void>(() => {});
  const short = waiting === '等待你的授权' ? '等你授权' : waiting === '等待你的回答' ? '等你回答' : '';
  const uploading = files.some((f) => !f.file && !f.error);
  const ready = files.filter((f): f is Attach & { file: UploadedFile } => !!f.file);
  // 能发的东西：一句话，或者至少一个传完的文件（只发一张图、什么也不说是合法的）
  const canSend = !!text.trim() || ready.length > 0;

  // ── `/` 斜杠命令补全（与桌面端同款：内置命令 + 会话技能 + `/skill ` 子命令）──
  const [cmdList, setCmdList] = useState<CommandDef[]>(FALLBACK_MOBILE_COMMANDS);
  const [skillCmdList, setSkillCmdList] = useState<CommandDef[]>([]);
  const [cmdDismissed, setCmdDismissed] = useState<string | null>(null);
  const cmdSeqRef = useRef(0);

  const refreshCommands = useCallback(() => {
    const seq = ++cmdSeqRef.current;
    void loadCommands().then((res) => {
      if (seq !== cmdSeqRef.current) return;
      setCmdList(res.commands.length > 0 ? res.commands : FALLBACK_MOBILE_COMMANDS);
      setSkillCmdList(res.skills);
    });
  }, [loadCommands]);

  useEffect(() => {
    setCmdDismissed(null);
    refreshCommands();
  }, [currentId, refreshCommands]);

  // 从终端「发给 AI」跳回时，把内容放进输入框并聚焦，用户可以直接补充问题再发送。
  const lastDraftSeqRef = useRef(0);
  useEffect(() => {
    if (!draftInsert || draftInsert.seq === lastDraftSeqRef.current) return;
    lastDraftSeqRef.current = draftInsert.seq;
    const prev = textRef.current;
    const next = prev ? `${prev.replace(/\s*$/, '\n')}${draftInsert.text}` : draftInsert.text;
    textRef.current = next;
    caretRef.current = next.length;
    setText(next);
    onDraftInserted?.();
    requestAnimationFrame(() => {
      inputRef.current?.focus();
      inputRef.current?.setNativeProps({ selection: { start: next.length, end: next.length } });
    });
  }, [draftInsert, onDraftInserted]);

  const slash = useMemo(
    () => slashPickerState(text, cmdList, skillCmdList),
    [text, cmdList, skillCmdList],
  );
  const slashOpen = slash.query !== null && cmdDismissed !== slash.query;

  // 每次刚敲出 `/` 时刷新一次技能清单，确保刚新增或重载的技能立刻出现
  const prevSlashOpenRef = useRef(false);
  useEffect(() => {
    const active = slash.query !== null;
    if (active && !prevSlashOpenRef.current) {
      refreshCommands();
    }
    prevSlashOpenRef.current = active;
  }, [slash.query, refreshCommands]);

  const acceptCommand = useCallback(
    (cmd: CommandDef) => {
      hapticSelect();
      if (cmd.name === 'model') {
        textRef.current = '';
        caretRef.current = 0;
        setText('');
        setCmdDismissed(null);
        onOpenModelPicker('');
        return;
      }
      const next = `/${cmd.name} `;
      textRef.current = next;
      caretRef.current = next.length;
      setText(next);
      setCmdDismissed(null);
      requestAnimationFrame(() => {
        inputRef.current?.focus();
        inputRef.current?.setNativeProps({ selection: { start: next.length, end: next.length } });
      });
    },
    [onOpenModelPicker],
  );

  // ── `@session:` / `@agent:` 补全 ─────────────────────────────────────────
  // 一条实体引用就是一段文本 `@session:<id>` / `@agent:<id>`：展开发生在桌面那一侧（agent/atfile），手机只负责
  // 把拼写写对。所以「什么算引用」必须和 desktop/frontend/src/lib.ts、agent/atfile 同一条
  // 规则（都在 refs.ts 里，和它一起被测）。
  const syncPick = useCallback((value: string, caret: number) => {
    if (!value.includes('@')) {
      setRefPick((p) => (p === null ? p : null));
      return;
    }
    const ref = refAt(value, caret);
    if (!ref || queryRef(ref.query).kind === 'none') {
      setRefPick((p) => (p === null ? p : null));
      return;
    }
    setRefPick({ start: ref.start, end: caret, query: ref.query });
  }, []);

  const pickKind = refPick ? queryRef(refPick.query) : { kind: 'none' as const };
  const rest = 'rest' in pickKind ? pickKind.rest : '';
  // 还没敲完前缀时（`@`、`@a`、`@s`）按前缀收窄：`@a` 只该列节点、`@s` 只该列会话、`@` 两组都列。
  // 不收窄的话打进 `@a` 会弹出一列会话，点一行还把它替换成 `@session:<id>`。
  const want = pickKind.kind === 'candidates'
    ? candidateNamespaces(refPick?.query ?? '')
    : { sessions: pickKind.kind === 'sessions', agents: pickKind.kind === 'agents' };
  // 节点候选取一次就够（那一趟要等网络），但失败要能重试、换会话要重取 —— 节点谁在线、
  // 新 pin 了谁都会变，而宽屏下 Composer 在切会话时不卸载，缓存不能一直沿用。
  // 手打 `@agent:<身份>` 不受这里影响，展开在桌面那一侧。
  const [agents, setAgents] = useState<AgentPanelRow[]>([]);
  const [agentsLoading, setAgentsLoading] = useState(false);
  // 这两个 ref 都按会话 id 记：宽屏下切会话 Composer 不卸载，上一位的行和标记不能沿用。
  const agentsLoaded = useRef<string | null>(null);
  const agentsInFlight = useRef<string | null>(null);
  useEffect(() => {
    agentsLoaded.current = null;
    agentsInFlight.current = null;
    setAgents([]);
    setAgentsLoading(false);
    setRefPick(null);
  }, [currentId]);
  useEffect(() => {
    if (!want.agents || agentsLoaded.current === currentId || agentsInFlight.current === currentId) return;
    agentsInFlight.current = currentId;
    setAgentsLoading(true);
    void loadAgents()
      .then((rows) => {
        if (agentsInFlight.current !== currentId) return;
        agentsLoaded.current = currentId;
        agentsInFlight.current = null;
        setAgentsLoading(false);
        setAgents(rows);
      })
      .catch(() => {
        if (agentsInFlight.current !== currentId) return;
        agentsInFlight.current = null;
        setAgentsLoading(false);
        setAgents([]);
      });
  }, [want.agents, currentId, loadAgents]);

  // 两个命名空间各列各的：`@session:` 是其它对话（手机手里就有），`@agent:` 是节点（要问一次那台电脑）。
  const sessionRows = useMemo(
    () => (want.sessions ? matchSessions(sessions, rest, currentId, REF_PICK_LIMIT) : []),
    [want.sessions, rest, sessions, currentId],
  );
  const agentRows = useMemo(
    () => (want.agents ? matchAgents(agents, rest, REF_PICK_LIMIT) : []),
    [want.agents, rest, agents],
  );

  const insertRef = useCallback(
    (id: string, kind: 'session' | 'agent') => {
      if (!refPick) return;
      const ref = kind === 'agent' ? agentRef(id) : sessionRef(id);
      const out = spliceRef(textRef.current, refPick.start, refPick.end, ref);
      textRef.current = out.value;
      caretRef.current = out.caret;
      setText(out.value);
      setRefPick(null);
      // 光标跟着落到那个补上的空格后面。不落的话这次插入还停在引用里，面板会立刻再弹回来。
      requestAnimationFrame(() =>
        inputRef.current?.setNativeProps({ selection: { start: out.caret, end: out.caret } }),
      );
    },
    [refPick],
  );

  // 挑到一个文件就先把它画成一条 chip，再传：上传要几秒，而这段时间里屏幕上是空的，
  // 读起来就是「点了没反应」。传完 chip 才变成能发的；失败的那条留在原地说为什么。
  const add = useCallback(
    async (picked: PickedFile | null) => {
      if (!picked) return;
      const key = `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
      setFiles((list) => [...list, { key, name: picked.name, size: picked.size }]);
      const { file, error } = await onUpload(picked);
      setFiles((list) =>
        list.map((f) =>
          f.key === key
            ? file
              ? { ...f, file, name: file.name, size: file.size }
              : { ...f, error: error || '没能传上去' }
            : f,
        ),
      );
    },
    [onUpload],
  );

  // 挑文件本身。取消（或没给权限）回 null，那是读者的选择，不是错误；但**真的出错**
  // 必须留一行字：这里原先是 `.catch(() => null)`，于是「点了没反应」连个理由都没有。
  const openPicker = useCallback(
    async (source: 'library' | 'camera' | 'document') => {
      try {
        const picked = source === 'document' ? await pickDocument() : await pickPhoto(source);
        await add(picked);
      } catch {
        const key = `${Date.now()}-pick`;
        const name = source === 'document' ? '文件' : '照片';
        setFiles((list) => [...list, { key, name, error: '打不开选择器' }]);
      }
    },
    [add],
  );

  // 三个入口都在这层浮出的 Modal 里。**要等它收完再开系统选择器**：iOS 上一个
  // controller 还在 dismiss 的时候去 present 另一个，会静默失败 —— 相机那条路因为
  // 先 await 了一次权限，恰好躲过了这一帧，所以「拍照能开、照片和文件没反应」。
  // onDismiss 只在 iOS 上有意义；Android 的选择器是另一个 Activity，直接开。
  const pendingPick = useRef<'library' | 'camera' | 'document' | null>(null);
  const pick = (source: 'library' | 'camera' | 'document') => {
    setMenu(false);
    if (Platform.OS === 'ios') {
      pendingPick.current = source;
      return;
    }
    void openPicker(source);
  };

  const submit = () => {
    setMenu(false);
    const v = text.trim();
    // 还有文件在路上：现在发出去就是把它弄丢，而屏幕上那句话已经发出去了 —— 挡下来。
    if (uploading) return;
    if (!v && ready.length === 0) {
      // 空着按发送 = 停掉这一轮（正在跑的时候才有意义）
      if (running) {
        onStop();
        return;
      }
      // 字在屏幕上、`text` 却是空的：中文输入法还在组合里（拼音没选字），点击先让它
      // 提交，state 要下一帧才跟上。不补这一下的话，第一次点击只是把拼音提交掉，
      // 消息发不出去 —— 表现就是「发送要点两次」。
      if (inputRef.current?.isFocused() && !retried.current) {
        retried.current = true;
        inputRef.current.blur();
        requestAnimationFrame(() => submitRef.current());
      }
      return;
    }
    retried.current = false;
    hapticLight();

    // `/model [关键词]` 直接在手机端打开可搜索模型弹窗（精准命中则直接切换），运行中也可用
    const modelQuery = parseModelCommand(v);
    if (modelQuery !== null) {
      textRef.current = '';
      caretRef.current = 0;
      setText('');
      setRefPick(null);
      setCmdDismissed(null);
      const exact = modelQuery
        ? providers.find((p) => p.toLowerCase() === modelQuery.toLowerCase())
        : undefined;
      if (exact) {
        onPickModel(exact);
      } else {
        onOpenModelPicker(modelQuery);
      }
      return;
    }

    // `/stopall` 在运行中也要直接生效，不进待发送队列
    if (isStopAllCommand(v)) {
      void onSend(v, 'send').then((ok) => {
        if (ok) {
          textRef.current = '';
          caretRef.current = 0;
          setText('');
          setRefPick(null);
          setCmdDismissed(null);
        }
      });
      return;
    }

    const isSlash = v.startsWith('/');
    const sent = isSlash ? [] : ready.map((f) => f.file);
    if (running) {
      onQueue(v, sent);
      textRef.current = '';
      setText('');
      setRefPick(null);
      if (!isSlash) setFiles([]);
      return;
    }
    const reloadSkillsAfter = isSkillReloadCommand(v);
    // 不在跑：服务端没收下就把字还给读者（拒绝的原因在顶部横幅里）—— 文件也留着，重发还是那几个
    void onSend(v, 'send', sent).then((ok) => {
      if (ok) {
        textRef.current = '';
        caretRef.current = 0;
        setText('');
        setRefPick(null);
        setCmdDismissed(null);
        if (!isSlash) setFiles([]);
        if (reloadSkillsAfter) setTimeout(refreshCommands, 400);
      }
    });
  };
  submitRef.current = submit;
  const pendingSwitchRef = useRef(false);

  return (
    // 没有通栏底栏、也没有顶上的那条线：输入区是浮在纸上的一块（桌面 `.composer` 是
    // transparent + `.composer-box` 自己带 --shadow-dock），而不是把屏幕切掉一截的灰条。
    <View style={styles.composer}>
      {pending.length > 0 ? (
        <View style={[styles.pendingBar, styles.column, { borderColor: t.accentLineSoft, backgroundColor: t.panel, shadowColor: t.shadow }]}>
          <View style={styles.pendingHead}>
            <Text style={{ color: t.accent2, fontSize: 11.5, flex: 1, fontWeight: '600' }} numberOfLines={1}>
              {running ? '待发送 · 本轮工具调用结束后自动插入' : '待发送消息'}
            </Text>
            <Pressable
              onPress={onSendPendingNow}
              style={({ pressed }) => [
                styles.pendingBtn,
                { backgroundColor: pressed ? t.accentHover : t.accentStrong },
              ]}
            >
              <Text style={{ color: t.onAccent, fontSize: 11.5, fontWeight: '600' }}>
                {running ? '立即发送 · 打断' : '发送'}
              </Text>
            </Pressable>
            <Pressable
              onPress={onClearPending}
              style={({ pressed }) => [
                styles.pendingBtn,
                { borderWidth: 1, borderColor: t.borderStrong, backgroundColor: pressed ? t.washStrong : t.wash },
              ]}
            >
              <Text style={{ color: t.dim, fontSize: 11.5 }}>清空</Text>
            </Pressable>
          </View>
          {pending.map((p, i) => (
            <PendingRow
              key={`${i}-${p.text.slice(0, 8)}`}
              text={[p.text, ...p.files.map((f) => `📎 ${f.name}`)].filter(Boolean).join('\n')}
              onSendNow={() => onSendPending(i)}
              onDrop={() => onDropPending(i)}
            />
          ))}
        </View>
      ) : null}

      {files.length > 0 ? (
        <View style={[styles.attachBar, styles.column]}>
          {files.map((f) => (
            <View
              key={f.key}
              style={[styles.fileChip, { backgroundColor: t.inputBg, borderColor: f.error ? t.red : t.border }]}
            >
              <Feather
                name={f.error ? 'alert-circle' : f.file?.kind === 'image' ? 'image' : 'file'}
                size={12}
                color={f.error ? t.red : t.faint}
              />
              <Text style={{ color: f.error ? t.red : t.dim, fontSize: 12, flexShrink: 1 }} numberOfLines={1}>
                {f.error ? `${f.name}：${f.error}` : f.name}
              </Text>
              {/* 正在传的那条没有 ×：它已经在路上了，删掉 chip 也停不下这次请求 */}
              {f.file || f.error ? (
                <Pressable onPress={() => setFiles((list) => list.filter((x) => x.key !== f.key))} hitSlop={8}>
                  <Feather name="x" size={12} color={t.faint} />
                </Pressable>
              ) : (
                <ActivityIndicator size="small" color={t.faint} />
              )}
            </View>
          ))}
        </View>
      ) : null}

      {/* 三个入口是一层浮出的选择，不是常驻的一行：点空白处、按返回键、端走任意一项都会收起来。
          之前它挂在输入框上面不走，读者挑完照片回到对话，那排字还留在那儿，看着像输入框多了一行。 */}
      <Modal
        visible={menu}
        transparent
        animationType="fade"
        onRequestClose={() => setMenu(false)}
        onDismiss={() => {
          const source = pendingPick.current;
          pendingPick.current = null;
          if (source) {
            void openPicker(source);
            return;
          }
          if (pendingSwitchRef.current) {
            pendingSwitchRef.current = false;
            onOpenSwitcher?.();
          }
        }}
      >
        <Pressable
          style={[
            styles.menuBackdrop,
            styles.column,
            { backgroundColor: t.scrim, paddingBottom: Math.max(20, insets.bottom + 14) },
          ]}
          onPress={() => setMenu(false)}
        >
          <View style={[styles.menuSheet, { backgroundColor: t.panel, borderColor: t.border, shadowColor: t.shadow }]}>
            <View style={styles.menuAttachRow}>
              <AttachItem icon="image" label="照片" onPress={() => pick('library')} />
              <AttachItem icon="camera" label="拍照" onPress={() => pick('camera')} />
              <AttachItem icon="file-text" label="文件" onPress={() => pick('document')} />
            </View>
            {onNewSession || onOpenSwitcher ? (
              <View style={[styles.menuQuickWrap, { borderTopColor: t.border }]}>
                {onNewSession ? (
                  <Pressable
                    onPress={() => {
                      hapticLight();
                      setMenu(false);
                      onNewSession();
                    }}
                    style={({ pressed }) => [styles.menuActionRow, pressed && { backgroundColor: t.wash }]}
                  >
                    <Feather name="plus-circle" size={17} color={t.accent2} />
                    <View style={{ flex: 1, minWidth: 0 }}>
                      <Text style={{ color: t.text, fontSize: 14, fontWeight: '500' }}>新建对话</Text>
                      <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 1 }} numberOfLines={1}>
                        {projectName ? `在「${projectName}」项目中新建` : '在当前电脑新建'}
                      </Text>
                    </View>
                    <Feather name="chevron-right" size={16} color={t.faint} />
                  </Pressable>
                ) : null}
                {onOpenSwitcher ? (
                  <Pressable
                    onPress={() => {
                      hapticSelect();
                      if (Platform.OS === 'ios') {
                        pendingSwitchRef.current = true;
                        setMenu(false);
                      } else {
                        setMenu(false);
                        onOpenSwitcher();
                      }
                    }}
                    style={({ pressed }) => [styles.menuActionRow, pressed && { backgroundColor: t.wash }]}
                  >
                    <Feather name="layers" size={17} color={t.dim} />
                    <Text style={{ color: t.text, fontSize: 14, fontWeight: '500', flex: 1 }}>切换对话</Text>
                    {(otherWaiting ?? 0) > 0 ? (
                      <View style={[styles.switchPill, { backgroundColor: t.amberWash, borderColor: t.amberLine }]}>
                        <PulseDot color={t.amber} size={5} active />
                        <Text style={[{ color: t.amber, fontSize: 11.5, fontWeight: '600' }, TABULAR_NUMS]}>
                          {otherWaiting}
                        </Text>
                      </View>
                    ) : null}
                    {(otherRunning ?? 0) > 0 ? (
                      <View style={[styles.switchPill, { backgroundColor: t.accentSoft, borderColor: t.accentLine }]}>
                        <PulseDot color={t.accent} size={5} active />
                        <Text style={[{ color: t.accent2, fontSize: 11.5, fontWeight: '600' }, TABULAR_NUMS]}>
                          {otherRunning}
                        </Text>
                      </View>
                    ) : null}
                    <Feather name="chevron-right" size={16} color={t.faint} />
                  </Pressable>
                ) : null}
              </View>
            ) : null}
          </View>
        </Pressable>
      </Modal>

      {running ? (
        <View style={[styles.runHint, styles.column]}>
          <PulseDot color={short ? t.amber : t.accent} size={5} active />
          <Text style={{ color: t.faint, fontSize: 11.5 }} numberOfLines={1}>
            {short ? `停在这里${short}` : '发送会排队'}
          </Text>
        </View>
      ) : null}
      {/* `/` 斜杠命令补全面板（内置命令 + 本会话技能 + `/skill ` 子命令） */}
      {slashOpen ? (
        <View
          style={[
            styles.slashBar,
            styles.column,
            { borderColor: t.borderStrong, backgroundColor: t.panel, shadowColor: t.shadow },
          ]}
        >
          <View style={[styles.slashHead, { borderBottomColor: t.border }]}>
            <Text style={{ color: t.faint, fontSize: 11, fontWeight: '600' }}>
              <Text style={{ color: t.accent2, fontFamily: MONO_FONT }}>
                {slash.isSkillSub ? '/skill' : '/'}
              </Text>
              {slash.isSkillSub ? ' 子命令与技能' : ' 命令'}
            </Text>
            <Pressable
              onPress={() => setCmdDismissed(slash.query)}
              hitSlop={10}
              accessibilityRole="button"
              accessibilityLabel="收起命令列表"
            >
              <Feather name="x" size={13} color={t.faint} />
            </Pressable>
          </View>
          {slash.items.length === 0 ? (
            <Text style={[styles.slashEmpty, { color: t.faint }]}>没有匹配的命令</Text>
          ) : (
            <ScrollView
              style={styles.slashList}
              keyboardShouldPersistTaps="always"
              nestedScrollEnabled
            >
              {slash.items.map((cmd) => (
                <Pressable
                  key={cmd.name}
                  onPress={() => acceptCommand(cmd)}
                  accessibilityRole="button"
                  accessibilityLabel={`选择命令 /${cmd.name}`}
                  style={({ pressed }) => [
                    styles.slashRow,
                    pressed && { backgroundColor: t.wash },
                  ]}
                >
                  <View style={styles.slashRowMain}>
                    <View style={styles.slashNameLine}>
                      <Text style={[styles.slashName, { color: t.accent2 }]} numberOfLines={1}>
                        /{cmd.name}
                      </Text>
                      {cmd.kind === 'skill' ? (
                        <View style={[styles.slashTag, { backgroundColor: t.accentSofter, borderColor: t.accentLineSoft }]}>
                          <Text style={[styles.slashTagText, { color: t.accent2 }]}>skill</Text>
                        </View>
                      ) : cmd.inputHint ? (
                        <View style={[styles.slashTag, { backgroundColor: t.wash, borderColor: t.border }]}>
                          <Text style={[styles.slashTagText, { color: t.faint }]} numberOfLines={1}>
                            {cmd.inputHint}
                          </Text>
                        </View>
                      ) : null}
                    </View>
                    {cmd.description ? (
                      <Text style={{ color: t.dim, fontSize: 11.5, marginTop: 2 }} numberOfLines={1}>
                        {cmd.description}
                      </Text>
                    ) : null}
                  </View>
                </Pressable>
              ))}
            </ScrollView>
          )}
        </View>
      ) : null}
      {/* `@session:` / `@agent:` 的候选。它挂在输入行上面而不是浮成一个覆盖层：手机上覆盖层会把正在写
          的那句话挡住，而读者做选择时正需要看那句话。没匹配时也留一行，否则 `@a` 打完没反应
          读者分不出是「没有节点」还是「没听懂」。 */}
      {!slashOpen && (sessionRows.length > 0 || agentRows.length > 0 || want.sessions || want.agents) ? (
        <View style={[styles.refBar, styles.column, { borderColor: t.border, backgroundColor: t.inputBg }]}>
          <Text style={{ color: t.faint, fontSize: 10.5 }}>
            {want.sessions && want.agents ? '引用会话或节点' : want.agents ? '引用一台节点（派活用）' : '引用另一段对话'}
          </Text>
          {sessionRows.length === 0 && agentRows.length === 0 ? (
            <Text style={{ color: t.faint, fontSize: 12.5, paddingVertical: 6 }}>
              {want.agents ? (agentsLoading ? '正在向那台电脑要节点…' : '还没有可引用的节点') : '没有匹配的会话'}
            </Text>
          ) : null}
          {sessionRows.map((row) => (
            <Pressable
              key={row.id}
              onPress={() => insertRef(row.id, 'session')}
              accessibilityRole="button"
              accessibilityLabel={`引用 ${row.title || row.id}`}
              style={({ pressed }) => [styles.refRow, pressed && { backgroundColor: t.wash }]}
            >
              <Feather name="corner-up-left" size={12} color={t.faint} />
              <Text style={{ color: t.dim, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                {row.title || '（无标题）'}
              </Text>
              <Text style={{ color: t.faint, fontSize: 11 }}>{row.id.slice(0, 8)}</Text>
            </Pressable>
          ))}
          {agentRows.map((row) => (
            <Pressable
              key={row.id}
              onPress={() => insertRef(row.id, 'agent')}
              accessibilityRole="button"
              accessibilityLabel={`引用节点 ${row.label || row.name || row.id}`}
              style={({ pressed }) => [styles.refRow, pressed && { backgroundColor: t.wash }]}
            >
              <Feather name="cpu" size={12} color={t.faint} />
              <Text style={{ color: t.dim, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                {row.label || row.name || row.id.slice(0, 8)}
              </Text>
              <Text style={{ color: t.faint, fontSize: 11 }}>{row.reach || ''}</Text>
            </Pressable>
          ))}
        </View>
      ) : null}
      <View
        style={[
          styles.dock,
          styles.column,
          {
            backgroundColor: t.panel,
            borderColor: focused ? t.accentLine : t.borderStrong,
            shadowColor: t.shadow,
          },
        ]}
      >
        <View style={styles.inputRow}>
          <Pressable
            onPress={() => {
              hapticSelect();
              setMenu((m) => !m);
            }}
            accessibilityRole="button"
            accessibilityLabel="更多操作与附件"
            style={({ pressed }) => [styles.attachBtn, pressed && { backgroundColor: t.wash }]}
          >
            <Feather name="plus" size={21} color={menu ? t.accent2 : t.faint} />
          </Pressable>
          <View style={styles.inputWrap}>
            <TextInput
              ref={inputRef}
              value={text}
              onFocus={() => setFocused(true)}
              onBlur={() => setFocused(false)}
              onChangeText={(v) => {
                const prev = textRef.current;
                textRef.current = v;
                setText(v);
                // 多出来的那几个字落在光标处：按这个差推进光标，末尾追加（最常见）才准；
                // 删除时往回收，准确位置由紧接着的 onSelectionChange 补上。
                const caret = Math.min(v.length, caretRef.current + Math.max(0, v.length - prev.length));
                caretRef.current = caret;
                syncPick(v, caret);
              }}
              // 光标移动（含打字之后）都要重算：补全面板跟着光标走，而不是跟着输入框的末尾。
              onSelectionChange={(e) => {
                const caret = e.nativeEvent.selection.start;
                caretRef.current = caret;
                syncPick(textRef.current, caret);
              }}
              placeholder="补一句…（/ 命令，# 引用）"
              placeholderTextColor={t.faint}
              style={[styles.input, { color: t.text }]}
              multiline
              // 回车 = 发送，不换行。两套平台各认一个开关：原生认 submitBehavior（多行输入框的
              // Return 从「插一个换行」变成「提交」，焦点不丢 —— 连发几句不用每次重新点输入框）；
              // react-native-web 还只认老的 blurOnSubmit，而它在多行输入框上正是同一个意思。
              // 想换行仍然有 Shift+Enter（web）。
              submitBehavior="submit"
              blurOnSubmit={Platform.OS === 'web' ? true : undefined}
              onSubmitEditing={() => submitRef.current()}
            />
          </View>
          {/* 运行中、又没有话要发：这颗按钮的意思就是「停」。它长成桌面那个转动的红环，
              而不是一个方块 + 上面一行「打断」—— 那个字在手机上是纯解释，形状本身已经说明白了。 */}
          {running && !canSend ? (
            <Pressable
              onPress={() => {
                hapticMedium();
                onStop();
              }}
              accessibilityRole="button"
              accessibilityLabel="停止"
            >
              <StopRing t={t} />
            </Pressable>
          ) : (
            <Pressable
              onPress={submit}
              // 只有图标：读屏和自动化都要靠这个名字认它
              accessibilityRole="button"
              accessibilityLabel="发送"
              // 没东西可发时是一颗安静的按钮（wash-2 + 淡墨），不是「淡掉的强调色」：
              // 桌面 `.send-btn:disabled` 就是这样 —— 淡掉的话白箭头跟着一起看不见。
              style={({ pressed }) => [
                styles.sendBtn,
                {
                  backgroundColor: !canSend ? t.washStrong : pressed ? t.accentHover : t.accentStrong,
                },
              ]}
            >
              <Feather name="arrow-up" size={20} color={canSend ? t.onAccent : t.faint} />
            </Pressable>
          )}
        </View>
      </View>
    </View>
  );
});

/**
 * 一轮的过程：一行概括，点开按记录里的先后展开（桌面的「N 步」那一行的手机版）。
 *
 * 折进去的是思考、成功的工具调用、以及模型在中途写的话；只有这一轮最后写的那段留在
 * 外面（它是答案），失败的那一步也留在外面。展开时顺序就是它们真正发生的顺序 —— 所以
 * 这里不要按种类分组。
 */
const ProcessFold = memo(function ProcessFold({ steps, running }: { steps: ProcessStep[]; running?: boolean }) {
  const { tokens: t } = useTheme();
  const [open, setOpen] = useState(false);
  const { label, summary } = useMemo(() => {
    let toolCount = 0;
    let thinkingCount = 0;
    let noteCount = 0;
    const unique: string[] = [];
    const seen = new Set<string>();
    for (const s of steps) {
      if (s.kind === 'tool') {
        toolCount++;
        const rawName = s.pair.msg.toolName ?? '';
        const name = rawName ? toolDisplayName(rawName, s.pair.msg.title) : '';
        if (name && !seen.has(name)) {
          seen.add(name);
          unique.push(name);
        }
      } else if (s.kind === 'thinking') {
        thinkingCount++;
      } else {
        noteCount++;
      }
    }
    // 只有中间写的话、没有工具也没有思考：说的就是「这一段是过程，不是答案」
    const nextLabel =
      toolCount > 0
        ? `${toolCount} 步`
        : thinkingCount > 0
          ? `思考 ${thinkingCount} 段`
          : `${noteCount} 段过程说明`;
    const nextSummary =
      unique.length === 0
        ? ''
        : unique.length > 2
          ? `${unique.slice(0, 2).join('、')} 等`
          : unique.join('、');
    return { label: nextLabel, summary: nextSummary };
  }, [steps]);

  return (
    // 桌面的工具调用是「一行安静的记录」，不是套在回复里的卡片（`chat.css` 的 `.tool-card`：
    // transparent、无边框、无阴影）。手机上跟着去掉那圈边框和底色，按下去时给一层最淡的强调色。
    <View style={styles.tool}>
      <Pressable
        onPress={() => {
          hapticSelect();
          setOpen((v) => !v);
        }}
        style={({ pressed }) => [styles.toolHead, pressed && { backgroundColor: t.accentSofter }]}
      >
        <Feather name={open ? 'chevron-up' : 'chevron-down'} size={13} color={t.faint} style={{ marginTop: 1 }} />
        <Text style={[styles.toolName, { color: t.dim }]}>{label}</Text>
        {running ? <Text style={{ color: t.accent2, fontSize: 11.5 }}>· 在跑</Text> : null}
        {summary ? (
          <Text style={[styles.toolSum, { color: t.faint }]} numberOfLines={1}>
            {summary}
          </Text>
        ) : null}
      </Pressable>
      {open ? (
        <View style={{ paddingBottom: 4, paddingTop: 2 }}>
          {steps.map((step) =>
            step.kind === 'tool' ? (
              <View key={step.key} style={{ paddingHorizontal: 4 }}>
                <ToolCard
                  name={step.pair.msg.toolName ?? ''}
                  title={step.pair.msg.title}
                  args={step.pair.msg.args}
                  result={step.pair.result?.toolResult}
                  isError={step.pair.result?.isError}
                  truncated={step.pair.result?.truncated}
                  running={running === true && step.pair.result === undefined}
                />
              </View>
            ) : (
              <View key={step.key} style={{ paddingHorizontal: 8 }}>
                {step.kind === 'thinking' ? <Thinking text={step.text} /> : <Markdown text={step.msg.content} />}
              </View>
            ),
          )}
        </View>
      ) : null}
    </View>
  );
});

/**
 * 活气泡：这一轮**正在写的那一段话**。之前写的已经由 items.ts 折成过程那一行了 ——
 * 两边各画一套的话，跑着的时候正文一段段堆在外面、停下来才折，画面会在轮次结束时整段跳。
 */
const LiveBubble = memo(function LiveBubble({ text, waiting }: { text: string; waiting?: boolean }) {
  const { tokens: t } = useTheme();
  if (!text) {
    return waiting ? <ThinkingDots t={t} /> : null;
  }
  return (
    <View style={styles.live}>
      <StreamingMarkdown text={text} />
    </View>
  );
});

/**
 * /btw 旁注：一次顺便问的问题。它和主对话一眼就能分开 —— 左边一条竖线、一个「旁注」标签，
 * 并且没有只有轮次才有的东西（费用、耗时、折叠的过程）。回答用普通正文的颜色，不是装饰：
 * 它仍然是一段要读的话。
 *
 * 它不是对话内容：桌面那边什么都不写，所以重连 / 切会话 / 重启就没了 —— 这就是「便签」。
 */
const BtwNoteView = memo(function BtwNoteView({ note }: { note: BtwNote }) {
  const { tokens: t } = useTheme();
  return (
    <View style={[styles.btw, { borderLeftColor: t.accentLine }]}>
      <View style={styles.btwHead}>
        <Text style={[styles.btwLabel, { color: t.accent2 }]}>旁注</Text>
        <Text style={[styles.btwQuestion, { color: t.dim }]} numberOfLines={2}>
          {note.question}
        </Text>
        {note.running ? <Text style={[styles.btwLive, { color: t.faint }]}>回答中…</Text> : null}
      </View>
      {note.tools.length > 0 ? (
        <View style={styles.btwTools}>
          {note.tools.map((line, i) => (
            <Text key={i} style={[styles.btwTool, { color: t.faint }]}>
              · {line}
            </Text>
          ))}
        </View>
      ) : null}
      {note.text ? (
        <View style={styles.btwBody}>
          <Markdown text={note.text} />
        </View>
      ) : null}
      {note.error ? <Text style={[styles.btwError, { color: t.red }]}>✗ {note.error}</Text> : null}
    </View>
  );
});

/** 即时斜杠命令的回显便签（/skill list、/skill reload、/stopall、/trim 等） */
const CommandNoticeView = memo(function CommandNoticeView({
  notice,
  onDismiss,
}: {
  notice: CommandNotice;
  onDismiss: (id: string) => void;
}) {
  const { tokens: t } = useTheme();
  return (
    <View style={[styles.cmdNotice, { backgroundColor: t.panel, borderColor: t.border }]}>
      <View style={styles.cmdNoticeHead}>
        <Text style={[styles.cmdNoticeTitle, { color: t.accent2 }]}>{notice.title}</Text>
        <Pressable
          onPress={() => onDismiss(notice.id)}
          hitSlop={10}
          accessibilityRole="button"
          accessibilityLabel="收起命令输出"
        >
          <Feather name="x" size={13} color={t.faint} />
        </Pressable>
      </View>
      <View style={styles.cmdNoticeBody}>
        <Markdown text={notice.text} />
      </View>
    </View>
  );
});

/**
 * 聊天页顶部的电脑控制条：把桌面底部浮条的核心能力搬到手机上。
 * - 显示当前是否处于电脑模式、正在操作哪个软件的哪一步；
 * - 暂停或助手请求接管时醒目提示，并支持在手机上直接「继续 / 纠正 / 停止」；
 * - 空闲或思考中可一键「退出」电脑模式。
 */
const ComputerControlBar = memo(function ComputerControlBar({
  computer,
  inThisSessionMode,
  sessionRunning,
  busy,
  error,
  onClearError,
  onControl,
  onExitMode,
}: {
  computer: ComputerState;
  inThisSessionMode: boolean;
  sessionRunning: boolean;
  busy: boolean;
  error: string | null;
  onClearError: () => void;
  onControl: (action: ComputerControlAction, text?: string) => void;
  onExitMode: () => void;
}) {
  const { tokens: t } = useTheme();
  const [correcting, setCorrecting] = useState(false);
  const [note, setNote] = useState('');

  useEffect(() => {
    if (!computer.paused) {
      setCorrecting(false);
      setNote('');
    }
  }, [computer.paused]);

  const sendCorrection = () => {
    const trimmed = note.trim();
    if (!trimmed) return;
    hapticLight();
    setCorrecting(false);
    setNote('');
    onControl('correct', trimmed);
  };

  const paused = computer.paused && (computer.active || computer.lingering);
  const active = computer.active;
  const barTone = paused
    ? { backgroundColor: t.amberWash, borderBottomColor: t.amberLine }
    : active
      ? { backgroundColor: t.accentSofter, borderBottomColor: t.accentLineSoft }
      : { backgroundColor: t.panel, borderBottomColor: t.border };

  const statusText = paused
    ? `${computer.handoff ? '需要你处理：' : '已暂停：'}${computer.reason || '等待你决定'}`
    : active
      ? `正在操作 ${computer.app || '电脑'}${computer.action ? ` · ${computer.action}` : ''}`
      : computer.lingering && computer.app
        ? `电脑模式 · ${computer.app}`
        : sessionRunning
          ? '电脑模式 · 执行中'
          : '电脑模式 · 待命';

  return (
    <View style={[styles.compBar, barTone]}>
      <View style={styles.compBarTop}>
        {paused ? (
          <Feather name="alert-circle" size={14} color={t.amber} style={{ marginTop: 1 }} />
        ) : active ? (
          <PulseDot color={t.accent} size={7} active />
        ) : (
          <Feather name="monitor" size={13.5} color={t.accent2} />
        )}
        <Text
          style={[styles.compBarText, { color: paused ? t.amber : t.text }]}
          numberOfLines={paused ? 3 : 1}
        >
          {statusText}
        </Text>
        <View style={styles.compBarActions}>
          {paused ? (
            <>
              <Pressable
                disabled={busy}
                onPress={() => {
                  hapticLight();
                  setCorrecting((v) => !v);
                }}
                style={({ pressed }) => [
                  styles.compBtn,
                  { borderColor: t.amberLine, backgroundColor: pressed ? t.washStrong : t.panel },
                ]}
              >
                <Text style={[styles.compBtnText, { color: t.text }]}>纠正</Text>
              </Pressable>
              <Pressable
                disabled={busy}
                onPress={() => {
                  hapticLight();
                  onControl('resume');
                }}
                style={({ pressed }) => [
                  styles.compBtn,
                  { borderColor: t.accentStrong, backgroundColor: pressed ? t.accentHover : t.accentStrong },
                ]}
              >
                <Text style={[styles.compBtnText, { color: t.onAccent }]}>继续</Text>
              </Pressable>
              <Pressable
                disabled={busy}
                onPress={() => {
                  hapticMedium();
                  onControl('stop');
                }}
                style={({ pressed }) => [
                  styles.compBtn,
                  { borderColor: t.redLine, backgroundColor: pressed ? t.redStrong : t.redWash },
                ]}
              >
                <Text style={[styles.compBtnText, { color: t.red }]}>停止</Text>
              </Pressable>
            </>
          ) : active ? (
            <>
              <Pressable
                disabled={busy}
                onPress={() => {
                  hapticLight();
                  onControl('pause');
                }}
                style={({ pressed }) => [
                  styles.compBtn,
                  { borderColor: t.borderStrong, backgroundColor: pressed ? t.washStrong : t.panel },
                ]}
              >
                <Text style={[styles.compBtnText, { color: t.text }]}>暂停</Text>
              </Pressable>
              <Pressable
                disabled={busy}
                onPress={() => {
                  hapticMedium();
                  onControl('stop');
                }}
                style={({ pressed }) => [
                  styles.compBtn,
                  { borderColor: t.redLine, backgroundColor: pressed ? t.redStrong : t.redWash },
                ]}
              >
                <Text style={[styles.compBtnText, { color: t.red }]}>停止</Text>
              </Pressable>
            </>
          ) : inThisSessionMode ? (
            <Pressable
              disabled={busy}
              onPress={() => {
                hapticLight();
                onExitMode();
              }}
              style={({ pressed }) => [
                styles.compBtn,
                { borderColor: t.borderStrong, backgroundColor: pressed ? t.washStrong : t.bg },
              ]}
            >
              <Text style={[styles.compBtnText, { color: t.dim }]}>退出</Text>
            </Pressable>
          ) : null}
        </View>
      </View>

      {paused && correcting ? (
        <View style={styles.compCorrectRow}>
          <TextInput
            value={note}
            onChangeText={setNote}
            autoFocus
            placeholder="告诉它哪里不对、该怎么改…"
            placeholderTextColor={t.faint}
            returnKeyType="send"
            onSubmitEditing={sendCorrection}
            style={[
              styles.compCorrectInput,
              { color: t.text, backgroundColor: t.panel, borderColor: t.amberLine },
            ]}
          />
          <Pressable
            disabled={busy || !note.trim()}
            onPress={sendCorrection}
            style={({ pressed }) => [
              styles.compBtn,
              {
                borderColor: t.accentStrong,
                backgroundColor: pressed ? t.accentHover : t.accentStrong,
                opacity: !note.trim() ? 0.5 : 1,
              },
            ]}
          >
            <Text style={[styles.compBtnText, { color: t.onAccent }]}>发送</Text>
          </Pressable>
          <Pressable
            onPress={() => {
              setCorrecting(false);
              setNote('');
            }}
            style={({ pressed }) => [
              styles.compBtn,
              { borderColor: t.borderStrong, backgroundColor: pressed ? t.washStrong : t.panel },
            ]}
          >
            <Text style={[styles.compBtnText, { color: t.dim }]}>取消</Text>
          </Pressable>
        </View>
      ) : null}

      {error ? (
        <Pressable onPress={onClearError} style={styles.compErrRow}>
          <Text style={{ color: t.red, fontSize: 11.5, flex: 1 }}>{error}</Text>
          <Feather name="x" size={13} color={t.red} />
        </Pressable>
      ) : null}
    </View>
  );
});

export const Chat = memo(function Chat({
  snapshot,
  live,
  btw,
  notices,
  onDismissNotice,
  onOpenTerminal,
  onOpenFiles,
  terminalBadge,
  computer,
  onSetComputerMode,
  onComputerControl,
  fallbackPlan,
  draftInsert,
  onDraftInserted,
  providers,
  onPickModel,
  loadCommands,
  fileSource,
  uploadSource,
  onOpenUpload,
  onBack,
  onToggleList,
  onDecide,
  onAnswer,
  onDecline,
  onOpenInfo,
  onOpenModels,
  onOpenFile,
  onSend,
  onUpload,
  onStop,
  onLoadOlder,
  olderLoading,
  onEdgeBack,
  onRename,
  pending,
  onQueue,
  onDropPending,
  onSendPending,
  onClearPending,
  onSendPendingNow,
  sessions,
  overview,
  onSwitchSession,
  onNewSession,
  loadAgents,
  machine,
  machineColor,
  reconnecting,
}: {
  snapshot: Snapshot;
  /** 全部对话，`@session:` 的候选就来自这里 —— 手机手里本来就有这份列表，不必为补全再问一次服务端。 */
  sessions: SessionSummary[];
  /** 跨电脑全部会话（供单手「切换对话」半屏面板使用） */
  overview?: OverviewRow[];
  onSwitchSession?: (deviceIndex: number, id: string) => void;
  /** 从当前对话直接新建一条对话（自动带出当前电脑与项目） */
  onNewSession?: () => void;
  /** `@agent:` 的候选：节点身份只在那台电脑上，所以要问一次（见 `loadPanels`） */
  loadAgents: () => Promise<AgentPanelRow[]>;
  /** `/` 斜杠命令候选（内置 + 会话技能） */
  loadCommands: () => Promise<{ commands: CommandDef[]; skills: CommandDef[] }>;
  /** 打开终端视图（可选指定默认选中的终端标签） */
  onOpenTerminal?: (name?: string) => void;
  /** 打开文件树（会话工作目录，点文件预览） */
  onOpenFiles?: () => void;
  /** 终端按钮状态：有任务在跑 / 有命令等待输入 */
  terminalBadge?: { hasLive: boolean; waitingName?: string; waitingReason?: string };
  /** 这台电脑的电脑模式及实时操作状态（顶部电脑控制条与顶栏开关用） */
  computer?: ComputerState | null;
  onSetComputerMode?: (enabled: boolean) => Promise<string | null>;
  onComputerControl?: (action: ComputerControlAction, text?: string) => Promise<string | null>;
  /** 从磁盘读取的最新计划（长对话翻页或重连后兜底展示） */
  fallbackPlan?: PlanData | null;
  /** 从终端「发给 AI」带回来的引用文本 */
  draftInsert?: { seq: number; text: string } | null;
  onDraftInserted?: () => void;
  /** 可切换的模型列表（`/model` 弹窗用） */
  providers: string[];
  onPickModel: (name: string) => void;
  /** 即时命令回显便签 */
  notices: CommandNotice[];
  onDismissNotice: (id: string) => void;
  /**
   * 这一段在哪台电脑上（手机上给它起的名字）。
   *
   * 首页把几台机器混在一列里，点进来之后必须能一眼确认「我在哪台上说话」—— 同一段标题
   * 在两台机器上都可能存在，而这一屏能做的事（跑什么、读哪个目录）完全由那台决定。
   */
  machine?: string;
  /** 那台机器的身份色（`ui/machineColor.ts`）；不给就退回主题的蓝 */
  machineColor?: string;
  /** tailnet 节点正在重连（启动 / 重启中）：机器标签上亮一个呼吸点 */
  reconnecting?: boolean;
  live: Live;
  /** /btw 旁注（见 api/types 的 BtwNote）。它不是对话的一部分：桌面不写，重载就没了。 */
  btw: BtwNote[];
  fileSource?: (a: AttachmentRef) => FileSource | null;
  /** 手机上传过的文件（按名字）：消息气泡里的图片缩略图 */
  uploadSource?: (name: string) => FileSource | null;
  onOpenUpload?: (name: string) => void;
  onBack: () => void;
  /** 宽屏：收起 / 展开左边那栏。没有它（窄屏）时 header 显示返回键。 */
  onToggleList?: () => void;
  onDecide: (toolId: string, decision: PermissionDecision) => void;
  /** 键是问题原文、值用 ", " 连接（协议里的答案形状） */
  onAnswer: (answers: Record<string, string>) => void;
  /** 「跳过」= decline，不是「交一份空答案」 */
  onDecline: () => void;
  onOpenInfo: () => void;
  onOpenModels: () => void;
  onOpenFile: (id: string) => void;
  onSend: (text: string, mode: SendMode, files?: UploadedFile[]) => Promise<boolean>;
  onStop: () => void;
  /** 上滑到头时翻一页更早的历史 */
  onLoadOlder: () => void;
  /** 一页更早的历史正在读 */
  olderLoading: boolean;
  /**
   * 从屏幕左缘往右划：窄屏=回列表，宽屏侧栏收起=把列表拉回来。
   * 只认「起点在左缘 24pt 内」的手势，否则会跟消息里的横向操作打架。
   */
  onEdgeBack?: () => void;
  /** 改这一段对话的名字（和列表里长按一行是同一个写入方、同一个对话框） */
  onRename: (id: string, title: string) => void;
  /** 待发送队列（运行中发的消息，连着挂在上面的文件）；渲染在输入框上方 */
  pending: PendingMessage[];
  onQueue: (text: string, files?: UploadedFile[]) => void;
  /** 把一个本地文件传给那台电脑；答案里是它存下来的名字，或者为什么没成 */
  onUpload: (f: PickedFile) => Promise<{ file?: UploadedFile; error?: string }>;
  onDropPending: (index: number) => void;
  /** 队列里的一条「现在就发」（待发送那一行往上划） */
  onSendPending: (index: number) => void;
  onClearPending: () => void;
  onSendPendingNow: () => void;
}) {
  const { tokens: t, isDark } = useTheme();
  const insets = useSafeAreaInsets();
  const [switchOpen, setSwitchOpen] = useState(false);
  const s = snapshot.session;
  const { otherWaiting, otherRunning } = useMemo(() => {
    let w = 0;
    let r = 0;
    for (const row of overview ?? []) {
      if (row.session.id === s.id) continue;
      const sec = sectionOf(row.session);
      if (sec === 'waiting') w += 1;
      else if (sec === 'running') r += 1;
    }
    return { otherWaiting: w, otherRunning: r };
  }, [overview, s.id]);
  // 三块分开算，只有历史进列表数据。
  //
  // 实时那一轮每个字都在变；它跟着进数组的话，整份数组每个字都重建一次，而列表单元是按
  // 引用判断要不要重画的（RN 的单元是 PureComponent，renderItem 就在它的 props 里）——
  // 一次重建就是整列重画，长会话里每来一段文字都要把可见消息的 markdown 重新解析一遍。
  // 所以历史只依赖消息数组本身（每次只改状态也会换一份 snapshot 对象，按整份快照算的话
  // 状态一变历史就整份重建、整列重画），实时那一轮和待答项挂在列表头部（见 ListHeaderComponent）。
  const history = useMemo(() => buildItems(snapshot.messages), [snapshot.messages]);
  // FlatList 是 inverted 的：数据倒过来喂，视觉上第一条在底部
  const reversed = useMemo(() => history.slice().reverse(), [history]);
  const liveTail = useMemo(() => buildLiveTail(live), [live]);
  const asks = useMemo(() => buildAskItems(snapshot.asks, snapshot.messages[0]), [snapshot.asks, snapshot.messages]);

  // 会变的东西走 ref：renderItem 的引用必须永久稳定，否则上层每帧新建的箭头函数
  // 会把它变成一个每帧都换引用的新函数，memo 和 PureComponent 就全都失效了。
  const env = useRef({
    t,
    fileSource,
    uploadSource,
    onOpenUpload,
    onDecide,
    onAnswer,
    onDecline,
    onOpenFile,
    attachments: snapshot.attachments,
  });
  env.current = {
    t,
    fileSource,
    uploadSource,
    onOpenUpload,
    onDecide,
    onAnswer,
    onDecline,
    onOpenFile,
    attachments: snapshot.attachments,
  };

  const renderBody = useCallback((item: Item) => {
    const e = env.current;
    if (item.kind === 'process') return <ProcessFold steps={item.steps} running={item.running} />;
    // 实时那一条只在列表头部渲染：它要每帧的 live，进了这里就等于把 live 塞进依赖
    if (item.kind === 'live') return null;
    return (
      <MessageView
        msg={item.msg}
        ask={item.ask}
        toolResult={item.result}
        running={item.running}
        attachments={e.attachments}
        fileSource={e.fileSource}
        uploadSource={e.uploadSource}
        onOpenUpload={e.onOpenUpload}
        onDecide={e.onDecide}
        onAnswer={e.onAnswer}
        onDecline={e.onDecline}
        onOpenFile={e.onOpenFile}
      />
    );
  }, []);
  const renderRow = useCallback(({ item }: { item: Item }) => renderBody(item), [renderBody]);
  const keyExtractor = useCallback((it: Item) => it.key, []);
  const listContentStyle = useMemo(() => [styles.messages, styles.column], []);
  // 一页在飞的时候不要再要一页：滚动事件一秒能来几十次，而服务端那一页是真的要读盘的
  const wantOlder = useCallback(() => {
    if (!snapshot.hasMore || olderLoading) return;
    onLoadOlder();
  }, [snapshot.hasMore, olderLoading, onLoadOlder]);
  const listFooter = useMemo(
    () =>
      olderLoading ? (
        <View style={styles.olderHead}>
          <ActivityIndicator size="small" color={t.faint} />
          <Text style={{ color: t.faint, fontSize: 13 }}>正在读更早的消息…</Text>
        </View>
      ) : snapshot.hasMore ? (
        <Pressable onPress={wantOlder} style={styles.olderHead}>
          <Feather name="chevron-up" size={13} color={t.faint} />
          <Text style={{ color: t.faint, fontSize: 13 }}>上滑（或点这里）看更早的消息</Text>
        </Pressable>
      ) : undefined,
    [olderLoading, snapshot.hasMore, wantOlder, t.faint],
  );
  const showWaiting = s.running && !s.waiting && asks.length === 0 && liveTail.every((it) => it.kind !== 'live' || !it.text);
  const activePlans = useMemo(
    () => resolveActivePlans(snapshot, live, fallbackPlan),
    [snapshot, live, fallbackPlan],
  );
  const listHeader = useMemo(
    () =>
      liveTail.length || asks.length || btw.length || notices.length || showWaiting ? (
        <View>
          {notices.map((n) => (
            <CommandNoticeView key={n.id} notice={n} onDismiss={onDismissNotice} />
          ))}
          {btw.map((n) => (
            <BtwNoteView key={n.btwId} note={n} />
          ))}
          {liveTail.map((it) => {
            if (it.kind === 'live') return <LiveBubble key={it.key} text={it.text} waiting={showWaiting} />;
            if (it.kind === 'process') return <ProcessFold key={it.key} steps={it.steps} running={it.running} />;
            // 剩下的是这一轮交出来的文件卡：用和历史同一个渲染，附件信息在环境里
            return <View key={it.key}>{renderBody(it)}</View>;
          })}
          {showWaiting && !liveTail.some((it) => it.kind === 'live') ? <ThinkingDots t={t} /> : null}
          {asks.map((it) => (
            <View key={it.key}>{renderBody(it)}</View>
          ))}
        </View>
      ) : undefined,
    [notices, onDismissNotice, btw, liveTail, asks, showWaiting, renderBody, t],
  );

  // 窄屏：滑走就离开这段对话（Chat 卸载）；宽屏：只是收起侧栏，页面还挂着，得归位。
  const back = useEdgeBack(onEdgeBack, { unmounts: onEdgeBack === onBack });
  // 消息区从右往左滑 = 进入文件与改动列表页（左边缘往右滑继续留给返回会话列表）
  const filesPull = useSharedValue(0);
  const filesCrossed = useSharedValue(false);
  const openFilesGesture = useMemo(
    () =>
      Gesture.Pan()
        .enabled(!!onOpenFiles)
        .activeOffsetX(-22)
        .failOffsetX(12)
        .failOffsetY([-22, 22])
        .onBegin(() => {
          filesCrossed.value = false;
        })
        .onUpdate((e) => {
          const pull = Math.max(0, Math.min(110, -e.translationX));
          filesPull.value = pull;
          const over = pull > 68;
          if (over !== filesCrossed.value) {
            filesCrossed.value = over;
            if (over) runOnJS(hapticLight)();
          }
        })
        .onEnd((e) => {
          const open = filesPull.value > 68 || e.velocityX < -550;
          if (open && onOpenFiles) {
            if (!filesCrossed.value) runOnJS(hapticLight)();
            filesPull.value = withTiming(0, { duration: 150, easing: Easing.out(Easing.cubic) });
            runOnJS(onOpenFiles)();
            return;
          }
          filesPull.value = withTiming(0, { duration: 160, easing: Easing.out(Easing.cubic) });
        })
        .onFinalize((_e, success) => {
          filesCrossed.value = false;
          if (!success && filesPull.value > 0) {
            filesPull.value = withTiming(0, { duration: 140, easing: Easing.out(Easing.cubic) });
          }
        }),
    [onOpenFiles, filesPull, filesCrossed],
  );
  const filesListShift = useAnimatedStyle(() => ({
    transform: [{ translateX: -filesPull.value * 0.25 }],
  }));
  const filesPeekStyle = useAnimatedStyle(() => ({
    opacity: interpolate(filesPull.value, [0, 18, 68], [0, 0.7, 1]),
    transform: [{ translateX: interpolate(filesPull.value, [0, 72], [44, 0]) }],
  }));
  // inverted 列表：offset 0 就是**最新那条**，越往上翻越大。所以「回到底部」= 滚到 0。
  const listRef = useRef<FlatList<Item>>(null);
  // 滚离底部时浮出那个胶囊。只有跨过阈值的那一帧过 JS —— 滚动事件一秒几十条，
  // 每条都 setState 的话，正是这段代码想避开的「整列重画」。
  const [away, setAway] = useState(false);
  const awayRef = useRef(false);
  const toBottom = useCallback(() => {
    listRef.current?.scrollToOffset({ offset: 0, animated: true });
  }, []);
  const onScroll = useCallback((e: NativeSyntheticEvent<NativeScrollEvent>) => {
    const next = e.nativeEvent.contentOffset.y > STAY_AWAY;
    if (next === awayRef.current) return;
    awayRef.current = next;
    setAway(next);
  }, []);
  // 换一段对话要归位：列表数据换了、偏移也从 0 重新开始，那颗胶囊不该留在屏上
  useEffect(() => {
    awayRef.current = false;
    setAway(false);
  }, [s.id]);
  // 发出去就跳回底部：读者刚说完话，等的是下面那条回复
  const send = useCallback(
    async (text: string, mode: SendMode, files?: UploadedFile[]) => {
      const ok = await onSend(text, mode, files);
      if (ok) toBottom();
      return ok;
    },
    [onSend, toBottom],
  );
  // 顶栏：双击回到底部、长按改名。两件事挂在同一个 Pressable 上不会互相误伤 ——
  // RN 里长按触发之后 onPress 就不再来了。
  const [renaming, setRenaming] = useState<{ id: string; title: string } | null>(null);
  const [compBusy, setCompBusy] = useState(false);
  const [compError, setCompError] = useState<string | null>(null);
  const inThisSessionComputerMode = Boolean(computer?.mode && computer.sessionId === s.id);
  const showComputerControlBar = Boolean(
    computer &&
      (inThisSessionComputerMode ||
        ((computer.active || computer.paused || computer.lingering) &&
          (!computer.sessionId || computer.sessionId === s.id))),
  );
  const canToggleComputerMode = Boolean(
    computer?.available && onSetComputerMode && !s.readOnly && !s.channelSession,
  );
  const handleToggleComputerMode = useCallback(async () => {
    if (!onSetComputerMode || compBusy) return;
    hapticSelect();
    setCompBusy(true);
    setCompError(null);
    try {
      const err = await onSetComputerMode(!inThisSessionComputerMode);
      if (err) setCompError(err);
    } finally {
      setCompBusy(false);
    }
  }, [compBusy, inThisSessionComputerMode, onSetComputerMode]);
  const handleComputerControl = useCallback(
    async (action: ComputerControlAction, text?: string) => {
      if (!onComputerControl || compBusy) return;
      setCompBusy(true);
      setCompError(null);
      try {
        const err = await onComputerControl(action, text);
        if (err) setCompError(err);
      } finally {
        setCompBusy(false);
      }
    },
    [compBusy, onComputerControl],
  );
  useEffect(() => {
    setCompError(null);
  }, [s.id]);
  // `/model` 或点击顶部模型药丸打开的可搜索模型选择弹窗（null = 关闭）
  const [modelPickerQuery, setModelPickerQuery] = useState<string | null>(null);
  const openModelPicker = useCallback((initialQuery = '') => setModelPickerQuery(initialQuery), []);
  const openModelsBar = useCallback(() => {
    if (providers.length > 0) setModelPickerQuery('');
    else onOpenModels();
  }, [providers.length, onOpenModels]);
  const headCtxRatio = snapshot.context.window > 0 ? snapshot.context.estimate / snapshot.context.window : 0;
  const headCtxColor = headCtxRatio >= 0.9 ? t.red : headCtxRatio >= 0.75 ? t.amber : t.faint;
  const tapAt = useRef(0);
  const tapTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  // 单击标题换模型（原来那一行「模型 + 跳过审批 + ⋯」整个收掉了），双击回到底部，长按改名。
  // 单击要等双击窗口过去才触发，否则双击的第一下就会先把模型选择器弹出来。
  const onPressTitle = useCallback(() => {
    const now = Date.now();
    if (now - tapAt.current < DOUBLE_TAP) {
      tapAt.current = 0;
      if (tapTimer.current) {
        clearTimeout(tapTimer.current);
        tapTimer.current = null;
      }
      toBottom();
      return;
    }
    tapAt.current = now;
    if (tapTimer.current) clearTimeout(tapTimer.current);
    tapTimer.current = setTimeout(() => {
      tapTimer.current = null;
      tapAt.current = 0;
      openModelsBar();
    }, DOUBLE_TAP);
  }, [toBottom, openModelsBar]);
  useEffect(() => {
    return () => {
      if (tapTimer.current) clearTimeout(tapTimer.current);
    };
  }, []);

  return (
      <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable
          onPress={onToggleList ?? onBack}
          style={({ pressed }) => [styles.back, pressed && { backgroundColor: t.wash }]}
        >
          <Feather name={onToggleList ? 'menu' : 'chevron-left'} size={onToggleList ? 20 : 24} color={t.dim} />
        </Pressable>
        {/* 标题这一块是双击回到底部、长按改名的地方（见 onPressTitle）。它本来就不是按钮，
            单击不做任何事，所以这两个手势不会盖掉谁的点击。 */}
        <Pressable
          onPress={onPressTitle}
          onLongPress={() => {
            hapticLight();
            setRenaming({ id: s.id, title: s.title });
          }}
          delayLongPress={400}
          accessibilityHint="单击换模型，双击回到底部，长按改名"
          style={styles.headInfo}
        >
          {/* 标题旁边说明这段对话属于哪个渠道：答复发在那边，而这一屏只能读和补充。 */}
          <View style={styles.headTitleRow}>
            <Text style={[styles.headTitle, { color: t.title }]} numberOfLines={1}>
              {s.title}
            </Text>
            {s.channelSession ? (
              <View style={[styles.headTag, { borderColor: t.border }]}>
                <Text style={[styles.headTagText, { color: t.faint }]} numberOfLines={1}>
                  {s.channelName || '渠道'}
                </Text>
              </View>
            ) : null}
            {snapshot.skipApproval ? (
              <View style={[styles.headTag, { borderColor: t.amberLine, backgroundColor: t.amberWash }]}>
                <Text style={[styles.headTagText, { color: t.amber }]} numberOfLines={1}>
                  跳过审批
                </Text>
              </View>
            ) : null}
          </View>
          {/* 副标题只放「只读事实」：在哪台机器上、用的哪个模型、上下文占了多少。
              花费、速度在「会话信息」里；项目名与「空闲 / 正在跑 / 等你回答」不写在这里。 */}
          <View style={styles.headSubRow}>
            {reconnecting ? <PulseDot color={t.amber} size={5} active /> : null}
            <Text style={[styles.headSub, { color: t.faint }]} numberOfLines={1}>
            {machine ? <Text style={{ color: machineColor ?? t.accent2 }}>{machine}</Text> : null}
            {machine ? ' · ' : ''}
            <Text style={{ color: s.running ? t.dim : t.faint }}>{snapshot.model}</Text>
            {' · '}
            <Text style={[{ color: headCtxColor }, TABULAR_NUMS]}>{Math.round(headCtxRatio * 100)}%</Text>
          </Text>
          </View>
        </Pressable>
        {canToggleComputerMode ? (
          <Pressable
            disabled={compBusy}
            onPress={() => void handleToggleComputerMode()}
            accessibilityRole="button"
            accessibilityLabel={inThisSessionComputerMode ? '退出电脑模式' : '进入电脑模式'}
            style={({ pressed }) => [
              styles.termBtn,
              inThisSessionComputerMode && { backgroundColor: t.accentSoft },
              pressed && { backgroundColor: t.wash },
            ]}
          >
            <Feather
              name="monitor"
              size={19}
              color={inThisSessionComputerMode ? t.accent2 : t.dim}
            />
            {inThisSessionComputerMode ? (
              <View
                style={[
                  styles.termDot,
                  { backgroundColor: computer?.paused ? t.amber : t.accent },
                ]}
              />
            ) : null}
          </Pressable>
        ) : null}
        {onOpenFiles ? (
          <Pressable
            onPress={onOpenFiles}
            accessibilityRole="button"
            accessibilityLabel="浏览文件"
            style={({ pressed }) => [styles.termBtn, pressed && { backgroundColor: t.wash }]}
          >
            <Feather name="folder" size={20} color={t.dim} />
          </Pressable>
        ) : null}
        {onOpenTerminal ? (
          <Pressable
            onPress={() => onOpenTerminal(terminalBadge?.waitingName)}
            accessibilityRole="button"
            accessibilityLabel={terminalBadge?.waitingName ? `终端等待输入：${terminalBadge.waitingName}` : '打开终端'}
            style={({ pressed }) => [
              styles.termBtn,
              terminalBadge?.waitingName && { backgroundColor: t.amberWash },
              pressed && { backgroundColor: t.wash },
            ]}
          >
            <Feather
              name="terminal"
              size={20}
              color={terminalBadge?.waitingName ? t.amber : terminalBadge?.hasLive ? t.accent2 : t.dim}
            />
            {terminalBadge?.waitingName || terminalBadge?.hasLive ? (
              <View
                style={[
                  styles.termDot,
                  { backgroundColor: terminalBadge.waitingName ? t.amber : t.green },
                ]}
              />
            ) : null}
          </Pressable>
        ) : null}
        <Pressable
          onPress={onOpenInfo}
          accessibilityRole="button"
          accessibilityLabel="会话信息"
          style={({ pressed }) => [styles.termBtn, pressed && { backgroundColor: t.wash }]}
        >
          <Feather name="more-horizontal" size={20} color={t.dim} />
        </Pressable>
      </View>

      {showComputerControlBar && computer ? (
        <ComputerControlBar
          computer={computer}
          inThisSessionMode={inThisSessionComputerMode}
          sessionRunning={s.running}
          busy={compBusy}
          error={compError}
          onClearError={() => setCompError(null)}
          onControl={(action, text) => void handleComputerControl(action, text)}
          onExitMode={() => void handleToggleComputerMode()}
        />
      ) : compError ? (
        <Pressable
          onPress={() => setCompError(null)}
          style={[styles.termWaitBar, { backgroundColor: t.redWash, borderBottomColor: t.redLine }]}
        >
          <Feather name="alert-circle" size={13} color={t.red} />
          <Text style={[styles.termWaitText, { color: t.red }]} numberOfLines={2}>
            {compError}
          </Text>
          <Feather name="x" size={13} color={t.red} />
        </Pressable>
      ) : null}

      {onOpenTerminal && terminalBadge?.waitingName ? (
        <Pressable
          onPress={() => onOpenTerminal(terminalBadge.waitingName)}
          style={[styles.termWaitBar, { backgroundColor: t.amberWash, borderBottomColor: t.amberLine }]}
        >
          <Feather name="lock" size={12.5} color={t.amber} />
          <Text style={[styles.termWaitText, { color: t.amber }]} numberOfLines={1}>
            终端等待输入：{terminalBadge.waitingName}（{terminalBadge.waitingReason || '等待输入'}）
          </Text>
          <Text style={[styles.termWaitAct, { color: t.amber }]}>去处理</Text>
        </Pressable>
      ) : null}

      <GestureDetector gesture={openFilesGesture}>
      <View style={styles.listWrap}>
      <Animated.View style={[styles.root, filesListShift]}>
      <FlatList
        ref={listRef}
        style={styles.list}
        data={reversed}
        keyExtractor={keyExtractor}
        contentContainerStyle={listContentStyle}
        // inverted：最新的一条在底部，偏移 0 就是「贴底」。这样打开会话自然停在最新处，
        // 往上翻出来的一页接在数组末尾（视觉上是顶部），画面一动不动 —— 不用去补偿滚动位置。
        inverted
        maintainVisibleContentPosition={KEEP_VISIBLE_POSITION}
        onScroll={onScroll}
        scrollEventThrottle={64}
        initialNumToRender={12}
        maxToRenderPerBatch={8}
        windowSize={9}
        updateCellsBatchingPeriod={30}
        removeClippedSubviews={false}
        // 手指在消息上往上滑就收键盘（iOS 跟手收，Android 滑一下就收）。少了这一条，
        // 键盘会一直占着下半屏，只能点别处或按返回 —— 而读历史正是要滑的。
        keyboardDismissMode={Platform.OS === 'ios' ? 'interactive' : 'on-drag'}
        // 键盘弹着时点消息里的卡片要能点开，别被「先收键盘」吃掉这一下
        keyboardShouldPersistTaps="handled"
        onEndReached={wantOlder}
        onEndReachedThreshold={0.2}
        ListFooterComponent={listFooter}
        ListHeaderComponent={listHeader}
        renderItem={renderRow}
      />
      </Animated.View>
      {onOpenFiles ? (
        <Animated.View
          pointerEvents="none"
          style={[
            styles.filesPeek,
            { backgroundColor: t.panel, borderColor: t.accentLine, shadowColor: t.shadow },
            filesPeekStyle,
          ]}
        >
          <Feather name="folder" size={14} color={t.accent2} />
          <Text style={{ color: t.accent2, fontSize: 12, fontWeight: '600' }}>改动 / 文件</Text>
        </Animated.View>
      ) : null}

      {/* 滚上去读历史时，最新那条在屏幕外面 —— 这一段对话还在跑也好、刚跑完也好，
          滑回去要滑很久。胶囊只在真滚远了才出现（判据见 STAY_AWAY）。 */}
      {away ? (
        <Animated.View
          entering={FadeInDown.duration(160)}
          exiting={FadeOutDown.duration(120)}
          style={styles.jumpWrap}
          pointerEvents="box-none"
        >
          <Pressable
            onPress={() => {
              hapticLight();
              toBottom();
            }}
            accessibilityRole="button"
            accessibilityLabel="回到底部"
            style={({ pressed }) => [
              styles.jump,
              {
                backgroundColor: pressed ? t.washStrong : t.panel,
                borderColor: t.borderStrong,
                shadowColor: t.shadow,
              },
            ]}
          >
            <Feather name="arrow-down" size={13} color={t.dim} />
            <Text style={{ color: t.dim, fontSize: 13 }}>回到底部</Text>
            {s.running ? <PulseDot color={t.amber} size={5} active /> : null}
          </Pressable>
        </Animated.View>
      ) : null}
      </View>
      </GestureDetector>

      <PlanDock plans={activePlans} />

      {s.readOnly ? (
        <View style={[styles.readOnlyNote, { borderTopColor: t.border }]}>
          <Text style={{ color: t.faint, fontSize: 13.5 }}>这段对话由别的任务占用，只能查看</Text>
        </View>
      ) : (
        <Composer
          running={s.running}
          waiting={s.waiting}
          pending={pending}
          onSend={send}
          onUpload={onUpload}
          onQueue={onQueue}
          onDropPending={onDropPending}
          onSendPending={onSendPending}
          onClearPending={onClearPending}
          onSendPendingNow={onSendPendingNow}
          onStop={onStop}
          sessions={sessions}
          currentId={s.id}
          loadAgents={loadAgents}
          loadCommands={loadCommands}
          providers={providers}
          onPickModel={onPickModel}
          onOpenModelPicker={openModelPicker}
          draftInsert={draftInsert}
          onDraftInserted={onDraftInserted}
          projectName={s.projectName}
          otherWaiting={otherWaiting}
          otherRunning={otherRunning}
          onNewSession={onNewSession}
          onOpenSwitcher={overview && onSwitchSession ? () => setSwitchOpen(true) : undefined}
        />
      )}
      {overview && onSwitchSession ? (
        <Modal
          visible={switchOpen}
          transparent
          animationType="slide"
          onRequestClose={() => setSwitchOpen(false)}
        >
          <Pressable
            style={[styles.switchBackdrop, { backgroundColor: t.scrim }]}
            onPress={() => setSwitchOpen(false)}
          >
            <Pressable
              onPress={() => {}}
              style={[
                styles.switchSheet,
                styles.column,
                {
                  backgroundColor: t.panel,
                  borderColor: t.border,
                  paddingBottom: Math.max(16, insets.bottom + 8),
                },
              ]}
            >
              <View style={[styles.switchHead, { borderBottomColor: t.border }]}>
                <Text style={{ color: t.title, fontSize: 15, fontWeight: '600', flex: 1 }}>切换对话</Text>
                {onNewSession ? (
                  <Pressable
                    onPress={() => {
                      hapticLight();
                      setSwitchOpen(false);
                      onNewSession();
                    }}
                    style={({ pressed }) => [
                      styles.switchNewBtn,
                      { backgroundColor: pressed ? t.washStrong : t.accentSoft, borderColor: t.accentLine },
                    ]}
                  >
                    <Feather name="plus" size={13} color={t.accent2} />
                    <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '600' }}>新建</Text>
                  </Pressable>
                ) : null}
                <Pressable
                  onPress={() => setSwitchOpen(false)}
                  hitSlop={8}
                  accessibilityLabel="关闭"
                  style={styles.switchClose}
                >
                  <Feather name="x" size={18} color={t.dim} />
                </Pressable>
              </View>
              <ScrollView style={styles.switchList} keyboardShouldPersistTaps="handled">
                {overview.map((row) => {
                  const cur = row.session.id === s.id;
                  const sec = sectionOf(row.session);
                  return (
                    <Pressable
                      key={`${row.key}:${row.session.id}`}
                      onPress={() => {
                        hapticSelect();
                        setSwitchOpen(false);
                        if (!cur) onSwitchSession(row.device, row.session.id);
                      }}
                      style={({ pressed }) => [
                        styles.switchRow,
                        cur && { backgroundColor: t.activeRow, borderColor: t.border },
                        !cur && pressed && { backgroundColor: t.wash },
                      ]}
                    >
                      <View style={{ flex: 1, minWidth: 0 }}>
                        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                          <Text
                            style={{ color: cur ? t.accent2 : t.text, fontSize: 14.5, fontWeight: cur ? '600' : '500', flexShrink: 1 }}
                            numberOfLines={1}
                          >
                            {row.session.title}
                          </Text>
                          {cur ? (
                            <Text style={{ color: t.accent2, fontSize: 11 }}>当前</Text>
                          ) : null}
                        </View>
                        <Text style={{ color: t.faint, fontSize: 12, marginTop: 2 }} numberOfLines={1}>
                          <Text style={{ color: colorForMachine(row.key, isDark) }}>{row.machine}</Text>
                          {row.session.projectName ? ` · ${row.session.projectName}` : ''}
                        </Text>
                      </View>
                      {sec === 'waiting' ? (
                        <View style={[styles.switchPill, { backgroundColor: t.amberWash, borderColor: t.amberLine }]}>
                          <PulseDot color={t.amber} size={5} active />
                          <Text style={{ color: t.amber, fontSize: 11, fontWeight: '600' }}>等你</Text>
                        </View>
                      ) : sec === 'running' ? (
                        <View style={[styles.switchPill, { backgroundColor: t.accentSoft, borderColor: t.accentLine }]}>
                          <PulseDot color={t.accent} size={5} active />
                          <Text style={{ color: t.accent2, fontSize: 11, fontWeight: '600' }}>在跑</Text>
                        </View>
                      ) : null}
                    </Pressable>
                  );
                })}
              </ScrollView>
            </Pressable>
          </Pressable>
        </Modal>
      ) : null}

      {modelPickerQuery !== null ? (
        <ModelPicker
          providers={providers}
          current={snapshot.model}
          initialQuery={modelPickerQuery}
          readOnly={s.readOnly}
          onPick={onPickModel}
          onClose={() => setModelPickerQuery(null)}
        />
      ) : null}

      {/* 长按顶栏标题打开它。和列表里长按一行是同一个写入方 —— 改完 sessions_changed
          回来，这一段的标题跟着换，桌面上那一行也换。 */}
      {renaming ? (
        <RenameDialog
          initial={renaming.title}
          onCancel={() => setRenaming(null)}
          onSave={(title) => {
            const id = renaming.id;
            setRenaming(null);
            onRename(id, title);
          }}
        />
      ) : null}
        <EdgeBackZone gesture={back.gesture} />
      </Animated.View>
  );
});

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
  back: { width: 44, height: 44, borderRadius: 12, alignItems: 'center', justifyContent: 'center' },
  headInfo: { flex: 1, minWidth: 0, paddingHorizontal: 4 },
  headTitle: { fontSize: 16, fontWeight: '600', flexShrink: 1 },
  headTitleRow: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  headTag: { borderWidth: 1, borderRadius: 20, paddingHorizontal: 8, paddingVertical: 3 },
  headTagText: { fontSize: 11.5 },
  headSub: { fontSize: 12.5, marginTop: 2, flexShrink: 1 },
  headSubRow: { flexDirection: 'row', alignItems: 'center', gap: 5 },
  termBtn: {
    width: 44,
    height: 44,
    borderRadius: 12,
    alignItems: 'center',
    justifyContent: 'center',
    position: 'relative',
  },
  termDot: {
    position: 'absolute',
    top: 9,
    right: 9,
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  termWaitBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 16,
    paddingVertical: 12,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  termWaitText: { flex: 1, fontSize: 13.5 },
  termWaitAct: { fontSize: 13.5, fontWeight: '600' },

  iconBtn: { width: 40, height: 40, borderRadius: 10, alignItems: 'center', justifyContent: 'center', flexShrink: 0 },

  messages: { paddingHorizontal: 16, paddingTop: 8, paddingBottom: 20 },
  // 列表与那个浮出的胶囊共用一块：胶囊绝对定位在它的底部（= 输入框上方）
  listWrap: { flex: 1 },
  list: { flex: 1 },
  filesPeek: {
    position: 'absolute',
    right: 12,
    top: '44%',
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    borderWidth: 1,
    borderRadius: 20,
    paddingHorizontal: 12,
    paddingVertical: 8,
    shadowOpacity: 0.14,
    shadowRadius: 10,
    shadowOffset: { width: 0, height: 3 },
    elevation: 4,
  },
  jumpWrap: {
    position: 'absolute',
    right: 16,
    bottom: 12,
  },
  jump: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 20,
    paddingHorizontal: 16,
    paddingVertical: 10,
    shadowOpacity: 0.14,
    shadowRadius: 12,
    shadowOffset: { width: 0, height: 4 },
    elevation: 4,
  },
  jumpDot: { width: 5, height: 5, borderRadius: 2.5 },
  olderHead: { flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 7, paddingVertical: 16 },
  // 平板那种宽屏下，一行别横跨整屏 —— 读一句话要来回甩头
  column: { width: '100%', maxWidth: 760, alignSelf: 'center' },
  live: { paddingVertical: 4 },

  // /btw 旁注：左边一条竖线和「旁注」标签把它和主对话分开；它也没有轮次那一套（费用、
  // 耗时、折叠过程）——不是没地方放，而是那些不属于一个问题。
  btw: { borderLeftWidth: 2, paddingLeft: 12, paddingVertical: 2, marginVertical: 8 },
  btwHead: { flexDirection: 'row', alignItems: 'baseline', flexWrap: 'wrap', gap: 8 },
  btwLabel: { fontSize: 13, fontWeight: '600' },
  btwQuestion: { fontSize: 14, fontStyle: 'italic', flexShrink: 1 },
  btwLive: { fontSize: 12 },
  btwTools: { marginTop: 6, gap: 2 },
  btwTool: { fontSize: 12 },
  btwBody: { marginTop: 8 },
  btwError: { marginTop: 8, fontSize: 13 },
  cmdNotice: {
    borderWidth: 1,
    borderRadius: 11,
    paddingHorizontal: 12,
    paddingVertical: 9,
    marginVertical: 8,
  },
  cmdNoticeHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    marginBottom: 4,
  },
  cmdNoticeTitle: { fontSize: 13, fontWeight: '600', fontFamily: MONO_FONT },
  cmdNoticeBody: { marginTop: 2 },
  liveText: { fontSize: 15, lineHeight: 25 },
  think: { borderLeftWidth: 2, paddingLeft: 10, marginVertical: 6, opacity: 0.9 },
  // 过程那一行：没有边框、没有底色（桌面的 `.tool-card`），按下时才有最淡的一层强调色
  tool: { marginVertical: 3 },
  toolHead: { flexDirection: 'row', alignItems: 'center', gap: 7, paddingHorizontal: 8, paddingVertical: 10, borderRadius: 10 },
  toolName: { fontSize: 13.5, fontWeight: '600' },
  toolSum: { flex: 1, fontSize: 13, fontFamily: MONO_FONT },
  toolBody: { borderTopWidth: StyleSheet.hairlineWidth, padding: 10 },

  // 输入区：没有通栏底栏、没有顶线 —— 整块浮在纸上（桌面 `.composer` transparent + `.composer-box`）
  composer: { paddingTop: 8, paddingBottom: 10, paddingHorizontal: 12 },
  // 待发送队列：桌面的 `.pending-bar` —— 浮起的卡片、一条很淡的强调色边
  pendingBar: {
    borderWidth: 1,
    borderRadius: 7,
    paddingHorizontal: 11,
    paddingVertical: 8,
    marginBottom: 9,
    shadowOpacity: 0.06,
    shadowRadius: 2,
    shadowOffset: { width: 0, height: 1 },
    elevation: 1,
  },
  pendingHead: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingBottom: 5 },
  pendingBtn: { borderRadius: 9, paddingHorizontal: 12, paddingVertical: 8 },
  pendingItem: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 6 },
  // 上滑 / 下滑时整行换底色，圆角让它看起来是「一条」而不是一段
  pendingRow: { borderRadius: 8 },
  runHint: { flexDirection: 'row', alignItems: 'center', gap: 7, paddingHorizontal: 16, paddingBottom: 6 },
  runDot: { width: 5, height: 5, borderRadius: 2.5 },
  // 输入岛（桌面 `.composer-box`：--panel-solid、--radius-xl、--shadow-dock，聚焦时换一圈赤陶的边）
  dock: {
    borderWidth: 1,
    borderRadius: 20,
    paddingHorizontal: 6,
    paddingVertical: 6,
    shadowOpacity: 0.1,
    shadowRadius: 13,
    shadowOffset: { width: 0, height: 4 },
    elevation: 4,
  },
  inputRow: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  refBar: { marginBottom: 8, paddingVertical: 6, paddingHorizontal: 10, borderWidth: 1, borderRadius: 12, gap: 2 },
  refRow: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 10, paddingHorizontal: 8, borderRadius: 10 },
  slashBar: {
    marginBottom: 8,
    borderWidth: 1,
    borderRadius: 12,
    overflow: 'hidden',
    shadowOpacity: 0.1,
    shadowRadius: 12,
    shadowOffset: { width: 0, height: 4 },
    elevation: 4,
  },
  slashHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 12,
    paddingVertical: 7,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  slashList: { maxHeight: 230 },
  slashRow: { paddingHorizontal: 12, paddingVertical: 13 },
  slashRowMain: { flex: 1, minWidth: 0 },
  slashNameLine: { flexDirection: 'row', alignItems: 'center', gap: 7 },
  slashName: { fontSize: 14.5, fontWeight: '600', fontFamily: MONO_FONT, flexShrink: 1 },
  slashTag: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 6,
    paddingHorizontal: 6,
    paddingVertical: 1,
    maxWidth: 150,
  },
  slashTagText: { fontSize: 10.5, fontFamily: MONO_FONT },
  slashEmpty: { fontSize: 12, textAlign: 'center', paddingVertical: 14 },
  attachBtn: { width: 44, height: 44, borderRadius: 22, alignItems: 'center', justifyContent: 'center' },
  attachBar: { paddingBottom: 6, gap: 5 },
  fileChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 12,
    paddingHorizontal: 9,
    paddingVertical: 5,
  },
  menuBackdrop: { flex: 1, justifyContent: 'flex-end', paddingHorizontal: 14 },
  menuSheet: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 16,
    padding: 10,
    gap: 6,
    // 浮在输入框之下那一块之上的阴影：不与页面的其它层共用，只有它自己会浮起来
    shadowOpacity: 0.16,
    shadowRadius: 16,
    shadowOffset: { width: 0, height: 6 },
    elevation: 6,
  },
  menuAttachRow: { flexDirection: 'row', justifyContent: 'space-around', gap: 8 },
  menuQuickWrap: { borderTopWidth: StyleSheet.hairlineWidth, paddingTop: 6, gap: 2 },
  menuActionRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 10,
    paddingVertical: 11,
    borderRadius: 11,
  },
  switchPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 7,
    paddingVertical: 2,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  switchBackdrop: { flex: 1, justifyContent: 'flex-end' },
  switchSheet: {
    maxHeight: '72%',
    borderTopLeftRadius: 18,
    borderTopRightRadius: 18,
    borderTopWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  switchHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 16,
    paddingVertical: 12,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  switchNewBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    paddingHorizontal: 10,
    paddingVertical: 5,
  },
  switchClose: { width: 32, height: 32, alignItems: 'center', justifyContent: 'center' },
  switchList: { paddingHorizontal: 10, paddingVertical: 8 },
  switchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 12,
    paddingVertical: 11,
    borderRadius: 11,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'transparent',
  },
  attachItem: { flex: 1, flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 8, paddingHorizontal: 10, paddingVertical: 16, borderRadius: 12 },
  inputWrap: { flex: 1, paddingHorizontal: 4, paddingVertical: 10 },
  input: { fontSize: 16, padding: 0, maxHeight: 110 },
  sendBtn: { width: 44, height: 44, borderRadius: 22, alignItems: 'center', justifyContent: 'center' },
  stopBtn: {
    width: 44,
    height: 44,
    borderRadius: 22,
    borderWidth: 1,
    alignItems: 'center',
    justifyContent: 'center',
    shadowOpacity: 0.14,
    shadowRadius: 10,
    shadowOffset: { width: 0, height: 4 },
    elevation: 4,
  },
  // 环比按钮小一圈：桌面是 inset -4（往外扩），手机上往外扩会压到上面那行提示
  stopRing: { position: 'absolute', width: 40, height: 40, borderRadius: 20, borderWidth: 2, borderColor: 'transparent' },
  stopSquare: { width: 11, height: 11, borderRadius: 2 },
  readOnlyNote: { borderTopWidth: StyleSheet.hairlineWidth, padding: 14, alignItems: 'center' },
  compBar: {
    borderBottomWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingVertical: 7,
    gap: 7,
  },
  compBarTop: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  compBarText: {
    flex: 1,
    minWidth: 0,
    fontSize: 12.5,
    fontWeight: '500',
    lineHeight: 17,
  },
  compBarActions: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    flexShrink: 0,
  },
  compBtn: {
    paddingHorizontal: 10,
    paddingVertical: 4,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  compBtnText: {
    fontSize: 12,
    fontWeight: '600',
  },
  compCorrectRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  compCorrectInput: {
    flex: 1,
    minWidth: 0,
    height: 34,
    borderRadius: 10,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 10,
    fontSize: 13,
    paddingVertical: 0,
  },
  compErrRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
});
