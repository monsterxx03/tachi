import { Feather } from '@expo/vector-icons';
import { useMemo, useState } from 'react';
import {
  Modal,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { useTheme } from '../theme/ThemeContext';
import { hapticSuccess } from './haptics';

/**
 * 可搜索的模型切换弹窗（手机版的 `/model` 体验，也可从聊天顶部模型药丸直接点开）。
 */
export function ModelPicker({
  providers,
  current,
  initialQuery = '',
  readOnly,
  onPick,
  onClose,
}: {
  providers: string[];
  current: string;
  initialQuery?: string;
  readOnly?: boolean;
  onPick: (name: string) => void;
  onClose: () => void;
}) {
  const { tokens: t } = useTheme();
  const [query, setQuery] = useState(initialQuery);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return providers;
    const prefix: string[] = [];
    const sub: string[] = [];
    for (const p of providers) {
      const low = p.toLowerCase();
      if (low.startsWith(q)) prefix.push(p);
      else if (low.includes(q)) sub.push(p);
    }
    return [...prefix, ...sub];
  }, [providers, query]);

  const choose = (name: string) => {
    if (readOnly) return;
    hapticSuccess();
    onPick(name);
    onClose();
  };

  return (
    <Modal visible transparent animationType="fade" onRequestClose={onClose}>
      <Pressable
        style={[styles.backdrop, { backgroundColor: t.scrim }]}
        onPress={onClose}
      >
        <Pressable
          onPress={() => {}}
          style={[
            styles.dialog,
            { backgroundColor: t.panel, borderColor: t.border, shadowColor: t.shadow },
          ]}
        >
          <View style={styles.head}>
            <Text style={[styles.title, { color: t.text }]}>切换模型</Text>
            <Pressable onPress={onClose} hitSlop={10} accessibilityRole="button" accessibilityLabel="关闭">
              <Feather name="x" size={16} color={t.faint} />
            </Pressable>
          </View>

          <View style={[styles.searchBox, { backgroundColor: t.inputBg, borderColor: t.borderStrong }]}>
            <Feather name="search" size={14} color={t.faint} />
            <TextInput
              value={query}
              onChangeText={setQuery}
              autoFocus
              autoCapitalize="none"
              autoCorrect={false}
              placeholder="搜模型名…"
              placeholderTextColor={t.faint}
              returnKeyType="done"
              onSubmitEditing={() => {
                if (filtered.length > 0 && !readOnly) choose(filtered[0]);
              }}
              style={[styles.searchInput, { color: t.text }]}
            />
            {query ? (
              <Pressable onPress={() => setQuery('')} hitSlop={8}>
                <Feather name="x-circle" size={14} color={t.faint} />
              </Pressable>
            ) : null}
          </View>

          <ScrollView
            style={styles.list}
            contentContainerStyle={styles.listInner}
            keyboardShouldPersistTaps="always"
          >
            {filtered.length === 0 ? (
              <Text style={[styles.empty, { color: t.faint }]}>
                {providers.length === 0 ? '这台电脑还没有配置可用模型' : '没有匹配的模型'}
              </Text>
            ) : (
              filtered.map((name) => {
                const on = name === current;
                return (
                  <Pressable
                    key={name}
                    disabled={readOnly}
                    onPress={() => choose(name)}
                    style={({ pressed }) => [
                      styles.row,
                      {
                        borderColor: on ? t.accentLine : t.border,
                        backgroundColor: on
                          ? t.accentSoft
                          : pressed
                            ? t.wash
                            : 'transparent',
                        opacity: readOnly ? 0.5 : 1,
                      },
                    ]}
                  >
                    <Text
                      style={{
                        color: on ? t.accent2 : t.text,
                        fontSize: 13.5,
                        fontWeight: on ? '600' : '400',
                        flex: 1,
                      }}
                      numberOfLines={1}
                    >
                      {name}
                    </Text>
                    {on ? <Feather name="check" size={14} color={t.accent2} /> : null}
                  </Pressable>
                );
              })
            )}
          </ScrollView>

          <Text style={[styles.hint, { color: t.faint }]}>
            {readOnly ? '这段对话由别的任务占用，暂时不能切换模型。' : '只影响这段对话，不改电脑上的默认模型。'}
          </Text>
        </Pressable>
      </Pressable>
    </Modal>
  );
}

const styles = StyleSheet.create({
  backdrop: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'flex-start',
    paddingHorizontal: 20,
    paddingTop: 84,
  },
  dialog: {
    width: '100%',
    maxWidth: 420,
    maxHeight: '72%',
    borderRadius: 14,
    borderWidth: 1,
    padding: 15,
    gap: 10,
    shadowOpacity: 0.16,
    shadowRadius: 20,
    shadowOffset: { width: 0, height: 8 },
    elevation: 8,
  },
  head: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
  },
  title: { fontSize: 15, fontWeight: '600' },
  searchBox: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    height: 38,
    borderWidth: 1,
    borderRadius: 9,
    paddingHorizontal: 10,
  },
  searchInput: { flex: 1, fontSize: 14, padding: 0 },
  list: { maxHeight: 280 },
  listInner: { gap: 7 },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    borderWidth: 1,
    borderRadius: 9,
    paddingHorizontal: 12,
    paddingVertical: 11,
  },
  empty: { fontSize: 12.5, textAlign: 'center', paddingVertical: 18 },
  hint: { fontSize: 11.5, lineHeight: 16 },
});
