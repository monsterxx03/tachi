import { useMemo } from 'react';
import { Dimensions, StyleSheet, useWindowDimensions, View } from 'react-native';
import { Gesture, GestureDetector } from 'react-native-gesture-handler';
import { Easing, runOnJS, useAnimatedStyle, useSharedValue, withTiming } from 'react-native-reanimated';
import { hapticLight } from './haptics';

/**
 * 左缘手势区宽度：30pt 让贴膜和手机壳边缘也能轻松起手。
 * 配合严格「只认右划」阈值（activeOffsetX(10) + failOffsetX(-8)），不会抢走代码块左滑，
 * 且从 header（58pt）下方开始铺设，不会挡住左上角返回键点击。
 */
const EDGE_BACK_ZONE = 30;
/** 默认宽度兜底（供测试或静态读取）；运行时以 useWindowDimensions() 为准 */
export const SCREEN = Dimensions.get('window').width;

/**
 * 从屏幕左缘往右划 = 返回上一屏。手势与动画全在 UI 线程执行。
 *
 * 动画走完把整页推到屏幕右侧；`onBack` 之后要不要把画面拉回原位，取决于这页还在不在：
 * - **默认归位**（调用方不声明）——`onBack` 只是换内容（退到上一级、收起侧栏），页面还挂着。
 *   不归位的话画面停在屏幕外：手机端会话列表垫在聊天页下面，露出来的就是列表，而且盖在上面
 *   的容器还挡着触摸，表现成「退回列表并卡死」。宁可默认安全。
 * - `{ unmounts: true }`——`onBack` 会让这一页卸载（关闭浮层 / 离开这一屏）。这时不在卸载前
 *   归位，否则会闪回原位造成撕裂。
 */
export function useEdgeBack(onBack?: () => void, opts?: { unmounts?: boolean }) {
  const resetOnBack = !(opts?.unmounts ?? false);
  const { width } = useWindowDimensions();
  const screenW = width > 0 ? width : SCREEN;
  const tx = useSharedValue(0);
  const crossed = useSharedValue(false);

  const gesture = useMemo(
    () =>
      Gesture.Pan()
        .enabled(!!onBack)
        // 单正值只认往右：>= 10px 激活；往左 8px 或竖着 22px 立即让给滚动与内部操作
        .activeOffsetX(10)
        .failOffsetX(-8)
        .failOffsetY([-22, 22])
        .onBegin(() => {
          crossed.value = false;
        })
        .onUpdate((e) => {
          const next = Math.max(0, Math.min(screenW, e.translationX));
          tx.value = next;
          const over = next > screenW * 0.25;
          if (over !== crossed.value) {
            crossed.value = over;
            if (over) runOnJS(hapticLight)();
          }
        })
        .onEnd((e) => {
          const done = tx.value > screenW * 0.25 || e.velocityX > 650;
          if (done && onBack) {
            if (!crossed.value) runOnJS(hapticLight)();
            tx.value = withTiming(screenW, { duration: 170, easing: Easing.out(Easing.quad) }, (finished) => {
              if (!finished) return;
              runOnJS(onBack)();
              // 仅在组件不会卸载（如宽屏切换侧栏）时立刻归位，否则会在卸载前闪回原位造成撕裂
              if (resetOnBack) tx.value = 0;
            });
            return;
          }
          tx.value = withTiming(0, { duration: 160, easing: Easing.out(Easing.cubic) });
        })
        .onFinalize((_e, success) => {
          crossed.value = false;
          if (!success && tx.value > 0 && tx.value < screenW) {
            tx.value = withTiming(0, { duration: 140, easing: Easing.out(Easing.cubic) });
          }
        }),
    [onBack, resetOnBack, screenW, tx, crossed],
  );

  const style = useAnimatedStyle(() => ({
    transform: [{ translateX: tx.value }],
  }));
  return { gesture, style };
}

/**
 * 挂左缘返回手势的透明条：放在页面根节点内容之后，从顶栏下方开始铺设，不遮挡返回按钮。
 */
export function EdgeBackZone({ gesture }: { gesture: ReturnType<typeof Gesture.Pan> }) {
  return (
    <GestureDetector gesture={gesture}>
      <View style={styles.zone} />
    </GestureDetector>
  );
}

/** 整页右滑：往右推够这么多才认领（单正值只设右半边） */
const PAGE_SWIPE = 18;

/**
 * 整页往右推 = 进下一个页面（会话列表页右滑进电脑清单）。
 * 18px 横向激活 + 26px 纵向容差，贴合单手拇指自然弧线，不再轻易因为微斜而失灵。
 */
export function usePageSwipe(onSwipe?: () => void) {
  const { width } = useWindowDimensions();
  const screenW = width > 0 ? width : SCREEN;
  const tx = useSharedValue(0);
  const crossed = useSharedValue(false);

  const gesture = useMemo(
    () =>
      Gesture.Pan()
        .enabled(!!onSwipe)
        .activeOffsetX(PAGE_SWIPE)
        .failOffsetX(-10)
        .failOffsetY([-26, 26])
        .onBegin(() => {
          crossed.value = false;
        })
        .onUpdate((e) => {
          const next = Math.max(0, Math.min(screenW, e.translationX));
          tx.value = next;
          const over = next > screenW * 0.25;
          if (over !== crossed.value) {
            crossed.value = over;
            if (over) runOnJS(hapticLight)();
          }
        })
        .onEnd((e) => {
          const done = tx.value > screenW * 0.25 || e.velocityX > 650;
          if (done && onSwipe) {
            if (!crossed.value) runOnJS(hapticLight)();
            tx.value = withTiming(screenW, { duration: 170, easing: Easing.out(Easing.quad) }, (finished) => {
              if (!finished) return;
              runOnJS(onSwipe)();
              tx.value = 0;
            });
            return;
          }
          tx.value = withTiming(0, { duration: 160, easing: Easing.out(Easing.cubic) });
        })
        .onFinalize((_e, success) => {
          crossed.value = false;
          if (!success && tx.value > 0 && tx.value < screenW) {
            tx.value = withTiming(0, { duration: 140, easing: Easing.out(Easing.cubic) });
          }
        }),
    [onSwipe, screenW, tx, crossed],
  );

  const style = useAnimatedStyle(() => ({
    transform: [{ translateX: tx.value }],
  }));
  return { gesture, style };
}

const styles = StyleSheet.create({
  zone: {
    position: 'absolute',
    left: 0,
    top: 58,
    bottom: 0,
    width: EDGE_BACK_ZONE,
    zIndex: 10,
  },
});
