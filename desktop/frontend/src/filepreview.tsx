// The attachment card: a file the agent handed over with SendFile, rendered
// wherever that call happened — the live turn and reloaded history alike, since
// it is rebuilt from the recorded tool call (fileFromSendFileArgs).
//
// Looking at an attachment never happens inside the card. The card is one line of metadata
// (kind, size, whether a preview exists at all) plus the two ways out that belong to the file
// itself (打开 / 在访达中显示); clicking it — or its 预览 button — hands the file to the right-hand
// preview column (previewopen.ts → PreviewPanel), the same column every other file preview uses.
// Mounting the card asks the backend for metadata only; the CONTENT is read when the reader asks
// to see it, and only then.

import { memo, useCallback, useEffect, useState } from 'react'
import { AgentService, type FilePreviewVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { CodeView } from './codeview'
import { FileKindIcon } from './icons'
import { fmtBytes, toLocalAsset, toLocalPath } from './lib'
import { revealFileInTree } from './filereveal'
import { REVEAL_LABEL } from './platform'
import { openFilePreview } from './previewopen'
import { MarkdownBlock } from './markdown'
import type { AttachmentInfo } from './types'

// attachmentPath resolves the path the way the SendFile tool did: an absolute one
// as-is, a relative one against the session's working directory — the model may
// well have written "report.md", and the card has to point at the same file the
// tool sent.
export function attachmentPath(path: string, workDir: string): string {
  if (path.startsWith('/') || !workDir) return path
  return `${workDir.replace(/\/+$/, '')}/${path}`
}

// dirOf is the directory a previewed document resolves its relative references
// against (a README's ![](shot.png)): the file's own directory, which is where
// whoever wrote it meant them to point.
export function dirOf(path: string): string {
  const i = path.lastIndexOf('/')
  return i > 0 ? path.slice(0, i) : ''
}

// FileBody renders one previewed file's CONTENT: the one place where a kind decides how a file is
// drawn. The right-hand preview column, the content column's file view and the image zoom all
// render this, so a kind cannot work in one of them and be missing in another — and preview.go's
// tables stay the single answer to what a file IS (the tree's icon hint is only a hint; this is
// where it is settled).
//
// What each surface adds around it stays with that surface: the preview column's header, the file
// view's header and diff mode. `onExpand` is the one optional gesture a content kind may offer
// outwards (an image's lightbox).
export function FileBody({ meta, path, name, onExpand }: {
  meta: FilePreviewVO
  path: string
  name: string
  onExpand?: () => void
}) {
  const note = meta.truncated ? <TruncatedNotice meta={meta} /> : null
  const expand = onExpand ? <ExpandButton onFull={onExpand} /> : null
  if (meta.error) return <div className="file-preview-note">无法读取：{meta.error}</div>

  switch (meta.kind) {
    case 'image':
      return (
        <>
          <img className="fileview-img" src={toLocalAsset(path, '')} alt={name}
            title="点击全屏查看" onClick={onExpand} />
          {expand}
        </>
      )
    case 'html':
      return (
        <>
          {/* Sandboxed with scripts allowed but WITHOUT allow-same-origin: a
              generated report's charts run, while the document itself sits in an
              opaque origin and can reach neither this page, the Wails bridge, nor
              read anything back out of /local. */}
          <iframe className="fileview-frame" src={toLocalPath(path)} title={name} sandbox="allow-scripts" />
          {expand}
        </>
      )
    case 'pdf':
      return (
        <>
          {/* No sandbox: the frame IS the webview's own PDF viewer (PDFKit), which
              needs the frame unrestricted to lay the pages out. A PDF cannot run
              script here — WebKit's viewer has no script engine — so the frame has
              nothing to isolate it from. */}
          <iframe className="fileview-frame is-pdf" src={toLocalPath(path)} title={name} />
          {expand}
        </>
      )
    case 'csv':
      return (
        <div className="fileview-doc is-table">
          {note}
          <CSVTable meta={meta} />
          {expand}
        </div>
      )
    case 'markdown':
      return (
        <div className="fileview-doc">
          {note}
          <MarkdownBlock text={meta.text || ''} workDir={dirOf(path)} />
          {expand}
        </div>
      )
    case 'text':
      // A previewed text file is SOURCE (codeview.tsx): line numbers, lines that are not re-broken
      // under them, the whole column.
      return (
        <>
          {note}
          <CodeView text={meta.text || ''} language={meta.language} path={path} />
        </>
      )
    default:
      return <div className="file-preview-note">该类型不支持预览</div>
  }
}

// FileCard is the attachment itself. `workDir` is the session's working
// directory, used to resolve a relative SendFile path.
export const FileCard = memo(function FileCard({ file, workDir }: { file: AttachmentInfo; workDir: string }) {
  const path = attachmentPath(file.path, workDir)
  const [meta, setMeta] = useState<FilePreviewVO | null>(null)

  // One cheap call per card (a stat + an 8KB probe): it is what turns the card
  // from "some file" into "README.md · 12.4 KB, previewable".
  useEffect(() => {
    let alive = true
    setMeta(null)
    AgentService.PreviewFile(path, false)
      .then((vo) => { if (alive) setMeta(vo) })
      .catch(() => { /* no backend (simulated mode): the card stays on its fallback icon */ })
    return () => { alive = false }
  }, [path])

  // 预览 opens the right-hand column (previewopen.ts). It is also the moment to show the reader
  // where this file lives, if they have the tree open (filereveal.ts): a select and an expand,
  // never a view switch.
  const open = useCallback(() => {
    revealFileInTree(path)
    openFilePreview(path, file.name)
  }, [path, file.name])

  const canPreview = !!meta?.previewable
  const note = !meta ? '' : meta.kind === 'missing'
    ? '文件已不存在（可能已被移动或删除）'
    : meta.error ? `无法读取：${meta.error}`
      : !meta.previewable ? '不支持预览，用「打开」'
        : ''

  return (
    <div className="file-card">
      <div className={`file-head${canPreview ? ' is-previewable' : ''}`}
        onClick={canPreview ? open : undefined}
        title={canPreview ? '在右侧预览' : undefined}>
        <span className="file-ico" aria-hidden="true"><FileKindIcon kind={meta?.kind} /></span>
        <span className="file-name" title={path}>{file.name}</span>
        {meta && meta.size > 0 ? <span className="file-size">{fmtBytes(meta.size)}</span> : null}
        <span className="file-actions">
          {canPreview ? <button className="file-btn" onClick={(e) => { e.stopPropagation(); open() }}>预览</button> : null}
          {meta && meta.kind !== 'missing' ? (
            <>
              <button className="file-btn" onClick={() => { AgentService.OpenPath(path).catch(() => {}) }}>打开</button>
              <button className="file-btn" onClick={() => { AgentService.RevealPath(path).catch(() => {}) }}>{REVEAL_LABEL}</button>
            </>
          ) : null}
        </span>
      </div>
      {note ? <div className="file-note">{note}</div> : null}
    </div>
  )
})

// CSVTable renders the table the backend parsed: row 0 is the header, the body
// scrolls inside its container, and the header stays put while it does — a
// 200-row export is unreadable once you have lost the column names.
//
// Short rows are padded rather than stretched: a CSV with trailing empty cells
// (what most exporters write) and one that simply omits them must look the same.
function CSVTable({ meta }: { meta: FilePreviewVO }) {
  // The generated binding types every row as possibly null (Go's [][]string), so
  // one pass normalises them: a row is a list of cells, empty when the file has
  // an empty line.
  const rows = (meta.rows || []).map((r) => r || [])
  if (rows.length === 0) return <div className="file-preview-note">空文件</div>

  const [head, ...body] = rows
  const cols = Math.max(head.length, ...body.map((r) => r.length))
  const cell = (r: string[], i: number) => r[i] ?? ''

  return (
    <div className="csv-scroll">
      <table className="csv-table">
        <thead>
          <tr>{Array.from({ length: cols }, (_, i) => <th key={i} title={cell(head, i)}>{cell(head, i)}</th>)}</tr>
        </thead>
        <tbody>
          {body.map((r, ri) => (
            <tr key={ri}>
              {Array.from({ length: cols }, (_, ci) => {
                const v = cell(r, ci)
                return <td key={ci} title={v} className={isNumericCell(v) ? 'is-num' : ''}>{v}</td>
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

// isNumericCell marks a cell for right alignment: numbers read as columns when
// their digits line up, and this is the one bit of spreadsheet convention that a
// plain table needs.
function isNumericCell(v: string): boolean {
  const s = v.trim()
  return s !== '' && /^[-+]?[\d,]*\.?\d+%?$/.test(s)
}

// ExpandButton is the image's way into the lightbox. An explicit button rather
// than "click the content": an iframe swallows clicks on its own area, and every
// kind should offer the same affordance.
function ExpandButton({ onFull }: { onFull: () => void }) {
  return <button className="file-expand" title="全屏查看" aria-label="全屏查看" onClick={onFull}>⤢</button>
}

// TruncatedNotice says the preview is a prefix. The size cap itself is the
// backend's (desktop/preview.go) and is not repeated here — a hard-coded number
// would drift the moment the cap moves.
function TruncatedNotice({ meta }: { meta: FilePreviewVO }) {
  return <div className="file-preview-note">只显示开头（共 {fmtBytes(meta.size)}）</div>
}
