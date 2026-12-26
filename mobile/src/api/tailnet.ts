import { requireOptionalNativeModule } from 'expo';
import { Platform } from 'react-native';

/**
 * 手机自己跑的那个 tailnet 节点（用户态，不需要系统 VPN 权限）。
 *
 * 手机上的请求（fetch / WebSocket / 文件上传）都只会直连一个 URL，没有「换一条网线」的
 * 参数。所以原生那边在 127.0.0.1 开了一个极小的 HTTP 网关，把目标为 tailnet 地址
 * （100.64.0.0/10、Tailscale 的 IPv6 前缀、*.ts.net）的请求改写成
 * `http://<网关>/<令牌>/t/<原 host>:<端口>/<原路径>` —— 网关用内嵌节点去拨目标。
 * 这一层只做地址改写；存下来的地址表、界面上的「哪条更快」都还是原来的裸地址。
 */

export interface TailnetNativeStatus {
  running: boolean;
  hostname?: string;
  addresses?: string[];
  /** 回环网关的地址（127.0.0.1:端口） */
  gateway?: string;
  /** 网关路径里的随机令牌：别的 App 就算连上回环端口也猜不出这条路 */
  secret?: string;
  error?: string;
}

export type TailnetPhase = 'off' | 'starting' | 'running' | 'error' | 'unavailable';

/** 界面读的那份状态（不含令牌） */
export interface TailnetView {
  available: boolean;
  phase: TailnetPhase;
  hostname?: string;
  addresses: string[];
  /** 这台手机上是否已经存过授权 key（存过就不必再输入，直接「开启」） */
  hasKey: boolean;
  /** 上次用的设备名（输入框的默认值） */
  savedHostname?: string;
  error?: string;
}

/**
 * tailnet 里的一台设备，和电脑上 `tachi tailnet` 的状态表是同一份信息：
 * 名字、在不在线、延迟、走哪条路（direct / peer-relay / derp）、它的 tailnet 地址。
 */
export interface TailnetPeer {
  name: string;
  dnsName?: string;
  os?: string;
  ips: string[];
  online: boolean;
  /** 走哪条路：direct <地址> / peer-relay <地址> / derp <区域>；离线时为空 */
  path?: string;
  /** disco ping 往返毫秒；0 = 离线或没应答 */
  latencyMs?: number;
}

/** 原生模块（modules/tachi-tailnet），返回的都是一串 JSON（Go 那半边定义的形状）。 */
interface NativeTailnet {
  start(authKey: string, hostname: string): Promise<string>;
  stop(): Promise<void>;
  status(): Promise<string>;
  wake?(): Promise<string>;
  consumeBackgroundExpired?(): Promise<boolean>;
  setKeepAlive?(enabled: boolean): Promise<boolean>;
  isIgnoringBatteryOptimizations?(): Promise<boolean>;
  requestIgnoreBatteryOptimizations?(): Promise<boolean>;
  peers(): Promise<string>;
}

function loadNative(): NativeTailnet | null {
  if (Platform.OS === 'web') return null;
  try {
    return requireOptionalNativeModule<NativeTailnet>('TachiTailnet');
  } catch {
    return null;
  }
}

const native = loadNative();

export function tailnetSupported(): boolean {
  return native != null;
}

/** 网关当前是否可用；null = 节点没开（tailnet 地址照常直连，只是通常不通） */
let gateway: { addr: string; secret: string } | null = null;

export function applyNativeStatus(s: TailnetNativeStatus): void {
  gateway = s.running && s.gateway && s.secret ? { addr: s.gateway, secret: s.secret } : null;
}

/** host（不带端口、不带方括号）是不是一个 tailnet 地址 */
export function isTailnetHost(host: string): boolean {
  const h = host.trim().toLowerCase().replace(/^\[|\]$/g, '');
  if (h === '') return false;
  // 100.64.0.0/10（CGNAT，Tailscale 的 IPv4 段）
  if (/^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.\d{1,3}\.\d{1,3}$/.test(h)) return true;
  // Tailscale 的 IPv6 段 fd7a:115c:a1e0::/48
  if (h.startsWith('fd7a:115c:a1e0:')) return true;
  // MagicDNS 名字
  return h.endsWith('.ts.net');
}

/** 一组地址里只留 tailnet 的那些（100.x / *.ts.net） */
export function tailnetAddresses(urls: string[]): string[] {
  return urls.filter((raw) => {
    const m = /^https?:\/\/(\[[^\]]+\]|[^/:?#]+)/i.exec(raw.trim());
    return m ? isTailnetHost(m[1]) : false;
  });
}

/** 这组地址里有没有 tailnet 的（100.x / *.ts.net）—— 有，才值得为「节点没恢复」去重启它 */
export function hasTailnetAddress(urls: string[]): boolean {
  return tailnetAddresses(urls).length > 0;
}

/**
 * 把一条 URL 改写成走回环网关的形状（纯函数，测试用）。
 * 只改写 http:// 和 ws:// 的 tailnet 地址；别的地址、没有网关时原样返回。
 * （移动接口是明文 HTTP；https/wss 原样留着 —— 网关不替它做 TLS。）
 */
export function mapTailnetUrl(raw: string, gw: { addr: string; secret: string } | null): string {
  if (!gw) return raw;
  const m = /^(http|ws):\/\/(\[[^\]]+\]|[^/:?#]+)(?::(\d+))?(\/[^#]*)?(#.*)?$/i.exec(raw);
  if (!m) return raw;
  const host = m[2];
  if (!isTailnetHost(host)) return raw;
  const bare = host.replace(/^\[|\]$/g, '');
  const port = m[3] ?? '80';
  const hostport = bare.includes(':') ? `[${bare}]:${port}` : `${bare}:${port}`;
  return `${m[1].toLowerCase()}://${gw.addr}/${gw.secret}/t/${hostport}${m[4] ?? ''}${m[5] ?? ''}`;
}

/** 发请求前调它：tailnet 地址走内嵌节点的网关，其余原样。 */
export function routeUrl(raw: string): string {
  return mapTailnetUrl(raw, gateway);
}

function parseStatus(raw: string): TailnetNativeStatus {
  try {
    return JSON.parse(raw) as TailnetNativeStatus;
  } catch {
    return { running: false, error: 'Tailnet 返回了看不懂的状态' };
  }
}

/**
 * 启动内嵌节点。authKey 在设备身份已经存在时可以传空串；返回启动后的状态。
 * 这里不抛错：失败原因放在 status.error 里，界面照常画一个可行动的提示。
 */
export async function startTailnet(authKey: string, hostname: string): Promise<TailnetNativeStatus> {
  if (!native) return { running: false, error: '这台手机上的 App 不支持内嵌 tailnet' };
  try {
    const out = parseStatus(await native.start(authKey, hostname));
    applyNativeStatus(out);
    return out;
  } catch (e) {
    const out = await readTailnetStatus();
    if (!out.error) out.error = (e as Error)?.message ?? String(e);
    return out;
  }
}

export async function stopTailnet(): Promise<void> {
  applyNativeStatus({ running: false });
  if (!native) return;
  try {
    await native.stop();
  } catch {
    // 已经停了
  }
}

export async function readTailnetStatus(): Promise<TailnetNativeStatus> {
  if (!native) return { running: false };
  try {
    const out = parseStatus(await native.status());
    applyNativeStatus(out);
    return out;
  } catch {
    applyNativeStatus({ running: false });
    return { running: false };
  }
}

/**
 * 锁屏挂起回来后的轻量唤醒：换新本地网关（清掉旧池化连接，绕开系统回收的监听端口）并让
 * tsnet 原地重绑套接字、断开僵死的 DERP、重新 STUN。比停掉重起快得多。
 * 老版原生包还没带 wake 时回退为只读状态。
 */
export async function wakeTailnet(): Promise<TailnetNativeStatus> {
  if (!native) return { running: false };
  if (typeof native.wake !== 'function') return readTailnetStatus();
  try {
    const out = parseStatus(await native.wake());
    applyNativeStatus(out);
    return out;
  } catch {
    return readTailnetStatus();
  }
}

/**
 * iOS 在进后台时会申请一小段缓冲时间；返回 true 表示这段缓冲到期、系统把进程挂起过
 * （套接字可能已被回收）。读取一次后清零；Android 或老版原生包恒返 false。
 */
export async function consumeBackgroundExpired(): Promise<boolean> {
  if (!native || typeof native.consumeBackgroundExpired !== 'function') return false;
  try {
    return Boolean(await native.consumeBackgroundExpired());
  } catch {
    return false;
  }
}

/** 当前设备是否支持锁屏常驻保活（仅 Android 原生包支持） */
export function tailnetKeepAliveSupported(): boolean {
  return Platform.OS === 'android' && native != null && typeof native.setKeepAlive === 'function';
}

export async function setTailnetKeepAlive(enabled: boolean): Promise<boolean> {
  if (!tailnetKeepAliveSupported() || !native?.setKeepAlive) return false;
  try {
    return Boolean(await native.setKeepAlive(enabled));
  } catch {
    return false;
  }
}

/** Android 上是否已将本 App 加入系统省电白名单（无限制） */
export async function isBatteryUnrestricted(): Promise<boolean> {
  if (!native || typeof native.isIgnoringBatteryOptimizations !== 'function') return true;
  try {
    return Boolean(await native.isIgnoringBatteryOptimizations());
  } catch {
    return true;
  }
}

/** 跳转到 Android 系统弹窗/设置页，关闭本 App 的电池优化限制 */
export async function requestBatteryUnrestricted(): Promise<boolean> {
  if (!native || typeof native.requestIgnoreBatteryOptimizations !== 'function') return false;
  try {
    return Boolean(await native.requestIgnoreBatteryOptimizations());
  } catch {
    return false;
  }
}

/**
 * tailnet 里的全部设备（状态表用），和 `tachi tailnet` 的那张表是同一份信息。
 * 节点没开、或原生模块是旧版（还没有 peers 方法）时返回空数组。
 */
export async function listTailnetPeers(): Promise<TailnetPeer[]> {
  if (!native || typeof native.peers !== 'function') return [];
  try {
    const parsed = JSON.parse(await native.peers()) as unknown;
    if (!Array.isArray(parsed)) return [];
    const out: TailnetPeer[] = [];
    for (const raw of parsed) {
      if (!raw || typeof raw !== 'object') continue;
      const p = raw as Partial<TailnetPeer>;
      if (typeof p.name !== 'string') continue;
      out.push({
        name: p.name,
        dnsName: typeof p.dnsName === 'string' ? p.dnsName : undefined,
        os: typeof p.os === 'string' ? p.os : undefined,
        ips: Array.isArray(p.ips) ? p.ips.filter((x): x is string => typeof x === 'string') : [],
        online: !!p.online,
        path: typeof p.path === 'string' ? p.path : undefined,
        latencyMs: typeof p.latencyMs === 'number' ? p.latencyMs : 0,
      });
    }
    return out;
  } catch {
    return [];
  }
}
