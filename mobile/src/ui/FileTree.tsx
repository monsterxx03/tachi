import { Feather } from '@expo/vector-icons';
import { useCallback, useEffect, useMemo, useState, type ComponentProps } from 'react';
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import Animated from 'react-native-reanimated';
import { api, ApiError, type Pairing } from '../api/client';
import type { DirListing, FileDiff, FileNode, WorkspaceChanges, WorkspaceRoots } from '../api/types';
import { useTheme } from '../theme/ThemeContext';
import { TABULAR_NUMS } from '../theme/tokens';
import { diffAbsPath, diffFileStatus, summarizeDiffFiles } from './diffRows';
import { DiffViewer } from './DiffViewer';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { FileViewer } from './FileViewer';
import { previewMimeType } from './fileKind';
import { hapticSelect } from './haptics';

/** 按扩展名挑一枚图标（只是个提示，不决定能不能预览 —— 那是预览接口的事） */
function iconOf(n: FileNode): ComponentProps<typeof Feather>['name'] {
  if (n.isDir) return 'folder';
  const lower = n.name.toLowerCase();
  if (/\.(png|jpe?g|webp|gif|heic)$/.test(lower)) return 'image';
  if (/\.(md|markdown|txt|log)$/.test(lower)) return 'file-text';
  if (/\.(json|ya?ml|toml|go|ts|tsx|js|jsx|css|html|xml|sql|sh|py|rs)$/.test(lower)) return 'code';
  return 'file';
}

function sizeText(n: FileNode): string {
  if (!n.size) return '';
  if (n.size > 1024 * 1024) return `${(n.size / 1048576).toFixed(1)} MB`;
  if (n.size >= 1024) return `${Math.round(n.size / 1024)} KB`;
  return `${n.size} B`;
}

/**
 * 文件树：從会话的工作目录开始，一层一层展开，点文件直接预览。
 *
 * 目录内容是电脑那边按需列的（一层一次请求，不整棵树拉一遍）—— 和桌面文件树同一份逻辑：
 * 路径不在工作目录里会被拒（403），.git 不列，被 gitignore 的只是灰显、不隐藏。
 * 预览用的是已有的受限预览接口（只允许工作目录 / 会话目录里的文件）；关闭预览回到同一个目录。
 */
export function FileTree({
  pairing,
  sessionId,
  onClose,
}: {
  pairing: Pairing;
  sessionId: string;
  onClose: () => void;
}) {
  const { tokens: t } = useTheme();
  const [tab, setTab] = useState<'changes' | 'files'>('changes');
  const [changes, setChanges] = useState<WorkspaceChanges | null>(null);
  const [changesLoading, setChangesLoading] = useState(true);
  const [changesFailed, setChangesFailed] = useState('');
  const [changesTick, setChangesTick] = useState(0);
  const [viewingDiff, setViewingDiff] = useState<FileDiff | null>(null);

  const [roots, setRoots] = useState<WorkspaceRoots | null>(null);
  /** 已经进来的目录路径（最后一个是当前目录）；空 = 停在「工作目录」那一层（多个附加目录时） */
  const [stack, setStack] = useState<string[]>([]);
  const [listing, setListing] = useState<DirListing | null>(null);
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState('');
  const [rootsTick, setRootsTick] = useState(0);
  const [dirTick, setDirTick] = useState(0);
  const [viewing, setViewing] = useState<FileNode | null>(null);

  const current = stack.length > 0 ? stack[stack.length - 1] : '';

  // 拉取当前会话工作区的未提交改动
  useEffect(() => {
    let alive = true;
    setChangesLoading(true);
    setChangesFailed('');
    void api
      .changes(pairing, sessionId)
      .then((r) => {
        if (!alive) return;
        setChanges({ ...r, files: r.files ?? [] });
        setChangesLoading(false);
      })
      .catch((e) => {
        if (!alive) return;
        if (e instanceof ApiError && e.code === 'http_404') {
          setChangesFailed('这台电脑的桌面端还是旧版本，暂不支持查看改动对比');
        } else {
          setChangesFailed(e instanceof Error ? e.message : String(e));
        }
        setChangesLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [pairing, sessionId, changesTick]);

  // 进文件树：先拿工作目录。只有一个（且还在）就直接进去；有多个 / 一个都没有就停在根目录那层
  useEffect(() => {
    let alive = true;
    setLoading(true);
    setFailed('');
    void api
      .workspaceRoots(pairing, sessionId)
      .then((r) => {
        if (!alive) return;
        setRoots(r);
        const live = r.roots.filter((x) => x.exists);
        if (live.length === 1) {
          setStack([live[0].path]);
        } else {
          setStack([]);
          setLoading(false);
        }
      })
      .catch((e) => {
        if (!alive) return;
        setFailed(e instanceof Error ? e.message : String(e));
        setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [pairing, sessionId, rootsTick]);

  // 列当前目录（一层）
  useEffect(() => {
    if (!current) {
      setListing(null);
      return;
    }
    let alive = true;
    setLoading(true);
    setFailed('');
    void api
      .listDir(pairing, sessionId, current)
      .then((r) => {
        if (!alive) return;
        setListing(r);
        setLoading(false);
      })
      .catch((e) => {
        if (!alive) return;
        setListing(null);
        setFailed(e instanceof Error ? e.message : String(e));
        setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [current, pairing, sessionId, dirTick]);

  const liveRoots = roots ? roots.roots.filter((r) => r.exists).length : 0;
  // 返回后还留在文件树里（退到上一级目录）——这时页面不会卸载。
  const staysOpenOnBack =
    tab === 'files' && (stack.length > 1 || (stack.length === 1 && liveRoots > 1));

  const goBack = useCallback(() => {
    if (tab === 'files') {
      if (stack.length > 1) {
        setStack(stack.slice(0, -1));
        return;
      }
      // 从上层的根目录列表进来的（有多个目录）：退回去，不是直接关整页
      if (stack.length === 1 && liveRoots > 1) {
        setStack([]);
        return;
      }
    }
    onClose();
  }, [tab, stack, liveRoots, onClose]);

  // 退到上一级目录时页面不卸载，useEdgeBack 默认会把画面归位；只有真的关掉整页才声明 unmounts。
  const back = useEdgeBack(goBack, { unmounts: !staysOpenOnBack });

  const openDir = useCallback((path: string) => {
    hapticSelect();
    setStack((s) => [...s, path]);
  }, []);

  // 刷新：在改动页重读 git 改动；在文件页重读当前目录
  const refresh = useCallback(() => {
    if (tab === 'changes') {
      setChangesTick((x) => x + 1);
      return;
    }
    if (current) setDirTick((x) => x + 1);
    else setRootsTick((x) => x + 1);
  }, [tab, current]);

  // 这两个对象按离开观看状态才变：每次父组件重渲染都给新对象的话，FileViewer 会跟着重拉文件。
  const viewingFile = useMemo(
    () =>
      viewing
        ? {
            id: viewing.path,
            name: viewing.name,
            mimeType: previewMimeType(viewing.name),
            size: viewing.size ?? 0,
            downloadable: true,
          }
        : null,
    [viewing],
  );
  const viewingSource = useMemo(
    () => (viewing ? api.previewFile(pairing, sessionId, viewing.path) : undefined),
    [viewing, pairing, sessionId],
  );

  const diffSummary = useMemo(
    () => summarizeDiffFiles(changes?.files ?? []),
    [changes],
  );

  if (viewing && viewingFile) {
    return (
      <FileViewer
        pairing={pairing}
        sessionId={sessionId}
        file={viewingFile}
        sourceOverride={viewingSource}
        onClose={() => setViewing(null)}
      />
    );
  }

  if (viewingDiff) {
    const abs = diffAbsPath(viewingDiff, changes?.root);
    const baseName = viewingDiff.path.split('/').pop() || viewingDiff.path;
    return (
      <DiffViewer
        file={viewingDiff}
        onClose={() => setViewingDiff(null)}
        onOpenFull={
          viewingDiff.deleted
            ? undefined
            : () =>
                setViewing({
                  name: baseName,
                  path: abs,
                  isDir: false,
                })
        }
      />
    );
  }

  const dirName = current ? current.split('/').pop() || current : '工作目录';
  const atRoots = stack.length === 0;

  return (
    <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable
          onPress={goBack}
          accessibilityRole="button"
          accessibilityLabel="返回"
          style={({ pressed }) => [styles.hdrBtn, pressed && { backgroundColor: t.wash }]}
        >
          <Feather name="chevron-left" size={24} color={t.dim} />
        </Pressable>
        <View style={styles.headInfo}>
          <Text style={[styles.title, { color: t.title }]} numberOfLines={1}>
            {tab === 'changes' ? '改动与文件' : dirName}
          </Text>
          <Text style={{ color: t.faint, fontSize: 12.5 }} numberOfLines={1}>
            {tab === 'changes'
              ? changes?.root || roots?.primary || '当前会话工作区'
              : current || '这个会话的工作目录'}
          </Text>
        </View>
        <Pressable
          onPress={refresh}
          accessibilityRole="button"
          accessibilityLabel="刷新"
          style={({ pressed }) => [styles.hdrBtn, pressed && { backgroundColor: t.wash }]}
        >
          <Feather name="refresh-cw" size={19} color={t.dim} />
        </Pressable>
      </View>

      <View style={[styles.tabs, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable
          onPress={() => {
            hapticSelect();
            setTab('changes');
          }}
          style={[
            styles.tab,
            {
              borderColor: tab === 'changes' ? t.accentLine : 'transparent',
              backgroundColor: tab === 'changes' ? t.accentSoft : 'transparent',
            },
          ]}
        >
          <Text style={{ color: tab === 'changes' ? t.accent2 : t.faint, fontSize: 13, fontWeight: '500' }}>
            改动{diffSummary.count > 0 ? ` ${diffSummary.count}` : ''}
          </Text>
        </Pressable>
        <Pressable
          onPress={() => {
            hapticSelect();
            setTab('files');
          }}
          style={[
            styles.tab,
            {
              borderColor: tab === 'files' ? t.accentLine : 'transparent',
              backgroundColor: tab === 'files' ? t.accentSoft : 'transparent',
            },
          ]}
        >
          <Text style={{ color: tab === 'files' ? t.accent2 : t.faint, fontSize: 13, fontWeight: '500' }}>
            文件
          </Text>
        </Pressable>
      </View>

      {tab === 'changes' ? (
        <ScrollView contentContainerStyle={styles.body}>
          {changesLoading ? (
            <View style={styles.center}>
              <ActivityIndicator size="small" color={t.faint} />
            </View>
          ) : changesFailed ? (
            <View style={[styles.errBox, { borderColor: t.redLine, backgroundColor: t.redWash }]}>
              <Text style={{ color: t.red, fontSize: 13.5, lineHeight: 20 }}>{changesFailed}</Text>
              <View style={{ flexDirection: 'row', gap: 8 }}>
                <Pressable
                  onPress={refresh}
                  style={({ pressed }) => [styles.retryBtn, { borderColor: t.redLine, opacity: pressed ? 0.6 : 1 }]}
                >
                  <Text style={{ color: t.red, fontSize: 13 }}>重试</Text>
                </Pressable>
                <Pressable
                  onPress={() => {
                    hapticSelect();
                    setTab('files');
                  }}
                  style={({ pressed }) => [styles.retryBtn, { borderColor: t.borderStrong, opacity: pressed ? 0.6 : 1 }]}
                >
                  <Text style={{ color: t.text, fontSize: 13 }}>浏览全部文件</Text>
                </Pressable>
              </View>
            </View>
          ) : diffSummary.count === 0 ? (
            <View style={styles.emptyChanges}>
              <Text style={[styles.note, { color: t.faint }]}>
                {changes?.note || '当前没有未提交的改动'}
              </Text>
              <Pressable
                onPress={() => {
                  hapticSelect();
                  setTab('files');
                }}
                style={({ pressed }) => [
                  styles.browseAllBtn,
                  { borderColor: t.borderStrong, backgroundColor: pressed ? t.wash : t.panel },
                ]}
              >
                <Feather name="folder" size={15} color={t.accent2} />
                <Text style={{ color: t.accent2, fontSize: 13.5, fontWeight: '500' }}>浏览全部文件</Text>
              </Pressable>
            </View>
          ) : (
            <>
              <View style={[styles.summaryBar, { backgroundColor: t.panel, borderColor: t.border }]}>
                <Text style={{ color: t.dim, fontSize: 12.5, flex: 1 }}>
                  共 {diffSummary.count} 个文件有改动
                </Text>
                <View style={styles.statPair}>
                  {diffSummary.added > 0 ? (
                    <Text style={[{ color: t.green, fontSize: 12.5, fontWeight: '600' }, TABULAR_NUMS]}>
                      +{diffSummary.added}
                    </Text>
                  ) : null}
                  {diffSummary.removed > 0 ? (
                    <Text style={[{ color: t.red, fontSize: 12.5, fontWeight: '600' }, TABULAR_NUMS]}>
                      -{diffSummary.removed}
                    </Text>
                  ) : null}
                </View>
              </View>
              {changes?.note ? (
                <Text style={{ color: t.faint, fontSize: 12, paddingHorizontal: 10, paddingBottom: 6 }}>
                  {changes.note}
                </Text>
              ) : null}
              {(changes?.files ?? []).map((f) => {
                const st = diffFileStatus(f);
                const badgeBg =
                  st.tone === 'green'
                    ? t.greenWash
                    : st.tone === 'red'
                      ? t.redWash
                      : st.tone === 'amber'
                        ? t.amberWash
                        : t.accentSoft;
                const badgeFg =
                  st.tone === 'green'
                    ? t.green
                    : st.tone === 'red'
                      ? t.red
                      : st.tone === 'amber'
                        ? t.amber
                        : t.accent2;
                const slash = f.path.lastIndexOf('/');
                const fileName = slash >= 0 ? f.path.slice(slash + 1) : f.path;
                const dirPart = slash >= 0 ? f.path.slice(0, slash) : '';
                return (
                  <Pressable
                    key={`${f.root ?? ''}:${f.path}`}
                    onPress={() => {
                      hapticSelect();
                      setViewingDiff(f);
                    }}
                    style={({ pressed }) => [styles.row, pressed && { backgroundColor: t.wash }]}
                  >
                    <View style={[styles.statusBadge, { backgroundColor: badgeBg }]}>
                      <Text style={{ color: badgeFg, fontSize: 11.5, fontWeight: '700' }}>{st.short}</Text>
                    </View>
                    <View style={styles.rowMain}>
                      <Text style={[styles.rowName, { color: t.text }]} numberOfLines={1}>
                        {fileName}
                      </Text>
                      {dirPart || f.rootLabel ? (
                        <Text style={{ color: t.faint, fontSize: 12 }} numberOfLines={1} ellipsizeMode="head">
                          {f.rootLabel ? `${f.rootLabel}${dirPart ? ` / ${dirPart}` : ''}` : dirPart}
                        </Text>
                      ) : null}
                    </View>
                    {f.binary ? (
                      <Text style={{ color: t.faint, fontSize: 11.5 }}>二进制</Text>
                    ) : (
                      <View style={styles.statPair}>
                        {f.added > 0 ? (
                          <Text style={[{ color: t.green, fontSize: 12, fontWeight: '600' }, TABULAR_NUMS]}>
                            +{f.added}
                          </Text>
                        ) : null}
                        {f.removed > 0 ? (
                          <Text style={[{ color: t.red, fontSize: 12, fontWeight: '600' }, TABULAR_NUMS]}>
                            -{f.removed}
                          </Text>
                        ) : null}
                      </View>
                    )}
                    <Feather name="chevron-right" size={16} color={t.faint} />
                  </Pressable>
                );
              })}
            </>
          )}
        </ScrollView>
      ) : (
      <ScrollView contentContainerStyle={styles.body}>
        {loading ? (
          <View style={styles.center}>
            <ActivityIndicator size="small" color={t.faint} />
          </View>
        ) : failed ? (
          <View style={[styles.errBox, { borderColor: t.redLine, backgroundColor: t.redWash }]}>
            <Text style={{ color: t.red, fontSize: 13.5, lineHeight: 20 }}>{failed}</Text>
            <Pressable
              onPress={refresh}
              style={({ pressed }) => [styles.retryBtn, { borderColor: t.redLine, opacity: pressed ? 0.6 : 1 }]}
            >
              <Text style={{ color: t.red, fontSize: 13.5 }}>重试</Text>
            </Pressable>
          </View>
        ) : atRoots ? (
          <>
            {(roots?.roots ?? []).map((r) => {
              const name = r.label || r.path.split('/').pop() || r.path;
              return (
                <Pressable
                  key={r.path}
                  disabled={!r.exists}
                  onPress={() => openDir(r.path)}
                  style={({ pressed }) => [styles.row, pressed && { backgroundColor: t.wash }]}
                >
                  <Feather name="folder" size={20} color={r.exists ? t.accent2 : t.faint} />
                  <View style={styles.rowMain}>
                    <Text
                      style={[styles.rowName, { color: r.exists ? t.text : t.faint }]}
                      numberOfLines={1}
                    >
                      {name}
                    </Text>
                    <Text style={{ color: t.faint, fontSize: 12.5 }} numberOfLines={1}>
                      {r.exists ? r.path : `${r.path} · 已不存在`}
                    </Text>
                  </View>
                  {r.exists ? <Feather name="chevron-right" size={18} color={t.faint} /> : null}
                </Pressable>
              );
            })}
            {roots && roots.roots.length === 0 ? (
              <Text style={[styles.note, { color: t.faint }]}>这个会话还没有工作目录</Text>
            ) : null}
          </>
        ) : listing?.error ? (
          <View style={[styles.errBox, { borderColor: t.amberLine, backgroundColor: t.amberWash }]}>
            <Text style={{ color: t.amber, fontSize: 13.5, lineHeight: 20 }}>{listing.error}</Text>
          </View>
        ) : listing && listing.entries.length === 0 ? (
          <Text style={[styles.note, { color: t.faint }]}>这个文件夹是空的</Text>
        ) : (
          <>
            {(listing?.entries ?? []).map((n) => (
              <Pressable
                key={n.path}
                onPress={() => {
                  if (n.isDir) openDir(n.path);
                  else {
                    hapticSelect();
                    setViewing(n);
                  }
                }}
                style={({ pressed }) => [styles.row, pressed && { backgroundColor: t.wash }]}
              >
                <Feather
                  name={iconOf(n)}
                  size={20}
                  color={n.isDir ? t.accent2 : n.ignored ? t.faint : t.dim}
                />
                <Text
                  style={[
                    styles.rowName,
                    { color: n.isDir ? t.text : n.ignored ? t.faint : t.text, flex: 1 },
                  ]}
                  numberOfLines={1}
                >
                  {n.name}
                  {n.link ? ' ↗' : ''}
                </Text>
                {n.isDir ? (
                  <Feather name="chevron-right" size={18} color={t.faint} />
                ) : (
                  <Text style={{ color: t.faint, fontSize: 12.5 }}>{sizeText(n)}</Text>
                )}
              </Pressable>
            ))}
            {listing?.truncated ? (
              <Text style={[styles.note, { color: t.faint }]}>
                另有 {Math.max(0, listing.total - listing.entries.length)} 项未显示
              </Text>
            ) : null}
          </>
        )}
      </ScrollView>
      )}
      <EdgeBackZone gesture={back.gesture} />
    </Animated.View>
  );
}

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
  hdrBtn: { width: 44, height: 44, borderRadius: 12, alignItems: 'center', justifyContent: 'center' },
  headInfo: { flex: 1, minWidth: 0, paddingHorizontal: 4 },
  title: { fontSize: 16, fontWeight: '600' },
  tabs: {
    flexDirection: 'row',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  tab: {
    paddingHorizontal: 14,
    paddingVertical: 6,
    borderRadius: 8,
    borderWidth: 1,
  },
  body: { paddingVertical: 8, paddingHorizontal: 8 },
  summaryBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 10,
    marginHorizontal: 4,
    marginBottom: 6,
  },
  statPair: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  statusBadge: {
    width: 24,
    height: 24,
    borderRadius: 6,
    alignItems: 'center',
    justifyContent: 'center',
  },
  emptyChanges: { alignItems: 'center', paddingVertical: 28, gap: 12 },
  browseAllBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 14,
    paddingVertical: 9,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 12,
    minHeight: 54,
    paddingHorizontal: 10,
    paddingVertical: 10,
    borderRadius: 12,
  },
  rowMain: { flex: 1, minWidth: 0 },
  rowName: { fontSize: 15.5 },
  note: { fontSize: 13.5, textAlign: 'center', paddingVertical: 20 },
  center: { paddingVertical: 30, alignItems: 'center' },
  errBox: {
    borderWidth: 1,
    borderRadius: 12,
    padding: 14,
    margin: 8,
    gap: 10,
  },
  retryBtn: {
    alignSelf: 'flex-start',
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 14,
    paddingVertical: 8,
  },
});
