import * as Haptics from 'expo-haptics';
import { Platform } from 'react-native';

/**
 * 克制的触觉反馈：只在有明确状态切换或越过手势阈值时轻震一下。
 * Web 端或旧版原生包里找不到模块时静默忽略，不抛错。
 */
export function hapticLight(): void {
  if (Platform.OS === 'web') return;
  try {
    void Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light);
  } catch {
    // 忽略
  }
}

export function hapticMedium(): void {
  if (Platform.OS === 'web') return;
  try {
    void Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium);
  } catch {
    // 忽略
  }
}

export function hapticSelect(): void {
  if (Platform.OS === 'web') return;
  try {
    void Haptics.selectionAsync();
  } catch {
    // 忽略
  }
}

export function hapticSuccess(): void {
  if (Platform.OS === 'web') return;
  try {
    void Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success);
  } catch {
    // 忽略
  }
}
