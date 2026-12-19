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
  bg: '#1e1d1a',
  bgTop: '#1e1d1a',
  sid: '#161513',
  panel: '#282622',
  inputBg: '#2e2c27',
  border: 'rgba(255,245,230,0.08)',
  borderStrong: 'rgba(255,245,230,0.14)',
  wash: 'rgba(255,245,230,0.048)',
  washStrong: 'rgba(255,245,230,0.078)',
  text: '#eeeae1',
  dim: '#b4ada1',
  faint: '#a19a8e',
  title: '#eeeae1',
  accent: '#dc7b5b',
  accent2: '#e79476',
  accentStrong: '#c25b39',
  accentHover: '#a84a2b',
  accentSoft: 'rgba(220,123,91,0.16)',
  accentSofter: 'rgba(220,123,91,0.10)',
  accentRing: 'rgba(220,123,91,0.28)',
  accentLineSoft: 'rgba(220,123,91,0.30)',
  accentLine: 'rgba(220,123,91,0.48)',
  onAccent: '#ffffff',
  green: '#69be8c',
  greenWash: 'rgba(105,190,140,0.12)',
  red: '#ec7779',
  redStrong: '#b8333a',
  redWash: 'rgba(236,119,121,0.14)',
  redLine: 'rgba(236,119,121,0.45)',
  amber: '#e2a556',
  amberWash: 'rgba(226,165,86,0.13)',
  amberLine: 'rgba(226,165,86,0.30)',
  activeRow: 'rgba(255,248,236,0.10)',
  userBg: '#2a2824',
  userInk: '#f0ece4',
  userInkDim: 'rgba(240,236,228,0.65)',
  codeBg: '#171613',
  codeInk: '#e79476',
  codeHead: '#22201c',
  synKw: '#e28769',
  synFn: '#8cb4de',
  synStr: '#84c094',
  synNum: '#dfb16c',
  synComment: '#857f74',
  cmdInk: '#eeeae1',
  shadow: '#000000',
  scrim: 'rgba(10,9,8,0.44)',
  switchKnob: '#ffffff',
};

export const light: ThemeTokens = {
  bg: '#fcfbf8',
  bgTop: '#fcfbf8',
  sid: '#f1ede6',
  panel: '#ffffff',
  inputBg: '#f4f0e8',
  border: 'rgba(42,34,24,0.085)',
  borderStrong: 'rgba(42,34,24,0.14)',
  wash: 'rgba(42,34,24,0.045)',
  washStrong: 'rgba(42,34,24,0.075)',
  text: '#22201d',
  dim: '#5c574f',
  faint: '#656058',
  title: '#22201d',
  accent: '#c45d3b',
  accent2: '#ae4c2c',
  accentStrong: '#ad4c2d',
  accentHover: '#96401f',
  accentSoft: 'rgba(196,93,59,0.12)',
  accentSofter: 'rgba(196,93,59,0.075)',
  accentRing: 'rgba(196,93,59,0.24)',
  accentLineSoft: 'rgba(196,93,59,0.30)',
  accentLine: 'rgba(196,93,59,0.48)',
  onAccent: '#ffffff',
  green: '#25704a',
  greenWash: 'rgba(37,112,74,0.09)',
  red: '#b93538',
  redStrong: '#b03134',
  redWash: 'rgba(185,53,56,0.10)',
  redLine: 'rgba(185,53,56,0.42)',
  amber: '#9b5b10',
  amberWash: 'rgba(155,91,16,0.10)',
  amberLine: 'rgba(155,91,16,0.30)',
  activeRow: 'rgba(255,255,255,0.88)',
  userBg: '#f2eee6',
  userInk: '#22201d',
  userInkDim: 'rgba(34,32,29,0.62)',
  codeBg: '#f5f2eb',
  codeInk: '#a6462b',
  codeHead: '#ede9e0',
  synKw: '#a6462b',
  synFn: '#365c85',
  synStr: '#2f6d49',
  synNum: '#98601c',
  synComment: '#7d776d',
  cmdInk: '#22201d',
  shadow: '#241c12',
  scrim: 'rgba(26,22,16,0.16)',
  switchKnob: '#ffffff',
};

/** 平台原生等宽字体：iOS 用 Menlo，避免落回松散的默认字体 */
export const MONO_FONT = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

/** 等宽数字，防止实时跳动时数字宽度变化导致抖动 */
export const TABULAR_NUMS = { fontVariant: ['tabular-nums'] as ['tabular-nums'] };

/** 用户可选的三种外观；`system` 跟随手机设置。 */
export type ThemeMode = 'system' | 'light' | 'dark';

export const themes: Record<'light' | 'dark', ThemeTokens> = { light, dark };
