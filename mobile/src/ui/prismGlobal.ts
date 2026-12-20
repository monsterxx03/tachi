import { Prism } from 'prism-react-renderer';

/**
 * prism-react-renderer 自带的 prism 是裁剪过的、不动全局的那一份；prismjs 的语言组件是
 * 往全局 `Prism` 上挂的（官方文档里就是这么扩语言的）。这里只把 Prism 交出去，
 * 具体注册哪些语言在 `CodeHighlight.tsx` 里按需 import。
 */
(globalThis as { Prism?: typeof Prism }).Prism = Prism;
