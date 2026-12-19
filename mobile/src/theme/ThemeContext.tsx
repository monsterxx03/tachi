import * as SystemUI from 'expo-system-ui';
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { Platform, useColorScheme } from 'react-native';
import { loadThemeMode, saveThemeMode } from '../api/storage';
import { themes, type ThemeMode, type ThemeTokens } from './tokens';

interface ThemeValue {
  tokens: ThemeTokens;
  isDark: boolean;
  /** 用户选的那一档（system / light / dark）；默认跟随系统 */
  mode: ThemeMode;
  setMode: (mode: ThemeMode) => void;
}

const ThemeCtx = createContext<ThemeValue | null>(null);

export function ThemeProvider({ children }: { children: ReactNode }) {
  const system = useColorScheme();
  const [mode, setModeState] = useState<ThemeMode>('system');

  useEffect(() => {
    let alive = true;
    void loadThemeMode().then((saved) => {
      if (alive) setModeState(saved);
    });
    return () => {
      alive = false;
    };
  }, []);

  const setMode = useCallback((next: ThemeMode) => {
    setModeState(next);
    void saveThemeMode(next);
  }, []);

  const isDark = mode === 'system' ? system !== 'light' : mode === 'dark';
  const tokens = themes[isDark ? 'dark' : 'light'];

  useEffect(() => {
    if (Platform.OS === 'web') return;
    try {
      void SystemUI.setBackgroundColorAsync(tokens.bg);
    } catch {
      // 忽略
    }
  }, [tokens.bg]);

  const value = useMemo<ThemeValue>(
    () => ({ tokens, isDark, mode, setMode }),
    [tokens, isDark, mode, setMode],
  );
  return <ThemeCtx.Provider value={value}>{children}</ThemeCtx.Provider>;
}

export function useTheme(): ThemeValue {
  const v = useContext(ThemeCtx);
  if (!v) throw new Error('useTheme 只能用在 ThemeProvider 里');
  return v;
}
