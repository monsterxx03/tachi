import type { AttachmentRef } from '../api/types';

/** 附件那一屏按哪一种看 —— 图片、markdown、纯文本，还是「手机打不开」。 */
export type FileKind = 'image' | 'markdown' | 'text' | 'other';

/** 没有 mime 可用时按名字兜底；大小写不敏感，`.MD` 也是 markdown。 */
const MARKDOWN_EXT = /\.(md|markdown|mdx)$/i;

const IMAGE_MIME: Record<string, string> = {
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.gif': 'image/gif',
  '.heic': 'image/heic',
};

/** 能当纯文本摊开看的后缀（和桌面 `previewMimeType` 认的那批对得上）。 */
const TEXT_EXT =
  /\.(md|markdown|mdx|txt|log|go|ts|tsx|js|jsx|json|ya?ml|toml|sh|css|html|xml|sql|py|rs|java|c|h|cc|cpp|hpp|rb|php|swift|kt|dart|ini|conf|cfg|proto|graphql|csv|tsv)$/;

/**
 * 预览接口那条路按文件名猜的 mime：会话里的文件只有路径和名字，没有 AttachmentRef 的 mimeType。
 * 只用来给 FileViewer 选渲染方式（图片 / markdown / 文本 / 其它）；服务端回的 Content-Type
 * 不在这里 —— 它决定的是取回那一步怎么读。
 *
 * **不认识的后缀必须落到 `application/octet-stream`（→ `other`，显示「手机打不开」）**：
 * 统一给 `text/plain` 会把 pdf、压缩包这些二进制当文本摊在屏幕上，一屏乱码。
 * 无后缀 / 点开头的文件名（`Makefile`、`.env`）按文本处理。
 */
export function previewMimeType(name: string): string {
  const lower = name.toLowerCase();
  const base = lower.slice(lower.lastIndexOf('/') + 1);
  const dot = base.lastIndexOf('.');
  const ext = dot > 0 ? base.slice(dot) : '';
  const image = IMAGE_MIME[ext];
  if (image) return image;
  if (ext === '.md' || ext === '.markdown') return 'text/markdown';
  if (ext === '' || TEXT_EXT.test(ext)) return 'text/plain';
  return 'application/octet-stream';
}

/**
 * 一个附件该怎么看。
 *
 * mime 是权威的（桌面那边按扩展名给：`.md` → `text/markdown`），但它不是唯一可信的来源 ——
 * 旧记录里可能是 `text/plain`，而文件本身明明是 markdown，所以扩展名再兜一次底。
 *
 * **markdown 必须在 text 之前判**：`text/markdown` 也以 `text/` 开头，先判 text 就等于
 * 永远走不到渲染那一步 —— 附件阅读器当初就是这么把一份 md 当源码摊在屏幕上的。
 */
export function fileKind(file: Pick<AttachmentRef, 'mimeType' | 'name'>): FileKind {
  const mime = file.mimeType.toLowerCase();
  if (mime.startsWith('image/')) return 'image';
  if (mime === 'text/markdown' || mime === 'text/x-markdown' || MARKDOWN_EXT.test(file.name)) {
    return 'markdown';
  }
  if (mime.startsWith('text/') || mime === 'application/json') return 'text';
  return 'other';
}
