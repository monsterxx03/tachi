// 补上 prism-react-renderer 自带那一份里没有的语言（bash / toml / java / ruby / php /
// diff / ini / docker / makefile）。必须排在 prismGlobal 后面：语言组件是往全局 Prism 上挂的。
import './prismGlobal';
import 'prismjs/components/prism-bash';
import 'prismjs/components/prism-toml';
import 'prismjs/components/prism-java';
import 'prismjs/components/prism-ruby';
// php 的钩子无条件调用 Prism.languages['markup-templating']，缺了它所有语言的高亮都会崩
import 'prismjs/components/prism-markup-templating';
import 'prismjs/components/prism-php';
import 'prismjs/components/prism-diff';
import 'prismjs/components/prism-ini';
import 'prismjs/components/prism-docker';
import 'prismjs/components/prism-makefile';
