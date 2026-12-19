import { Asset } from 'expo-asset';
import { File } from 'expo-file-system';
import { Feather } from '@expo/vector-icons';
import { memo, useEffect, useMemo, useState } from 'react';
import { Modal, Pressable, StyleSheet, Text, View } from 'react-native';
import { WebView } from 'react-native-webview';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { useTheme } from '../theme/ThemeContext';
import type { ThemeTokens } from '../theme/tokens';
import { hapticLight } from './haptics';

let cachedJS: string | null = null;
/**
 * 渲染过的 SVG 缓存（键为 主题色签名 + 源码）：
 * 1. 来回滚动消息列表时直接展示缓存的矢量图，不再重复执行 5MB 的 mermaid.min.txt；
 * 2. 点击全屏放大时秒开同一份 SVG，省内存且无加载闪烁。
 */
const MAX_SVG_CACHE = 30;
const svgCache = new Map<string, { svg: string; height: number }>();

function cacheKey(theme: ThemeTokens, source: string): string {
  return `${theme.bg}|${theme.accent}|${source}`;
}

function putCache(key: string, entry: { svg: string; height: number }) {
  if (svgCache.has(key)) svgCache.delete(key);
  svgCache.set(key, entry);
  if (svgCache.size > MAX_SVG_CACHE) {
    const oldest = svgCache.keys().next().value;
    if (oldest !== undefined) svgCache.delete(oldest);
  }
}

async function loadMermaidJS(): Promise<string> {
  if (cachedJS) return cachedJS;
  const asset = Asset.fromModule(require('../../assets/mermaid.min.txt'));
  if (!asset.localUri) await asset.downloadAsync();
  cachedJS = await new File(asset.localUri ?? asset.uri).text();
  return cachedJS;
}

function escapeHtml(s: string): string {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

const INLINE_VIEWPORT = 'width=device-width,initial-scale=1,maximum-scale=1';
const ZOOM_VIEWPORT = 'width=device-width,initial-scale=1,user-scalable=yes,maximum-scale=6';
const ZOOM_PADDING = 16;

/** 直接展示已缓存的 SVG（不需要再加载和执行 mermaid.js） */
function buildCachedSvgHtml(svg: string, theme: ThemeTokens, zoom: boolean): string {
  const background = zoom ? theme.bg : 'transparent';
  const wrapPadding = zoom ? `${ZOOM_PADDING}px` : '8px';
  const svgSize = zoom ? 'width:100%;height:auto' : 'max-width:100%;height:auto';
  return `<!doctype html>
<html><head><meta charset="utf-8">
<meta name="viewport" content="${zoom ? ZOOM_VIEWPORT : INLINE_VIEWPORT}">
<style>
  html,body{margin:0;padding:0;background:${background}}
  .wrap{display:flex;align-items:center;justify-content:center;padding:${wrapPadding}}
  svg{${svgSize}}
</style></head>
<body>
<div class="wrap">${svg}</div>
<script>
  if (${zoom}) (function () {
    var svg = document.querySelector('.wrap svg');
    if (!svg) return;
    var h = svg.getBoundingClientRect().height;
    var top = Math.max(${ZOOM_PADDING}, Math.round((window.innerHeight - h) / 2));
    document.querySelector('.wrap').style.paddingTop = top + 'px';
  })();
</script>
</body></html>`;
}

function buildMermaidHtml(
  js: string | null,
  source: string,
  theme: ThemeTokens,
  zoom: boolean,
): string | null {
  if (!js) return null;
  const background = zoom ? theme.bg : 'transparent';
  const wrapPadding = zoom ? `${ZOOM_PADDING}px` : '8px';
  const svgSize = zoom ? 'width:100%;height:auto' : 'max-width:100%;height:auto';
  const reportHeight = !zoom;
  return `<!doctype html>
<html><head><meta charset="utf-8">
<meta name="viewport" content="${zoom ? ZOOM_VIEWPORT : INLINE_VIEWPORT}">
<style>
  html,body{margin:0;padding:0;background:${background}}
  .wrap{display:flex;align-items:center;justify-content:center;padding:${wrapPadding}}
  svg{${svgSize}}
</style></head>
<body>
<div class="wrap"><pre class="mermaid">${escapeHtml(source)}</pre></div>
<script>${js}</script>
<script>
  mermaid.initialize({
    startOnLoad: true,
    securityLevel: 'strict',
    theme: 'base',
    themeVariables: {
      background: '${theme.panel}',
      primaryColor: '${theme.inputBg}',
      primaryTextColor: '${theme.text}',
      primaryBorderColor: '${theme.accent}',
      lineColor: '${theme.accentLine}',
      secondaryColor: '${theme.bg}',
      tertiaryColor: '${theme.sid}',
      fontFamily: '-apple-system, system-ui, sans-serif',
      fontSize: '13px'
    },
    flowchart: { curve: 'basis', useMaxWidth: true }
  });

  if (${reportHeight}) (function () {
    var tries = 0;
    function report() {
      var svg = document.querySelector('.wrap svg');
      if (svg) {
        var h = Math.ceil(svg.getBoundingClientRect().height) + 24;
        if (window.ReactNativeWebView) {
          window.ReactNativeWebView.postMessage(JSON.stringify({ h: h, svg: svg.outerHTML }));
        }
        return;
      }
      if (tries++ < 60) setTimeout(report, 100);
    }
    report();
  })();

  if (${zoom}) (function () {
    var tries = 0;
    function center() {
      var svg = document.querySelector('.wrap svg');
      if (!svg) {
        if (tries++ < 60) setTimeout(center, 100);
        return;
      }
      var h = svg.getBoundingClientRect().height;
      var top = Math.max(${ZOOM_PADDING}, Math.round((window.innerHeight - h) / 2));
      document.querySelector('.wrap').style.paddingTop = top + 'px';
    }
    center();
  })();
</script>
</body></html>`;
}

export const Mermaid = memo(function Mermaid({ source, height = 220 }: { source: string; height?: number }) {
  const { tokens: t } = useTheme();
  const insets = useSafeAreaInsets();
  const key = cacheKey(t, source);
  const initialHit = svgCache.get(key) ?? null;

  const [js, setJs] = useState<string | null>(cachedJS);
  // inline 视图是否直接走缓存：初次无缓存时跑完 mermaid.js 只写缓存不替换当前 inline WebView 的 html，
  // 避免刚画完就闪一次；后续重新挂载或点击全屏放大则直接秒开缓存 SVG。
  const [inlineCached, setInlineCached] = useState<{ svg: string; height: number } | null>(initialHit);
  const [zoomCached, setZoomCached] = useState<string | null>(initialHit?.svg ?? null);
  const [boxHeight, setBoxHeight] = useState(initialHit?.height ?? height);
  const [zoomed, setZoomed] = useState(false);

  useEffect(() => {
    const hit = svgCache.get(key) ?? null;
    setInlineCached(hit);
    setZoomCached(hit?.svg ?? null);
    if (hit) setBoxHeight(hit.height);
  }, [key]);

  useEffect(() => {
    if (inlineCached || js) return;
    let alive = true;
    void loadMermaidJS()
      .then((s) => {
        if (alive) setJs(s);
      })
      .catch(() => {
        // 读不出来就停在占位上
      });
    return () => {
      alive = false;
    };
  }, [js, inlineCached]);

  const html = useMemo(() => {
    if (inlineCached) return buildCachedSvgHtml(inlineCached.svg, t, false);
    return buildMermaidHtml(js, source, t, false);
  }, [inlineCached, js, source, t]);

  const zoomHtml = useMemo(() => {
    if (!zoomed) return null;
    if (zoomCached) return buildCachedSvgHtml(zoomCached, t, true);
    return buildMermaidHtml(js, source, t, true);
  }, [zoomed, zoomCached, js, source, t]);

  return (
    <>
      <View style={[styles.box, { borderColor: t.border, backgroundColor: t.panel }]}>
        {html ? (
          <>
            <WebView
              originWhitelist={['*']}
              source={{ html }}
              style={{ height: boxHeight, backgroundColor: 'transparent' }}
              scrollEnabled={false}
              onMessage={(e) => {
                const raw = e.nativeEvent.data;
                try {
                  const parsed = JSON.parse(raw) as { h?: number; svg?: string };
                  const h = Number(parsed.h);
                  if (Number.isFinite(h) && h > 60) {
                    const next = Math.min(Math.ceil(h), 1600);
                    setBoxHeight((prev) => (prev === next ? prev : next));
                    if (typeof parsed.svg === 'string' && parsed.svg.startsWith('<svg')) {
                      putCache(key, { svg: parsed.svg, height: next });
                      setZoomCached(parsed.svg);
                    }
                  }
                } catch {
                  const h = Number(raw);
                  if (Number.isFinite(h) && h > 60) {
                    const next = Math.min(Math.ceil(h), 1600);
                    setBoxHeight((prev) => (prev === next ? prev : next));
                  }
                }
              }}
            />
            <Pressable
              style={StyleSheet.absoluteFill}
              onPress={() => {
                hapticLight();
                setZoomed(true);
              }}
              accessibilityRole="button"
              accessibilityLabel="放大这张图"
            />
          </>
        ) : (
          <View style={[styles.placeholder, { height: boxHeight }]}>
            <Text style={{ color: t.faint, fontSize: 12 }}>正在准备图的渲染器…</Text>
          </View>
        )}
      </View>

      <Modal
        visible={zoomed}
        animationType="fade"
        onRequestClose={() => setZoomed(false)}
      >
        <View
          style={[
            styles.zoomRoot,
            {
              backgroundColor: t.bg,
              paddingTop: insets.top,
              paddingBottom: insets.bottom,
              paddingLeft: insets.left,
              paddingRight: insets.right,
            },
          ]}
        >
          {zoomHtml ? (
            <WebView
              originWhitelist={['*']}
              source={{ html: zoomHtml }}
              style={{ flex: 1, backgroundColor: t.bg }}
              setBuiltInZoomControls
              setDisplayZoomControls={false}
            />
          ) : null}
          <Pressable
            onPress={() => setZoomed(false)}
            style={[
              styles.closeBtn,
              {
                top: insets.top + 12,
                right: insets.right + 16,
                backgroundColor: t.panel,
                borderColor: t.border,
              },
            ]}
            accessibilityRole="button"
            accessibilityLabel="关闭"
          >
            <Feather name="x" size={17} color={t.text} />
          </Pressable>
        </View>
      </Modal>
    </>
  );
});

const styles = StyleSheet.create({
  box: { borderWidth: 1, borderRadius: 10, marginVertical: 10, overflow: 'hidden' },
  placeholder: { alignItems: 'center', justifyContent: 'center' },
  zoomRoot: { flex: 1 },
  closeBtn: {
    position: 'absolute',
    width: 34,
    height: 34,
    borderRadius: 17,
    borderWidth: 1,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
