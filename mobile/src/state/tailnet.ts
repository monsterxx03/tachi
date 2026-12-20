import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AppState } from 'react-native';
import {
  discoverInstances,
  instancesFromFound,
  type FoundInstance,
  type TailnetInstance,
} from '../api/discover';
import { loadTailnetPrefs, saveTailnetPrefs, type TailnetPrefs } from '../api/storage';
import {
  listTailnetPeers,
  readTailnetStatus,
  startTailnet,
  stopTailnet,
  tailnetSupported,
  type TailnetNativeStatus,
  type TailnetView,
} from '../api/tailnet';

/** 第一次没填设备名时用的名字（和电脑端默认名一样只是个好认的串） */
export const DEFAULT_TAILNET_HOSTNAME = 'tachi-phone';

/** 节点开着时，多久重新探一次 tailnet 里的 Tachi 实例（要给每台发 ping，别太密） */
const INSTANCES_POLL_MS = 10_000;

const NO_PREFS: TailnetPrefs = { enabled: false, authKey: '', hostname: '' };

export interface TailnetApi {
  /** 界面读的那份状态（不含授权 key 和网关令牌） */
  view: TailnetView;
  /**
   * tailnet 里**能配对的 Tachi 实例**（探到了的 `tachi-*`），不是所有 tailscale 设备：
   * 名字、延迟、走哪条路、地址。定位与 `tachi tailnet` 那张表同源，只是筛掉非 Tachi 的。
   */
  instances: TailnetInstance[];
  /** 立刻重新探一次（卡片上的刷新按钮） */
  refreshInstances: () => Promise<void>;
  /** 开启：存下 key 和设备名，起内嵌节点。返回后 view 已经是新状态 */
  start: (authKey: string, hostname: string) => Promise<void>;
  /** 断开：节点关掉，key 和设备名留着，下次点开启不用再粘一遍 */
  stop: () => Promise<void>;
  /**
   * 把节点重起一遍（用存着的 key 和名字）。锁屏回来后节点还在跑、却怎么都不通的时候用：
   * 重启完成后 `onUp` 会再跑一遍，地址重新比、连接重建。
   */
  restart: () => Promise<void>;
}

/**
 * 手机内嵌 tailnet 节点的那份状态与开关。
 *
 * `onUp` 在节点真的起来之后调一次（手动开启和启动自动重连都会走到）：地址表里那些 100.x
 * 的候选在此之前根本连不上，节点一起来就该重新比一遍地址，别让界面停在「连不上」。
 */
export function useTailnet(onUp: () => void): TailnetApi {
  const [prefs, setPrefs] = useState<TailnetPrefs>(NO_PREFS);
  const [native, setNative] = useState<TailnetNativeStatus>({ running: false });
  const [starting, setStarting] = useState(false);
  // found 是探到的原始结果（配对要用 ping 里的 deviceId / urls）；instances 是卡片上显示的那份
  const [found, setFound] = useState<FoundInstance[]>([]);
  const onUpRef = useRef(onUp);
  onUpRef.current = onUp;

  const prefsRef = useRef(prefs);
  prefsRef.current = prefs;
  const prefsLoadedRef = useRef(false);

  // 启动：存过 key 并且上次是开着的 → 直接起节点（身份已经在，不用再填 key）。
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      if (!tailnetSupported()) return;
      const p = (await loadTailnetPrefs()) ?? NO_PREFS;
      if (cancelled) return;
      prefsLoadedRef.current = true;
      setPrefs(p);
      const st = await readTailnetStatus();
      if (cancelled) return;
      if (st.running) {
        setNative(st);
        onUpRef.current();
        return;
      }
      if (!p.enabled) {
        // 上一轮 JS 重载前失败留下的错误不该当成这一次的：没在跑就是没在跑
        setNative({ running: false });
        return;
      }
      setStarting(true);
      const out = await startTailnet(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
      if (cancelled) return;
      setStarting(false);
      setNative(out);
      if (out.running) onUpRef.current();
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  const start = useCallback(async (authKey: string, hostname: string) => {
    const next: TailnetPrefs = {
      enabled: true,
      // 留空 = 沿用已经保存的 key（界面不会把存过的钥匙串再显示出来）
      authKey: authKey.trim() || prefsRef.current.authKey,
      hostname: hostname.trim() || prefsRef.current.hostname || DEFAULT_TAILNET_HOSTNAME,
    };
    setPrefs(next);
    await saveTailnetPrefs(next);
    setStarting(true);
    const out = await startTailnet(next.authKey, next.hostname);
    setStarting(false);
    setNative(out);
    if (out.running) onUpRef.current();
  }, []);

  const stop = useCallback(async () => {
    const next: TailnetPrefs = { ...prefsRef.current, enabled: false };
    setPrefs(next);
    await saveTailnetPrefs(next);
    await stopTailnet();
    setNative({ running: false });
    setFound([]);
  }, []);

  const restart = useCallback(async () => {
    const p = prefsRef.current;
    if (!p.enabled) return;
    setStarting(true);
    const out = await startTailnet(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
    setStarting(false);
    setNative(out);
    if (out.running) onUpRef.current();
  }, []);

  // 回前台：重新读一次节点状态。锁屏期间进程可能被系统挂了或杀了；节点没在跑、而开关
  // 还是开着的，就照存着的 key 把它重新起起来（起完 onUp 会重新比地址、重建连接）。
  useEffect(() => {
    const sub = AppState.addEventListener('change', (state) => {
      if (state !== 'active' || !tailnetSupported() || !prefsLoadedRef.current) return;
      void (async () => {
        const st = await readTailnetStatus();
        setNative(st);
        if (st.running || !prefsRef.current.enabled) return;
        setStarting(true);
        const p = prefsRef.current;
        const out = await startTailnet(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
        setStarting(false);
        setNative(out);
        if (out.running) onUpRef.current();
      })();
    });
    return () => sub.remove();
  }, []);

  const view = useMemo<TailnetView>(() => {
    const hasKey = prefs.authKey !== '';
    const savedHostname = prefs.hostname || undefined;
    if (!tailnetSupported()) {
      return { available: false, phase: 'unavailable', addresses: [], hasKey: false };
    }
    if (starting) {
      return {
        available: true,
        phase: 'starting',
        hostname: savedHostname,
        addresses: [],
        hasKey,
        savedHostname,
      };
    }
    if (native.running) {
      return {
        available: true,
        phase: 'running',
        hostname: native.hostname,
        addresses: native.addresses ?? [],
        hasKey,
        savedHostname,
      };
    }
    if (native.error) {
      return {
        available: true,
        phase: 'error',
        hostname: savedHostname,
        addresses: [],
        hasKey,
        savedHostname,
        error: native.error,
      };
    }
    return {
      available: true,
      phase: 'off',
      hostname: savedHostname,
      addresses: [],
      hasKey,
      savedHostname,
    };
  }, [prefs, native, starting]);

  const refreshInstances = useCallback(async () => {
    const peers = await listTailnetPeers();
    setFound(await discoverInstances(peers));
  }, []);

  const instances = useMemo(() => instancesFromFound(found), [found]);

  // 节点开着时定时探一次（只有前台才探：后台探是拿电量换一个没人看的表）。
  const running = view.phase === 'running';
  useEffect(() => {
    if (!running) {
      setFound([]);
      return;
    }
    let cancelled = false;
    const tick = async () => {
      const peers = await listTailnetPeers();
      const next = await discoverInstances(peers);
      if (!cancelled) setFound(next);
    };
    void tick();
    const timer = setInterval(() => {
      if (AppState.currentState === 'active') void tick();
    }, INSTANCES_POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [running]);

  return { view, instances, refreshInstances, start, stop, restart };
}
