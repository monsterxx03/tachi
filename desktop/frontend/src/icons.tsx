// One icon set, one stroke, three sizes — because "the icons look off" is not a drawing problem.
//
// Every UI glyph across the desktop app goes through this module (lucide-react) so stroke weight,
// optical alignment, and sizing stay consistent across sidebar, titlebar, file tree, attachments,
// review findings, popovers, settings, and launcher. Never pass strokeWidth at a call site.
//
// Two marks stay custom data graphics rather than UI icons:
//   Caret        its box is --caret-size, and the sidebar's fold target depends on that number
//   ContextMeter / CacheRing   data graphics — the arcs carry a numeric proportion
import {
  AlertTriangle,
  BookOpen,
  Bug,
  FileBox,
  FileCode2,
  FileText,
  Folder,
  Globe,
  Image,
  Info,
  Table,
  type LucideIcon,
} from 'lucide-react'

export const ICON_STROKE = 1.75
export const ICON_XS = 12
export const ICON_SM = 14
export const ICON_MD = 16

export function Icon({ as: Glyph, size = ICON_SM, className }: {
  as: LucideIcon
  size?: number
  className?: string
}) {
  return <Glyph size={size} strokeWidth={ICON_STROKE} className={className} aria-hidden="true" />
}

const FILE_KIND_GLYPH: Record<string, LucideIcon> = {
  image: Image,
  markdown: FileText,
  html: Globe,
  pdf: BookOpen,
  csv: Table,
  text: FileCode2,
  binary: FileBox,
  dir: Folder,
  missing: AlertTriangle,
}

export function FileKindIcon({ kind, size = ICON_SM, className }: {
  kind?: string
  size?: number
  className?: string
}) {
  const Glyph = FILE_KIND_GLYPH[kind || ''] || FileText
  const cls = [
    'file-kind-ico',
    kind ? `is-${kind}` : '',
    className || '',
  ].filter(Boolean).join(' ')
  return <Icon as={Glyph} size={size} className={cls} />
}

const SEVERITY_GLYPH: Record<string, LucideIcon> = {
  bug: Bug,
  warn: AlertTriangle,
  info: Info,
}

export function SeverityIcon({ severity, size = ICON_XS }: {
  severity?: string
  size?: number
}) {
  const Glyph = SEVERITY_GLYPH[severity || ''] || Info
  return <Icon as={Glyph} size={size} />
}
