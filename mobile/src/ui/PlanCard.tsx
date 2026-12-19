import { Feather } from '@expo/vector-icons';
import { memo, useState } from 'react';
import { Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import { useTheme } from '../theme/ThemeContext';
import { TABULAR_NUMS } from '../theme/tokens';
import { hapticSelect } from './haptics';
import { Markdown } from './Markdown';
import { planProgress, type PlanData } from './plan';

const MAX_STEPS_HEIGHT = 176;

const PlanCardItem = memo(function PlanCardItem({ plan }: { plan: PlanData }) {
  const { tokens: t } = useTheme();
  const [open, setOpen] = useState(true);
  const [showDoc, setShowDoc] = useState(false);

  const { done, total } = planProgress(plan.steps);
  const pct = total > 0 ? Math.min(100, Math.round((done / total) * 100)) : 0;
  const activeStep = plan.steps.find((s) => s.status === 'in_progress');

  return (
    <View style={[styles.card, { backgroundColor: t.panel, borderColor: t.borderStrong, shadowColor: t.shadow }]}>
      <Pressable
        onPress={() => {
          hapticSelect();
          setOpen((v) => !v);
        }}
        accessibilityRole="button"
        accessibilityLabel={`${plan.title} 进度 ${done}/${total}`}
        style={({ pressed }) => [styles.head, pressed && { backgroundColor: t.wash }]}
      >
        <Feather name="check-square" size={14} color={t.accent2} />
        <Text style={[styles.title, { color: t.text }]} numberOfLines={1}>
          {plan.title}
        </Text>
        {!open && activeStep ? (
          <Text style={[styles.activeHint, { color: t.faint }]} numberOfLines={1}>
            · {activeStep.content}
          </Text>
        ) : null}
        <Text style={[styles.count, TABULAR_NUMS, { color: t.dim }]}>
          {done}/{total}
        </Text>
        <Feather name={open ? 'chevron-down' : 'chevron-right'} size={14} color={t.faint} />
      </Pressable>

      <View style={[styles.barTrack, { backgroundColor: t.border }]}>
        <View style={[styles.barFill, { width: `${pct}%`, backgroundColor: t.accentStrong }]} />
      </View>

      {open ? (
        <ScrollView
          style={styles.body}
          contentContainerStyle={styles.bodyContent}
          nestedScrollEnabled
          showsVerticalScrollIndicator={plan.steps.length > 5}
        >
          {plan.steps.map((s, idx) => {
            const isDone = s.status === 'completed';
            const isActive = s.status === 'in_progress';
            const iconName = isDone ? 'check' : isActive ? 'play' : 'circle';
            const iconColor = isDone ? t.green : isActive ? t.accent2 : t.faint;
            const textColor = isDone ? t.faint : isActive ? t.text : t.dim;
            return (
              <View key={idx} style={styles.stepRow}>
                <Feather name={iconName} size={isActive ? 11 : 12} color={iconColor} style={styles.stepIcon} />
                <Text
                  style={[
                    styles.stepText,
                    { color: textColor },
                    isDone && styles.stepDone,
                    isActive && styles.stepActive,
                  ]}
                >
                  {s.content}
                </Text>
              </View>
            );
          })}

          {plan.content ? (
            <View style={styles.docWrap}>
              <Pressable
                onPress={() => {
                  hapticSelect();
                  setShowDoc((v) => !v);
                }}
                style={({ pressed }) => [styles.docBtn, { borderColor: t.border }, pressed && { backgroundColor: t.wash }]}
              >
                <Feather name="file-text" size={12} color={t.dim} />
                <Text style={[styles.docBtnText, { color: t.dim }]}>
                  {showDoc ? '收起说明' : '查看说明'}
                </Text>
              </Pressable>
              {showDoc ? (
                <View style={[styles.docBody, { backgroundColor: t.wash, borderColor: t.border }]}>
                  <Markdown text={plan.content} />
                </View>
              ) : null}
            </View>
          ) : null}
        </ScrollView>
      ) : null}
    </View>
  );
});

export const PlanDock = memo(function PlanDock({ plans }: { plans: PlanData[] }) {
  if (plans.length === 0) return null;
  return (
    <View style={styles.dock}>
      {plans.map((p) => (
        <PlanCardItem key={p.key} plan={p} />
      ))}
    </View>
  );
});

const styles = StyleSheet.create({
  dock: {
    paddingHorizontal: 12,
    paddingTop: 6,
    gap: 6,
  },
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 11,
    overflow: 'hidden',
    shadowOpacity: 0.06,
    shadowRadius: 6,
    shadowOffset: { width: 0, height: 1 },
    elevation: 1,
  },
  head: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 11,
    paddingVertical: 8,
  },
  title: {
    fontSize: 12.5,
    fontWeight: '600',
    flexShrink: 0,
    maxWidth: 180,
  },
  activeHint: {
    fontSize: 11.5,
    flex: 1,
    minWidth: 0,
  },
  count: {
    fontSize: 11.5,
    marginLeft: 'auto',
    fontWeight: '600',
  },
  barTrack: {
    height: 2,
    width: '100%',
  },
  barFill: {
    height: 2,
  },
  body: {
    maxHeight: MAX_STEPS_HEIGHT,
  },
  bodyContent: {
    paddingHorizontal: 11,
    paddingVertical: 7,
    gap: 5,
  },
  stepRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 7,
  },
  stepIcon: {
    marginTop: 3,
    width: 13,
  },
  stepText: {
    flex: 1,
    fontSize: 12,
    lineHeight: 17,
  },
  stepDone: {
    textDecorationLine: 'line-through',
  },
  stepActive: {
    fontWeight: '500',
  },
  docWrap: {
    marginTop: 4,
    gap: 6,
  },
  docBtn: {
    alignSelf: 'flex-start',
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: 6,
    borderWidth: StyleSheet.hairlineWidth,
  },
  docBtnText: {
    fontSize: 11.5,
  },
  docBody: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    paddingHorizontal: 10,
    paddingVertical: 6,
  },
});
