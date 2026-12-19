import { memo, useEffect } from 'react';
import { Pressable, StyleSheet, Text, View } from 'react-native';
import Animated, {
  Easing,
  useAnimatedStyle,
  useSharedValue,
  withDelay,
  withRepeat,
  withSequence,
  withSpring,
  withTiming,
} from 'react-native-reanimated';
import type { useTheme } from '../theme/ThemeContext';
import { hapticSelect } from './haptics';

/**
 * 开关：与桌面端同一套赤陶配色，滑块在 UI 线程带轻微弹性滑动并配轻触觉反馈。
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
  const pos = useSharedValue(on ? 1 : 0);

  useEffect(() => {
    pos.value = withSpring(on ? 1 : 0, {
      damping: 18,
      stiffness: 260,
      mass: 0.7,
    });
  }, [on, pos]);

  const knobStyle = useAnimatedStyle(() => ({
    transform: [{ translateX: pos.value * 19 }],
  }));

  return (
    <Pressable
      disabled={disabled}
      onPress={() => {
        hapticSelect();
        onPress();
      }}
      accessibilityRole="switch"
      accessibilityState={{ checked: on, disabled }}
      style={[
        styles.switch,
        {
          backgroundColor: on ? t.accent : t.washStrong,
          borderColor: on ? t.accent : t.borderStrong,
          opacity: disabled ? 0.4 : 1,
        },
      ]}
    >
      <Animated.View
        style={[
          styles.knob,
          { backgroundColor: t.switchKnob, shadowColor: t.shadow },
          knobStyle,
        ]}
      />
    </Pressable>
  );
}

/**
 * 呼吸状态点：用于「正在跑」「流式生成」等活跃态，缓慢柔和地明暗呼吸。
 */
export const PulseDot = memo(function PulseDot({
  color,
  size = 5,
  active = true,
}: {
  color: string;
  size?: number;
  active?: boolean;
}) {
  const op = useSharedValue(1);

  useEffect(() => {
    if (!active) {
      op.value = 1;
      return;
    }
    op.value = withRepeat(
      withSequence(
        withTiming(0.32, { duration: 680, easing: Easing.inOut(Easing.quad) }),
        withTiming(1, { duration: 680, easing: Easing.inOut(Easing.quad) }),
      ),
      -1,
      false,
    );
  }, [active, op]);

  const animStyle = useAnimatedStyle(() => ({ opacity: op.value }));

  return (
    <Animated.View
      style={[
        { width: size, height: size, borderRadius: size / 2, backgroundColor: color },
        animStyle,
      ]}
    />
  );
});

function SingleDot({ color, delay }: { color: string; delay: number }) {
  const op = useSharedValue(0.3);
  useEffect(() => {
    op.value = withDelay(
      delay,
      withRepeat(
        withSequence(
          withTiming(1, { duration: 420, easing: Easing.inOut(Easing.quad) }),
          withTiming(0.28, { duration: 420, easing: Easing.inOut(Easing.quad) }),
        ),
        -1,
        false,
      ),
    );
  }, [delay, op]);
  const style = useAnimatedStyle(() => ({ opacity: op.value }));
  return <Animated.View style={[styles.thinkDot, { backgroundColor: color }, style]} />;
}

/**
 * 刚发出消息、首字尚未吐出时的柔和等待提示，避免聊天区完全静止。
 */
export const ThinkingDots = memo(function ThinkingDots({
  t,
  label = '正在思考',
}: {
  t: ReturnType<typeof useTheme>['tokens'];
  label?: string;
}) {
  return (
    <View style={styles.thinkingRow}>
      <View style={styles.dots}>
        <SingleDot color={t.accent} delay={0} />
        <SingleDot color={t.accent} delay={160} />
        <SingleDot color={t.accent} delay={320} />
      </View>
      <Text style={{ color: t.faint, fontSize: 12 }}>{label}</Text>
    </View>
  );
});

const styles = StyleSheet.create({
  switch: {
    width: 44,
    height: 26,
    borderRadius: 13,
    borderWidth: 1,
    justifyContent: 'center',
    paddingHorizontal: 2,
  },
  knob: {
    width: 20,
    height: 20,
    borderRadius: 10,
    shadowOpacity: 0.22,
    shadowRadius: 3,
    shadowOffset: { width: 0, height: 1 },
    elevation: 2,
  },
  thinkingRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingVertical: 10,
  },
  dots: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
  },
  thinkDot: {
    width: 5,
    height: 5,
    borderRadius: 2.5,
  },
});
