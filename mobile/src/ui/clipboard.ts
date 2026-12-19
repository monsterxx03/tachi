import * as Clipboard from 'expo-clipboard';
import { Platform } from 'react-native';

/**
 * 复制一段文字到剪贴板。Web 端回退到浏览器 API，失败时返回 false。
 */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (Platform.OS === 'web') {
      if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
        return true;
      }
      return false;
    }
    await Clipboard.setStringAsync(text);
    return true;
  } catch {
    return false;
  }
}
