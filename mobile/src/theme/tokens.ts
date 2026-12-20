import { Platform } from 'react-native';

/**
 * 与桌面同一份配色 token —— 镜的是 `desktop/frontend/public/base.css` 的**当前**值：
 * 浅色是暖纸（#fcfbf8）配赤陶强调色（#c45d3b），深色是暖炭黑（#1e1d1a）配顶边微高光。
 *
 * 桌面在 96945866「重构为暖纸嵌板视觉风格」里换过整套色板（之前是暖纸 + 墨蓝 / Ayu Mirage
 * 石墨 + 蓝），这里跟着换 —— 手机上任何一个颜色都不该是那次重构之前的。
 *
 * 规矩：不在组件里散落新的硬编码颜色 —— 要加颜色先进 base.css，再同步过来。
 *
 * 三个和桌面「同名但不同值」的地方，都是因为手机上没有那层能力：
 *   • `bgTop`（桌面 --titlebar-bg）是半透明磨砂；手机没有便宜的毛玻璃（blur 要原生模块），
 *     顶栏下面也不是滚动的正文（它是列表的兄弟节点，不叠在上面），所以直接用不透明的 --bg。
 *   • `shadow` 桌面是一组多层 box-shadow；手机只有「一个颜色 + 偏移 + 模糊」，所以拆成
 *     一个颜色 token，偏移/模糊/透明度由用它的那处按桌面的 --shadow-dock / --shadow-2 给。
 *   • `activeRow` 桌面是 --active-row-bg 加一圈 0.5px 的 --active-row-shadow；手机上那圈
 *     细线用 1px 的 --border 画（hairline），底色照抄。
 */
export interface ThemeTokens {
  bg: string;
  /** 顶栏底色：不透明的 --bg（桌面的 --titlebar-bg 是半透明磨砂，见文件头） */
  bgTop: string;
  /** 会话列表那一栏的底色（桌面的导轨 --chrome，比正文画布深一档） */
  sid: string;
  /** 浮起的卡片、输入岛、设置分组（--panel-solid） */
  panel: string;
  /** 内嵌的次级表面：输入框、键帽、小药丸（--panel-2） */
  inputBg: string;
  border: string;
  borderStrong: string;
  wash: string;
  washStrong: string;
  text: string;
  dim: string;
  faint: string;
  title: string;
  accent: string;
  /** 强调色当**文字**用时的那个色（--accent-2） */
  accent2: string;
  /** 强调色当**填充**用、上面压白字时的那个色（--accent-strong） */
  accentStrong: string;
  /** 填充按钮按下去的那一档：永远比 accentStrong 深，不是浅（--accent-strong-hover） */
  accentHover: string;
  accentSoft: string;
  /** 比 accentSoft 还淡一档：过程行 hover、提问卡的头（--accent-softer） */
  accentSofter: string;
  accentRing: string;
  accentLineSoft: string;
  accentLine: string;
  onAccent: string;
  green: string;
  greenWash: string;
  red: string;
  /** 红当填充、上面压白字（--red-strong） */
  redStrong: string;
  redWash: string;
  redLine: string;
  amber: string;
  amberWash: string;
  amberLine: string;
  /** 侧栏选中行：一块浮起来的纸，不是通栏的色块（--active-row-bg） */
  activeRow: string;
  /** 用户气泡：一层浅浅的暖色 + 深色墨水，不是饱和填充（--user-fill / --user-ink） */
  userBg: string;
  userInk: string;
  userInkDim: string;
  codeBg: string;
  codeInk: string;
  /** 围栏代码块头上那条（--code-head） */
  codeHead: string;
  /** 代码块的暖色语法高亮（桌面 --syn-*；分类与 `widgets.css` 的 `.hljs-*` 一致） */
  synKw: string;
  synFn: string;
  synStr: string;
  synNum: string;
  synComment: string;
  cmdInk: string;
  /** 投影的颜色（桌面 --shadow-* 里那个暖黑）；偏移与模糊由使用处给 */
  shadow: string;
  /** 遮罩层（对话框 / 菜单 / 阅读器背后那层） */
  scrim: string;
  switchKnob: string;
}

export const dark: ThemeTokens = {
  bg: '#121316',
  bgTop: '#121316',
  sid: '#0d0e10',
  panel: '#1b1d21',
  inputBg: '#23252a',
  border: 'rgba(255,255,255,0.08)',
  borderStrong: 'rgba(255,255,255,0.16)',
  wash: 'rgba(255,255,255,0.045)',
  washStrong: 'rgba(255,255,255,0.085)',
  text: '#f2f3f5',
  dim: '#a8adb7',
  faint: '#7d828c',
  title: '#f2f3f5',
  accent: '#60a5fa',
  accent2: '#93c5fd',
  accentStrong: '#2563eb',
  accentHover: '#1d4ed8',
  accentSoft: 'rgba(96,165,250,0.16)',
  accentSofter: 'rgba(96,165,250,0.10)',
  accentRing: 'rgba(96,165,250,0.28)',
  accentLineSoft: 'rgba(96,165,250,0.30)',
  accentLine: 'rgba(96,165,250,0.50)',
  onAccent: '#ffffff',
  green: '#4ade80',
  greenWash: 'rgba(74,222,128,0.12)',
  red: '#f87171',
  redStrong: '#dc2626',
  redWash: 'rgba(248,113,113,0.14)',
  redLine: 'rgba(248,113,113,0.45)',
  amber: '#fb923c',
  amberWash: 'rgba(251,146,60,0.13)',
  amberLine: 'rgba(251,146,60,0.32)',
  activeRow: 'rgba(255,255,255,0.10)',
  userBg: '#23252a',
  userInk: '#f2f3f5',
  userInkDim: 'rgba(242,243,245,0.65)',
  codeBg: '#0b0c0e',
  codeInk: '#93c5fd',
  codeHead: '#17181c',
  synKw: '#ff7b72',
  synFn: '#d2a8ff',
  synStr: '#a5d6ff',
  synNum: '#79c0ff',
  synComment: '#8b949e',
  cmdInk: '#f2f3f5',
  shadow: '#000000',
  scrim: 'rgba(0,0,0,0.56)',
  switchKnob: '#ffffff',
};

export const light: ThemeTokens = {
  bg: '#f6f6f7',
  bgTop: '#f6f6f7',
  sid: '#ffffff',
  panel: '#ffffff',
  inputBg: '#f2f3f5',
  border: 'rgba(15,17,21,0.08)',
  borderStrong: 'rgba(15,17,21,0.14)',
  wash: 'rgba(15,17,21,0.045)',
  washStrong: 'rgba(15,17,21,0.08)',
  text: '#111318',
  dim: '#4f545f',
  faint: '#878c97',
  title: '#111318',
  accent: '#2563eb',
  accent2: '#1d4ed8',
  accentStrong: '#2563eb',
  accentHover: '#1d4ed8',
  accentSoft: 'rgba(37,99,235,0.10)',
  accentSofter: 'rgba(37,99,235,0.06)',
  accentRing: 'rgba(37,99,235,0.22)',
  accentLineSoft: 'rgba(37,99,235,0.30)',
  accentLine: 'rgba(37,99,235,0.48)',
  onAccent: '#ffffff',
  green: '#15803d',
  greenWash: 'rgba(21,128,61,0.09)',
  red: '#d92d20',
  redStrong: '#c0392b',
  redWash: 'rgba(217,45,32,0.09)',
  redLine: 'rgba(217,45,32,0.40)',
  amber: '#c2620a',
  amberWash: 'rgba(194,98,10,0.10)',
  amberLine: 'rgba(194,98,10,0.30)',
  activeRow: '#ffffff',
  userBg: '#eef0f3',
  userInk: '#111318',
  userInkDim: 'rgba(17,19,24,0.60)',
  codeBg: '#f4f5f7',
  codeInk: '#1d4ed8',
  codeHead: '#eceef1',
  synKw: '#cf222e',
  synFn: '#8250df',
  synStr: '#0a3069',
  synNum: '#0550ae',
  synComment: '#6e7781',
  cmdInk: '#111318',
  shadow: '#0b1220',
  scrim: 'rgba(15,17,21,0.32)',
  switchKnob: '#ffffff',
};

/** 平台原生等宽字体：iOS 用 Menlo，避免落回松散的默认字体 */
export const MONO_FONT = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

/** 等宽数字，防止实时跳动时数字宽度变化导致抖动 */
export const TABULAR_NUMS = { fontVariant: ['tabular-nums'] as ['tabular-nums'] };

/** 用户可选的三种外观；`system` 跟随手机设置。 */
export type ThemeMode = 'system' | 'light' | 'dark';

export const themes: Record<'light' | 'dark', ThemeTokens> = { light, dark };
