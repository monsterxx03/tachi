import { codeLanguage } from './codeLang';

describe('codeLanguage', () => {
  it('maps common extensions to prism language ids', () => {
    expect(codeLanguage('main.go')).toBe('go');
    expect(codeLanguage('App.tsx')).toBe('tsx');
    expect(codeLanguage('notes.md')).toBe('markdown');
    expect(codeLanguage('deploy.yml')).toBe('yaml');
    expect(codeLanguage('run.sh')).toBe('bash');
    expect(codeLanguage('src/ui/Chat.TS')).toBe('typescript');
  });

  it('recognises whole-file names without an extension', () => {
    expect(codeLanguage('Dockerfile')).toBe('docker');
    expect(codeLanguage('Makefile')).toBe('makefile');
  });

  it('returns empty for unknown suffixes so the caller shows plain text', () => {
    expect(codeLanguage('README')).toBe('');
    expect(codeLanguage('data.unknownext')).toBe('');
  });
});
