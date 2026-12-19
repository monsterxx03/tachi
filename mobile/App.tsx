import { Feather } from '@expo/vector-icons';
import { StatusBar } from 'expo-status-bar';
import { memo, useCallback, useEffect, useRef, useState } from 'react';
import {
  AppState,
  BackHandler,
  Keyboard,
  Linking,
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
import type { AttachmentRef, PendingMessage, SessionSummary } from './src/api/types';
import { api, type Pairing as PairingInfo } from './src/api/client';
import { deviceKey, type Device } from './src/api/storage';
import type { ChatState, MobileApi } from './src/state/mobile';
import { useMobile } from './src/state/mobile';
import type { OverviewRow } from './src/state/overview';
import { ThemeProvider, useTheme } from './src/theme/ThemeContext';
import { Chat } from './src/ui/Chat';
import { FileViewer } from './src/ui/FileViewer';
import { Pairing } from './src/ui/Pairing';
import { SessionInfo } from './src/ui/SessionInfo';
import { SessionList } from './src/ui/SessionList';
import { NewSession } from './src/ui/NewSession';
import { Devices } from './src/ui/Devices';
import { machineColor } from './src/ui/machineColor';
import { DeviceDetail } from './src/ui/DeviceDetail';
import { Opening } from './src/ui/Opening';

const NOTICE_MS = 8000;
const KB_EASING = Easing.bezier(0.38, 0.7, 0.125, 1);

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
  cronAction: MobileApi['cronAction'];
  decide: MobileApi['decide'];
  answer: MobileApi['answer'];
  decline: MobileApi['decline'];
  stop: MobileApi['stop'];
  loadOlder: MobileApi['loadOlder'];
  setProvider: MobileApi['setProvider'];
  setSkipApproval: MobileApi['setSkipApproval'];
  setNotifyOff: MobileApi['setNotifyOff'];
  close: MobileApi['close'];
  open: MobileApi['open'];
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
  openFile: AttachmentRef | null;
  setOpenFile: (f: AttachmentRef | null) => void;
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
  cronAction,
  decide,
  answer,
  decline,
  stop,
  loadOlder,
  setProvider,
  setSkipApproval,
  setNotifyOff,
  close,
  open,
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
  openFile,
  setOpenFile,
  onToggleList,
}: ChatPaneProps) {
  const { tokens: t, isDark } = useTheme();
  const inChat = Boolean(openId && chat.snapshot);
  const attachmentsRef = useRef(chat.snapshot?.attachments);
  attachmentsRef.current = chat.snapshot?.attachments;

  const loadAgents = useCallback(async () => {
    const { panels } = await loadPanels();
    return panels?.agents.peers ?? [];
  }, [loadPanels]);
  const fileSource = useCallback(
    (a: AttachmentRef) => (pairing && openId ? api.file(pairing, openId, a) : null),
    [pairing, openId],
  );
  const onDecide = useCallback(
    (toolId: string, allow: boolean) => void decide(toolId, allow ? 'allow_once' : 'deny'),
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
  const onCloseInfo = useCallback(() => setShowInfo(false), [setShowInfo]);
  const onPickModel = useCallback((name: string) => void setProvider(name), [setProvider]);
  const onToggleSkip = useCallback((skip: boolean) => void setSkipApproval(skip), [setSkipApproval]);
  const onToggleNotify = useCallback((off: boolean) => void setNotifyOff(off), [setNotifyOff]);
  const onRetryOpen = useCallback(() => {
    if (openId) void open(openId);
  }, [open, openId]);

  if (openFile && pairing && openId)
    return <FileViewer pairing={pairing} sessionId={openId} file={openFile} onClose={onCloseFile} />;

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
      <Chat
        sessions={sessions}
        machine={devices[activeDevice]?.label}
        machineColor={
          devices[activeDevice]
            ? machineColor(deviceKey(devices[activeDevice]), isDark)
            : undefined
        }
        loadAgents={loadAgents}
        loadCommands={loadCommands}
        providers={providers}
        onPickModel={onPickModel}
        snapshot={chat.snapshot}
        live={chat.live}
        btw={chat.btw}
        notices={chat.notices}
        onDismissNotice={dismissNotice}
        fileSource={fileSource}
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
  const { width } = useWindowDimensions();
  const insets = useSafeAreaInsets();
  const wide = width >= 768; // 平板：列表和对话并排
  const [showSettings, setShowSettings] = useState(false);
  const [deviceDetail, setDeviceDetail] = useState<number | null>(null);
  const [filterKey, setFilterKey] = useState<string | null>(null);
  const [showNew, setShowNew] = useState(false);
  const [addingDevice, setAddingDevice] = useState(false);
  const [creating, setCreating] = useState(false);
  const [showInfo, setShowInfo] = useState(false);
  const [openFile, setOpenFile] = useState<AttachmentRef | null>(null);
  const [sideCollapsed, setSideCollapsed] = useState(false);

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

  const kbStyle = useAnimatedStyle(() => ({
    paddingBottom: kbHeight.value > insetBottom.value ? kbHeight.value : insetBottom.value,
  }));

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
      if (showInfo) {
        setShowInfo(false);
        return true;
      }
      if (addingDevice) {
        setAddingDevice(false);
        return true;
      }
      if (showNew) {
        setShowNew(false);
        return true;
      }
      if (showSettings) {
        if (deviceDetail != null) setDeviceDetail(null);
        else setShowSettings(false);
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
  }, [openFile, showInfo, showNew, showSettings, deviceDetail, addingDevice, openIdRef, closeChat, wide, sideCollapsed]);

  useEffect(() => {
    const sub = AppState.addEventListener('change', (state) => {
      if (state === 'active') void reloadCurrent();
      else if (state === 'background') backgroundChat();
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
  const openNew = useCallback(() => setShowNew(true), []);
  const toggleSide = useCallback(() => setSideCollapsed((v) => !v), []);

  const list = (onForward?: () => void) => (
    <SessionList
      rows={m.overview}
      devices={m.devices}
      reachable={m.reachable}
      currentId={m.openId}
      conn={m.conn}
      filterKey={filterKey}
      onFilter={setFilterKey}
      error={m.error}
      onOpen={m.openOn}
      onSettings={openSettings}
      onNew={openNew}
      onRefresh={m.refresh}
      onDelete={m.deleteSessionOn}
      onPin={m.setPinnedOn}
      onRename={m.renameSessionOn}
      onForward={onForward}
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
    cronAction: m.cronAction,
    decide: m.decide,
    answer: m.answer,
    decline: m.decline,
    stop: m.stop,
    loadOlder: m.loadOlder,
    setProvider: m.setProvider,
    setSkipApproval: m.setSkipApproval,
    setNotifyOff: m.setNotifyOff,
    close: m.close,
    open: m.open,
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
    openFile,
    setOpenFile,
  };

  const create = async (deviceIndex: number, opts: { projectId?: string; workingDir?: string }) => {
    setCreating(true);
    try {
      const s = await m.createSessionOn(deviceIndex, opts);
      if (s) setShowNew(false);
    } finally {
      setCreating(false);
    }
  };

  if (!m.ready) return <SafeAreaView style={[styles.root, { backgroundColor: t.bg }]} edges={['top', 'bottom']} />;

  const chromeBg = m.pairing && !addingDevice && !showNew && !showSettings && (wide || !m.openId) ? t.sid : t.bg;

  return (
    <SafeAreaView style={[styles.root, { backgroundColor: chromeBg }]} edges={['top']}>
      <Animated.View style={[styles.root, kbStyle]}>
        <StatusBar style={isDark ? 'light' : 'dark'} />
        {m.pairing && m.error && !addingDevice && !showNew ? (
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
          <NewSession
            devices={m.devices}
            reachable={m.reachable}
            loadProjects={m.projectsFor}
            busy={creating}
            onClose={() => setShowNew(false)}
            onCreate={(i, opts) => void create(i, opts)}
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
            />
          )
        ) : wide ? (
          <View style={[styles.wide, { backgroundColor: t.sid }]}>
            {sideCollapsed ? null : <View style={styles.wideSide}>{list()}</View>}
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
        ) : m.openId ? (
          <ChatPane {...chatPaneProps} />
        ) : (
          list(openSettings)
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
  wide: { flex: 1, flexDirection: 'row' },
  wideSide: { width: 320 },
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
