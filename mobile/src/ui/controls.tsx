import { Pressable, StyleSheet, View } from 'react-native';
import type { useTheme } from '../theme/ThemeContext';

/**
 * 开关。规格只有一份：会话信息页（审批、保持唤醒）和设置页画的是同一个东西 ——
 * 两处各写一个的话，圆角、滑块位置和禁用态迟早会分叉。
 *
 * 颜色跟着桌面那个 macOS 开关（`settings.css` 的 `.set-check`）：开着是赤陶实心 + 白滑块，
 * 关着是 wash-2 的底 + 一条 border-2。桌面原来那版是琥珀色，那是重构前的配色。
 */
export function Switch({
  on,
  disabled,
  onPress,
  t,
}: {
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
        styles.switch,
        {
          backgroundColor: on ? t.accent : t.washStrong,
          borderColor: on ? t.accent : t.borderStrong,
          opacity: disabled ? 0.4 : 1,
        },
      ]}
    >
      <View
        style={[
          styles.knob,
          { left: on ? 21 : 2, backgroundColor: t.switchKnob, shadowColor: t.shadow },
        ]}
      />
    </Pressable>
  );
}

const styles = StyleSheet.create({
  switch: { width: 44, height: 26, borderRadius: 13, borderWidth: 1, justifyContent: 'center' },
  // 滑块自己带一点投影：桌面的 knob 是 `0 1px 3px rgba(0,0,0,.22)`，没有它白滑块在浅底上只是一团
  knob: {
    position: 'absolute',
    width: 20,
    height: 20,
    borderRadius: 10,
    shadowOpacity: 0.22,
    shadowRadius: 3,
    shadowOffset: { width: 0, height: 1 },
    elevation: 2,
  },
});
