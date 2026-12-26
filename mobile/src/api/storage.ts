import { Platform } from 'react-native';
import * as SecureStore from 'expo-secure-store';
import type { Pairing } from './client';
import { hostOf } from './label';

/**
 * 配对信息（地址 + 令牌）存在哪。
 *
 * 一台手机可以同时记住几台电脑（家里 / 公司各一台），但**同时只连一台**：桌面进程是会话的
 * 宿主，两台各有一份会话，混着显示没有意义。所以这里是「列表 + 一个当前项」。
 *
 * 手机上是系统的钥匙串；跑在 web 目标上时退化成 localStorage —— 这层适配是
 * 「界面要能跑在浏览器里」的代价，也是它成立的前提（agent 靠那条路自己看界面）。
 */
const KEY = 'tachi.devices';
/** 单台时代的键：读到就迁进列表，然后删掉（否则每次启动都会多出一条） */
const LEGACY_KEY = 'tachi.pairing';
/** 外观偏好（system / light / dark） */
const THEME_KEY = 'tachi.theme';
/** 终端字号偏好 */
const TERM_FONT_KEY = 'tachi.termFont';
/** 内嵌 tailnet：开关、授权 key（凭据，和配对令牌一样进钥匙串）、设备名 */
const TAILNET_KEY = 'tachi.tailnet';
/** 平板分栏偏好：左栏宽度、有没有收起 */
const SIDEBAR_KEY = 'tachi.sidebar';
/** 新建会话上次选的机器、项目、目录 —— 下次打开直接带回来 */
const NEW_SESSION_KEY = 'tachi.newSession';
/** 会话列表上次选中的电脑与项目筛选 —— 重开 App 直接回到上次停的地方 */
const LIST_FILTER_KEY = 'tachi.listFilter';

export interface TailnetPrefs {
  enabled: boolean;
  authKey: string;
  hostname: string;
  /** Android 专属：是否开启通知栏常驻，让锁屏期间也保持连接 */
  keepAlive?: boolean;
}

export interface Device extends Pairing {
  /** 给人看的名字：配对时取那台机器自报的名字，之后可以在设置页改（只存在这台手机上） */
  label: string;
  /**
   * /v1/ping 报上来的机器名，原名留着。
   *
   * 改名之后仍然要它：清空输入时回到的默认值就是它，排查「这条是哪台机器」也靠它。老服务端
   * 没有这个字段（协议后加的），所以是可选的。
   */
  hostname?: string;
  /**
   * 读者自己加 / 改过的地址（详情页那一页）。服务端每次 ping 都会重报一份地址表，
   * 合并时要把这一份带上，否则手改的地址会被冲掉 —— 见 `api/deviceUrls.ts`。
   */
  custom?: string[];
  /** 读者删掉的服务端地址：下次 ping 还会报上来，靠它挡着 */
  hidden?: string[];
}

/**
 * 一台电脑在这台手机上的稳定键。
 *
 * 用它而不是 devices 的下标：删掉前面一台，下面的全都会挪位置，而缓存、深链、正在读的
 * 那一段都还指着一个具体的人。deviceId 是那台机器自己生成、不随名字和地址变的那个值；
 * 老配对还没有它（协议后加的），退回到令牌 —— 令牌在重新配对之前也是稳定的。
 */
export function deviceKey(d: { deviceId?: string; token: string }): string {
  return d.deviceId || d.token;
}

export interface DeviceBook {
  devices: Device[];
  /** 当前那一台在 devices 里的下标；列表空时无意义 */
  active: number;
}

const EMPTY: DeviceBook = { devices: [], active: 0 };

export async function loadDevices(): Promise<DeviceBook> {
  try {
    const raw = await readRaw(KEY);
    if (raw) {
      const book = JSON.parse(raw) as DeviceBook;
      const devices = (book.devices ?? []).filter((d) => d && d.baseUrl && d.token);
      const active = Math.min(Math.max(book.active ?? 0, 0), Math.max(devices.length - 1, 0));
      if (devices.length > 0) return { devices, active };
    }
    const legacy = await readRaw(LEGACY_KEY);
    if (!legacy) return EMPTY;
    const p = JSON.parse(legacy) as Pairing;
    if (!p?.baseUrl || !p?.token) return EMPTY;
    const migrated: DeviceBook = { devices: [{ ...p, label: hostOf(p.baseUrl) }], active: 0 };
    // 迁移写失败也不要紧：下次启动会再迁一遍，结果一样
    await saveDevices(migrated.devices, migrated.active);
    await removeRaw(LEGACY_KEY);
    return migrated;
  } catch {
    return EMPTY;
  }
}

export async function saveDevices(devices: Device[], active: number): Promise<void> {
  if (devices.length === 0) {
    await removeRaw(KEY);
    return;
  }
  await writeRaw(KEY, JSON.stringify({ devices, active }));
}

export async function loadThemeMode(): Promise<'system' | 'light' | 'dark'> {
  const raw = await readRaw(THEME_KEY);
  if (raw === 'light' || raw === 'dark' || raw === 'system') return raw;
  return 'system';
}

export async function saveThemeMode(mode: 'system' | 'light' | 'dark'): Promise<void> {
  try {
    await writeRaw(THEME_KEY, mode);
  } catch {
    // 忽略存储异常
  }
}

export async function loadTailnetPrefs(): Promise<TailnetPrefs | null> {
  const raw = await readRaw(TAILNET_KEY);
  if (!raw) return null;
  try {
    const p = JSON.parse(raw) as Partial<TailnetPrefs>;
    return {
      enabled: !!p.enabled,
      authKey: typeof p.authKey === 'string' ? p.authKey : '',
      hostname: typeof p.hostname === 'string' ? p.hostname : '',
      keepAlive: !!p.keepAlive,
    };
  } catch {
    return null;
  }
}

export async function saveTailnetPrefs(p: TailnetPrefs): Promise<void> {
  try {
    await writeRaw(TAILNET_KEY, JSON.stringify(p));
  } catch {
    // 写不进去只是下次要重新填 key，不影响已经连上的节点
  }
}

export interface SidebarPrefs {
  /** 左栏宽度（dp） */
  width: number;
  collapsed: boolean;
}

export async function loadSidebarPrefs(): Promise<SidebarPrefs | null> {
  const raw = await readRaw(SIDEBAR_KEY);
  if (!raw) return null;
  try {
    const p = JSON.parse(raw) as Partial<SidebarPrefs>;
    const width = Number(p.width);
    if (!Number.isFinite(width)) return null;
    return { width, collapsed: !!p.collapsed };
  } catch {
    return null;
  }
}

export async function saveSidebarPrefs(p: SidebarPrefs): Promise<void> {
  try {
    await writeRaw(SIDEBAR_KEY, JSON.stringify(p));
  } catch {
    // 记不住只是下次回到默认宽度
  }
}

export interface NewSessionPrefs {
  /** 那台电脑的 deviceKey（不是设备簿的下标 —— 下标会变） */
  device: string;
  projectId: string;
  workingDir: string;
}

export async function loadNewSessionPrefs(): Promise<NewSessionPrefs | null> {
  const raw = await readRaw(NEW_SESSION_KEY);
  if (!raw) return null;
  try {
    const p = JSON.parse(raw) as Partial<NewSessionPrefs>;
    if (typeof p.device !== 'string' || !p.device) return null;
    return {
      device: p.device,
      projectId: typeof p.projectId === 'string' ? p.projectId : '',
      workingDir: typeof p.workingDir === 'string' && p.workingDir ? p.workingDir : '~/workspace',
    };
  } catch {
    return null;
  }
}

export async function saveNewSessionPrefs(p: NewSessionPrefs): Promise<void> {
  try {
    await writeRaw(NEW_SESSION_KEY, JSON.stringify(p));
  } catch {
    // 记不住只是下次要重新选
  }
}

export type SavedProjectFilter = null | { kind: 'project'; name: string } | { kind: 'none' };

export interface ListFilterPrefs {
  device: string | null;
  project: SavedProjectFilter;
}

export async function loadListFilterPrefs(): Promise<ListFilterPrefs | null> {
  const raw = await readRaw(LIST_FILTER_KEY);
  if (!raw) return null;
  try {
    const p = JSON.parse(raw) as Partial<ListFilterPrefs>;
    const device = typeof p.device === 'string' && p.device ? p.device : null;
    let project: SavedProjectFilter = null;
    if (p.project && typeof p.project === 'object') {
      if (p.project.kind === 'none') {
        project = { kind: 'none' };
      } else if (p.project.kind === 'project' && typeof p.project.name === 'string' && p.project.name.trim()) {
        project = { kind: 'project', name: p.project.name.trim() };
      }
    }
    return { device, project };
  } catch {
    return null;
  }
}

export async function saveListFilterPrefs(p: ListFilterPrefs): Promise<void> {
  try {
    await writeRaw(LIST_FILTER_KEY, JSON.stringify(p));
  } catch {
    // 记不住只是下次回到「所有对话」
  }
}

export async function loadTerminalFontSize(): Promise<number | null> {
  const raw = await readRaw(TERM_FONT_KEY);
  if (!raw) return null;
  const n = Number(raw);
  return Number.isFinite(n) && n >= 9 && n <= 18 ? Math.round(n) : null;
}

export async function saveTerminalFontSize(size: number): Promise<void> {
  try {
    await writeRaw(TERM_FONT_KEY, String(Math.round(size)));
  } catch {
    // 忽略存储异常
  }
}

async function readRaw(key: string): Promise<string | null> {
  if (Platform.OS === 'web') return readWebStorage(key);
  try {
    return await SecureStore.getItemAsync(key);
  } catch {
    return null;
  }
}

async function writeRaw(key: string, raw: string): Promise<void> {
  if (Platform.OS === 'web') {
    writeWebStorage(key, raw);
    return;
  }
  await SecureStore.setItemAsync(key, raw);
}

async function removeRaw(key: string): Promise<void> {
  if (Platform.OS === 'web') {
    writeWebStorage(key, '');
    return;
  }
  try {
    await SecureStore.deleteItemAsync(key);
  } catch {
    // 已经没有了
  }
}

/** web 目标上的「存储」：原生有钥匙串，浏览器只有 localStorage（隐私模式下还可能没有） */
export function readWebStorage(key: string): string | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage.getItem(key);
  } catch {
    return null;
  }
}

export function writeWebStorage(key: string, raw: string): void {
  try {
    if (typeof localStorage === 'undefined') return;
    if (raw) localStorage.setItem(key, raw);
    else localStorage.removeItem(key);
  } catch {
    // 隐私模式下没有 localStorage，那就当没配对
  }
}
