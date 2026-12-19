import { splitMarkdownBlocks } from './markdownSplit';

describe('splitMarkdownBlocks', () => {
  it('returns empty for empty text', () => {
    expect(splitMarkdownBlocks('')).toEqual({ stable: [], tail: '' });
  });

  it('keeps single paragraph in tail', () => {
    expect(splitMarkdownBlocks('hello world')).toEqual({ stable: [], tail: 'hello world' });
  });

  it('splits completed paragraphs into stable blocks', () => {
    const res = splitMarkdownBlocks('第一段\n\n第二段\n\n正在写');
    expect(res.stable).toEqual(['第一段', '第二段']);
    expect(res.tail).toBe('正在写');
  });

  it('never splits inside an open code fence even with blank lines', () => {
    const src = '说明\n\n```ts\nconst a = 1;\n\nconst b = 2;';
    const res = splitMarkdownBlocks(src);
    expect(res.stable).toEqual(['说明']);
    expect(res.tail).toBe('```ts\nconst a = 1;\n\nconst b = 2;');
  });

  it('splits after a closed code fence followed by new paragraph', () => {
    const src = '```ts\nconst a = 1;\n\nconst b = 2;\n```\n\n总结一下';
    const res = splitMarkdownBlocks(src);
    expect(res.stable).toEqual(['```ts\nconst a = 1;\n\nconst b = 2;\n```']);
    expect(res.tail).toBe('总结一下');
  });

  it('keeps loose ordered list items together so numbering stays intact', () => {
    const src = '1. 第一项\n\n2. 第二项\n\n结论';
    const res = splitMarkdownBlocks(src);
    expect(res.stable).toEqual(['1. 第一项\n\n2. 第二项']);
    expect(res.tail).toBe('结论');
  });
});
