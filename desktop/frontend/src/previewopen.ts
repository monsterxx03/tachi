// The one way to ask the app to show a file in the right-hand preview column.
//
// Everything that offers a preview — an attachment card in the conversation, a file link in a
// reply, the diff panel's 预览, the plan panel — lives deep inside react-markdown's component map
// and does not have App's state. It is passed through a module-level slot for the same reason
// filereveal.ts is: the app has exactly ONE right-hand column, and one subscriber is all there is.
// A file preview never opens an overlay of its own: the reader asked to look at a file, and the
// column beside the conversation is where this app looks at files.

export type PreviewTarget =
  | { kind: 'file'; path: string; name?: string }
  | { kind: 'markdown'; title: string; text: string; workDir?: string; source?: string }

let openHandler: ((target: PreviewTarget) => void) | null = null

// onOpenPreview registers App's handler for as long as the app is mounted.
export function onOpenPreview(fn: (target: PreviewTarget) => void): () => void {
  openHandler = fn
  return () => {
    if (openHandler === fn) openHandler = null
  }
}

// openFilePreview shows a file on disk in the right-hand preview column.
export function openFilePreview(path: string, name?: string): void {
  if (!path) return
  openHandler?.({ kind: 'file', path, name })
}

// openMarkdownPreview shows markdown text that is not read from a file at click time (a plan's
// body comes from the panel's own payload). `source` is what a 引用 attaches as its file — the
// plan's path when there is one — so the model still receives an absolute path.
export function openMarkdownPreview(title: string, text: string, opts?: { workDir?: string; source?: string }): void {
  openHandler?.({ kind: 'markdown', title, text, workDir: opts?.workDir, source: opts?.source })
}
