import { Feather } from '@expo/vector-icons';
import { useEffect, useMemo, useRef, useState } from 'react';
import { File, Paths } from 'expo-file-system';
import * as Sharing from 'expo-sharing';
import {
  ActivityIndicator,
  Alert,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  useWindowDimensions,
  View,
} from 'react-native';
import { Gesture, GestureDetector } from 'react-native-gesture-handler';
import Animated, {
  Easing,
  runOnJS,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from 'react-native-reanimated';
import { api, type Pairing } from '../api/client';
import type { AttachmentRef } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT } from '../theme/tokens';
import { copyText } from './clipboard';
import { HighlightedCode, TEXT_HIGHLIGHT_MAX } from './CodeHighlight';
import { codeLanguage } from './codeLang';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { fileKind } from './fileKind';
import { hapticSuccess } from './haptics';
import { Markdown } from './Markdown';
import { ZoomableImage } from './Zoomable';

/** 1 倍就是 1 倍：捏合与双击都会让它离 1 有一点小数级的偏差 */
const BASE_SCALE = 1.01;
/** 拖过屏幕高度的这个比例就关掉，短于此弹回去 */
const DISMISS_RATIO = 0.14;
/** 甩得比这快就不用拖那么远（pt/s） */
const DISMISS_VELOCITY = 900;
/**
 * 文本预览的等待上限。普通接口请求是 15 秒（见 api/client.ts），预览文件可能更大、
 * 又可能走 tailnet，所以宽一点；超过就中止请求并显示失败，不让加载圈一直转下去。
 */
const PREVIEW_TIMEOUT_MS = 30_000;

/**
 * 图片那一屏：捏合、放大后拖动、双击来回**归缩放**（见 ./Zoomable），
 * **竖直往下拖 = 关掉**（相册那张图的手感）。原来只有一个返回箭头在左上角。
 *
 * 两套手势不打架，靠的是同一个 `scale`：库自己的平移在按下那一刻发现只有 1 倍就主动
 * fail（`useGestures` 的 `onTouchesDown`），所以 1 倍时纵向只剩这一条；放大之后反过来，
 * 我们这条在按下时让位 —— 放大过的图要能上下拖到边角，不能一拖就关屏。
 */
function ImagePane({
  source,
  onClose,
}: {
  source: { uri: string; headers?: Record<string, string> };
  onClose: () => void;
}) {
  const { height } = useWindowDimensions();
  const scale = useSharedValue(1);
  const ty = useSharedValue(0);

  const pan = useMemo(
    () =>
      Gesture.Pan()
        // 放大着的时候让位给库的平移：它一激活，我们就不该存在
        .onTouchesDown((_e, manager) => {
          if (scale.value > BASE_SCALE) manager.fail();
        })
        // 竖着划够 12px 才认领；横着先划够 14px 就放弃（横划归缩放/平移）
        .activeOffsetY([-12, 12])
        .failOffsetX([-14, 14])
        .onUpdate((e) => {
          // 只跟往下：往上拖没有对应的动作，停在原地
          ty.value = Math.max(0, e.translationY);
        })
        .onEnd((e) => {
          const done = ty.value > height * DISMISS_RATIO || e.velocityY > DISMISS_VELOCITY;
          if (done) {
            ty.value = withTiming(height, { duration: 160, easing: Easing.out(Easing.quad) }, () => {
              runOnJS(onClose)();
            });
            return;
          }
          ty.value = withTiming(0, { duration: 150, easing: Easing.out(Easing.cubic) });
        })
        // 被别处接管（比如双指捏合赢了）：归位，别停在半路
        .onFinalize((_e, success) => {
          if (!success) ty.value = withTiming(0, { duration: 120, easing: Easing.out(Easing.cubic) });
        }),
    [height, onClose, scale, ty],
  );

  // 拖下去的同时淡一点：让人看得出这一下是「把它送走」，不是把它挪到别处
  const style = useAnimatedStyle(() => ({
    transform: [{ translateY: ty.value }],
    opacity: 1 - Math.min(0.6, ty.value / (height * 0.7)),
  }));

  return (
    <GestureDetector gesture={pan}>
      <Animated.View style={[styles.imageHost, style]}>
        <ZoomableImage source={source} scale={scale} />
      </Animated.View>
    </GestureDetector>
  );
}

/**
 * 附件阅读器：手机上能看的，只有 agent 在这段对话里用 SendFile 交出去的那几个。
 *
 * 取文件走带令牌的下载端点，端点只认交付记录里的 id（不接受路径）——
 * 所以这里拿到的永远是"这段对话真的交付过"的东西。
 */
export function FileViewer({
  pairing,
  sessionId,
  file,
  sourceOverride,
  onClose,
}: {
  pairing: Pairing;
  sessionId: string;
  file: AttachmentRef;
  sourceOverride?: { url: string; headers: Record<string, string> };
  onClose: () => void;
}) {
  const { tokens: t } = useTheme();
  const kind = fileKind(file);
  const isImage = kind === 'image';
  const isMarkdown = kind === 'markdown';
  // 图片横向手势留给缩放平移；文档与文本页支持左缘右滑返回
  const back = useEdgeBack(isImage ? undefined : onClose, { unmounts: true });
  // markdown 也是取回来的一段文本，只是拿去渲染而不是摊开
  const isText = kind === 'text' || isMarkdown;
  const [text, setText] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(isText);
  const [reloadTick, setReloadTick] = useState(0);
  const [copied, setCopied] = useState(false);
  const [sharing, setSharing] = useState(false);
  const copyTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => {
    return () => {
      if (copyTimer.current) clearTimeout(copyTimer.current);
    };
  }, []);

  const sizeText =
    file.size <= 0
      ? ''
      : file.size > 1024 * 1024
        ? `${(file.size / 1048576).toFixed(1)} MB`
        : `${Math.round(file.size / 1024)} KB`;

  const remote = useMemo(
    () => sourceOverride ?? api.file(pairing, sessionId, file),
    [sourceOverride, pairing, sessionId, file],
  );
  // 只按「地址 + 请求头内容」判断要不要重取：调用方每次渲染给的 remote 对象都是新的，
  // 拿对象本身当依赖会让父组件一重渲染就重拉一遍。最新的 remote 放在 ref 里给 effect 读。
  const remoteRef = useRef(remote);
  remoteRef.current = remote;
  const remoteKey = `${remote.url}\n${JSON.stringify(remote.headers)}`;

  useEffect(() => {
    if (!isText) return;
    let alive = true;
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), PREVIEW_TIMEOUT_MS);
    const { url, headers } = remoteRef.current;
    // 新的尝试开始时先把上一次的失败/正文清掉，否则重试或换文件时会一闪而过旧错误。
    setFailed(false);
    setLoading(true);
    setText(null);
    fetch(url, { headers, signal: ctrl.signal })
      .then((r) => {
        if (!r.ok) throw new Error(String(r.status));
        return r.text();
      })
      .then((body) => {
        if (alive) setText(body);
      })
      .catch(() => {
        if (alive) setFailed(true);
      })
      .finally(() => {
        if (alive) setLoading(false);
        clearTimeout(timer);
      });
    return () => {
      alive = false;
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [remoteKey, isText, reloadTick]);

  const failedBlock = (
    <View style={{ alignItems: 'center', paddingTop: 20 }}>
      <Text style={{ color: t.red, fontSize: 13 }}>取不到这个文件了。</Text>
      <Pressable
        onPress={() => setReloadTick((x) => x + 1)}
        accessibilityRole="button"
        accessibilityLabel="再试一次"
        style={({ pressed }) => [styles.retryBtn, { borderColor: t.border, backgroundColor: pressed ? t.wash : t.panel }]}
      >
        <Text style={{ color: t.dim, fontSize: 12.5 }}>再试一次</Text>
      </Pressable>
    </View>
  );

  const lang = codeLanguage(file.name);
  // 认得出语言、且文件不太大才上色；超了按纯文本显示（和桌面 codeview 同一道上限）
  const coloured = isText && !isMarkdown && lang !== '' && (text?.length ?? 0) <= TEXT_HIGHLIGHT_MAX;

  const onCopy = () => {
    if (text == null) return;
    void copyText(text).then((ok) => {
      if (!ok) return;
      hapticSuccess();
      setCopied(true);
      if (copyTimer.current) clearTimeout(copyTimer.current);
      copyTimer.current = setTimeout(() => setCopied(false), 1600);
    });
  };

  // 存给自己/发给别人：先把文件取到本地缓存（带着鉴权头），再交给系统分享面板 ——
  // 存到相册、发给微信、存到文件都走那一张面板，不用各做一个按钮。
  const onShare = () => {
    if (sharing || Platform.OS === 'web') return;
    setSharing(true);
    const { url, headers } = remoteRef.current;
    const safeName = file.name.replace(/[/\\]/g, '_') || 'file';
    const dest = new File(Paths.cache, safeName);
    File.downloadFileAsync(url, dest, { headers, idempotent: true })
      .then(async () => {
        if (!(await Sharing.isAvailableAsync())) {
          Alert.alert('这台设备不支持分享');
          return;
        }
        await Sharing.shareAsync(dest.uri, {
          mimeType: file.mimeType || undefined,
          dialogTitle: file.name,
        });
      })
      .catch(() => Alert.alert('分享失败', '文件没取下来，检查网络后再试。'))
      .finally(() => setSharing(false));
  };

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable onPress={onClose} style={({ pressed }) => [styles.back, pressed && { backgroundColor: t.wash }]}>
          <Feather name="chevron-left" size={22} color={t.dim} />
        </Pressable>
        <View style={styles.headInfo}>
          <Text style={[styles.title, { color: t.title }]} numberOfLines={1}>
            {file.name}
          </Text>
          <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 2 }}>
            {isImage ? '图片' : isMarkdown ? 'Markdown' : isText ? '文本' : '其他'}
            {sizeText ? ` · ${sizeText}` : ''}
          </Text>
        </View>
        {isText && text != null ? (
          <Pressable
            onPress={onCopy}
            hitSlop={8}
            accessibilityRole="button"
            accessibilityLabel="复制文件内容"
            style={({ pressed }) => [styles.copyBtn, pressed && { backgroundColor: t.wash }]}
          >
            <Feather name={copied ? 'check' : 'copy'} size={13} color={copied ? t.green : t.faint} />
            <Text style={{ color: copied ? t.green : t.faint, fontSize: 12 }}>{copied ? '已复制' : '复制'}</Text>
          </Pressable>
        ) : null}
        {Platform.OS !== 'web' && file.downloadable ? (
          <Pressable
            onPress={onShare}
            disabled={sharing}
            hitSlop={8}
            accessibilityRole="button"
            accessibilityLabel="分享或保存文件"
            style={({ pressed }) => [styles.copyBtn, pressed && { backgroundColor: t.wash }]}
          >
            {sharing ? (
              <ActivityIndicator size="small" color={t.faint} />
            ) : (
              <>
                <Feather name="share" size={13} color={t.faint} />
                <Text style={{ color: t.faint, fontSize: 12 }}>分享</Text>
              </>
            )}
          </Pressable>
        ) : null}
      </View>

      {isImage ? (
        // 捏合放大 / 拖动 / 双击（见 ./Zoomable），往下拖关闭（见上面的 ImagePane）。
        // 原来那个 ScrollView 的 maximumZoomScale 只有 iOS 认，安卓上是一张不会动的图。
        <ImagePane source={{ uri: remote.url, headers: remote.headers }} onClose={onClose} />
      ) : isMarkdown ? (
        // 一份 md 是给人读的，不是给人看源码的：交给正文同一个渲染器（表格、列表、
        // 代码块都有；围栏里的 mermaid 也是那张图），外层只负责滚动和内边距。
        <ScrollView contentContainerStyle={styles.textWrap}>
          {loading ? (
            <ActivityIndicator color={t.faint} style={{ marginTop: 30 }} />
          ) : failed ? (
            failedBlock
          ) : (
            <View style={[styles.docCard, { backgroundColor: t.panel, borderColor: t.border }]}>
              <Markdown text={text ?? ''} />
            </View>
          )}
        </ScrollView>
      ) : isText ? (
        <ScrollView contentContainerStyle={styles.textWrap}>
          {loading ? (
            <ActivityIndicator color={t.faint} style={{ marginTop: 30 }} />
          ) : failed ? (
            <Text style={{ color: t.red, fontSize: 13 }}>取不到这个文件了。</Text>
          ) : coloured ? (
            <View style={[styles.codeCard, { backgroundColor: t.panel, borderColor: t.border }]}>
              <HighlightedCode code={text ?? ''} lang={lang} t={t} />
            </View>
          ) : (
            <Text style={[styles.doc, { color: t.text, backgroundColor: t.panel, borderColor: t.border }]}>
              {text}
            </Text>
          )}
        </ScrollView>
      ) : (
        <View style={styles.notice}>
          <Feather name="external-link" size={22} color={t.faint} />
          <Text style={{ color: t.faint, fontSize: 13, marginTop: 10, textAlign: 'center' }}>
            这种文件手机打不开，在电脑上打开。
          </Text>
        </View>
      )}
      {!isImage ? <EdgeBackZone gesture={back.gesture} /> : null}
    </Animated.View>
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
  headInfo: { flex: 1, minWidth: 0, paddingHorizontal: 4 },
  title: { fontSize: 14.5, fontWeight: '600' },
  imageHost: { flex: 1, padding: 16 },
  textWrap: { padding: 16 },
  doc: {
    borderWidth: 1,
    borderRadius: 11,
    padding: 14,
    fontSize: 13,
    lineHeight: 21,
    fontFamily: MONO_FONT,
  },
  /** 渲染出来的 markdown：同一张卡片，但里面是正文样式，所以不要 monospace、不要行高。 */
  docCard: { borderWidth: 1, borderRadius: 11, padding: 14, overflow: 'hidden' },
  /** 带语法高亮的那张卡片：内边距由 HighlightedCode 自己给，这里只画框 */
  codeCard: { borderWidth: 1, borderRadius: 11, overflow: 'hidden' },
  copyBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 6,
    borderRadius: 8,
  },
  retryBtn: {
    marginTop: 12,
    paddingHorizontal: 14,
    paddingVertical: 7,
    borderWidth: 1,
    borderRadius: 9,
  },
  notice: { flex: 1, alignItems: 'center', justifyContent: 'center', padding: 30 },
});
