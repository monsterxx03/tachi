import { Feather } from '@expo/vector-icons';
import { StatusBar } from 'expo-status-bar';
import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  AppState,
  BackHandler,
  Keyboard,
  Linking,
  PanResponder,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  useWindowDimensions,
  View,
} from 'react-native';
import { GestureHandlerRootView } from 'react-native-gesture-handler';
import Animated, {
  Easing,
  FadeInUp,
  FadeOutUp,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from 'react-native-reanimated';
import { SafeAreaProvider, SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import type { AttachmentRef, PendingMessage, PermissionDecision, ProjectRef, SessionSummary, TerminalEntry } from './src/api/types';
import { api, type Pairing as PairingInfo } from './src/api/client';
import { deviceKey, loadListFilterPrefs, loadSidebarPrefs, saveListFilterPrefs, saveSidebarPrefs, type Device } from './src/api/storage';
import type { ChatState, MobileApi } from './src/state/mobile';
import { useMobile } from './src/state/mobile';
import type { OverviewRow } from './src/state/overview';
import { ThemeProvider, useTheme } from './src/theme/ThemeContext';
import { Chat } from './src/ui/Chat';
import { FileTree } from './src/ui/FileTree';
import { FileViewer } from './src/ui/FileViewer';
import { previewMimeType } from './src/ui/fileKind';
import { FileLinkProvider, RefLinkProvider } from './src/ui/Markdown';
import { copyText } from './src/ui/clipboard';
import { Pairing } from './src/ui/Pairing';
import { planFromVO, type PlanData } from './src/ui/plan';
import { SessionInfo } from './src/ui/SessionInfo';
import { SessionList } from './src/ui/SessionList';
import { type ProjectFilter, resolveInitialNewSessionDevice } from './src/ui/projectFilter';
import { TerminalView } from './src/ui/TerminalView';
import { NewProject } from './src/ui/NewProject';
import { NewSession } from './src/ui/NewSession';
import { Devices } from './src/ui/Devices';
import { machineColor } from './src/ui/machineColor';
import { DeviceDetail } from './src/ui/DeviceDetail';
import { Opening } from './src/ui/Opening';

const NOTICE_MS = 8000;
const KB_EASING = Easing.bezier(0.38, 0.7, 0.125, 1);
/** 平板分栏的左栏宽度（dp）：默认 320，可拖，记住上次 */
const SIDE_DEFAULT = 320;
const SIDE_MIN = 240;
const SIDE_MAX = 480;
function clampSideWidth(w: number): number {
  return Math.min(SIDE_MAX, Math.max(SIDE_MIN, Math.round(w)));
}

const NoticeBar = memo(function NoticeBar({ text, onDismiss }: { text: string; onDismiss: () => void }) {
  const { tokens: t } = useTheme();
  const dismissRef = useRef(onDismiss);
  dismissRef.current = onDismiss;
  useEffect(() => {
    const timer = setTimeout(() => dismissRef.current(), NOTICE_MS);
    return () => clearTimeout(timer);
  }, [text]);
  return (
    <Animated.View entering={FadeInUp.duration(180)} exiting={FadeOutUp.duration(140)}>
      <Pressable
        onPress={onDismiss}
        accessibilityRole="button"
        accessibilityLabel="收起提示"
        style={[styles.notice, { backgroundColor: t.redWash, borderBottomColor: t.border }]}
      >
        <View style={[styles.noticeDot, { backgroundColor: t.red }]} />
        <Text style={{ color: t.red, fontSize: 12, flex: 1, lineHeight: 17 }}>{text}</Text>
        <Feather name="x" size={14} color={t.red} style={{ paddingHorizontal: 2 }} />
      </Pressable>
    </Animated.View>
  );
});

interface ChatPaneProps {
  openId: string | null;
  chat: ChatState;
  pairing: PairingInfo | null;
  devices: Device[];
  activeDevice: number;
  sessions: SessionSummary[];
  overview: OverviewRow[];
  providers: string[];
  pending: PendingMessage[];
  olderLoading: boolean;
  cronVersion: number;
  loadPanels: MobileApi['loadPanels'];
  loadCommands: MobileApi['loadCommands'];
  dismissNotice: MobileApi['dismissNotice'];
  sendTerminalInput: MobileApi['sendTerminalInput'];
  watchTerminal: MobileApi['watchTerminal'];
  subscribeTerminalEvents: MobileApi['subscribeTerminalEvents'];
  cronAction: MobileApi['cronAction'];
  decide: MobileApi['decide'];
  answer: MobileApi['answer'];
  decline: MobileApi['decline'];
  stop: MobileApi['stop'];
  loadOlder: MobileApi['loadOlder'];
  setProvider: MobileApi['setProvider'];
  setSkipApproval: MobileApi['setSkipApproval'];
  setNotifyOff: MobileApi['setNotifyOff'];
  computer: MobileApi['computer'];
  setComputerMode: MobileApi['setComputerMode'];
  computerControl: MobileApi['computerControl'];
  close: MobileApi['close'];
  open: MobileApi['open'];
  openOn: MobileApi['openOn'];
  onNewFromChat: () => void;
  send: MobileApi['send'];
  uploadFile: MobileApi['uploadFile'];
  queueMessage: MobileApi['queueMessage'];
  dropPending: MobileApi['dropPending'];
  sendPending: MobileApi['sendPending'];
  clearPending: MobileApi['clearPending'];
  sendPendingNow: MobileApi['sendPendingNow'];
  renameSession: MobileApi['renameSession'];
  showInfo: boolean;
  setShowInfo: (v: boolean) => void;
  showTerminal: boolean;
  terminalTarget: string;
  onOpenTerminal: (name?: string) => void;
  onCloseTerminal: () => void;
  showFiles: boolean;
  onOpenFiles: () => void;
  onCloseFiles: () => void;
  tailnetReconnecting: boolean;
  openFile: AttachmentRef | null;
  setOpenFile: (f: AttachmentRef | null) => void;
  /** 手机上传过的一张图（按存下来的名字）：点气泡缩略图后打开的那一张 */
  openUpload: string | null;
  setOpenUpload: (name: string | null) => void;
  previewPath: string | null;
  setPreviewPath: (p: string | null) => void;
  onToggleList?: () => void;
}

/** 对话那一栏该显示什么：层压在它上面，然后是聊天，最后是空态 */
const ChatPane = memo(function ChatPane({
  openId,
  chat,
  pairing,
  devices,
  activeDevice,
  sessions,
  overview,
  providers,
  pending,
  olderLoading,
  cronVersion,
  loadPanels,
  loadCommands,
  dismissNotice,
  sendTerminalInput,
  watchTerminal,
  subscribeTerminalEvents,
  cronAction,
  decide,
  answer,
  decline,
  stop,
  loadOlder,
  setProvider,
  setSkipApproval,
  setNotifyOff,
  computer,
  setComputerMode,
  computerControl,
  close,
  open,
  openOn,
  onNewFromChat,
  send,
  uploadFile,
  queueMessage,
  dropPending,
  sendPending,
  clearPending,
  sendPendingNow,
  renameSession,
  showInfo,
  setShowInfo,
  showTerminal,
  terminalTarget,
  onOpenTerminal,
  onCloseTerminal,
  showFiles,
  onOpenFiles,
  onCloseFiles,
  tailnetReconnecting,
  openFile,
  setOpenFile,
  openUpload,
  setOpenUpload,
  previewPath,
  setPreviewPath,
  onToggleList,
}: ChatPaneProps) {
  const { tokens: t, isDark } = useTheme();
  const inChat = Boolean(openId && chat.snapshot);
  const [terminalEntries, setTerminalEntries] = useState<TerminalEntry[]>([]);
  const [terminalsLoaded, setTerminalsLoaded] = useState(false);
  const [terminalBadge, setTerminalBadge] = useState<{ hasLive: boolean; waitingName?: string; waitingReason?: string }>({ hasLive: false });
  const [fallbackPlan, setFallbackPlan] = useState<PlanData | null>(null);
  const [draftInsert, setDraftInsert] = useState<{ seq: number; text: string } | null>(null);
  const draftSeqRef = useRef(0);
  const termListSeqRef = useRef(0);
  const planSeqRef = useRef(0);
  const inChatRef = useRef(inChat);
  inChatRef.current = inChat;
  const autoOpenedWaitRef = useRef('');
  const showTerminalRef = useRef(showTerminal);
  showTerminalRef.current = showTerminal;
  const overlayOpenRef = useRef(false);
  overlayOpenRef.current = Boolean(openFile || openUpload || previewPath || showInfo || showFiles);
  const attachmentsRef = useRef(chat.snapshot?.attachments);
  attachmentsRef.current = chat.snapshot?.attachments;

  const refreshTerminals = useCallback(async (): Promise<TerminalEntry[]> => {
    if (!pairing || !openId) {
      setTerminalEntries([]);
      setTerminalsLoaded(false);
      setTerminalBadge({ hasLive: false });
      return [];
    }
    const seq = ++termListSeqRef.current;
    try {
      const { terminals } = await api.terminals(pairing, openId);
      if (termListSeqRef.current !== seq) return [];
      const list = terminals ?? [];
      setTerminalEntries(list);
      setTerminalsLoaded(true);
      const hit = list.find((item) => item.running && item.waitingInput);
      setTerminalBadge({
        hasLive: list.some((item) => item.running),
        waitingName: hit?.name,
        waitingReason: hit?.waitingReason,
      });
      if (hit) {
        const waitKey = `${openId}\0${hit.name}`;
        if (inChatRef.current && !overlayOpenRef.current && autoOpenedWaitRef.current !== waitKey) {
          autoOpenedWaitRef.current = waitKey;
          if (!showTerminalRef.current) onOpenTerminal(hit.name);
        }
      } else {
        autoOpenedWaitRef.current = '';
      }
      return list;
    } catch {
      if (termListSeqRef.current === seq) {
        setTerminalsLoaded(true);
      }
      return [];
    }
  }, [pairing, openId, onOpenTerminal]);

  useEffect(() => {
    if (!pairing || !openId) {
      planSeqRef.current += 1;
      setFallbackPlan(null);
      return;
    }
    const seq = ++planSeqRef.current;
    api.plan(pairing, openId)
      .then(({ plan }) => {
        if (planSeqRef.current === seq) setFallbackPlan(planFromVO(plan));
      })
      .catch(() => {
        if (planSeqRef.current === seq) setFallbackPlan(null);
      });
  }, [pairing, openId, chat.snapshot?.session.running]);

  useEffect(() => {
    if (!pairing || !openId) {
      termListSeqRef.current += 1;
      autoOpenedWaitRef.current = '';
      setTerminalEntries([]);
      setTerminalsLoaded(false);
      setTerminalBadge({ hasLive: false });
      return;
    }
    void refreshTerminals();
  }, [pairing, openId, inChat, chat.terminalVersion, refreshTerminals]);

  const onQuoteFromTerminal = useCallback(
    (text: string) => {
      draftSeqRef.current += 1;
      setDraftInsert({ seq: draftSeqRef.current, text });
      onCloseTerminal();
    },
    [onCloseTerminal],
  );
  const onDraftInserted = useCallback(() => setDraftInsert(null), []);

  const loadAgents = useCallback(async () => {
    const { panels } = await loadPanels();
    return panels?.agents.peers ?? [];
  }, [loadPanels]);
  // 气泡里的 #s: / #a: 引用（见 ui/Markdown 的 tachiRefInline）：会话直接打开，节点弹出身份可复制。
  const onOpenSessionRef = useCallback((id: string) => void open(id), [open]);
  const onOpenAgentRef = useCallback(
    (id: string) => {
      void loadPanels().then(({ panels }) => {
        const rows = panels?.agents.peers ?? [];
        const matches = rows.filter((row) => row.id && (row.id === id || row.id.startsWith(id)));
        const hit = matches.length === 1 ? matches[0] : null;
        let detail = `#a:${id}`;
        if (hit) {
          detail += `\n${hit.label || hit.name || hit.id}`;
          if (hit.reach) detail += ` · ${hit.reach}`;
          if (hit.note) detail += `\n${hit.note}`;
        } else if (matches.length > 1) {
          detail += '\n有多台节点匹配这个前缀';
        } else {
          detail += '\n本机没有这台节点的记录';
        }
        Alert.alert('节点引用', detail, [
          { text: '复制身份', onPress: () => void copyText(id) },
          { text: '关闭', style: 'cancel' },
        ]);
      });
    },
    [loadPanels],
  );
  // 手机上传过的文件按名字取（气泡里的图片缩略图和点开大图）：令牌走请求头，名字只在
  // 这段会话自己的 uploads/ 里解析。
  const uploadSource = useCallback(
    (name: string) => (pairing && openId ? api.uploadFileSource(pairing, openId, name) : null),
    [pairing, openId],
  );
  const onOpenUpload = useCallback((name: string) => setOpenUpload(name), [setOpenUpload]);
  const fileSource = useCallback(
    (a: AttachmentRef) => (pairing && openId ? api.file(pairing, openId, a) : null),
    [pairing, openId],
  );
  const onDecide = useCallback(
    (toolId: string, decision: PermissionDecision) => void decide(toolId, decision),
    [decide],
  );
  const onAnswer = useCallback((answers: Record<string, string>) => void answer(answers), [answer]);
  const onDecline = useCallback(() => void decline(), [decline]);
  const onOpenInfo = useCallback(() => setShowInfo(true), [setShowInfo]);
  const onOpenFile = useCallback(
    (id: string) => {
      const f = attachmentsRef.current?.find((a) => a.id === id);
      if (f) setOpenFile(f);
    },
    [setOpenFile],
  );
  const onStop = useCallback(() => void stop(), [stop]);
  const onLoadOlder = useCallback(() => void loadOlder(), [loadOlder]);
  const onCloseFile = useCallback(() => setOpenFile(null), [setOpenFile]);
  const onClosePreview = useCallback(() => setPreviewPath(null), [setPreviewPath]);
  const onOpenPreviewPath = useCallback((p: string) => setPreviewPath(p), [setPreviewPath]);
  const onCloseInfo = useCallback(() => setShowInfo(false), [setShowInfo]);
  const onPickModel = useCallback((name: string) => void setProvider(name), [setProvider]);
  const onToggleSkip = useCallback((skip: boolean) => void setSkipApproval(skip), [setSkipApproval]);
  const onToggleNotify = useCallback((off: boolean) => void setNotifyOff(off), [setNotifyOff]);
  const onRetryOpen = useCallback(() => {
    if (openId) void open(openId);
  }, [open, openId]);

  if (openFile && pairing && openId)
    return <FileViewer pairing={pairing} sessionId={openId} file={openFile} onClose={onCloseFile} />;

  if (openUpload && pairing && openId)
    return (
      <FileViewer
        pairing={pairing}
        sessionId={openId}
        file={{
          id: openUpload,
          name: openUpload,
          mimeType: previewMimeType(openUpload),
          size: 0,
          downloadable: false,
        }}
        sourceOverride={api.uploadFileSource(pairing, openId, openUpload)}
        onClose={() => setOpenUpload(null)}
      />
    );

  if (previewPath && pairing && openId) {
    const baseName = previewPath.split('/').pop() || previewPath;
    return (
      <FileViewer
        pairing={pairing}
        sessionId={openId}
        file={{ id: previewPath, name: baseName, mimeType: previewMimeType(baseName), size: 0, downloadable: true }}
        sourceOverride={api.previewFile(pairing, openId, previewPath)}
        onClose={onClosePreview}
      />
    );
  }

  if (showInfo && inChat && chat.snapshot)
    return (
      <SessionInfo
        snapshot={chat.snapshot}
        live={chat.live}
        providers={providers}
        onClose={onCloseInfo}
        onPickModel={onPickModel}
        onToggleSkip={onToggleSkip}
        onToggleNotify={onToggleNotify}
        loadPanels={loadPanels}
        cronVersion={cronVersion}
        onCronAction={cronAction}
      />
    );

  if (inChat && chat.snapshot)
    return (
      <View style={styles.root}>
        <View style={StyleSheet.absoluteFill} pointerEvents={showTerminal || showFiles ? 'none' : 'auto'}>
          <FileLinkProvider onOpenPath={onOpenPreviewPath}>
            <RefLinkProvider onOpenSession={onOpenSessionRef} onOpenAgent={onOpenAgentRef}>
            <Chat
              sessions={sessions}
              overview={overview}
              onSwitchSession={openOn}
              onNewSession={onNewFromChat}
              machine={devices[activeDevice]?.label}
              machineColor={
                devices[activeDevice]
                  ? machineColor(deviceKey(devices[activeDevice]), isDark)
                  : undefined
              }
              loadAgents={loadAgents}
              loadCommands={loadCommands}
              onOpenTerminal={onOpenTerminal}
              onOpenFiles={onOpenFiles}
              reconnecting={tailnetReconnecting}
              terminalBadge={terminalBadge}
              computer={computer}
              onSetComputerMode={setComputerMode}
              onComputerControl={computerControl}
              fallbackPlan={fallbackPlan}
              draftInsert={draftInsert}
              onDraftInserted={onDraftInserted}
              providers={providers}
              onPickModel={onPickModel}
              snapshot={chat.snapshot}
              live={chat.live}
              btw={chat.btw}
              notices={chat.notices}
              onDismissNotice={dismissNotice}
              fileSource={fileSource}
              uploadSource={uploadSource}
              onOpenUpload={onOpenUpload}
              onBack={close}
              onToggleList={onToggleList}
              onDecide={onDecide}
              onAnswer={onAnswer}
              onDecline={onDecline}
              onOpenInfo={onOpenInfo}
              onOpenModels={onOpenInfo}
              onOpenFile={onOpenFile}
              onSend={send}
              onUpload={uploadFile}
              onStop={onStop}
              pending={pending}
              onQueue={queueMessage}
              onDropPending={dropPending}
              onSendPending={sendPending}
              onClearPending={clearPending}
              onSendPendingNow={sendPendingNow}
              onLoadOlder={onLoadOlder}
              olderLoading={olderLoading}
              onRename={renameSession}
              onEdgeBack={onToggleList ?? close}
            />
            </RefLinkProvider>
          </FileLinkProvider>
        </View>
        {showFiles && pairing && openId ? (
          // 文件树盖在聊天页上面（不是替换它）：右滑时底下露出来的是消息页，不是会话列表。
          <View style={StyleSheet.absoluteFill}>
            <FileTree pairing={pairing} sessionId={openId} onClose={onCloseFiles} />
          </View>
        ) : null}
        {showTerminal && pairing && openId ? (
          <View style={StyleSheet.absoluteFill}>
            <TerminalView
              pairing={pairing}
              sessionId={openId}
              entries={terminalEntries}
              loaded={terminalsLoaded}
              initialName={terminalTarget}
              onRefreshList={refreshTerminals}
              onSendInput={sendTerminalInput}
              onWatchTerminal={watchTerminal}
              onSubscribeTerminalEvents={subscribeTerminalEvents}
              onQuoteToChat={onQuoteFromTerminal}
              onClose={onCloseTerminal}
            />
          </View>
        ) : null}
      </View>
    );

  if (showTerminal && pairing && openId)
    return (
      <TerminalView
        pairing={pairing}
        sessionId={openId}
        entries={terminalEntries}
        loaded={terminalsLoaded}
        initialName={terminalTarget}
        onRefreshList={refreshTerminals}
        onSendInput={sendTerminalInput}
        onWatchTerminal={watchTerminal}
        onSubscribeTerminalEvents={subscribeTerminalEvents}
        onQuoteToChat={onQuoteFromTerminal}
        onClose={onCloseTerminal}
      />
    );

  if (openId) {
    const row =
      overview.find((r) => r.session.id === openId)?.session ??
      sessions.find((s) => s.id === openId);
    return (
      <Opening
        title={row?.title}
        onBack={onToggleList ?? close}
        onRetry={onRetryOpen}
      />
    );
  }

  return (
    <View style={styles.emptyPane}>
      <Text style={{ color: t.faint, fontSize: 13 }}>从左边挑一段对话</Text>
    </View>
  );
});

function Shell() {
  const { tokens: t, isDark } = useTheme();
  const m = useMobile();
  const { width, height } = useWindowDimensions();
  const insets = useSafeAreaInsets();
  // 平板：列表和对话并排。宽和高都要够 —— 手机横屏宽度也上 800，但高度只有 400 上下，
  // 两栏一挤两边都看不清；那种情况仍按单栏用。
  const wide = width >= 768 && height >= 600;
  const [showSettings, setShowSettings] = useState(false);
  const [deviceDetail, setDeviceDetail] = useState<number | null>(null);
  const [filterKey, setFilterKey] = useState<string | null>(null);
  const [projectFilter, setProjectFilter] = useState<ProjectFilter>(null);
  const filterTouchedRef = useRef(false);
  const [projectDrawerOpen, setProjectDrawerOpen] = useState(false);
  const [showNew, setShowNew] = useState(false);
  const [newSessionOverride, setNewSessionOverride] = useState<{
    deviceKey: string | null;
    project: ProjectFilter;
  } | null>(null);
  const [newProjectOrigin, setNewProjectOrigin] = useState<{
    from: 'list' | 'newSession';
    deviceKey: string | null;
  } | null>(null);
  const [editingProject, setEditingProject] = useState<{
    deviceIndex: number;
    project: ProjectRef;
  } | null>(null);
  const [createdForNewSession, setCreatedForNewSession] = useState<{
    seq: number;
    deviceKey: string;
    project: ProjectRef;
  } | null>(null);
  const createdProjectSeqRef = useRef(0);
  const [addingDevice, setAddingDevice] = useState(false);
  const [creating, setCreating] = useState(false);
  const [showInfo, setShowInfo] = useState(false);
  const [showTerminal, setShowTerminal] = useState(false);
  const [showFiles, setShowFiles] = useState(false);
  const [terminalTarget, setTerminalTarget] = useState('');
  const [openFile, setOpenFile] = useState<AttachmentRef | null>(null);
  const [openUpload, setOpenUpload] = useState<string | null>(null);
  const [previewPath, setPreviewPath] = useState<string | null>(null);
  const [sideCollapsed, setSideCollapsed] = useState(false);
  const [sideWidth, setSideWidth] = useState(SIDE_DEFAULT);
  const sideWidthRef = useRef(sideWidth);
  sideWidthRef.current = sideWidth;
  const sideCollapsedRef = useRef(sideCollapsed);
  sideCollapsedRef.current = sideCollapsed;
  useEffect(() => {
    let dead = false;
    void loadSidebarPrefs().then((p) => {
      if (dead || !p) return;
      setSideWidth(clampSideWidth(p.width));
      setSideCollapsed(p.collapsed);
    });
    void loadListFilterPrefs().then((p) => {
      if (dead || !p || filterTouchedRef.current) return;
      setFilterKey(p.device);
      setProjectFilter(p.project);
    });
    return () => {
      dead = true;
    };
  }, []);
  // 左栏右边那条细缝：按住左右拖调宽度，松手记住
  const dragStart = useRef(0);
  const resizer = useMemo(
    () =>
      PanResponder.create({
        onStartShouldSetPanResponder: () => true,
        onMoveShouldSetPanResponder: () => true,
        onPanResponderTerminationRequest: () => false,
        onPanResponderGrant: () => {
          dragStart.current = sideWidthRef.current;
        },
        onPanResponderMove: (_ev, g) => {
          const next = clampSideWidth(dragStart.current + g.dx);
          if (next !== sideWidthRef.current) {
            sideWidthRef.current = next;
            setSideWidth(next);
          }
        },
        onPanResponderRelease: () => {
          void saveSidebarPrefs({ width: sideWidthRef.current, collapsed: sideCollapsedRef.current });
        },
        onPanResponderTerminate: () => {
          void saveSidebarPrefs({ width: sideWidthRef.current, collapsed: sideCollapsedRef.current });
        },
      }),
    [],
  );
  const onOpenTerminal = useCallback((name?: string) => {
    setTerminalTarget(name || '');
    setShowTerminal(true);
  }, []);
  const onCloseTerminal = useCallback(() => setShowTerminal(false), []);
  const onOpenFiles = useCallback(() => setShowFiles(true), []);
  const onCloseFiles = useCallback(() => setShowFiles(false), []);
  useEffect(() => {
    setShowTerminal(false);
    setTerminalTarget('');
    setPreviewPath(null);
    setShowFiles(false);
    setProjectDrawerOpen(false);
  }, [m.openId]);

  // 键盘高度在 UI 线程动画：iOS 跟随 keyboardWillShow 同步升降，无延迟跳变，
  // 且弹出/收起键盘不触发整棵 React 树重渲染。
  const kbHeight = useSharedValue(0);
  const insetBottom = useSharedValue(insets.bottom);
  useEffect(() => {
    insetBottom.value = insets.bottom;
  }, [insets.bottom, insetBottom]);

  useEffect(() => {
    const showEvent = Platform.OS === 'ios' ? 'keyboardWillShow' : 'keyboardDidShow';
    const hideEvent = Platform.OS === 'ios' ? 'keyboardWillHide' : 'keyboardDidHide';
    const show = Keyboard.addListener(showEvent, (e) => {
      const duration = Platform.OS === 'ios' ? Math.max(180, e.duration || 250) : 140;
      kbHeight.value = withTiming(e.endCoordinates.height, { duration, easing: KB_EASING });
    });
    const hide = Keyboard.addListener(hideEvent, (e) => {
      const duration = Platform.OS === 'ios' ? Math.max(160, e.duration || 220) : 120;
      kbHeight.value = withTiming(0, { duration, easing: KB_EASING });
    });
    return () => {
      show.remove();
      hide.remove();
    };
  }, [kbHeight]);

  const kbStyle = useAnimatedStyle(() => {
    if (kbHeight.value <= 0) return { paddingBottom: insetBottom.value };
    // Android 15+ edge-to-edge 下 keyboardDidShow 的 height 可能不含手势导航栏高度，
    // 补上底部安全区避免输入框被键盘上沿遮掉半截。
    const pad = Platform.OS === 'android' ? kbHeight.value + insetBottom.value : kbHeight.value;
    return { paddingBottom: Math.max(pad, insetBottom.value) };
  });

  const openIdRef = m.openId;
  const closeChat = m.close;
  const reloadCurrent = m.reloadCurrent;
  const backgroundChat = m.background;

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (openFile) {
        setOpenFile(null);
        return true;
      }
      if (openUpload) {
        setOpenUpload(null);
        return true;
      }
      if (previewPath) {
        setPreviewPath(null);
        return true;
      }
      if (showTerminal) {
        setShowTerminal(false);
        return true;
      }
      if (showFiles) {
        setShowFiles(false);
        return true;
      }
      if (showInfo) {
        setShowInfo(false);
        return true;
      }
      if (addingDevice) {
        setAddingDevice(false);
        return true;
      }
      if (editingProject) {
        setEditingProject(null);
        return true;
      }
      if (newProjectOrigin) {
        setNewProjectOrigin(null);
        return true;
      }
      if (showNew) {
        setNewSessionOverride(null);
        setShowNew(false);
        return true;
      }
      if (showSettings) {
        if (deviceDetail != null) setDeviceDetail(null);
        else setShowSettings(false);
        return true;
      }
      if (projectDrawerOpen) {
        setProjectDrawerOpen(false);
        return true;
      }
      if (openIdRef) {
        if (wide && sideCollapsed) {
          setSideCollapsed(false);
          return true;
        }
        closeChat();
        return true;
      }
      return false;
    });
    return () => sub.remove();
  }, [openFile, openUpload, previewPath, showTerminal, showFiles, showInfo, editingProject, newProjectOrigin, showNew, showSettings, deviceDetail, addingDevice, projectDrawerOpen, openIdRef, closeChat, wide, sideCollapsed]);

  const wasBackgroundRef = useRef(false);
  const backgroundedAtRef = useRef(0);
  useEffect(() => {
    const sub = AppState.addEventListener('change', (state) => {
      if (state === 'background') {
        wasBackgroundRef.current = true;
        backgroundedAtRef.current = Date.now();
        backgroundChat();
      } else if (state === 'active' && wasBackgroundRef.current) {
        // 只有真正进过后台（锁屏/切 App）才走恢复；下拉通知栏/控制中心/面容弹窗只经过 inactive，不打断好好的连接
        const awayMs = backgroundedAtRef.current > 0 ? Date.now() - backgroundedAtRef.current : 0;
        wasBackgroundRef.current = false;
        void reloadCurrent(awayMs);
      }
    });
    return () => sub.remove();
  }, [reloadCurrent, backgroundChat]);

  useEffect(() => {
    if (!m.ready) return;
    let cancelled = false;
    void Linking.getInitialURL().then((url) => {
      if (url && !cancelled) m.handleLink(url);
    });
    const sub = Linking.addEventListener('url', (e) => m.handleLink(e.url));
    return () => {
      cancelled = true;
      sub.remove();
    };
  }, [m.ready, m.handleLink]);

  const loadAwakeFor = useCallback(() => {
    void m.loadAwake(deviceDetail ?? undefined);
  }, [m.loadAwake, deviceDetail]);

  const openSettings = useCallback(() => setShowSettings(true), []);
  const openNew = useCallback(() => {
    setCreatedForNewSession(null);
    setNewSessionOverride(null);
    setShowNew(true);
  }, []);
  const activeDeviceKey = m.devices[m.activeDevice] ? deviceKey(m.devices[m.activeDevice]) : null;
  const openNewFromChat = useCallback(() => {
    const pname = (m.chat.snapshot?.session.projectName ?? '').trim();
    setCreatedForNewSession(null);
    setNewSessionOverride({
      deviceKey: activeDeviceKey,
      project: pname ? { kind: 'project', name: pname } : { kind: 'none' },
    });
    setShowNew(true);
  }, [activeDeviceKey, m.chat.snapshot?.session.projectName]);
  const openNewProjectFromList = useCallback(() => {
    setNewProjectOrigin({ from: 'list', deviceKey: filterKey });
  }, [filterKey]);
  const openEditProjectFromList = useCallback(
    (projectName: string) => {
      void (async () => {
        const target = projectName.trim();
        if (!target) return;
        const deviceIndices = filterKey
          ? m.devices
              .map((d, i) => ({ d, i }))
              .filter(({ d }) => deviceKey(d) === filterKey)
              .map(({ i }) => i)
          : m.devices.map((_, i) => i);

        const matches: { deviceIndex: number; project: ProjectRef }[] = [];
        for (const idx of deviceIndices) {
          const d = m.devices[idx];
          if (!d) continue;
          const key = deviceKey(d);
          let list = m.projectsByKey[key];
          if (!list) {
            list = await m.projectsFor(idx);
          }
          const hit = list.find((p) => p.name.trim() === target);
          if (hit) matches.push({ deviceIndex: idx, project: hit });
        }

        if (matches.length === 0) {
          Alert.alert('找不到项目信息', '对应电脑当前连不上或项目已不存在，请稍后重试。');
          return;
        }
        if (matches.length === 1) {
          setEditingProject(matches[0]);
          return;
        }
        Alert.alert(
          `选择要编辑的「${target}」`,
          '多台电脑上都有同名项目，请选择哪一台：',
          [
            ...matches.map((item) => ({
              text: m.devices[item.deviceIndex]?.label || m.devices[item.deviceIndex]?.baseUrl || '电脑',
              onPress: () => setEditingProject(item),
            })),
            { text: '取消', style: 'cancel' as const },
          ],
        );
      })();
    },
    [filterKey, m.devices, m.projectsByKey, m.projectsFor],
  );
  const openNewProjectFromNewSession = useCallback((devKey: string | null) => {
    setNewProjectOrigin({ from: 'newSession', deviceKey: devKey });
  }, []);
  const toggleSide = useCallback(() => {
    setSideCollapsed((v) => {
      const next = !v;
      sideCollapsedRef.current = next;
      void saveSidebarPrefs({ width: sideWidthRef.current, collapsed: next });
      return next;
    });
  }, []);

  const handleMachineFilter = useCallback((next: string | null) => {
    filterTouchedRef.current = true;
    setFilterKey(next);
    setProjectFilter(null);
    void saveListFilterPrefs({ device: next, project: null });
  }, []);

  const handleProjectFilter = useCallback(
    (next: ProjectFilter) => {
      filterTouchedRef.current = true;
      setProjectFilter(next);
      void saveListFilterPrefs({ device: filterKey, project: next });
    },
    [filterKey],
  );

  // 把当前筛选范围内已知机器的项目一并传入抽屉，让刚建好但还没会话的项目也能立刻看到。
  const drawerProjects = useMemo(() => {
    if (filterKey) return m.projectsByKey[filterKey];
    const all: ProjectRef[] = [];
    for (const d of m.devices) {
      const list = m.projectsByKey[deviceKey(d)];
      if (list) all.push(...list);
    }
    return all.length > 0 ? all : m.projects;
  }, [filterKey, m.devices, m.projectsByKey, m.projects]);
  const newSessionDeviceKey = useMemo(
    () =>
      resolveInitialNewSessionDevice({
        deviceKeys: m.devices.map((d) => deviceKey(d)),
        filterKey,
        projectFilter,
        overview: m.overview,
        activeDeviceKey,
        activeDeviceProjects: drawerProjects,
        projectsByKey: m.projectsByKey,
      }),
    [m.devices, filterKey, projectFilter, m.overview, activeDeviceKey, drawerProjects, m.projectsByKey],
  );

  const list = () => (
    <SessionList
      rows={m.overview}
      devices={m.devices}
      reachable={m.reachable}
      currentId={m.openId}
      conn={m.conn}
      filterKey={filterKey}
      onFilter={handleMachineFilter}
      projects={drawerProjects}
      projectFilter={projectFilter}
      onProjectFilter={handleProjectFilter}
      drawerOpen={projectDrawerOpen}
      onDrawerOpenChange={setProjectDrawerOpen}
      error={m.error}
      onOpen={m.openOn}
      onSettings={openSettings}
      onNew={openNew}
      onNewProject={openNewProjectFromList}
      onEditProject={openEditProjectFromList}
      onRefresh={m.refresh}
      onDelete={m.deleteSessionOn}
      onPin={m.setPinnedOn}
      onRename={m.renameSessionOn}
      reconnecting={m.tailnet.view.phase === 'starting'}
    />
  );

  const chatPaneProps = {
    openId: m.openId,
    chat: m.chat,
    pairing: m.pairing,
    devices: m.devices,
    activeDevice: m.activeDevice,
    sessions: m.sessions,
    overview: m.overview,
    providers: m.providers,
    pending: m.pending,
    olderLoading: m.olderLoading,
    cronVersion: m.cronVersion,
    loadPanels: m.loadPanels,
    loadCommands: m.loadCommands,
    dismissNotice: m.dismissNotice,
    sendTerminalInput: m.sendTerminalInput,
    watchTerminal: m.watchTerminal,
    subscribeTerminalEvents: m.subscribeTerminalEvents,
    cronAction: m.cronAction,
    decide: m.decide,
    answer: m.answer,
    decline: m.decline,
    stop: m.stop,
    loadOlder: m.loadOlder,
    setProvider: m.setProvider,
    setSkipApproval: m.setSkipApproval,
    setNotifyOff: m.setNotifyOff,
    computer: m.computer,
    setComputerMode: m.setComputerMode,
    computerControl: m.computerControl,
    close: m.close,
    open: m.open,
    openOn: m.openOn,
    onNewFromChat: openNewFromChat,
    send: m.send,
    uploadFile: m.uploadFile,
    queueMessage: m.queueMessage,
    dropPending: m.dropPending,
    sendPending: m.sendPending,
    clearPending: m.clearPending,
    sendPendingNow: m.sendPendingNow,
    renameSession: m.renameSession,
    showInfo,
    setShowInfo,
    showTerminal,
    terminalTarget,
    onOpenTerminal,
    onCloseTerminal,
    showFiles,
    onOpenFiles,
    onCloseFiles,
    tailnetReconnecting: m.tailnet.view.phase === 'starting',
    openFile,
    setOpenFile,
    openUpload,
    setOpenUpload,
    previewPath,
    setPreviewPath,
  };

  const create = async (deviceIndex: number, opts: { projectId?: string; workingDir?: string }) => {
    setCreating(true);
    try {
      const s = await m.createSessionOn(deviceIndex, opts);
      if (s) {
        setNewSessionOverride(null);
        setShowNew(false);
      }
    } finally {
      setCreating(false);
    }
  };

  const createProject = async (
    deviceIndex: number,
    opts: { name?: string; primary: string; additional?: string[] },
  ): Promise<{ project?: ProjectRef; error?: string }> => {
    const res = await m.createProjectOn(deviceIndex, opts);
    if (!res.project) return res;
    const dev = m.devices[deviceIndex];
    const devKey = dev ? deviceKey(dev) : '';
    const origin = newProjectOrigin;
    setNewProjectOrigin(null);
    if (origin?.from === 'newSession') {
      createdProjectSeqRef.current += 1;
      setCreatedForNewSession({
        seq: createdProjectSeqRef.current,
        deviceKey: devKey,
        project: res.project,
      });
    } else {
      const nextDevice = filterKey && devKey && filterKey !== devKey ? devKey : filterKey;
      const nextProj: ProjectFilter = { kind: 'project', name: res.project.name };
      filterTouchedRef.current = true;
      if (nextDevice !== filterKey) setFilterKey(nextDevice);
      setProjectFilter(nextProj);
      void saveListFilterPrefs({ device: nextDevice, project: nextProj });
    }
    return res;
  };

  const updateProject = async (
    deviceIndex: number,
    id: string,
    opts: { name: string; primary: string; additional?: string[] },
  ): Promise<{ project?: ProjectRef; error?: string }> => {
    const prevName = editingProject?.project.name ?? '';
    const res = await m.updateProjectOn(deviceIndex, id, opts);
    if (!res.project) return res;
    setEditingProject(null);
    if (
      projectFilter?.kind === 'project' &&
      prevName &&
      projectFilter.name === prevName &&
      res.project.name !== prevName
    ) {
      const nextProj: ProjectFilter = { kind: 'project', name: res.project.name };
      filterTouchedRef.current = true;
      setProjectFilter(nextProj);
      void saveListFilterPrefs({ device: filterKey, project: nextProj });
    }
    return res;
  };

  const deleteProject = async (
    deviceIndex: number,
    id: string,
  ): Promise<{ error?: string }> => {
    const prevName = editingProject?.project.name ?? '';
    const res = await m.deleteProjectOn(deviceIndex, id);
    if (res.error) return res;
    setEditingProject(null);
    if (projectFilter?.kind === 'project' && prevName && projectFilter.name === prevName) {
      filterTouchedRef.current = true;
      setProjectFilter(null);
      void saveListFilterPrefs({ device: filterKey, project: null });
    }
    return res;
  };

  if (!m.ready) return <SafeAreaView style={[styles.root, { backgroundColor: t.bg }]} edges={['top', 'bottom']} />;

  const chromeBg =
    m.pairing && !addingDevice && !showNew && !newProjectOrigin && !editingProject && !showSettings && (wide || !m.openId)
      ? t.sid
      : t.bg;

  return (
    <SafeAreaView style={[styles.root, { backgroundColor: chromeBg }]} edges={['top']}>
      <Animated.View style={[styles.root, kbStyle]}>
        <StatusBar style={isDark ? 'light' : 'dark'} />
        {m.pairing && m.error && !addingDevice && !showNew && !newProjectOrigin && !editingProject ? (
          <NoticeBar text={m.error} onDismiss={m.dismissError} />
        ) : null}

        {!m.pairing || addingDevice ? (
          <Pairing
            onPaired={(p, meta) => {
              setAddingDevice(false);
              void m.pair(p, meta);
            }}
            onClose={m.pairing ? () => setAddingDevice(false) : undefined}
          />
        ) : showNew ? (
          <View style={styles.root}>
            <View style={StyleSheet.absoluteFill} pointerEvents={newProjectOrigin ? 'none' : 'auto'}>
              <NewSession
                devices={m.devices}
                initialDeviceKey={newSessionOverride ? newSessionOverride.deviceKey : newSessionDeviceKey}
                initialProject={newSessionOverride ? newSessionOverride.project : projectFilter}
                projectsByKey={m.projectsByKey}
                createdProject={createdForNewSession}
                reachable={m.reachable}
                loadProjects={m.projectsFor}
                browseDirs={m.browseDirsFor}
                busy={creating}
                onClose={() => {
                  setNewSessionOverride(null);
                  setShowNew(false);
                }}
                onNewProject={openNewProjectFromNewSession}
                onCreate={(i, opts) => void create(i, opts)}
              />
            </View>
            {newProjectOrigin ? (
              <View style={StyleSheet.absoluteFill}>
                <NewProject
                  devices={m.devices}
                  initialDeviceKey={newProjectOrigin.deviceKey}
                  reachable={m.reachable}
                  browseDirs={m.browseDirsFor}
                  onClose={() => setNewProjectOrigin(null)}
                  onCreate={createProject}
                />
              </View>
            ) : null}
          </View>
        ) : editingProject ? (
          <NewProject
            devices={m.devices}
            editing={editingProject}
            reachable={m.reachable}
            browseDirs={m.browseDirsFor}
            onClose={() => setEditingProject(null)}
            onUpdate={updateProject}
            onDelete={deleteProject}
          />
        ) : newProjectOrigin ? (
          <NewProject
            devices={m.devices}
            initialDeviceKey={newProjectOrigin.deviceKey}
            reachable={m.reachable}
            browseDirs={m.browseDirsFor}
            onClose={() => setNewProjectOrigin(null)}
            onCreate={createProject}
          />
        ) : showSettings ? (
          deviceDetail != null && m.devices[deviceDetail] ? (
            <DeviceDetail
              device={m.devices[deviceDetail]}
              online={m.reachable[deviceKey(m.devices[deviceDetail])] !== false}
              conn={deviceDetail === m.activeDevice ? m.conn : 'idle'}
              syncedAt={m.syncedAt(deviceKey(m.devices[deviceDetail]))}
              onBack={() => setDeviceDetail(null)}
              onRemove={() => {
                const at = deviceDetail;
                setDeviceDetail(null);
                void m.removeDevice(at);
              }}
              onRename={(label) => void m.renameDevice(deviceDetail, label)}
              onSelectAddress={(url) => void m.selectAddress(deviceDetail, url)}
              onEditAddress={(old, next) => m.editDeviceAddress(deviceDetail, old, next)}
              onAddAddress={(url) => m.addDeviceAddress(deviceDetail, url)}
              onRemoveAddress={(url) => m.removeDeviceAddress(deviceDetail, url)}
              awake={m.awakeOf(deviceKey(m.devices[deviceDetail]))}
              onLoadAwake={loadAwakeFor}
              onSetAwake={(on, min) => m.setAwake(deviceDetail, on, min)}
            />
          ) : (
            <Devices
              devices={m.devices}
              reachable={m.reachable}
              syncedAt={m.syncedAt}
              onAddDevice={() => setAddingDevice(true)}
              onOpen={(i) => setDeviceDetail(i)}
              onBack={() => setShowSettings(false)}
              tailnet={m.tailnet}
            />
          )
        ) : wide ? (
          <View style={[styles.wide, { backgroundColor: t.sid }]}>
            {sideCollapsed ? null : (
              <>
                <View style={[styles.wideSide, { width: sideWidth }]}>{list()}</View>
                <View style={styles.sideResizer} {...resizer.panHandlers}>
                  <View style={[styles.sideResizerLine, { backgroundColor: t.borderStrong }]} />
                </View>
              </>
            )}
            <View
              style={[
                styles.wideMain,
                sideCollapsed && styles.wideMainFolded,
                { backgroundColor: t.bg, borderColor: t.border, shadowColor: t.shadow },
              ]}
            >
              <ChatPane {...chatPaneProps} onToggleList={toggleSide} />
            </View>
          </View>
        ) : (
          <View style={styles.phoneStack}>
            <View style={StyleSheet.absoluteFill} pointerEvents={m.openId ? 'none' : 'auto'}>
              {list()}
            </View>
            {m.openId ? (
              <View style={StyleSheet.absoluteFill}>
                <ChatPane {...chatPaneProps} />
              </View>
            ) : null}
          </View>
        )}
      </Animated.View>
    </SafeAreaView>
  );
}

export default function App() {
  return (
    <GestureHandlerRootView style={{ flex: 1 }}>
      <SafeAreaProvider>
        <ThemeProvider>
          <Shell />
        </ThemeProvider>
      </SafeAreaProvider>
    </GestureHandlerRootView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  phoneStack: { flex: 1, overflow: 'hidden' },
  wide: { flex: 1, flexDirection: 'row' },
  wideSide: {},
  sideResizer: { width: 9, alignItems: 'center', justifyContent: 'center' },
  sideResizerLine: { width: 2, height: 44, borderRadius: 1, opacity: 0.5 },
  wideMain: {
    flex: 1,
    marginTop: 6,
    marginRight: 6,
    marginBottom: 6,
    borderRadius: 11,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
    shadowOpacity: 0.07,
    shadowRadius: 8,
    shadowOffset: { width: 0, height: 2 },
    elevation: 2,
  },
  wideMainFolded: { marginLeft: 6 },
  emptyPane: { flex: 1, alignItems: 'center', justifyContent: 'center' },
  notice: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingVertical: 8,
    paddingHorizontal: 16,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  noticeDot: { width: 7, height: 7, borderRadius: 3.5 },
});
