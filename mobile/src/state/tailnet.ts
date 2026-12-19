import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { loadTailnetPrefs, saveTailnetPrefs, type TailnetPrefs } from '../api/storage';
import {
  readTailnetStatus,
  startTailnet,
  stopTailnet,
  tailnetSupported,
  type TailnetNativeStatus,
  type TailnetView,
} from '../api/tailnet';

/** 第一次没填设备名时用的名字（和电脑端默认名一样只是个好认的串） */
export const DEFAULT_TAILNET_HOSTNAME = 'tachi-phone';

const NO_PREFS: TailnetPrefs = { enabled: false, authKey: '', hostname: '' };

export interface TailnetApi {
  /** 界面读的那份状态（不含授权 key 和网关令牌） */
  view: TailnetView;
  /** 开启：存下 key 和设备名，起内嵌节点。返回后 view 已经是新状态 */
  start: (authKey: string, hostname: string) => Promise<void>;
  /** 断开：节点关掉，key 和设备名留着，下次点开启不用再粘一遍 */
  stop: () => Promise<void>;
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
  const onUpRef = useRef(onUp);
  onUpRef.current = onUp;

  const prefsRef = useRef(prefs);
  prefsRef.current = prefs;

  // 启动：存过 key 并且上次是开着的 → 直接起节点（身份已经在，不用再填 key）。
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      if (!tailnetSupported()) return;
      const p = (await loadTailnetPrefs()) ?? NO_PREFS;
      if (cancelled) return;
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

  return { view, start, stop };
}
