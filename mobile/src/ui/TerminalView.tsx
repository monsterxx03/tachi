import { Feather } from '@expo/vector-icons';
import * as Clipboard from 'expo-clipboard';
import { memo, useCallback, useEffect, useRef, useState, type ComponentProps, type ComponentRef, type ComponentType, type Ref } from 'react';
import {
  ActivityIndicator,
  Keyboard,
  Modal,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import Animated from 'react-native-reanimated';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { WebView, type WebViewProps } from 'react-native-webview';
import { api, type Pairing } from '../api/client';
import { loadTerminalFontSize, saveTerminalFontSize } from '../api/storage';
import type { TerminalEntry, TerminalFrame } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import type { ThemeTokens } from '../theme/tokens';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { hapticLight, hapticMedium, hapticSelect } from './haptics';
import {
  DEFAULT_TERM_FONT_SIZE,
  INPUT_SENTINEL,
  MAX_TERM_FONT_SIZE,
  MIN_TERM_FONT_SIZE,
  QUICK_KEYS,
  clampTerminalFontSize,
  diffTerminalInput,
  terminalTabLabel,
  trimTerminalQuote,
} from './terminal';
import { TERMINAL_WEB_SOURCE } from './terminalHtml';

type WebViewHandle = { injectJavaScript: (script: string) => void };
const WebViewWithRef = WebView as unknown as ComponentType<WebViewProps & { ref?: Ref<WebViewHandle> }>;

function dotColorFor(entry: TerminalEntry, t: ThemeTokens): string {
  if (entry.running && entry.waitingInput) return t.amber;
  if (entry.running) return t.green;
  return entry.exitCode === 0 ? t.faint : t.red;
}

function allowLocalShellRequest(url: string): boolean {
  return !url || url === 'about:blank' || url.startsWith('data:');
}

function TermMenuRow({
  icon,
  label,
  color,
  onPress,
}: {
  icon: ComponentProps<typeof Feather>['name'];
  label: string;
  color: string;
  onPress: () => void;
}) {
  return (
    <Pressable onPress={onPress} style={({ pressed }) => [styles.menuRow, pressed && styles.menuRowPressed]}>
      <Feather name={icon} size={17} color={color} />
      <Text style={[styles.menuRowText, { color }]}>{label}</Text>
    </Pressable>
  );
}

export const TerminalView = memo(function TerminalView({
  pairing,
  sessionId,
  entries,
  loaded,
  initialName,
  onRefreshList,
  onSendInput,
  onWatchTerminal,
  onSubscribeTerminalEvents,
  onQuoteToChat,
  onClose,
}: {
  pairing: Pairing;
  sessionId: string;
  entries: TerminalEntry[];
  loaded: boolean;
  initialName?: string;
  onRefreshList: () => Promise<TerminalEntry[]>;
  onSendInput: (name: string, data: string) => Promise<boolean>;
  onWatchTerminal: (name: string | null) => boolean;
  onSubscribeTerminalEvents: (handlers: {
    onFrame: (frame: TerminalFrame) => void;
    onClosed: (sessionId: string, name: string) => void;
  }) => () => void;
  onQuoteToChat: (text: string) => void;
  onClose: () => void;
}) {
  const { tokens: t } = useTheme();
  const insets = useSafeAreaInsets();
  const [menuOpen, setMenuOpen] = useState(false);
  const handleClose = useCallback(() => {
    Keyboard.dismiss();
    onClose();
  }, [onClose]);
  const back = useEdgeBack(handleClose, { unmounts: true });

  const [selected, setSelected] = useState(initialName || '');
  const [snapshot, setSnapshot] = useState<TerminalFrame | null>(null);
  const [termFocused, setTermFocused] = useState(false);
  const [ctrlArmed, setCtrlArmed] = useState(false);
  const [fontSize, setFontSize] = useState(DEFAULT_TERM_FONT_SIZE);
  const [scrolledUp, setScrolledUp] = useState(false);
  const [startingShell, setStartingShell] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [copied, setCopied] = useState(false);
  const [errMsg, setErrMsg] = useState('');
  const [webLoaded, setWebLoaded] = useState(false);

  const selectedRef = useRef(selected);
  selectedRef.current = selected;
  const entriesRef = useRef(entries);
  const prevEntriesRef = useRef<TerminalEntry[]>(entries);
  entriesRef.current = entries;
  const ctrlArmedRef = useRef(ctrlArmed);
  ctrlArmedRef.current = ctrlArmed;
  const fontSizeRef = useRef(fontSize);
  fontSizeRef.current = fontSize;
  const termFocusedRef = useRef(termFocused);
  termFocusedRef.current = termFocused;

  const inputRef = useRef<ComponentRef<typeof TextInput>>(null);
  const prevCaptureRef = useRef(INPUT_SENTINEL);
  const ignoreEmptyUntilRef = useRef(0);
  const lastFocusedNameRef = useRef('');
  const webRef = useRef<WebViewHandle>(null);
  const webLoadedRef = useRef(false);
  webLoadedRef.current = webLoaded;
  const lastRenderedNameRef = useRef('');
  const frameVerRef = useRef(0);
  const rowsRef = useRef<string[]>([]);
  const styleRef = useRef('');
  const lastFrameRef = useRef<TerminalFrame | null>(null);
  const pendingInputRef = useRef<{ name: string; buf: string }>({ name: '', buf: '' });
  const inputInFlightRef = useRef(false);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const tabScrollRef = useRef<ComponentRef<typeof ScrollView>>(null);
  const tabLayoutsRef = useRef<Record<string, { x: number; width: number }>>({});

  // 读取上次保存的字号偏好
  useEffect(() => {
    let cancelled = false;
    void loadTerminalFontSize().then((saved) => {
      if (!cancelled && saved != null) setFontSize(saved);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  // 卸载时清理复制反馈定时器
  useEffect(() => {
    return () => {
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    };
  }, []);

  const focusTerminal = useCallback(() => {
    inputRef.current?.focus();
  }, []);

  const setCtrl = useCallback((next: boolean) => {
    ctrlArmedRef.current = next;
    setCtrlArmed(next);
  }, []);

  const adjustFontSize = useCallback((delta: number) => {
    hapticSelect();
    setFontSize((prev) => {
      const next = clampTerminalFontSize(prev + delta);
      if (next !== prev) void saveTerminalFontSize(next);
      return next;
    });
  }, []);

  // 列表更新时保证 selected 始终指向存在的标签；若当前标签关闭则切到等待中或邻近标签。
  useEffect(() => {
    const prevList = prevEntriesRef.current;
    prevEntriesRef.current = entries;
    const cur = selectedRef.current;
    if (entries.length === 0) {
      if (cur) setSelected('');
      setSnapshot(null);
      return;
    }
    if (!cur || !entries.some((e) => e.name === cur)) {
      const oldIdx = cur ? prevList.findIndex((e) => e.name === cur) : -1;
      const waiting = entries.find((e) => e.running && e.waitingInput);
      const pick = waiting ? waiting.name : entries[oldIdx >= 0 ? Math.min(oldIdx, entries.length - 1) : 0].name;
      setSelected(pick);
    }
  }, [entries]);

  // 选中标签变化时自动把该标签滚动到可见范围。
  useEffect(() => {
    if (!selected) return;
    const layout = tabLayoutsRef.current[selected];
    if (layout && tabScrollRef.current) {
      tabScrollRef.current.scrollTo({ x: Math.max(0, layout.x - 24), animated: true });
    }
  }, [selected, entries.length]);

  const injectFrameToWeb = useCallback((frame: TerminalFrame, forceFull: boolean) => {
    if (!webRef.current) return;
    const snapBottom = lastRenderedNameRef.current !== frame.name;
    lastRenderedNameRef.current = frame.name;
    const payload = forceFull
      ? {
          full: true,
          style: styleRef.current,
          totalRows: rowsRef.current.length,
          rowHtml: rowsRef.current,
          showCursor: Boolean(frame.running && frame.interactive && frame.cursorVisible),
          cursorX: Math.max(0, frame.cursorX || 0),
          cursorY: Math.max(0, (frame.scrollbackRows || 0) + (frame.cursorY || 0)),
          focused: termFocusedRef.current,
          fontSize: fontSizeRef.current,
          snapBottom,
        }
      : {
          full: Boolean(frame.full),
          style: frame.style,
          dropTop: frame.dropTop || 0,
          totalRows: frame.totalRows || 0,
          rowHtml: frame.full ? frame.rowHtml || [] : undefined,
          patches: frame.full ? undefined : frame.patches || undefined,
          showCursor: Boolean(frame.running && frame.interactive && frame.cursorVisible),
          cursorX: Math.max(0, frame.cursorX || 0),
          cursorY: Math.max(0, (frame.scrollbackRows || 0) + (frame.cursorY || 0)),
          focused: termFocusedRef.current,
          fontSize: fontSizeRef.current,
          snapBottom,
        };
    webRef.current.injectJavaScript(`window.__tachiRender && window.__tachiRender(${JSON.stringify(payload)});true;`);
  }, []);

  // 订阅当前选中标签的实时画面帧推送；切换或离开页面自动退订。
  useEffect(() => {
    frameVerRef.current = 0;
    rowsRef.current = [];
    styleRef.current = '';
    lastFrameRef.current = null;
    pendingInputRef.current = { name: '', buf: '' };
    if (!selected) {
      onWatchTerminal(null);
      setSnapshot(null);
      return;
    }
    onWatchTerminal(selected);
    return () => {
      onWatchTerminal(null);
    };
  }, [selected, onWatchTerminal]);

  // 接收服务端主动推来的全量 / 行级增量画面帧，直接喂给 WebView 局部更新。
  useEffect(() => {
    return onSubscribeTerminalEvents({
      onFrame: (frame) => {
        const curName = selectedRef.current;
        if (!curName || frame.name !== curName) return;
        if (frame.sessionId && frame.sessionId !== sessionId) return;

        if (!frame.full) {
          if (frameVerRef.current === 0 || frame.baseVersion !== frameVerRef.current) {
            onWatchTerminal(curName);
            return;
          }
        }
        frameVerRef.current = frame.version;

        if (frame.style !== undefined && frame.style !== null) {
          styleRef.current = frame.style;
        }
        if (frame.full) {
          rowsRef.current = frame.rowHtml ? frame.rowHtml.slice() : [];
        } else {
          const dropTop = frame.dropTop || 0;
          const totalRows = frame.totalRows || 0;
          const curRows = rowsRef.current;
          if (dropTop > 0) curRows.splice(0, dropTop);
          if (curRows.length > totalRows) curRows.length = totalRows;
          while (curRows.length < totalRows) curRows.push('');
          if (frame.patches) {
            for (const p of frame.patches) {
              if (p.i >= 0 && p.i < curRows.length) curRows[p.i] = p.h;
            }
          }
        }
        lastFrameRef.current = frame;
        setSnapshot(frame);
        if (webLoadedRef.current) {
          injectFrameToWeb(frame, false);
        }
      },
      onClosed: (sid, name) => {
        if (sid && sid !== sessionId) return;
        if (name && name === selectedRef.current) {
          frameVerRef.current = 0;
          rowsRef.current = [];
          lastFrameRef.current = null;
          setSnapshot(null);
        }
        void onRefreshList();
      },
    });
  }, [sessionId, onSubscribeTerminalEvents, onWatchTerminal, onRefreshList, injectFrameToWeb]);

  // WebView 初次加载完成时，把已经缓存好的完整画面一次性灌进去。
  useEffect(() => {
    if (!webLoaded || !lastFrameRef.current) return;
    injectFrameToWeb(lastFrameRef.current, true);
  }, [webLoaded, injectFrameToWeb]);

  useEffect(() => {
    if (!webLoaded || !webRef.current) return;
    webRef.current.injectJavaScript(`window.__tachiFont && window.__tachiFont(${fontSize});true;`);
  }, [webLoaded, fontSize]);

  useEffect(() => {
    if (!webLoaded || !webRef.current) return;
    webRef.current.injectJavaScript(`window.__tachiFocus && window.__tachiFocus(${termFocused ? 'true' : 'false'});true;`);
  }, [webLoaded, termFocused]);

  // 键盘弹起后终端可视区变矮：等布局落定再把画面推回最下面，提示符不被键盘挡住。
  // 用 keyboardDidShow 而不是 willShow：iOS 的 willShow 在动画开始前就触发，那时 WebView 还没
  // 变矮，滚过去的「底」是旧高度算出来的；动画结束后再补一次才能落在真正的最后一行。
  useEffect(() => {
    const sub = Keyboard.addListener('keyboardDidShow', () => {
      setTimeout(() => {
        webRef.current?.injectJavaScript('window.__tachiScrollBottom && window.__tachiScrollBottom();true;');
      }, 60);
    });
    return () => sub.remove();
  }, []);

  const hasSnapshot = Boolean(snapshot);
  useEffect(() => {
    if (!hasSnapshot) {
      setWebLoaded(false);
      setScrolledUp(false);
      lastRenderedNameRef.current = '';
    }
  }, [hasSnapshot]);

  // 只有当前快照与选中标签一致且可交互运行中时才允许发送，避免切标签瞬间误打到旧终端。
  const isSnapshotCurrent = Boolean(snapshot && snapshot.name === selected);
  const canType = Boolean(isSnapshotCurrent && snapshot?.interactive && snapshot?.running);
  const canTypeRef = useRef(canType);
  canTypeRef.current = canType;
  const activeTermName = canType && snapshot ? snapshot.name : '';
  const activeTermNameRef = useRef(activeTermName);
  activeTermNameRef.current = activeTermName;

  const drainInput = useCallback(async () => {
    if (inputInFlightRef.current) return;
    inputInFlightRef.current = true;
    try {
      while (pendingInputRef.current.buf) {
        const { name: termName, buf } = pendingInputRef.current;
        pendingInputRef.current.buf = '';
        try {
          const usedWs = await onSendInput(termName, buf);
          if (!usedWs) {
            onWatchTerminal(termName);
            void onRefreshList();
          }
        } catch {
          setErrMsg('发送失败，检查网络后再试');
          pendingInputRef.current.buf = '';
          break;
        }
      }
    } finally {
      inputInFlightRef.current = false;
    }
  }, [onSendInput, onWatchTerminal, onRefreshList]);

  const sendRaw = useCallback(
    (data: string) => {
      const termName = activeTermNameRef.current;
      if (!termName || !data) return;
      setErrMsg('');
      const cur = pendingInputRef.current;
      if (cur.name === termName) {
        cur.buf += data;
      } else {
        pendingInputRef.current = { name: termName, buf: data };
      }
      void drainInput();
    },
    [drainInput],
  );

  const clearCapture = useCallback(() => {
    ignoreEmptyUntilRef.current = Date.now() + 80;
    prevCaptureRef.current = '';
    inputRef.current?.clear();
  }, []);

  const restoreSentinel = useCallback(() => {
    prevCaptureRef.current = INPUT_SENTINEL;
    inputRef.current?.setNativeProps({
      text: INPUT_SENTINEL,
      selection: { start: INPUT_SENTINEL.length, end: INPUT_SENTINEL.length },
    });
  }, []);

  // 直接打字：用非受控 TextInput + 前后差值实时送进终端，避免快打时异步重置导致重复字符，
  // 且普通回车不清空输入框缓冲，避免 RN Fabric 下清空失败造成上一条命令拼到下一条前面。
  const handleDirectChange = useCallback(
    (next: string) => {
      if (next.length === 0 && Date.now() < ignoreEmptyUntilRef.current) {
        ignoreEmptyUntilRef.current = 0;
        prevCaptureRef.current = '';
        return;
      }
      const prev = prevCaptureRef.current;
      const { backspaces, inserted, needsReset } = diffTerminalInput(prev, next);
      if (needsReset) {
        restoreSentinel();
      } else {
        prevCaptureRef.current = next;
      }
      if (!canTypeRef.current) return;
      if (backspaces === 0 && !inserted) return;

      let seq = backspaces > 0 ? '\x7f'.repeat(backspaces) : '';
      if (inserted) {
        if (ctrlArmedRef.current && backspaces === 0 && inserted.length === 1) {
          const ch = inserted.toLowerCase();
          setCtrl(false);
          if (ch >= 'a' && ch <= 'z') {
            hapticSelect();
            sendRaw(String.fromCharCode(ch.charCodeAt(0) - 96));
            return;
          }
        }
        seq += inserted.replace(/\r\n|\n/g, '\r');
      }
      setCtrl(false);
      sendRaw(seq);
    },
    [sendRaw, restoreSentinel, setCtrl],
  );

  const handleDirectSubmit = useCallback(() => {
    if (!canTypeRef.current) return;
    setCtrl(false);
    sendRaw('\r');
    if (snapshot?.echoOff) {
      clearCapture();
    }
  }, [snapshot?.echoOff, sendRaw, clearCapture, setCtrl]);

  const handleQuickKey = useCallback(
    (item: (typeof QUICK_KEYS)[number]) => {
      hapticSelect();
      if (item.ctrlToggle) {
        setCtrl(!ctrlArmedRef.current);
        focusTerminal();
        return;
      }
      setCtrl(false);
      if (item.seq) sendRaw(item.seq);
    },
    [sendRaw, focusTerminal, setCtrl],
  );

  // 每当隐形输入框挂载/重挂或切换交互终端时重置前值，避免切去只读标签再切回时误发退格键。
  useEffect(() => {
    if (!canType || !snapshot?.name) {
      lastFocusedNameRef.current = '';
      prevCaptureRef.current = INPUT_SENTINEL;
      setCtrl(false);
      return;
    }
    if (lastFocusedNameRef.current && lastFocusedNameRef.current !== snapshot.name) {
      clearCapture();
    } else if (!lastFocusedNameRef.current) {
      prevCaptureRef.current = INPUT_SENTINEL;
    }
    lastFocusedNameRef.current = snapshot.name;
    const timer = setTimeout(() => focusTerminal(), 120);
    return () => clearTimeout(timer);
  }, [canType, snapshot?.name, focusTerminal, clearCapture, setCtrl]);

  const handleNewShell = useCallback(async () => {
    if (startingShell) return;
    hapticLight();
    setStartingShell(true);
    setErrMsg('');
    try {
      const { name } = await api.startTerminalShell(pairing, sessionId);
      if (name) {
        setSelected(name);
        await onRefreshList();
      }
    } catch {
      setErrMsg('新建命令行失败');
    } finally {
      setStartingShell(false);
    }
  }, [startingShell, pairing, sessionId, onRefreshList]);

  // 打开终端页时，如果这段会话还没有任何终端，自动新建一个辅助终端。只在第一次拿到列表时试
  // 一次（按会话记）：之后读者自己关掉最后一个标签，不会被立刻又开一个。
  const autoStartedRef = useRef('');
  useEffect(() => {
    if (!loaded || autoStartedRef.current === sessionId) return;
    autoStartedRef.current = sessionId;
    if (entries.length === 0) void handleNewShell();
  }, [loaded, entries.length, sessionId, handleNewShell]);

  const handleStop = useCallback(async () => {
    if (!snapshot?.name || !snapshot.running || stopping) return;
    hapticMedium();
    setStopping(true);
    setErrMsg('');
    try {
      await api.stopTerminal(pairing, sessionId, snapshot.name);
      await onRefreshList();
    } catch {
      setErrMsg('停止失败');
    } finally {
      setStopping(false);
    }
  }, [snapshot, stopping, pairing, sessionId, onRefreshList]);

  const handleDismiss = useCallback(
    async (name: string) => {
      hapticLight();
      setErrMsg('');
      try {
        await api.dismissTerminal(pairing, sessionId, name);
        await onRefreshList();
      } catch {
        setErrMsg('关闭标签失败');
      }
    },
    [pairing, sessionId, onRefreshList],
  );

  const handleTogglePrivacy = useCallback(async () => {
    if (!snapshot?.name || !snapshot.running) return;
    hapticSelect();
    setErrMsg('');
    try {
      await api.setTerminalPrivacy(pairing, sessionId, snapshot.name, !snapshot.privacy);
    } catch {
      setErrMsg('切换隐私保护失败');
    }
  }, [snapshot, pairing, sessionId]);

  const handleCopy = useCallback(async () => {
    if (!snapshot?.name) return;
    hapticLight();
    try {
      const { plain } = await api.terminalPlain(pairing, sessionId, snapshot.name);
      if (!plain) return;
      await Clipboard.setStringAsync(plain);
      setCopied(true);
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
      copyTimerRef.current = setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1400);
    } catch {
      setErrMsg('复制失败，请重试');
    }
  }, [pairing, sessionId, snapshot?.name]);

  const handleQuote = useCallback(async () => {
    if (!snapshot || snapshot.privacy || snapshot.echoOff) return;
    try {
      const { plain } = await api.terminalPlain(pairing, sessionId, snapshot.name);
      const text = trimTerminalQuote(plain || '');
      if (!text) return;
      hapticLight();
      const label = snapshot.kind === 'shell' ? `辅助终端 ${snapshot.name}` : `终端 ${snapshot.name}`;
      onQuoteToChat(`引用自${label}：\n\`\`\`\n${text}\n\`\`\`\n`);
    } catch {
      setErrMsg('读取终端内容失败，请重试');
    }
  }, [pairing, sessionId, snapshot, onQuoteToChat]);

  const handleScrollBottom = useCallback(() => {
    hapticLight();
    webRef.current?.injectJavaScript('window.__tachiScrollBottom && window.__tachiScrollBottom();true;');
  }, []);

  const sendBlockedByPrivacy = Boolean(snapshot?.privacy || snapshot?.echoOff);
  const canQuote = Boolean(snapshot?.hasOutput && !sendBlockedByPrivacy);

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable
          onPress={handleClose}
          accessibilityRole="button"
          accessibilityLabel="返回对话"
          style={({ pressed }) => [styles.iconBtn, pressed && { backgroundColor: t.wash }]}
        >
          <Feather name="chevron-left" size={24} color={t.dim} />
        </Pressable>
        {entries.length > 0 ? (
          <ScrollView
            ref={tabScrollRef}
            style={styles.headTabs}
            horizontal
            showsHorizontalScrollIndicator={false}
            contentContainerStyle={styles.tabContent}
            keyboardShouldPersistTaps="handled"
          >
          {entries.map((e) => {
            const active = e.name === selected;
            const closable = !e.running || e.kind === 'shell';
            return (
              <View
                key={e.name}
                onLayout={(ev) => {
                  tabLayoutsRef.current[e.name] = {
                    x: ev.nativeEvent.layout.x,
                    width: ev.nativeEvent.layout.width,
                  };
                  if (e.name === selected && tabScrollRef.current) {
                    tabScrollRef.current.scrollTo({
                      x: Math.max(0, ev.nativeEvent.layout.x - 24),
                      animated: false,
                    });
                  }
                }}
                style={[
                  styles.tabWrap,
                  {
                    borderColor: active ? t.borderStrong : 'transparent',
                    backgroundColor: active ? t.activeRow : 'transparent',
                  },
                ]}
              >
                <Pressable
                  onPress={() => {
                    hapticSelect();
                    setSelected(e.name);
                    setErrMsg('');
                  }}
                  style={styles.tab}
                >
                  <View style={[styles.dot, { backgroundColor: dotColorFor(e, t) }]} />
                  <Text
                    style={[
                      styles.tabText,
                      { color: active ? t.text : t.dim, fontWeight: active ? '600' : '400' },
                    ]}
                    numberOfLines={1}
                  >
                    {terminalTabLabel(e)}
                  </Text>
                </Pressable>
                {closable ? (
                  <Pressable
                    onPress={() => void handleDismiss(e.name)}
                    hitSlop={6}
                    accessibilityLabel={`关闭 ${e.name}`}
                    style={styles.tabClose}
                  >
                    <Feather name="x" size={12} color={t.faint} />
                  </Pressable>
                ) : null}
              </View>
            );
          })}
        </ScrollView>
        ) : (
          <Text style={[styles.title, { color: t.title }]} numberOfLines={1}>
            终端
          </Text>
        )}
        <View style={styles.headerActions}>
          {snapshot?.running && snapshot.kind !== 'shell' ? (
            <Pressable
              onPress={() => void handleStop()}
              disabled={stopping}
              accessibilityLabel={`停止 ${snapshot.name}`}
              style={({ pressed }) => [styles.iconBtn, pressed && { backgroundColor: t.redWash }]}
            >
              <Feather name="square" size={18} color={t.red} />
            </Pressable>
          ) : null}
          <Pressable
            onPress={() => void handleNewShell()}
            disabled={startingShell}
            accessibilityLabel="新建命令行"
            style={({ pressed }) => [styles.iconBtn, pressed && { backgroundColor: t.wash }]}
          >
            {startingShell ? (
              <ActivityIndicator size="small" color={t.dim} />
            ) : (
              <Feather name="plus" size={22} color={t.dim} />
            )}
          </Pressable>
          <Pressable
            onPress={() => {
              hapticSelect();
              setMenuOpen(true);
            }}
            accessibilityLabel="更多终端操作"
            style={({ pressed }) => [styles.iconBtn, pressed && { backgroundColor: t.wash }]}
          >
            <Feather name="more-horizontal" size={22} color={t.dim} />
          </Pressable>
        </View>
      </View>

      <Modal visible={menuOpen} transparent animationType="fade" onRequestClose={() => setMenuOpen(false)}>
        <Pressable
          style={[styles.menuBackdrop, { backgroundColor: t.scrim, paddingBottom: Math.max(20, insets.bottom + 14) }]}
          onPress={() => setMenuOpen(false)}
        >
          <View
            style={[styles.menuSheet, { backgroundColor: t.panel, borderColor: t.border, shadowColor: t.shadow }]}
          >
            {snapshot && snapshot.hasOutput ? (
              <TermMenuRow
                icon={copied ? 'check' : 'copy'}
                label={copied ? '已复制' : '复制终端内容'}
                color={copied ? t.green : t.dim}
                onPress={() => {
                  void handleCopy();
                  setMenuOpen(false);
                }}
              />
            ) : null}
            {canQuote ? (
              <TermMenuRow
                icon="message-square"
                label="发给 AI"
                color={t.accent2}
                onPress={() => {
                  void handleQuote();
                  setMenuOpen(false);
                }}
              />
            ) : null}
            {snapshot?.running && snapshot.interactive ? (
              <TermMenuRow
                icon="shield"
                label={snapshot.privacy ? '关闭隐私保护（AI 可以看）' : '开启隐私保护（AI 暂时看不到）'}
                color={snapshot.privacy ? t.amber : t.dim}
                onPress={() => {
                  void handleTogglePrivacy();
                  setMenuOpen(false);
                }}
              />
            ) : null}
            <View style={[styles.menuFontRow, { borderTopColor: t.border }]}>
              <Text style={[styles.menuFontLabel, { color: t.dim }]}>字号</Text>
              <View style={styles.menuFontBtns}>
                <Pressable
                  onPress={() => adjustFontSize(-1)}
                  disabled={fontSize <= MIN_TERM_FONT_SIZE}
                  hitSlop={6}
                  style={[styles.menuFontBtn, { borderColor: t.borderStrong }]}
                  accessibilityLabel="缩小字号"
                >
                  <Text
                    style={[
                      styles.menuFontBtnText,
                      { color: t.text, opacity: fontSize <= MIN_TERM_FONT_SIZE ? 0.4 : 1 },
                    ]}
                  >
                    A-
                  </Text>
                </Pressable>
                <Text style={[styles.menuFontSize, { color: t.faint }]}>{fontSize}</Text>
                <Pressable
                  onPress={() => adjustFontSize(1)}
                  disabled={fontSize >= MAX_TERM_FONT_SIZE}
                  hitSlop={6}
                  style={[styles.menuFontBtn, { borderColor: t.borderStrong }]}
                  accessibilityLabel="放大字号"
                >
                  <Text
                    style={[
                      styles.menuFontBtnText,
                      { color: t.text, opacity: fontSize >= MAX_TERM_FONT_SIZE ? 0.4 : 1 },
                    ]}
                  >
                    A+
                  </Text>
                </Pressable>
              </View>
            </View>
          </View>
        </Pressable>
      </Modal>

      {snapshot?.running && (snapshot.echoOff || snapshot.privacy) ? (
        <View style={[styles.banner, { backgroundColor: t.amberWash, borderBottomColor: t.amberLine }]}>
          <Feather name="lock" size={13} color={t.amber} />
          <Text style={[styles.bannerText, { color: t.amber }]}>
            {snapshot.echoOff
              ? '检测到密码输入：输入已自动隐藏，不会进入 AI 上下文'
              : '隐私保护已开启：AI 暂时看不到此终端内容'}
          </Text>
          {snapshot.privacy ? (
            <Pressable onPress={() => void handleTogglePrivacy()} style={styles.bannerBtn}>
              <Text style={{ color: t.amber, fontSize: 11.5, fontWeight: '600' }}>恢复</Text>
            </Pressable>
          ) : null}
        </View>
      ) : snapshot?.running && snapshot.waitingInput ? (
        <View style={[styles.banner, { backgroundColor: t.amberWash, borderBottomColor: t.amberLine }]}>
          <Feather name="alert-circle" size={13} color={t.amber} />
          <Text style={[styles.bannerText, { color: t.amber }]}>
            等待操作：{snapshot.waitingReason || '等待输入'}
          </Text>
        </View>
      ) : null}

      {errMsg ? (
        <View style={[styles.banner, { backgroundColor: t.redWash, borderBottomColor: t.redLine }]}>
          <Text style={[styles.bannerText, { color: t.red }]}>{errMsg}</Text>
        </View>
      ) : null}

      {snapshot ? (
        <View style={styles.screenWrap}>
          {canType ? (
            <TextInput
              ref={inputRef}
              defaultValue={INPUT_SENTINEL}
              onChangeText={handleDirectChange}
              onSubmitEditing={handleDirectSubmit}
              onFocus={() => setTermFocused(true)}
              onBlur={() => setTermFocused(false)}
              secureTextEntry={Boolean(snapshot.echoOff && !ctrlArmed)}
              autoCapitalize="none"
              autoCorrect={false}
              spellCheck={false}
              autoComplete="off"
              textContentType="none"
              importantForAutofill="no"
              caretHidden
              submitBehavior="submit"
              style={styles.hiddenCapture}
              accessibilityLabel={`终端 ${snapshot.name} 直接键盘输入`}
            />
          ) : null}
          <WebViewWithRef
            ref={webRef}
            source={TERMINAL_WEB_SOURCE}
            style={styles.webview}
            originWhitelist={['about:blank', 'data:*']}
            onShouldStartLoadWithRequest={(req) => allowLocalShellRequest(req.url)}
            javaScriptEnabled
            scrollEnabled
            contentInsetAdjustmentBehavior="never"
            showsVerticalScrollIndicator
            showsHorizontalScrollIndicator
            onLoadEnd={() => {
              setWebLoaded(true);
            }}
            onMessage={(e) => {
              const msg = e.nativeEvent.data;
              if (msg === 'focus' && canTypeRef.current) {
                focusTerminal();
              } else if (msg === 'scroll:up') {
                setScrolledUp(true);
              } else if (msg === 'scroll:bottom') {
                setScrolledUp(false);
              }
            }}
          />
          {scrolledUp ? (
            <Pressable
              onPress={handleScrollBottom}
              accessibilityLabel="回到底部"
              style={({ pressed }) => [styles.scrollBottomBtn, { opacity: pressed ? 0.75 : 0.92 }]}
            >
              <Feather name="arrow-down" size={14} color="#e5e7eb" />
              <Text style={styles.scrollBottomText}>回到底部</Text>
            </Pressable>
          ) : null}
        </View>
      ) : loaded && entries.length === 0 ? (
        <View style={styles.empty}>
          <Feather name="terminal" size={28} color={t.faint} />
          <Text style={[styles.emptyTitle, { color: t.text }]}>当前会话还没有终端</Text>
          <Text style={[styles.emptySub, { color: t.faint }]}>
            电脑那边的命令需要输入密码或查看实时输出时会出现在这里；你也可以新建一个命令行直接在手机上操作。
          </Text>
          <Pressable
            onPress={() => void handleNewShell()}
            disabled={startingShell}
            style={({ pressed }) => [
              styles.emptyBtn,
              { backgroundColor: pressed ? t.accentHover : t.accentStrong },
            ]}
          >
            <Feather name="plus" size={14} color={t.onAccent} />
            <Text style={{ color: t.onAccent, fontSize: 13.5, fontWeight: '600' }}>
              {startingShell ? '启动中…' : '新建命令行'}
            </Text>
          </Pressable>
        </View>
      ) : (
        <View style={styles.empty}>
          <ActivityIndicator size="small" color={t.faint} />
        </View>
      )}

      {canType ? (
        <View style={[styles.dock, { borderTopColor: t.border, backgroundColor: t.panel }]}>
          <ScrollView
            horizontal
            showsHorizontalScrollIndicator={false}
            style={styles.quickScroll}
            contentContainerStyle={styles.quickRow}
            keyboardShouldPersistTaps="always"
          >
            {QUICK_KEYS.map((item) => {
              const armed = Boolean(item.ctrlToggle && ctrlArmed);
              return (
                <Pressable
                  key={item.label}
                  onPress={() => handleQuickKey(item)}
                  style={({ pressed }) => [
                    styles.keyBtn,
                    {
                      borderColor: armed ? t.accentLine : t.borderStrong,
                      backgroundColor: armed ? t.accentSoft : pressed ? t.washStrong : t.inputBg,
                    },
                  ]}
                >
                  <Text style={[styles.keyText, { color: armed ? t.accent2 : t.text }]}>
                    {item.label}
                  </Text>
                </Pressable>
              );
            })}
          </ScrollView>
          <View style={[styles.pinnedKeys, { borderLeftColor: t.border }]}>
            <Pressable
              onPress={() => {
                hapticSelect();
                setCtrl(false);
                sendRaw('\r');
              }}
              accessibilityLabel="回车"
              style={({ pressed }) => [
                styles.keyBtn,
                {
                  borderColor: t.borderStrong,
                  backgroundColor: pressed ? t.washStrong : t.inputBg,
                },
              ]}
            >
              <Text style={[styles.keyText, { color: t.text }]}>↵</Text>
            </Pressable>
            <Pressable
              onPress={() => {
                hapticSelect();
                if (termFocused) Keyboard.dismiss();
                else focusTerminal();
              }}
              accessibilityLabel={termFocused ? '收起键盘' : '唤起键盘'}
              style={({ pressed }) => [
                styles.keyBtn,
                {
                  borderColor: termFocused ? t.accentLine : t.borderStrong,
                  backgroundColor: termFocused ? t.accentSoft : pressed ? t.washStrong : t.inputBg,
                },
              ]}
            >
              <Feather name="type" size={13} color={termFocused ? t.accent2 : t.text} />
            </Pressable>
          </View>
        </View>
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
    height: 58,
    paddingHorizontal: 6,
    gap: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  title: { fontSize: 17, fontWeight: '600', flex: 1 },
  headerActions: { flexDirection: 'row', alignItems: 'center', gap: 2 },
  iconBtn: {
    width: 44,
    height: 44,
    borderRadius: 12,
    alignItems: 'center',
    justifyContent: 'center',
  },
  headTabs: { flex: 1, minWidth: 0 },
  tabContent: { flexDirection: 'row', alignItems: 'center', gap: 6, paddingRight: 8 },
  tabWrap: {
    flexDirection: 'row',
    alignItems: 'center',
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
    maxWidth: 190,
  },
  tab: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 12,
    paddingVertical: 9,
  },
  dot: { width: 6, height: 6, borderRadius: 3 },
  tabText: { fontSize: 13.5, flexShrink: 1 },
  tabClose: { paddingRight: 9, paddingLeft: 2, paddingVertical: 9 },
  menuBackdrop: { flex: 1, justifyContent: 'flex-end', paddingHorizontal: 14 },
  menuSheet: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 16,
    paddingVertical: 6,
    paddingHorizontal: 6,
    shadowOpacity: 0.16,
    shadowRadius: 16,
    shadowOffset: { width: 0, height: 6 },
    elevation: 6,
  },
  menuRow: { flexDirection: 'row', alignItems: 'center', gap: 12, paddingHorizontal: 12, paddingVertical: 13, borderRadius: 10 },
  menuRowPressed: { opacity: 0.6 },
  menuRowText: { fontSize: 14.5, flex: 1 },
  menuFontRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingVertical: 10,
    marginTop: 2,
  },
  menuFontLabel: { fontSize: 14.5 },
  menuFontBtns: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  menuFontBtn: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 9,
    paddingHorizontal: 14,
    paddingVertical: 8,
    minWidth: 48,
    alignItems: 'center',
  },
  menuFontBtnText: { fontSize: 13.5, fontWeight: '600' },
  menuFontSize: { fontSize: 12.5, minWidth: 20, textAlign: 'center' },
  banner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 14,
    paddingVertical: 11,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  bannerText: { fontSize: 13, flex: 1, lineHeight: 18 },
  bannerBtn: { paddingHorizontal: 10, paddingVertical: 8 },
  screenWrap: { flex: 1, backgroundColor: '#282c34', position: 'relative' },
  hiddenCapture: {
    position: 'absolute',
    width: 1,
    height: 1,
    opacity: 0,
    left: 0,
    top: 0,
  },
  webview: { flex: 1, backgroundColor: '#282c34' },
  scrollBottomBtn: {
    position: 'absolute',
    right: 12,
    bottom: 12,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 14,
    paddingVertical: 10,
    borderRadius: 999,
    backgroundColor: 'rgba(30, 34, 42, 0.9)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.2)',
  },
  scrollBottomText: { color: '#e5e7eb', fontSize: 13, fontWeight: '600' },
  empty: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 32,
    gap: 10,
  },
  emptyTitle: { fontSize: 16.5, fontWeight: '600', marginTop: 4 },
  emptySub: { fontSize: 13.5, textAlign: 'center', lineHeight: 21 },
  emptyBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 20,
    paddingVertical: 13,
    borderRadius: 999,
    marginTop: 6,
  },
  dock: {
    flexDirection: 'row',
    alignItems: 'center',
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingLeft: 10,
    paddingRight: 8,
    paddingVertical: 8,
    gap: 6,
  },
  quickScroll: { flex: 1 },
  quickRow: { flexDirection: 'row', alignItems: 'center', gap: 5, paddingRight: 4 },
  pinnedKeys: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingLeft: 6,
    borderLeftWidth: StyleSheet.hairlineWidth,
  },
  keyBtn: {
    paddingHorizontal: 11,
    paddingVertical: 11,
    borderRadius: 9,
    borderWidth: StyleSheet.hairlineWidth,
    minWidth: 40,
    alignItems: 'center',
    justifyContent: 'center',
  },
  keyText: { fontSize: 13, fontWeight: '600' },
});
