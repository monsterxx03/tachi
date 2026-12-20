import { normalizeAddresses } from './addresses';
import { ping, tailnetPair, type Pairing, type PingResult } from './client';
import type { TailnetPeer } from './tailnet';

/**
 * 自动配对：手机里的内嵌 tailnet 节点能看见同一个 tailnet 里的每台设备（`listTailnetPeers`），
 * 其中电脑版 / 无头版的 Tachi 在默认端口上应答 `/v1/ping`（产品名 `tachi-desktop`），
 * 再向它 `POST /v1/pair` 领取配对令牌 —— 不需要二维码、也不用去那台机器上操作。
 *
 * 信任边界就是「在同一个 tailnet 里」：服务端只对经由内嵌节点转发、带 TAILNET-PEER 标识的
 * 连接开放 `/v1/pair`（局域网直连会被 403 拒绝）。
 */

/** Tachi 手机接口的默认端口（协议）。改过端口的机器要手动配对。 */
export const DISCOVERY_PORT = 8787;
/** 探测一台设备最多等多久 */
export const DISCOVERY_TIMEOUT_MS = 4000;

/** 这个 ping 答复是不是一台 Tachi（产品名每台安装都一样，协议里就是拿它判明的）。 */
export function isTachiPing(p: unknown): p is PingResult {
  if (!p || typeof p !== 'object') return false;
  const r = p as Partial<PingResult>;
  return r.ok === true && typeof r.name === 'string' && r.name.startsWith('tachi-');
}

/**
 * 一台 tailnet 设备上可以试的地址：IPv4 优先（每台都有），否则 IPv6（加方括号）。
 */
export function peerUrls(peer: TailnetPeer, port: number = DISCOVERY_PORT): string[] {
  const v4: string[] = [];
  const v6: string[] = [];
  for (const raw of peer.ips ?? []) {
    const ip = raw.trim();
    if (!ip) continue;
    if (ip.includes(':')) v6.push(ip);
    else v4.push(ip);
  }
  return [...v4, ...v6].map((ip) => `http://${ip.includes(':') ? `[${ip}]` : ip}:${port}`);
}

export interface FoundInstance {
  /** 应答的那条地址（tailnet 地址） */
  url: string;
  ping: PingResult;
  /** 那台设备在 tailnet 里的状态（名字 / 延迟 / 路径），来自设备表 */
  peer: TailnetPeer;
}

/** 卡片上列出来的一台「能配对的 Tachi」（只列 Tachi 实例，不列其它 tailscale 设备） */
export interface TailnetInstance {
  /** 界面上的名字：ping 里自报的 hostname，没有就用 tailnet 设备名 */
  name: string;
  /** 应答的那条 tailnet 地址（`http://<ip>:8787`） */
  url: string;
  ping: PingResult;
  path?: string;
  latencyMs?: number;
}

/**
 * 并发探所有在线的 tailnet 设备，找出其中的 Tachi。离线设备直接跳过；不是 Tachi 的
 * （别的服务、真机的手机自己）忽略。每条地址单独限时，免得一台慢设备拖住整轮。
 */
export async function discoverInstances(
  peers: TailnetPeer[],
  probe: (url: string, signal?: AbortSignal) => Promise<PingResult> = ping,
  timeoutMs: number = DISCOVERY_TIMEOUT_MS,
): Promise<FoundInstance[]> {
  const jobs = peers
    .filter((p) => p.online)
    .map(async (peer): Promise<FoundInstance | null> => {
      for (const url of peerUrls(peer)) {
        const ctrl = new AbortController();
        const timer = setTimeout(() => ctrl.abort(), timeoutMs);
        try {
          const p = await probe(url, ctrl.signal);
          if (isTachiPing(p)) return { url, ping: p, peer };
        } catch {
          // 这条地址不通（或对面不是 Tachi），试下一条
        } finally {
          clearTimeout(timer);
        }
      }
      return null;
    });
  const out = await Promise.all(jobs);
  return out.filter((x): x is FoundInstance => x != null);
}

/** 把探测结果整理成卡片上那张「能配对的 Tachi」表 */
export function instancesFromFound(found: FoundInstance[]): TailnetInstance[] {
  return found
    .map((f) => ({
      name: (f.ping.hostname ?? '').trim() || f.peer.name,
      url: f.url,
      ping: f.ping,
      path: f.peer.path,
      latencyMs: f.peer.latencyMs,
    }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

/**
 * 把「探测到的 Tachi」和「/v1/pair 领到的令牌」拼成一份配对。地址表以应答的那条
 * tailnet 地址开头，后面跟着服务端自报的全部地址（局域网、其它 tailnet 地址），
 * 之后由 `heal` 并发试、谁快用谁。
 */
export function pairingFromDiscovery(
  url: string,
  p: PingResult,
  pair: { token: string; deviceId?: string },
): Pairing | null {
  const token = (pair.token ?? '').trim();
  if (!token) return null;
  const urls = normalizeAddresses({ baseUrl: url, urls: [...(p.urls ?? []), url] });
  return {
    baseUrl: url,
    token,
    urls: urls.length > 1 ? urls : undefined,
    deviceId: pair.deviceId || p.deviceId,
  };
}

/** 给找到的一台 Tachi 领令牌并拼成配对；失败返回 null（不打断其它机器的添加）。 */
export async function pairDiscovered(
  url: string,
  p: PingResult,
  pair: (url: string) => Promise<{ token: string; deviceId?: string }> = tailnetPair,
): Promise<Pairing | null> {
  try {
    return pairingFromDiscovery(url, p, await pair(url));
  } catch {
    return null;
  }
}
