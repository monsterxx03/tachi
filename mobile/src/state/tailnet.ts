import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AppState, PermissionsAndroid, Platform } from 'react-native';
import {
  discoverInstances,
  instancesFromFound,
  type FoundInstance,
  type TailnetInstance,
} from '../api/discover';
import { loadTailnetPrefs, saveTailnetPrefs, type TailnetPrefs } from '../api/storage';
import {
  consumeBackgroundExpired,
  isBatteryUnrestricted,
  listTailnetPeers,
  readTailnetStatus,
  requestBatteryUnrestricted,
  setTailnetKeepAlive,
  startTailnet,
  stopTailnet,
  tailnetKeepAliveSupported,
  tailnetSupported,
  wakeTailnet,
  type TailnetNativeStatus,
  type TailnetView,
} from '../api/tailnet';

/** 第一次没填设备名时用的名字（和电脑端默认名一样只是个好认的串） */
export const DEFAULT_TAILNET_HOSTNAME = 'tachi-phone';

/** 节点开着时，多久重新探一次 tailnet 里的 Tachi 实例（要给每台发 ping，别太密） */
const INSTANCES_POLL_MS = 10_000;
/** 解锁瞬间网络还没缓过来导致启动失败时，自动重试的退避步长（毫秒） */
const RETRY_DELAYS_MS = [2_000, 4_000, 8_000, 15_000];

const NO_PREFS: TailnetPrefs = { enabled: false, authKey: '', hostname: '', keepAlive: false };

export interface TailnetResumeResult {
  /** 这次回前台是否调用了原生 Wake（换新网关 + 原地刷新网络） */
  woke: boolean;
  /** 返回时节点是否处于运行状态 */
  ready: boolean;
  /** 短时间锁屏期间系统缓冲保活成功，连接未中断，无需重建 */
  keptAlive: boolean;
}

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
  /** 轻量唤醒：不关掉整个 tsnet，只换新本地网关并原地重绑 UDP / 重连 DERP。
   * 返回唤醒后节点是否仍在跑。
   */
  wake: () => Promise<boolean>;
  /** 同步读取是否正在启动/重启中（供重连逻辑判断，避免等下一次渲染） */
  isStarting: () => boolean;
  /**
   * 回到前台时由外层按顺序调用（先于 socket 重连和刷新列表）。
   * 短时间未挂起则保持原连接；挂起过则先轻量唤醒；已死/报错则拉起并自带失败重试。
   */
  resume: (probablySuspended: boolean) => Promise<TailnetResumeResult>;
  /**
   * 把节点重起一遍（用存着的 key 和名字）。轻量唤醒也救不回来时的兜底：
   * 重启完成后 `onUp` 会再跑一遍，地址重新比、连接重建。
   */
  restart: () => Promise<void>;
  /** 是否支持锁屏常驻保活（仅 Android） */
  keepAliveSupported: boolean;
  /** 锁屏常驻保活开关状态（偏好） */
  keepAlive: boolean;
  /** 切换 Android 锁屏常驻保活 */
  setKeepAlive: (enabled: boolean) => Promise<void>;
  /** Android 是否已关闭系统省电限制（null = 非 Android 或尚未检测） */
  batteryUnrestricted: boolean | null;
  /** 刷新电池省电白名单状态 */
  refreshBatteryStatus: () => Promise<void>;
  /** 打开 Android 系统关闭省电限制的引导弹窗 */
  requestBatteryUnrestricted: () => Promise<void>;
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
  const keepAliveSupported = tailnetKeepAliveSupported();
  const [batteryUnrestricted, setBatteryUnrestricted] = useState<boolean | null>(null);
  const keepAliveActiveRef = useRef(false);
  // found 是探到的原始结果（配对要用 ping 里的 deviceId / urls）；instances 是卡片上显示的那份
  const [found, setFound] = useState<FoundInstance[]>([]);
  const onUpRef = useRef(onUp);
  onUpRef.current = onUp;

  const prefsRef = useRef(prefs);
  prefsRef.current = prefs;
  const prefsLoadedRef = useRef(false);

  // 防止多个恢复路径同时起节点（第二次会把第一次刚起来的杀掉）；genRef 在用户手动 stop 时递增
  const genRef = useRef(0);
  const startInflightRef = useRef<Promise<TailnetNativeStatus> | null>(null);
  const wakeInflightRef = useRef<Promise<TailnetNativeStatus> | null>(null);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const retryAttemptRef = useRef(0);

  const clearRetry = useCallback(() => {
    if (retryTimerRef.current) {
      clearTimeout(retryTimerRef.current);
      retryTimerRef.current = null;
    }
  }, []);

  const refreshBatteryStatus = useCallback(async () => {
    if (!keepAliveSupported) return;
    setBatteryUnrestricted(await isBatteryUnrestricted());
  }, [keepAliveSupported]);

  const syncKeepAlive = useCallback(
    async (wantOn: boolean) => {
      if (!keepAliveSupported) return;
      const active = await setTailnetKeepAlive(wantOn);
      keepAliveActiveRef.current = wantOn && active;
      if (wantOn) void refreshBatteryStatus();
    },
    [keepAliveSupported, refreshBatteryStatus],
  );

  const runStart = useCallback(
    (authKey: string, hostname: string, opts?: { force?: boolean }): Promise<TailnetNativeStatus> => {
      if (!opts?.force && startInflightRef.current) {
        return startInflightRef.current;
      }
      clearRetry();
      const myGen = genRef.current;
      setStarting(true);
      const task = (async () => {
        const out = await startTailnet(authKey, hostname);
        if (genRef.current !== myGen) {
          return { running: false };
        }
        setStarting(false);
        setNative(out);
        if (out.running) {
          retryAttemptRef.current = 0;
          if (prefsRef.current.keepAlive) void syncKeepAlive(true);
          onUpRef.current();
        } else if (prefsRef.current.enabled) {
          // 刚解锁或刚开机时手机网络可能还没通：自动在前景重试，别停在报错态不动
          const delay = RETRY_DELAYS_MS[Math.min(retryAttemptRef.current, RETRY_DELAYS_MS.length - 1)];
          retryAttemptRef.current += 1;
          retryTimerRef.current = setTimeout(() => {
            retryTimerRef.current = null;
            if (genRef.current !== myGen || !prefsRef.current.enabled) return;
            if (AppState.currentState !== 'active') return;
            const p = prefsRef.current;
            void runStart(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
          }, delay);
        }
        return out;
      })();
      startInflightRef.current = task;
      void task.finally(() => {
        if (startInflightRef.current === task) startInflightRef.current = null;
      });
      return task;
    },
    [clearRetry, syncKeepAlive],
  );

  // 卸载时清掉重试定时器
  useEffect(() => clearRetry, [clearRetry]);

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
        if (p.keepAlive) void syncKeepAlive(true);
        onUpRef.current();
        return;
      }
      if (!p.enabled) {
        // 上一轮 JS 重载前失败留下的错误不该当成这一次的：没在跑就是没在跑
        setNative({ running: false });
        return;
      }
      await runStart(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
    })();
    return () => {
      cancelled = true;
    };
  }, [runStart, syncKeepAlive]);

  const start = useCallback(
    async (authKey: string, hostname: string) => {
      const next: TailnetPrefs = {
        ...prefsRef.current,
        enabled: true,
        // 留空 = 沿用已经保存的 key（界面不会把存过的钥匙串再显示出来）
        authKey: authKey.trim() || prefsRef.current.authKey,
        hostname: hostname.trim() || prefsRef.current.hostname || DEFAULT_TAILNET_HOSTNAME,
      };
      setPrefs(next);
      await saveTailnetPrefs(next);
      genRef.current += 1;
      retryAttemptRef.current = 0;
      await runStart(next.authKey, next.hostname, { force: true });
    },
    [runStart],
  );

  const stop = useCallback(async () => {
    genRef.current += 1;
    clearRetry();
    retryAttemptRef.current = 0;
    const next: TailnetPrefs = { ...prefsRef.current, enabled: false };
    setPrefs(next);
    await saveTailnetPrefs(next);
    setStarting(false);
    keepAliveActiveRef.current = false;
    await stopTailnet();
    setNative({ running: false });
    setFound([]);
  }, [clearRetry]);

  const setKeepAlive = useCallback(
    async (enabled: boolean) => {
      const next: TailnetPrefs = { ...prefsRef.current, keepAlive: enabled };
      setPrefs(next);
      prefsRef.current = next;
      await saveTailnetPrefs(next);
      if (!keepAliveSupported) return;
      if (enabled && Platform.OS === 'android' && Number(Platform.Version) >= 33) {
        try {
          await PermissionsAndroid.request(PermissionsAndroid.PERMISSIONS.POST_NOTIFICATIONS);
        } catch {
          // 即使没给通知权限，前台服务在系统里仍可启动
        }
      }
      if (next.enabled) {
        const st = await readTailnetStatus();
        if (st.running) {
          await syncKeepAlive(enabled);
          return;
        }
      }
      if (!enabled) {
        await syncKeepAlive(false);
      }
    },
    [keepAliveSupported, syncKeepAlive],
  );

  const openBatteryUnrestricted = useCallback(async () => {
    if (!keepAliveSupported) return;
    await requestBatteryUnrestricted();
    void refreshBatteryStatus();
  }, [keepAliveSupported, refreshBatteryStatus]);

  const wake = useCallback(async (): Promise<boolean> => {
    if (!tailnetSupported() || !prefsRef.current.enabled) return false;
    if (wakeInflightRef.current) {
      const res = await wakeInflightRef.current;
      return res.running;
    }
    const myGen = genRef.current;
    const task = wakeTailnet();
    wakeInflightRef.current = task;
    try {
      const out = await task;
      if (genRef.current !== myGen) return false;
      setNative(out);
      return out.running;
    } finally {
      if (wakeInflightRef.current === task) wakeInflightRef.current = null;
    }
  }, []);

  const restart = useCallback(async () => {
    const p = prefsRef.current;
    if (!p.enabled) return;
    await runStart(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
  }, [runStart]);

  const resume = useCallback(
    async (probablySuspended: boolean): Promise<TailnetResumeResult> => {
      if (!tailnetSupported() || !prefsLoadedRef.current || !prefsRef.current.enabled) {
        return { woke: false, ready: false, keptAlive: false };
      }
      clearRetry();
      if (startInflightRef.current) {
        const out = await startInflightRef.current;
        return { woke: false, ready: out.running, keptAlive: false };
      }
      const st = await readTailnetStatus();
      setNative(st);
      if (!st.running) {
        // 进程被杀过或上次启动报错：立刻在后台拉起，起来后 onUp 会统一重连
        retryAttemptRef.current = 0;
        const p = prefsRef.current;
        void runStart(p.authKey, p.hostname || DEFAULT_TAILNET_HOSTNAME);
        return { woke: false, ready: false, keptAlive: false };
      }
      const expired = await consumeBackgroundExpired();
      if (keepAliveSupported && prefsRef.current.keepAlive) {
        // 回来时顺手刷新电池白名单状态，并确保常驻服务仍在运行
        void refreshBatteryStatus();
        if (!keepAliveActiveRef.current) void syncKeepAlive(true);
        if (keepAliveActiveRef.current) {
          // Android 前台服务一直在保活，先按未断线处理；若锁屏期间切换了 Wi-Fi/5G，外层探活会自动触发 Wake
          return { woke: false, ready: true, keptAlive: true };
        }
      }
      if (!probablySuspended && !expired) {
        // 短时间切出/息屏，iOS 后台缓冲没到期，连接仍活着
        return { woke: false, ready: true, keptAlive: true };
      }
      const running = await wake();
      return { woke: true, ready: running, keptAlive: false };
    },
    [clearRetry, runStart, wake, keepAliveSupported, refreshBatteryStatus, syncKeepAlive],
  );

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

  const isStarting = useCallback(() => startInflightRef.current !== null, []);

  return {
    view,
    instances,
    refreshInstances,
    start,
    stop,
    wake,
    isStarting,
    resume,
    restart,
    keepAliveSupported,
    keepAlive: Boolean(prefs.keepAlive),
    setKeepAlive,
    batteryUnrestricted,
    refreshBatteryStatus,
    requestBatteryUnrestricted: openBatteryUnrestricted,
  };
}
