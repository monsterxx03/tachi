import { Feather } from '@expo/vector-icons';
import { memo, useMemo, useState } from 'react';
import {
  ActivityIndicator,
  Image,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { ScrollView } from 'react-native-gesture-handler';
import Animated, { useAnimatedStyle, useSharedValue, withTiming } from 'react-native-reanimated';
import type { FileSource } from '../api/client';
import type { AgentQuestion, AttachmentRef, PendingAsk, PermissionDecision, PermissionKind, SessionMessage } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { MONO_FONT } from '../theme/tokens';
import { hapticLight, hapticMedium, hapticSelect } from './haptics';
import { formatMessageTime } from './time';
import { Markdown } from './Markdown';
import { hasBlockMarkdown } from './markdownSplit';
import { stripReminders } from './reminder';
import { formatToolCardHeader } from './toolLabel';

/**
 * 助手的一段回复：整段交给 Markdown（围栏里的 mermaid 也在它的 fence 规则里接管）。
 *
 * **长按归系统。** 正文是 `selectable` 的，长按弹出原生选区（在 Android 上可以拖选择柄圈一段）
 * —— 那是手机上唯一能只复制半句的办法，所以这一层不加任何自己的长按手势：包一层
 * `Pressable onLongPress` 的话，原生选区在 Android 上就被吃掉了（做过，又撤了）。
 */
const AssistantText = memo(function AssistantText({ text }: { text: string }) {
  const clean = stripReminders(text);
  if (!clean) return null;
  return <Markdown text={clean} />;
});

/** 工具参数从 JSON 字符串摊开，读起来像一段代码而不是一行 */
function prettyArgs(args?: string): string {
  if (!args) return '';
  try {
    return JSON.stringify(JSON.parse(args), null, 2);
  } catch {
    return args;
  }
}

/**
 * 工具调用：一行，点开看参数和结果。
 *
 * 实时那一轮和历史记录用同一个组件 —— 两边各画一套的结果是「正在跑的时候点不开、
 * 停下来才恢复正常」，那种差异没有理由存在。
 *
 * `defaultOpen` 只决定**初始**那一帧：用户自己点名的调用（桌面的 /sh，见
 * mobile-protocol.md 的 tool_start.autoExpand）自带输出就是要看的东西，让它再点一下才看见
 * 自己刚要求的输出没有道理。之后的展开/收起照旧是读者说了算。
 */
export const ToolCard = memo(function ToolCard({
  name,
  title,
  args,
  result,
  isError,
  truncated,
  running,
  defaultOpen,
}: {
  name: string;
  title?: string;
  args?: string;
  result?: string;
  isError?: boolean;
  /** 结果在线上只带了开头一段：卡片里要说清楚，否则那半句话看起来就是全部 */
  truncated?: boolean;
  running?: boolean;
  defaultOpen?: boolean;
}) {
  const { tokens: t } = useTheme();
  const [open, setOpen] = useState(!!defaultOpen);
  const formattedArgs = useMemo(() => prettyArgs(args), [args]);
  const fallbackSummary = formattedArgs ? formattedArgs.split('\n')[0] : '';
  const { displayName, summary } = useMemo(
    () => formatToolCardHeader(name, title, args, fallbackSummary),
    [name, title, args, fallbackSummary],
  );

  return (
    // 桌面的工具调用是回复**里的一行安静记录**，不是套在回复里的卡片（`chat.css` 的
    // `.tool-card`：transparent、无边框、无阴影），状态在行尾；展开后才是参数 / 结果那两块。
    <View style={styles.tool}>
      <Pressable
        onPress={() => {
          hapticSelect();
          setOpen((v) => !v);
        }}
        style={({ pressed }) => [styles.toolHead, pressed && { backgroundColor: t.accentSofter }]}
      >
        <Feather
          name={open ? 'chevron-up' : 'chevron-down'}
          size={13}
          color={t.faint}
          style={{ marginTop: 1 }}
        />
        <Text style={[styles.toolName, { color: isError ? t.red : t.dim }]} numberOfLines={1}>
          {displayName}
        </Text>
        {summary ? (
          <Text style={[styles.toolSum, { color: t.faint }]} numberOfLines={1}>
            {summary}
          </Text>
        ) : null}
        {/* 行尾的状态（桌面 `.tool-status`）：在跑 / 成功 / 失败。它比名字更早回答「它成了吗」 */}
        {running ? (
          <ActivityIndicator size="small" color={t.accent2} />
        ) : isError ? (
          <Feather name="x" size={13} color={t.red} />
        ) : result !== undefined ? (
          <Feather name="check" size={13} color={t.green} />
        ) : null}
      </Pressable>
      {open ? (
        <View style={styles.toolBody}>
          {/* 失败的那次调用先报错再参数（与桌面一致）：读者展开失败行，第一眼找的是报错原因 */}
          {isError && result ? (
            <Text
              style={[
                styles.block,
                styles.blockErr,
                { color: t.red, backgroundColor: t.redWash, borderLeftColor: t.redLine },
              ]}
            >
              {result.trimEnd()}
            </Text>
          ) : null}
          {formattedArgs ? (
            <Text style={[styles.block, { color: t.dim, backgroundColor: t.wash }]}>{formattedArgs}</Text>
          ) : null}
          {!isError && result ? (
            <Text style={[styles.block, { color: t.dim, backgroundColor: t.wash }]}>{result.trimEnd()}</Text>
          ) : null}
          {truncated && result ? (
            <Text style={{ color: t.faint, fontSize: 12, marginTop: 4 }}>
              结果太长，只显示了开头一段（完整内容在电脑上看）
            </Text>
          ) : null}
          {!args && !result ? (
            <Text style={{ color: t.faint, fontSize: 12 }}>{running ? '还在跑…' : '没有留下参数'}</Text>
          ) : null}
        </View>
      ) : null}
    </View>
  );
});

/** 权限卡：等你的授权 */
function PermissionCard({
  preview,
  toolName,
  permissionKind,
  onDecide,
}: {
  preview: string;
  toolName: string;
  permissionKind?: PermissionKind;
  onDecide: (decision: PermissionDecision) => void;
}) {
  const { tokens: t } = useTheme();
  const [lines, ...rest] = preview.split('\n');
  const rule = rest.join(' ').trim();
  const sessionLabel = permissionKind === 'mcp_search' ? '本会话不再问费用' : '本会话不再询问';

  return (
    // 桌面的 `.perm-form`：浮起的卡片，头是一条 wash，命令摊在正文里（等宽、不换行、横着滚），
    // 动作条在脚下。标题用琥珀 —— 这一张问的是「要不要跑这条命令」。
    <View style={[styles.card, { borderColor: t.borderStrong, backgroundColor: t.panel, shadowColor: t.shadow }]}>
      <View style={[styles.cardHeadBar, { backgroundColor: t.wash, borderBottomColor: t.border }]}>
        <Text style={[styles.cardHead, { color: t.amber }]}>等待你的授权</Text>
        <Text style={{ color: t.faint, fontSize: 11.5 }} numberOfLines={1}>
          {toolName}
        </Text>
      </View>
      <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.cmdScroll}>
        <Text style={[styles.cmd, { color: t.cmdInk }]}>{lines}</Text>
      </ScrollView>
      {rule ? <Text style={[styles.cardNote, { color: t.faint }]}>{rule}</Text> : null}
      <View style={[styles.cardActions, { backgroundColor: t.wash, borderTopColor: t.border }]}>
        <Pressable
          onPress={() => {
            hapticMedium();
            onDecide('deny');
          }}
          style={({ pressed }) => [
            styles.btnGhost,
            { borderColor: t.redLine, backgroundColor: pressed ? t.redWash : 'transparent' },
          ]}
        >
          <Text style={{ color: t.red, fontSize: 14.5, fontWeight: '600' }}>拒绝</Text>
        </Pressable>
        <Pressable
          onPress={() => {
            hapticMedium();
            onDecide('allow_once');
          }}
          style={({ pressed }) => [
            styles.btnPrimary,
            { backgroundColor: pressed ? t.accentHover : t.accentStrong },
          ]}
        >
          <Text style={{ color: t.onAccent, fontSize: 14.5, fontWeight: '600' }}>允许一次</Text>
        </Pressable>
      </View>
      <Pressable
        onPress={() => {
          hapticMedium();
          onDecide('allow_session');
        }}
        style={({ pressed }) => [
          styles.sessionAllowRow,
          { borderTopColor: t.border, backgroundColor: pressed ? t.washStrong : t.wash },
        ]}
      >
        <Feather name="check-circle" size={14} color={t.dim} />
        <Text style={{ color: t.dim, fontSize: 13, fontWeight: '500' }}>{sessionLabel}</Text>
      </Pressable>
    </View>
  );
}

/** 提问卡：agent 想确认一件事 */
function QuestionCard({
  questions,
  onAnswer,
  onDecline,
}: {
  questions: AgentQuestion[];
  onAnswer: (answers: Record<string, string>) => void;
  onDecline: () => void;
}) {
  const { tokens: t } = useTheme();
  // 每一问一格：多选是**数组**，单选也走同一条路（数组里最多一个）
  const [picked, setPicked] = useState<Record<string, string[]>>({});
  const [free, setFree] = useState<Record<string, string>>({});

  const toggle = (q: AgentQuestion, opt: string) =>
    setPicked((p) => {
      const cur = p[q.question] ?? [];
      if (!q.multiSelect) return { ...p, [q.question]: cur[0] === opt ? [] : [opt] };
      return {
        ...p,
        [q.question]: cur.includes(opt) ? cur.filter((x) => x !== opt) : [...cur, opt],
      };
    });

  // 每一问都答了才让提交：少答一题，模型拿到的就是一段缺了半句的话
  const complete = questions.every(
    (q) => (picked[q.question] ?? []).length > 0 || (free[q.question] ?? '').trim() !== '',
  );

  const submit = () => {
    const answers: Record<string, string> = {};
    for (const q of questions) {
      // 形状沿用桌面：键是问题原文，值用 ", " 连接（选了选项又自己补一句 = 两段）
      const parts = [...(picked[q.question] ?? [])];
      const extra = (free[q.question] ?? '').trim();
      if (extra) parts.push(extra);
      if (parts.length > 0) answers[q.question] = parts.join(', ');
    }
    onAnswer(answers);
  };

  return (
    // 桌面的 `.ask-form`：和授权卡同一个壳，区别是头用最淡的强调色（这一张是「它想问你」，
    // 不是「要不要跑一条命令」），选项选中时是 accent-line 的边 + accent-softer 的底。
    <View style={[styles.card, { borderColor: t.accentLineSoft, backgroundColor: t.panel, shadowColor: t.shadow }]}>
      <View style={[styles.cardHeadBar, { backgroundColor: t.accentSofter, borderBottomColor: t.border }]}>
        <Text style={[styles.cardHead, { color: t.text }]}>
          它想确认{questions.length > 1 ? `${questions.length} 件事` : '一件事'}
        </Text>
      </View>
      <View style={styles.cardBody}>
        {questions.map((q) => (
          <View key={q.question}>
            <Text style={[styles.question, { color: t.text }]}>{q.question}</Text>
            {q.options?.map((opt) => {
              const on = (picked[q.question] ?? []).includes(opt);
              return (
                <Pressable
                  key={opt}
                  onPress={() => {
                    hapticSelect();
                    toggle(q, opt);
                  }}
                  style={[
                    styles.option,
                    {
                      borderColor: on ? t.accentLine : t.border,
                      backgroundColor: on ? t.accentSofter : 'transparent',
                    },
                  ]}
                >
                  <View
                    style={[
                      styles.radio,
                      // 多选画方框，单选画圆点：让人一眼看出能不能选好几个
                      q.multiSelect ? { borderRadius: 4 } : null,
                      // 选中时整颗涂实（桌面 `.ask-option.is-on .ask-mark`），里面一个白勾
                      { borderColor: on ? t.accent : t.borderStrong, backgroundColor: on ? t.accent : 'transparent' },
                    ]}
                  >
                    {on ? <Feather name="check" size={10} color={t.onAccent} /> : null}
                  </View>
                  <Text style={{ color: t.text, fontSize: 15, flex: 1 }}>{opt}</Text>
                </Pressable>
              );
            })}
            <View style={[styles.freeInput, { backgroundColor: t.inputBg, borderColor: t.borderStrong }]}>
              <TextInput
                value={free[q.question] ?? ''}
                onChangeText={(text) => setFree((f) => ({ ...f, [q.question]: text }))}
                placeholder="或者自己写一句…"
                placeholderTextColor={t.faint}
                style={{ color: t.text, fontSize: 15, padding: 0 }}
                multiline
              />
            </View>
          </View>
        ))}
      </View>
      <View style={[styles.cardActions, { backgroundColor: t.wash, borderTopColor: t.border }]}>
        {/* 「跳过」在左、提交在右（桌面 `.ask-actions` 里 hint 用 margin-right: auto 顶到左边） */}
        <Pressable onPress={onDecline} style={styles.btnFlat}>
          <Text style={{ color: t.faint, fontSize: 14.5 }}>跳过</Text>
        </Pressable>
        <Pressable
          disabled={!complete}
          onPress={() => {
            hapticLight();
            submit();
          }}
          style={({ pressed }) => [
            styles.btnPrimary,
            {
              backgroundColor: pressed ? t.accentHover : t.accentStrong,
              opacity: complete ? 1 : 0.45,
            },
          ]}
        >
          <Text style={{ color: t.onAccent, fontSize: 14.5, fontWeight: '600' }}>回答</Text>
        </Pressable>
      </View>
    </View>
  );
}

/** SendFile 交付过来的东西：图片直接把缩略图铺在气泡里，文档是一张卡片 */
const FileCard = memo(function FileCard({
  file,
  fileSource,
  onOpen,
}: {
  file: AttachmentRef;
  fileSource?: (a: AttachmentRef) => FileSource | null;
  onOpen: (id: string) => void;
}) {
  const { tokens: t } = useTheme();
  const source = useMemo(() => fileSource?.(file), [fileSource, file]);
  const isImage = file.mimeType.startsWith('image/');
  const sizeText = file.size > 1024 * 1024 ? `${(file.size / 1048576).toFixed(1)} MB` : `${Math.round(file.size / 1024)} KB`;
  const [imgState, setImgState] = useState<'loading' | 'ok' | 'err'>('loading');
  const fade = useSharedValue(0);
  const fadeStyle = useAnimatedStyle(() => ({ opacity: fade.value }));

  if (isImage)
    return (
      <Pressable
        onPress={() => onOpen(file.id)}
        style={({ pressed }) => [
          styles.imageCard,
          { borderColor: t.borderStrong, backgroundColor: t.panel, opacity: pressed ? 0.9 : 1 },
        ]}
      >
        {source && imgState !== 'err' ? (
          <View style={[styles.thumb, { backgroundColor: t.wash }]}>
            {imgState === 'loading' ? (
              <View style={[StyleSheet.absoluteFill, styles.imagePh]}>
                <ActivityIndicator size="small" color={t.faint} />
              </View>
            ) : null}
            <Animated.View style={[StyleSheet.absoluteFill, fadeStyle]}>
              <Image
                source={{
                  uri: source.url,
                  headers: source.headers,
                  ...(Platform.OS === 'ios' ? { cache: 'force-cache' as const } : {}),
                }}
                style={styles.thumb}
                resizeMode="cover"
                onLoad={() => {
                  setImgState('ok');
                  fade.value = withTiming(1, { duration: 180 });
                }}
                onError={() => setImgState('err')}
              />
            </Animated.View>
          </View>
        ) : (
          <View style={[styles.imagePh, { backgroundColor: t.wash }]}>
            <Feather name="image" size={24} color={t.faint} />
          </View>
        )}
        <View style={styles.imageMeta}>
          <Text style={[styles.fileName, { color: t.text }]} numberOfLines={1}>
            {file.name}
          </Text>
          <Text style={{ color: t.faint, fontSize: 11, marginTop: 2 }}>
            图片 · {sizeText}
          </Text>
        </View>
      </Pressable>
    );

  return (
    <Pressable
      onPress={() => onOpen(file.id)}
      style={({ pressed }) => [
        styles.fileCard,
        { borderColor: t.borderStrong, backgroundColor: pressed ? t.wash : t.panel },
      ]}
    >
      {/* 桌面的 `.file-card`：一个素图标 + 等宽的文件名 + 大小，没有套底的色块 */}
      <Feather name="file-text" size={17} color={t.dim} />
      <View style={styles.fileMeta}>
        <Text style={[styles.fileName, { color: t.text }]} numberOfLines={1}>
          {file.name}
        </Text>
        <Text style={{ color: t.faint, fontSize: 11, marginTop: 2 }}>
          文本 · {sizeText}
        </Text>
      </View>
      <Feather name="chevron-right" size={16} color={t.faint} />
    </Pressable>
  );
});

/** 思考：默认折叠（它很长，而且多半不是你要找的那句） */
export const Thinking = memo(function Thinking({ text }: { text: string }) {
  const { tokens: t } = useTheme();
  const [open, setOpen] = useState(false);
  return (
    <View style={[styles.think, { borderLeftColor: t.borderStrong }]}>
      <Pressable onPress={() => setOpen((v) => !v)} style={styles.thinkHead}>
        <Feather name={open ? 'chevron-down' : 'chevron-right'} size={12} color={t.faint} />
        <Text style={{ color: t.faint, fontSize: 12.5 }}>思考</Text>
      </Pressable>
      {open ? (
        <Text style={{ color: t.faint, fontSize: 13.5, lineHeight: 21, marginTop: 4 }}>{text}</Text>
      ) : null}
    </View>
  );
});

/** SendFile 调用参数里的那一个 path —— 记录里它永远是 {"path": "..."} */
function fileFromSendFileArgs(msg: SessionMessage): AttachmentRef | null {
  if (!msg.args) return null;
  let path = '';
  try {
    const v = JSON.parse(msg.args) as { path?: unknown };
    if (typeof v?.path === 'string') path = v.path;
  } catch {
    return null;
  }
  if (!path) return null;
  const name = path.split(/[\\/]/).pop() || path;
  const ext = name.slice(name.lastIndexOf('.') + 1).toLowerCase();
  const mime: Record<string, string> = {
    png: 'image/png',
    jpg: 'image/jpeg',
    jpeg: 'image/jpeg',
    gif: 'image/gif',
    webp: 'image/webp',
    svg: 'image/svg+xml',
    pdf: 'application/pdf',
    md: 'text/markdown',
    txt: 'text/plain',
    json: 'application/json',
  };
  return {
    id: msg.toolCallId ?? '',
    name,
    mimeType: mime[ext] ?? 'application/octet-stream',
    // 参数里没有大小：卡片照常显示名字和图标，下载留给有记录的那一条
    size: 0,
    downloadable: false,
  };
}

/** 气泡里能直接画的图片后缀（和服务端上传时认的同一组） */
const IMAGE_UPLOAD_RE = /\.(png|jpe?g|gif|webp)$/i;

/**
 * 把「用户的话 + 每行一个 📎 名字」拆回两半：文字照常渲染，图片那几行换成缩略图。
 * 规则与 `state/attach.ts` 的 displayOf、服务端 `mobileMessageWithFiles` 是同一条。
 */
function splitUploadLines(text: string): { text: string; images: string[] } {
  const keep: string[] = [];
  const images: string[] = [];
  for (const line of text.split('\n')) {
    const m = /^📎\s+(.+)$/.exec(line.trim());
    if (m && IMAGE_UPLOAD_RE.test(m[1])) {
      images.push(m[1]);
      continue;
    }
    keep.push(line);
  }
  return { text: keep.join('\n').trim(), images };
}

export const MessageView = memo(function MessageView({
  msg,
  toolResult,
  running,
  ask,
  attachments,
  fileSource,
  uploadSource,
  onOpenUpload,
  onDecide,
  onAnswer,
  onDecline,
  onOpenFile,
}: {
  msg: SessionMessage;
  toolResult?: SessionMessage;
  /** 工具还在跑（只有实时那一轮会给） */
  running?: boolean;
  ask?: PendingAsk;
  attachments: AttachmentRef[];
  fileSource?: (a: AttachmentRef) => FileSource | null;
  /** 手机上传过的文件（按名字）——用户气泡里画图片缩略图 */
  uploadSource?: (name: string) => FileSource | null;
  onOpenUpload?: (name: string) => void;
  /** 带 toolId：卡片自己绑不上它，见下面的 PermissionCard 调用 */
  onDecide: (toolId: string, decision: PermissionDecision) => void;
  onAnswer: (answers: Record<string, string>) => void;
  onDecline: () => void;
  onOpenFile: (id: string) => void;
}) {
  const { tokens: t } = useTheme();

  if (ask?.kind === 'permission')
    return (
      <PermissionCard
        preview={ask.preview}
        toolName={ask.toolName}
        permissionKind={ask.permissionKind}
        onDecide={(decision) => onDecide(ask.toolId, decision)}
      />
    );
  if (ask?.kind === 'question')
    return <QuestionCard questions={ask.questions} onAnswer={onAnswer} onDecline={onDecline} />;

  if (msg.role === 'user') {
    const raw = stripReminders(msg.displayContent ?? msg.content);
    const { text: userText, images } = splitUploadLines(raw);
    const wide = hasBlockMarkdown(userText);
    return (
      // 桌面 `.msg-user .msg-content`：一层平的暖色 + 深墨 + 一条很淡的边，没有渐变也没有尾巴。
      <View
        style={[
          styles.userBubble,
          wide && styles.userBubbleWide,
          { backgroundColor: t.userBg, borderColor: t.border },
        ]}
      >
        {userText ? <Markdown text={userText} ink={t.userInk} wide={wide} /> : null}
        {images.map((name) => {
          const src = uploadSource?.(name);
          if (!src) {
            return (
              <Text key={name} style={{ color: t.userInkDim, fontSize: 13 }}>
                📎 {name}
              </Text>
            );
          }
          return (
            <Pressable
              key={name}
              onPress={() => onOpenUpload?.(name)}
              accessibilityRole="button"
              accessibilityLabel={`查看图片 ${name}`}
              style={({ pressed }) => [styles.uploadThumb, pressed && { opacity: 0.85 }]}
            >
              <Image
                source={{ uri: src.url, headers: src.headers }}
                style={styles.uploadThumbImg}
                resizeMode="cover"
              />
            </Pressable>
          );
        })}
        {msg.timestamp ? (
          <Text style={[styles.msgTime, { color: t.userInkDim, textAlign: 'right' }]}>
            {formatMessageTime(msg.timestamp)}
          </Text>
        ) : null}
      </View>
    );
  }

  if (msg.role === 'assistant') {
    return (
      <View>
        {msg.thinking ? <Thinking text={msg.thinking} /> : null}
        <AssistantText text={msg.content} />
        {msg.timestamp ? (
          <Text style={[styles.msgTime, { color: t.faint }]}>{formatMessageTime(msg.timestamp)}</Text>
        ) : null}
      </View>
    );
  }

  if (msg.role === 'tool_call') {
    // 后端的附件列表是权威（它有大小、可下载标志）；没有那一条时从调用参数里兜一个出来 ——
    // 否则一个刚跑完、快照还没带上附件的 SendFile 会退回成一张普通工具卡，读者看不出
    // 模型到底递了个什么文件过来。
    const file =
      attachments.find((a) => a.id === msg.toolCallId) ??
      (msg.toolName === 'SendFile' ? fileFromSendFileArgs(msg) : null);
    if (file) return <FileCard file={file} fileSource={fileSource} onOpen={onOpenFile} />;
    return (
      <ToolCard
        name={msg.toolName ?? ''}
        title={msg.title}
        args={msg.args}
        result={toolResult?.toolResult}
        isError={toolResult?.isError}
        truncated={toolResult?.truncated}
        running={running}
        defaultOpen={msg.autoExpand}
      />
    );
  }

  // tool_result 由它上面那条 tool_call 一起画
  if (msg.role === 'tool_result') return null;

  // 系统提醒不在手机上展示：它跟着某一轮被注入，原样显示只会把真正的回复挤走
  if (msg.role === 'reminder') return null;

  return null;
});

const styles = StyleSheet.create({
  body: { paddingVertical: 4 },
  assistantText: { fontSize: 16, lineHeight: 26 },
  codeBlock: { borderRadius: 8, padding: 10, marginVertical: 8 },
  // 一条消息的时刻：小、灰、贴着它的气泡 —— 它是给「这是什么时候说的」这个问题的，
  // 不该跟正文抢注意力（手机上这一屏的字本来就密）。
  msgTime: { fontSize: 11.5, marginTop: 5 },
  userBubble: {
    alignSelf: 'flex-end',
    maxWidth: '82%',
    borderRadius: 14,
    borderBottomRightRadius: 4,
    borderWidth: 1,
    paddingHorizontal: 14,
    paddingVertical: 11,
    marginTop: 8,
    marginBottom: 10,
  },
  userBubbleWide: {
    width: '82%',
  },
  think: { borderLeftWidth: 2, paddingLeft: 10, marginVertical: 6, opacity: 0.9 },
  thinkHead: { flexDirection: 'row', alignItems: 'center', gap: 5 },

  // 工具调用：一行安静的记录，没有边框也没有底色（桌面 `.tool-card`）
  tool: { marginVertical: 2 },
  toolHead: { flexDirection: 'row', alignItems: 'center', gap: 7, paddingHorizontal: 8, paddingVertical: 10, borderRadius: 10 },
  toolName: { fontSize: 13.5, fontWeight: '600' },
  toolSum: { flex: 1, fontSize: 13, fontFamily: MONO_FONT },
  toolBody: { paddingHorizontal: 6, paddingBottom: 6, gap: 6 },
  // 参数 / 结果：桌面的 `.tool-summary` —— 一块 wash 的底、7px 的圆角；失败时左边加一条红边
  block: { fontFamily: MONO_FONT, fontSize: 12.5, lineHeight: 19, padding: 10, borderRadius: 8 },
  blockErr: { borderLeftWidth: 2 },

  // 授权卡 / 提问卡共用一个壳（桌面 `.perm-form` / `.ask-form`：浮起的卡片，头 / 正文 / 动作条）
  card: {
    borderWidth: 1,
    borderRadius: 11,
    marginVertical: 10,
    overflow: 'hidden',
    shadowOpacity: 0.06,
    shadowRadius: 2,
    shadowOffset: { width: 0, height: 1 },
    elevation: 1,
  },
  cardHeadBar: {
    flexDirection: 'row',
    alignItems: 'baseline',
    gap: 8,
    paddingHorizontal: 14,
    paddingTop: 10,
    paddingBottom: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  cardHead: { fontSize: 13, fontWeight: '600' },
  cardBody: { paddingHorizontal: 14, paddingVertical: 12, gap: 14 },
  cardNote: { fontSize: 12.5, paddingHorizontal: 14, paddingBottom: 12 },
  // 命令摊在正文里：等宽、不换行、一行太长就横着滚（桌面 `.perm-preview` 的 white-space: pre）
  cmdScroll: { paddingHorizontal: 14, paddingVertical: 12 },
  cmd: { fontFamily: MONO_FONT, fontSize: 12.5, lineHeight: 19 },
  cardActions: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'flex-end',
    gap: 8,
    paddingHorizontal: 14,
    paddingVertical: 12,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  btnPrimary: { borderRadius: 10, paddingHorizontal: 18, paddingVertical: 12 },
  btnGhost: { borderRadius: 10, borderWidth: 1, paddingHorizontal: 18, paddingVertical: 12 },
  btnFlat: { marginRight: 'auto', paddingHorizontal: 10, paddingVertical: 12 },
  sessionAllowRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
    paddingVertical: 11,
    borderTopWidth: StyleSheet.hairlineWidth,
  },

  question: { fontSize: 15, lineHeight: 22, marginBottom: 4 },
  option: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 13,
    marginTop: 8,
  },
  radio: { width: 19, height: 19, borderRadius: 10, borderWidth: 1.5, alignItems: 'center', justifyContent: 'center' },
  freeInput: { borderWidth: 1, borderRadius: 10, paddingHorizontal: 12, paddingVertical: 12, marginTop: 8 },

  fileCard: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 9,
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 12,
    marginVertical: 8,
  },
  fileName: { fontFamily: MONO_FONT, fontSize: 13 },
  fileMeta: { flex: 1, minWidth: 0 },
  imageMeta: { paddingHorizontal: 10, paddingVertical: 8 },
  uploadThumb: { marginTop: 8, borderRadius: 10, overflow: 'hidden', alignSelf: 'flex-start' },
  uploadThumbImg: { width: 180, height: 180, backgroundColor: 'rgba(0,0,0,0.06)' },
  imageCard: { borderWidth: 1, borderRadius: 10, overflow: 'hidden', marginVertical: 8, maxWidth: 320 },
  thumb: { width: '100%', height: 170 },
  imagePh: { height: 130, alignItems: 'center', justifyContent: 'center' },
});
