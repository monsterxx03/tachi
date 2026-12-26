import { Feather } from '@expo/vector-icons';
import { useEffect, useRef, useState } from 'react';
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import type { Device } from '../api/storage';
import { deviceKey, loadNewSessionPrefs, saveNewSessionPrefs } from '../api/storage';
import type { BrowseDirResult, ProjectRef } from '../api/types';
import Animated from 'react-native-reanimated';
import { useTheme } from '../theme/ThemeContext';
import { DirPicker } from './DirPicker';
import { EdgeBackZone, useEdgeBack } from './edgeBack';
import { hapticLight, hapticSelect } from './haptics';
import { machineColor } from './machineColor';
import { type ProjectFilter, resolveProjectIdForList } from './projectFilter';

/**
 * 新建一段对话。项目是可选的；选择「无项目」时可以改工作目录 —— 手机上没有文件选择器，
 * 所以这里就是一个文本框，`~` 由电脑那边展开成它的主目录。留空就是 `~/workspace`。
 */
export function NewSession({
  devices,
  initialDeviceKey,
  initialProject,
  projectsByKey,
  createdProject,
  reachable,
  loadProjects,
  browseDirs,
  busy,
  onClose,
  onNewProject,
  onCreate,
}: {
  devices: Device[];
  /** 会话列表当前已选中的机器 tab（或唯一拥有所选项目的机器）的 deviceKey；非空时优先默认选中这台，不被上次记忆覆盖 */
  initialDeviceKey?: string | null;
  /** 会话列表当前已选中的项目筛选；非空时优先按它预选，不被上次记忆覆盖 */
  initialProject?: ProjectFilter;
  /** 已读好的各机器项目列表，用于首帧直出所选项目，避免闪回「无项目」 */
  projectsByKey?: Record<string, ProjectRef[]>;
  /** 刚从「新建项目」返回时带回来的新项目，自动合入列表并选中 */
  createdProject?: { seq: number; deviceKey: string; project: ProjectRef } | null;
  /** 这一轮读到没有（键是 deviceKey）：连不上的那台仍然可以选，只是先说一声 */
  reachable: Record<string, boolean>;
  /** 某一台上能挑的项目（项目属于那台机器，不是这台手机的） */
  loadProjects: (deviceIndex: number) => Promise<ProjectRef[]>;
  /** 浏览指定电脑上的文件夹 */
  browseDirs?: (deviceIndex: number, path?: string) => Promise<BrowseDirResult>;
  busy: boolean;
  onClose: () => void;
  onNewProject?: (deviceKey: string | null) => void;
  onCreate: (deviceIndex: number, opts: { projectId?: string; workingDir?: string }) => void;
}) {
  const { tokens: t, isDark } = useTheme();
  const back = useEdgeBack(onClose, { unmounts: true });
  const pinnedIndex = initialDeviceKey
    ? devices.findIndex((d) => deviceKey(d) === initialDeviceKey)
    : -1;
  // 会话列表已选中某台机器 tab 时直接默认选它；否则只有一台电脑时默认选中，多台再按上次记忆回填
  const initDeviceIndex = pinnedIndex >= 0 ? pinnedIndex : devices.length === 1 ? 0 : null;
  const initDeviceKey =
    initDeviceIndex != null && devices[initDeviceIndex] ? deviceKey(devices[initDeviceIndex]) : '';
  const initSeededProjects =
    initDeviceKey && projectsByKey?.[initDeviceKey]?.length ? projectsByKey[initDeviceKey] : [];

  const [deviceIndex, setDeviceIndex] = useState<number | null>(initDeviceIndex);
  const deviceIndexRef = useRef<number | null>(deviceIndex);
  deviceIndexRef.current = deviceIndex;
  const [projects, setProjects] = useState<ProjectRef[]>(initSeededProjects);
  const projectsRef = useRef<ProjectRef[]>(projects);
  projectsRef.current = projects;
  const projectsDeviceRef = useRef<string>(initSeededProjects.length > 0 ? initDeviceKey : '');
  const userPickedDeviceRef = useRef(false);
  const userPickedProjectRef = useRef(false);
  const userEditedDirRef = useRef(false);
  const handledCreatedSeqRef = useRef(0);
  const pendingCreatedRef = useRef<{ deviceKey: string; project: ProjectRef } | null>(null);
  const [loadingProjects, setLoadingProjects] = useState(false);
  // '' = 无项目（普通会话），否则就是项目 id
  const [projectId, setProjectId] = useState<string>(() =>
    initDeviceKey && initSeededProjects.length > 0
      ? resolveProjectIdForList(initSeededProjects, initDeviceKey, initialProject, null)
      : '',
  );
  const [workingDir, setWorkingDir] = useState('~/workspace');
  const [browsingDir, setBrowsingDir] = useState(false);
  // 上次建会话选的那一套（机器、项目、目录）直接带回来：每次重选太啰嗦。项目要等它那台
  // 电脑的项目列表读回来才认得，先搁在 ref 里，列表到了再挑。
  const restoreProjectRef = useRef<{ device: string; projectId: string } | null>(null);
  const restoredRef = useRef(false);
  useEffect(() => {
    if (restoredRef.current) return;
    let dead = false;
    void loadNewSessionPrefs().then((prefs) => {
      if (dead || restoredRef.current) return;
      restoredRef.current = true;
      if (!prefs) return;
      const hasInitialProject = initialProject != null;
      if (pinnedIndex >= 0) {
        // 已按当前机器 tab 锁定初始机器：只在「上次记忆也是同一台」时回填目录（及未选项目时的项目），不切走机器
        const pinned = devices[pinnedIndex];
        if (!pinned || deviceKey(pinned) !== prefs.device) return;
        if (!userEditedDirRef.current) setWorkingDir(prefs.workingDir);
        if (!hasInitialProject && prefs.projectId && !userPickedProjectRef.current) {
          const restore = { device: prefs.device, projectId: prefs.projectId };
          if (projectsDeviceRef.current === prefs.device && projectsRef.current.length > 0) {
            const id = resolveProjectIdForList(projectsRef.current, prefs.device, initialProject, restore);
            if (id) setProjectId(id);
          } else {
            restoreProjectRef.current = restore;
          }
        }
        return;
      }
      if (userPickedDeviceRef.current) return;
      const idx = devices.findIndex((d) => deviceKey(d) === prefs.device);
      if (idx < 0) return;
      setDeviceIndex(idx);
      if (!userEditedDirRef.current) setWorkingDir(prefs.workingDir);
      if (!hasInitialProject && prefs.projectId && !userPickedProjectRef.current) {
        const restore = { device: prefs.device, projectId: prefs.projectId };
        if (
          deviceIndexRef.current === idx &&
          projectsDeviceRef.current === prefs.device &&
          projectsRef.current.length > 0
        ) {
          const id = resolveProjectIdForList(projectsRef.current, prefs.device, initialProject, restore);
          if (id) setProjectId(id);
        } else {
          restoreProjectRef.current = restore;
        }
      }
    });
    return () => {
      dead = true;
    };
  }, [devices, pinnedIndex, initialProject]);

  const pick = (id: string) => {
    hapticSelect();
    userPickedProjectRef.current = true;
    setProjectId(id);
  };

  // 刚从「新建项目」返回时，自动切到那台电脑并选中新建好的项目
  useEffect(() => {
    if (!createdProject || createdProject.seq === handledCreatedSeqRef.current) return;
    handledCreatedSeqRef.current = createdProject.seq;
    const idx = devices.findIndex((d) => deviceKey(d) === createdProject.deviceKey);
    if (idx < 0) return;
    userPickedDeviceRef.current = true;
    userPickedProjectRef.current = true;
    if (deviceIndexRef.current === idx) {
      setProjects((prev) => [
        createdProject.project,
        ...prev.filter((p) => p.id !== createdProject.project.id),
      ]);
      projectsDeviceRef.current = createdProject.deviceKey;
      setProjectId(createdProject.project.id);
    } else {
      pendingCreatedRef.current = {
        deviceKey: createdProject.deviceKey,
        project: createdProject.project,
      };
      setDeviceIndex(idx);
    }
  }, [createdProject, devices]);

  // 换了一台电脑，项目列表也换了 —— 拿着上一台的项目 id 去建，在那边根本不存在
  useEffect(() => {
    if (deviceIndex == null) return;
    let dead = false;
    const dev = devices[deviceIndex];
    const devKey = dev ? deviceKey(dev) : '';
    const pendingCreated =
      pendingCreatedRef.current && pendingCreatedRef.current.deviceKey === devKey
        ? pendingCreatedRef.current.project
        : null;
    if (pendingCreated) pendingCreatedRef.current = null;
    const hasSeededForDevice = Boolean(
      devKey && projectsDeviceRef.current === devKey && projectsRef.current.length > 0,
    );
    if (pendingCreated) {
      setProjects([pendingCreated]);
      projectsDeviceRef.current = devKey;
      setProjectId(pendingCreated.id);
    } else if (!hasSeededForDevice) {
      setProjects([]);
      projectsDeviceRef.current = '';
      setProjectId('');
    }
    setLoadingProjects(!hasSeededForDevice && !pendingCreated);
    void loadProjects(deviceIndex)
      .then((list) => {
        if (dead) return;
        const merged =
          pendingCreated && !list.some((p) => p.id === pendingCreated.id)
            ? [pendingCreated, ...list]
            : list;
        setProjects(merged);
        projectsDeviceRef.current = devKey;
        const restore = restoreProjectRef.current;
        restoreProjectRef.current = null;
        if (pendingCreated) {
          setProjectId(pendingCreated.id);
        } else if (!userPickedProjectRef.current && devKey) {
          const nextId = resolveProjectIdForList(merged, devKey, initialProject, restore);
          if (nextId || !hasSeededForDevice) {
            setProjectId(nextId);
          } else {
            // 已经预填过项目时，刷新列表后若原项目不可用则回退到「无项目」
            setProjectId((cur) => (cur && merged.some((p) => p.id === cur && p.runnable) ? cur : ''));
          }
        }
      })
      .finally(() => {
        if (!dead) setLoadingProjects(false);
      });
    return () => {
      dead = true;
    };
  }, [deviceIndex, devices, loadProjects, initialProject]);

  return (
      <Animated.View style={[styles.root, { backgroundColor: t.bg }, back.style]}>
      <View style={[styles.header, { borderBottomColor: t.border, backgroundColor: t.bgTop }]}>
        <Pressable onPress={onClose} style={({ pressed }) => [styles.back, pressed && { backgroundColor: t.wash }]}>
          <Feather name="chevron-left" size={22} color={t.dim} />
        </Pressable>
        <Text style={[styles.title, { color: t.title }]}>新建会话</Text>
      </View>

      <ScrollView contentContainerStyle={styles.body} keyboardShouldPersistTaps="handled">
        <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <Text style={[styles.cardTitle, { color: t.text }]}>建在哪台</Text>
          {devices.map((d, i) => {
            const dead = reachable[deviceKey(d)] === false;
            return (
              <Row
                key={deviceKey(d)}
                dot={machineColor(deviceKey(d), isDark)}
                label={d.label || d.baseUrl}
                hint={dead ? '现在连不上，建的时候要它在线' : d.baseUrl.replace(/^https?:\/\//, '')}
                on={deviceIndex === i}
                onPress={() => {
                  hapticSelect();
                  userPickedDeviceRef.current = true;
                  if (deviceIndex === i) return;
                  setDeviceIndex(i);
                  // 换机器时把「无项目 + 默认目录」重置一次，避免把上一台的输入带过去
                  userEditedDirRef.current = false;
                  setWorkingDir('~/workspace');
                }}
                t={t}
              />
            );
          })}
        </View>

        {deviceIndex == null ? (
          <Text style={[styles.hint, { color: t.faint, textAlign: 'center' }]}>
            先选一台电脑，再挑项目或工作目录。
          </Text>
        ) : (
          <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
          <View style={styles.cardHeaderRow}>
            <Text style={[styles.cardTitle, { color: t.text }]}>项目</Text>
            {onNewProject ? (
              <Pressable
                onPress={() => {
                  hapticSelect();
                  const dev = devices[deviceIndex];
                  onNewProject(dev ? deviceKey(dev) : null);
                }}
                style={({ pressed }) => [styles.cardAction, pressed && { backgroundColor: t.wash }]}
              >
                <Feather name="plus" size={13} color={t.accent2} />
                <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '500' }}>新建项目</Text>
              </Pressable>
            ) : null}
          </View>
          <Row
            label="无项目"
            hint="自己指定一个工作目录"
            on={projectId === ''}
            onPress={() => pick('')}
            t={t}
          />
          {projects.map((p) => (
            <Row
              key={p.id}
              label={p.name}
              hint={p.runnable ? p.primary : `目录不在了：${p.primary}`}
              on={projectId === p.id}
              disabled={!p.runnable}
              onPress={() => pick(p.id)}
              t={t}
            />
          ))}
          <Text style={[styles.hint, { color: t.faint }]}>
            项目会带来它的工作目录与附加目录，和电脑上新建一个绑定项目的会话一样。
          </Text>
          {loadingProjects ? (
            <Text style={[styles.hint, { color: t.faint }]}>正在读这台电脑上的项目…</Text>
          ) : null}
        </View>
        )}

        {deviceIndex != null && projectId === '' ? (
          <View style={[styles.card, { borderColor: t.border, backgroundColor: t.panel }]}>
            <View style={styles.cardHeaderRow}>
              <Text style={[styles.cardTitle, { color: t.text }]}>工作目录</Text>
              {browseDirs ? (
                <Pressable
                  onPress={() => {
                    hapticSelect();
                    setBrowsingDir(true);
                  }}
                  style={({ pressed }) => [styles.cardAction, pressed && { backgroundColor: t.wash }]}
                >
                  <Feather name="folder" size={13} color={t.accent2} />
                  <Text style={{ color: t.accent2, fontSize: 12.5, fontWeight: '500' }}>浏览文件夹</Text>
                </Pressable>
              ) : null}
            </View>
            <TextInput
              value={workingDir}
              onChangeText={(text) => {
                userEditedDirRef.current = true;
                setWorkingDir(text);
              }}
              autoCapitalize="none"
              autoCorrect={false}
              placeholder="~/workspace"
              placeholderTextColor={t.faint}
              style={[styles.input, { backgroundColor: t.inputBg, borderColor: t.border, color: t.text }]}
            />
            <Text style={[styles.hint, { color: t.faint }]}>
              可点「浏览文件夹」挑选，留空默认 ~/workspace；目录不存在会自动建出来。
            </Text>
          </View>
        ) : null}

        <Pressable
          disabled={busy || deviceIndex == null}
          onPress={() => {
            if (deviceIndex == null) return;
            hapticLight();
            const dev = devices[deviceIndex];
            if (dev) {
              void saveNewSessionPrefs({
                device: deviceKey(dev),
                projectId,
                workingDir: workingDir.trim() || '~/workspace',
              });
            }
            onCreate(
              deviceIndex,
              projectId === '' ? { workingDir: workingDir.trim() } : { projectId },
            );
          }}
          style={({ pressed }) => [
            styles.btn,
            {
              // 填充上压白字：桌面一律用 --accent-strong，按下去再深一档（--accent-strong-hover）
              backgroundColor: pressed ? t.accentHover : t.accentStrong,
              opacity: busy || deviceIndex == null ? 0.5 : 1,
            },
          ]}
        >
          {busy ? (
            <ActivityIndicator color={t.onAccent} size="small" />
          ) : (
            <Text style={{ color: t.onAccent, fontSize: 14, fontWeight: '600' }}>创建</Text>
          )}
        </Pressable>

        <Text style={[styles.hint, { color: t.faint, textAlign: 'center' }]}>
          会话建在电脑上，电脑也能看到它。
        </Text>
      </ScrollView>
        <EdgeBackZone gesture={back.gesture} />
        {browseDirs && deviceIndex != null ? (
          <DirPicker
            visible={browsingDir}
            title="选择工作目录"
            machineLabel={devices[deviceIndex]?.label || devices[deviceIndex]?.baseUrl}
            initialPath={workingDir}
            allowWideRoot
            browseDirs={(path) => browseDirs(deviceIndex, path)}
            onClose={() => setBrowsingDir(false)}
            onSelect={(selected) => {
              userEditedDirRef.current = true;
              setWorkingDir(selected);
              setBrowsingDir(false);
            }}
          />
        ) : null}
      </Animated.View>
  );
}

function Row({
  label,
  hint,
  dot,
  on,
  disabled,
  onPress,
  t,
}: {
  label: string;
  hint?: string;
  /** 机器身份色的小圆点（只有「建在哪台」那几行有） */
  dot?: string;
  on: boolean;
  disabled?: boolean;
  onPress: () => void;
  t: ReturnType<typeof useTheme>['tokens'];
}) {
  return (
    <Pressable
      disabled={disabled}
      onPress={onPress}
      style={[
        styles.row,
        {
          borderColor: on ? t.accentLine : t.border,
          backgroundColor: on ? t.accentSoft : 'transparent',
          opacity: disabled ? 0.5 : 1,
        },
      ]}
    >
      <View style={{ flex: 1, minWidth: 0 }}>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
          {dot ? <View style={{ width: 7, height: 7, borderRadius: 3.5, backgroundColor: dot }} /> : null}
          <Text style={{ color: t.text, fontSize: 13.5 }}>{label}</Text>
        </View>
        {hint ? (
          <Text style={{ color: t.faint, fontSize: 11.5, marginTop: 2 }} numberOfLines={1}>
            {hint}
          </Text>
        ) : null}
      </View>
      {on ? <Feather name="check" size={14} color={t.accent2} /> : null}
    </Pressable>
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
  title: { fontSize: 15, fontWeight: '600' },
  body: { padding: 16, gap: 12 },
  card: { borderWidth: 1, borderRadius: 11, padding: 13 },
  cardHeaderRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  cardTitle: { fontSize: 13.5, fontWeight: '600' },
  cardAction: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: 6,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    borderWidth: 1,
    borderRadius: 7,
    paddingHorizontal: 12,
    paddingVertical: 11,
    marginTop: 8,
  },
  input: { borderWidth: 1, borderRadius: 7, paddingHorizontal: 12, paddingVertical: 11, fontSize: 14, marginTop: 10 },
  hint: { fontSize: 11.5, lineHeight: 17, marginTop: 8 },
  btn: { borderRadius: 9, paddingVertical: 14, alignItems: 'center' },
});
