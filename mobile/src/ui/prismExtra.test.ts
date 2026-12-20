import { Prism } from 'prism-react-renderer';
import './prismExtra';

describe('prismExtra', () => {
  it('registers the languages the vendored prism does not ship', () => {
    for (const lang of ['bash', 'toml', 'java', 'ruby', 'php', 'diff', 'ini', 'docker', 'makefile']) {
      expect(Prism.languages[lang]).toBeDefined();
    }
    // 自带的仍在
    expect(Prism.languages.go).toBeDefined();
    expect(Prism.languages.tsx).toBeDefined();
  });

  it('runs the global tokenize hooks without throwing (php registers one)', () => {
    // Highlight 每次都会跑 before/after-tokenize 钩子；php 的钩子会用到 markup-templating，
    // 少了那个组件，任何一种语言都会在钩子里崩 —— 这里照 Highlight 的顺序走一遍。
    for (const [language, code] of [
      ['php', '<?php echo 1; ?>'],
      ['text', 'hello'],
    ] as const) {
      const tokens: unknown[] = [];
      const env = { code, grammar: Prism.languages[language], language, tokens };
      expect(() => {
        Prism.hooks.run('before-tokenize', env);
        tokens.push(...Prism.tokenize(code, env.grammar));
        Prism.hooks.run('after-tokenize', env);
      }).not.toThrow();
    }
  });

  it('tokenises a shell script with the added grammar', () => {
    const tokens = Prism.tokenize('echo "hi" # done', Prism.languages.bash);
    const flat = JSON.stringify(tokens);
    expect(flat).toContain('"builtin"');
    expect(flat).toContain('"comment"');
  });
});
