// The file view: one file, read in the content column.
//
// It is the OTHER half of the file tree — the tree navigates, this reads — and it takes the column
// the conversation was in rather than a box of its own, because reading a document needs that width
// (design §4.7). The conversation stays MOUNTED underneath it (only inert): its scroll position, the
// composer's draft and a streaming reply all survive a look at a file, which is the same bargain the
// settings page makes and the reason it is not unmounted.
//
// Three rules live here rather than in the tree:
//
//   - ⌘F belongs to this view while it is up. The text on screen is the file's, not the
//     conversation's (its own find bar is closed while this view stands), and find.tsx's stack makes
//     the topmost host the owner — this one mounts last.
//   - Esc leaves. It is a view with its own two ways in and out, exactly like the settings page.
//   - THE BODY IS NEVER REWRITTEN FROM THE POLL. When the file moves on disk the reader gets a line
//     offering to re-read it; re-reading on its own would reflow a document under their eyes, in the
//     one place they chose to look (design §8.4).
//   - A SELECTION is a thing the reader can act on: 复制, or ask the conversation about it
//     (selask.tsx). The menu is the same one the attachment card's preview gets, because the text
//     under the pointer is the same text.

import { useEffect, useRef, useState } from 'react'
import { ArrowLeft } from 'lucide-react'
import { AgentService, type FilePreviewVO, type TurnDiffVO } from '../bindings/github.com/monsterxx03/tachi/desktop'
import { CodeView } from './codeview'
import { DiffCounts, DiffLines, setDiffSplit, useDiffSplit } from './diff'
import { FileBody } from './filepreview'
import { FindBar, FindButton, useFind } from './find'
import { Icon, ICON_XS } from './icons'
import { copyText, fmtBytes, toLocalAsset } from './lib'
import { REVEAL_LABEL } from './platform'
import { SelectionAsk } from './selask'
import { ImageViewer } from './viewer'
import type { FileTreeApi, FileViewMode } from './useFileTree'

// relPath is a file's path as the header shows it: the part below its root, with the root's label in
// front of it when that root has one. The label comes from the BACKEND (rootLabels: "" is the primary
// root, otherwise the root's base name — or its full path when two roots share one), so this is only
// the arithmetic on two paths the view already holds.
function relPath(root: string, label: string, path: string): string {
	const rel = root && path.startsWith(root) ? path.slice(root.length).replace(/^\/+/, '') : path
	return label ? `${label}/${rel}` : rel
}

// stampTime renders a modification time as the header's short clock (12:03), computed from the poll's
// millisecond value rather than from a date string: the backend hands over what stat said.
function stampTime(ms: number): string {
	const d = new Date(ms)
	if (Number.isNaN(d.getTime())) return ''
	return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

// FileDiffBody is the OTHER reading of the file this view holds: its uncommitted changes, against
// git HEAD. The tree's 「只看改动」 list opens a row in this mode — reviewing what is uncommitted is
// one gesture there and should not dead-end in 「打开文件」 — and the header offers the switch both
// ways, so the two readings of one file are one view with a flag rather than two surfaces.
//
// The diff is read ONCE per open, like the file itself: it is a statement about a moment (the
// backend diffs the working tree as it is now), and the poll's 「文件已更新」 line is what tells the
// reader the disk has moved since they opened it.
function FileDiffBody({ sessionId, path, nonce }: { sessionId: string; path: string; nonce: number }) {
	const [diff, setDiff] = useState<TurnDiffVO | null>(null)
	const [error, setError] = useState('')
	const split = useDiffSplit()

	useEffect(() => {
		let alive = true
		setDiff(null)
		setError('')
		AgentService.GetTurnDiff(sessionId, [path])
			.then((vo) => { if (alive) setDiff(vo || null) })
			.catch((e) => { if (alive) setError(String(e)) })
		return () => { alive = false }
	}, [sessionId, path, nonce])

	if (error) {
		return <div className="fileview-empty"><div>读不到这个文件的改动</div><div className="fileview-hint">{error}</div></div>
	}
	if (!diff) return <div className="fileview-empty">读取改动…</div>

	const file = (diff.files || [])[0]
	if (!file) {
		// A file that is no longer uncommitted (committed, reverted, ignored) is not an error — the
		// answer is the fact, and the backend's note explains the case that has one.
		return (
			<div className="fileview-empty">
				<div>这个文件现在没有未提交的改动（可能已经提交）</div>
				{diff.note ? <div className="fileview-hint">{diff.note}</div> : null}
			</div>
		)
	}
	return (
		<div className="fileview-diff">
			{/* The header already names the file, so this line carries only what the DIFF says about
			    it: its badges, the comparison and the counts. */}
			<div className="fileview-diff-head">
				{file.oldPath && file.oldPath !== file.path ? (
					<span className="diff-badge" title={`原路径 ${file.oldPath}`}>重命名</span>
				) : null}
				{file.created ? <span className="diff-badge is-new">新增</span> : null}
				{file.deleted ? <span className="diff-badge is-gone">删除</span> : null}
				{file.binary ? <span className="diff-badge">二进制</span> : null}
				<span className="fileview-diff-source">与 git HEAD 对照</span>
				{/* The same layout switch the review panel has, in this surface too — and the same ONE
				    setting behind it (setDiffSplit): the reader picked 左右 because that is how they read
				    a diff, not because of which surface they were standing in. A second, local copy is
				    how one file comes out 上下 here and 左右 in the panel. */}
				<span className="diff-layout" role="group" aria-label="diff 布局">
					<button type="button" className={`diff-layout-btn${split ? '' : ' is-on'}`}
						aria-pressed={!split} title="上下：改动的两个版本逐行对照，长行整行横着看"
						onClick={() => setDiffSplit(false)}>上下</button>
					<button type="button" className={`diff-layout-btn${split ? ' is-on' : ''}`}
						aria-pressed={split} title="左右：旧的一列、新的一列，一行一行对齐着看"
						onClick={() => setDiffSplit(true)}>左右</button>
				</span>
				<DiffCounts added={file.added} removed={file.removed} />
			</div>
			{file.binary ? (
				<div className="diff-panel-empty">二进制文件，git 不逐行比较</div>
			) : file.hunks?.length ? (
				<DiffLines hunks={file.hunks} lineNumbers split={split} />
			) : (
				<div className="diff-panel-empty">没有内容改动（可能是权限或重命名）</div>
			)}
		</div>
	)
}

export function FileView({ api, sessionId, onBack, onInsertRef }: {
	api: FileTreeApi
	sessionId: string
	onBack: () => void
	onInsertRef?: (path: string) => void
}) {
	const selected = api.selected
	const path = selected?.path || ''
	// What this view is reading: the file, or its uncommitted changes. The row that opened it decides
	// (see useFileTree's OpenFile.mode); the buttons in the header switch it from either side.
	const [mode, setMode] = useState<FileViewMode>(selected?.mode || 'preview')
	const [meta, setMeta] = useState<FilePreviewVO | null>(null)
	const [showSource, setShowSource] = useState(false)
	const [zoom, setZoom] = useState(false)
	// What the file looked like when this view READ it. The poll's answer for the same path is
	// compared against it, which is how 「文件已更新」 knows there is something new to offer.
	const [read, setRead] = useState<{ mtimeMs: number; size: number } | null>(null)
	const [nonce, setNonce] = useState(0)
	const bodyRef = useRef<HTMLDivElement>(null)
	const find = useFind(bodyRef)

	// The row that opened this file says what to read first (a change-list row is a diff, a file-tree
	// row is the file). Keyed by the SELECTION object, not by path and mode: clicking the same diff row
	// again means "show me the diff" again, and by then the reader may have switched to the file.
	useEffect(() => {
		setMode(selected?.mode || 'preview')
	}, [selected])

	// One read per file (and per explicit re-read). The stamp is taken AFTER the content, from the
	// same stat the poll uses, so the two are comparable — and a content read that failed still gets a
	// stamp, because "it is gone" is exactly what the header has to be able to say.
	//
	// Nothing is read while the diff is on screen: it is a different question, asked by FileDiffBody,
	// and reading a 50MB file to head a diff the reader is not looking at would be work for nobody.
	useEffect(() => {
		if (!path || mode !== 'preview') { setMeta(null); setRead(null); return }
		let alive = true
		setMeta(null)
		void (async () => {
			try {
				const vo = await AgentService.PreviewFile(path, true)
				if (!alive) return
				setMeta(vo || null)
			} catch {
				if (!alive) return
				setMeta({ path, name: selected?.name || path, kind: 'missing', size: 0, language: '', previewable: false, text: '', rows: [], truncated: false, error: '读取失败' } as FilePreviewVO)
			}
			try {
				const [st] = (await AgentService.PollWorkspacePaths(sessionId, [path])) || []
				if (!alive) return
				setRead(st && st.exists ? { mtimeMs: st.mtimeMs || 0, size: st.size || 0 } : null)
			} catch { if (alive) setRead(null) }
		})()
		return () => { alive = false }
	}, [path, sessionId, nonce, mode, selected?.name])

	// Esc leaves the view. Claimed (preventDefault) so nothing behind it treats the same press as its
	// own dismissal — the chat is inert here but its window-level listeners are alive. A bar that is
	// OPEN has already stopped this event before it gets here (find.tsx runs in the capture phase).
	useEffect(() => {
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape' || e.defaultPrevented) return
			e.preventDefault()
			onBack()
		}
		window.addEventListener('keydown', onKey)
		return () => window.removeEventListener('keydown', onKey)
	}, [onBack])

	useEffect(() => { setShowSource(false) }, [path])

	// Scroll to and briefly highlight a requested line number (e.g. from Cmd+clicking main.go:42 in terminal).
	useEffect(() => {
		const line = selected?.line
		if (!line || !meta || mode !== 'preview') return
		const body = bodyRef.current
		if (!body) return
		let flashTimer = 0
		const raf = window.requestAnimationFrame(() => {
			const ln = body.querySelector<HTMLElement>(`.cv-ln[data-ln="${line}"]`)
			if (!ln) return
			const row = ln.closest<HTMLElement>('.cv-line') || ln
			row.scrollIntoView({ block: 'center', inline: 'nearest' })
			row.classList.remove('is-jump-flash')
			void row.offsetWidth
			row.classList.add('is-jump-flash')
			flashTimer = window.setTimeout(() => row.classList.remove('is-jump-flash'), 1600)
		})
		return () => {
			window.cancelAnimationFrame(raf)
			window.clearTimeout(flashTimer)
		}
	}, [selected?.path, selected?.line, selected?.lineNonce, meta, mode, showSource])

	const current = path ? api.polledState(path) : undefined
	// Two things the poll can tell a reader who is looking at a file: what they are reading has moved
	// on, or it is not there any more. Both are OFFERS (the button re-reads; nothing happens on its
	// own), and both need the fact that the view READ the file — a file nobody read has no baseline to
	// compare against.
	const gone = !!read && !!current && !current.exists
	const moved = !!read && !!current && current.exists &&
		(current.mtimeMs !== read.mtimeMs || current.size !== read.size)
	const note = !meta ? ''
		: meta.kind === 'missing' ? '文件已不存在（可能已被移动或删除）'
			: meta.kind === 'dir' ? '目录本身不是一个可预览的文件'
				: !meta.previewable ? '不支持预览，用「打开」' : ''
	const target = path || ''
	// The file is uncommitted, so both readings exist. The button is the way BETWEEN them: a diff is
	// about a moment, the file is the thing itself, and a reader reviewing changes needs the file as
	// often as the change.
	const changed = !!target && !!api.gitStatus[target]

	return (
		<section className="file-view" aria-label="文件">
			<header className="fileview-head">
				<button type="button" className="fileview-back" onClick={onBack} title="返回会话（Esc）">
					<Icon as={ArrowLeft} size={ICON_XS} />
					<span>返回会话</span>
				</button>
				<span className="fileview-name" title={target}>{selected?.name || '没有打开的文件'}</span>
				{meta && meta.size > 0 && mode === 'preview' ? <span className="fileview-size">{fmtBytes(meta.size)}</span> : null}
				<span className="fileview-actions">
					{mode === 'diff' ? (
						<>
							<button type="button" className="file-btn" title="重新读取 git 改动"
								onClick={() => setNonce((n) => n + 1)}>刷新</button>
							<button type="button" className="file-btn" title="看这个文件本身"
								onClick={() => setMode('preview')}>预览</button>
						</>
					) : (
						<>
							{meta?.kind === 'markdown' ? (
								<button type="button" className="file-btn" aria-pressed={showSource}
									title={showSource ? '切换回 Markdown 渲染视图' : '查看 Markdown 源码与行号'}
									onClick={() => setShowSource((v) => !v)}>{showSource ? '渲染' : '源码'}</button>
							) : null}
							{changed ? (
								<button type="button" className="file-btn" title="看这个文件未提交的改动（与 git HEAD 对照）"
									onClick={() => setMode('diff')}>改动</button>
							) : null}
						</>
					)}
					<FindButton find={find} />
					{target ? (
						<>
							{onInsertRef ? (
								<button type="button" className="file-btn" title="把这个文件作为 @ 引用插入输入框并返回会话"
									onClick={() => { onInsertRef(target); onBack() }}>插入 @</button>
							) : null}
							<button type="button" className="file-btn" title="用系统默认应用打开"
								onClick={() => { AgentService.OpenPath(target).catch(() => {}) }}>打开</button>
							<button type="button" className="file-btn" title="在文件夹中显示"
								onClick={() => { AgentService.RevealPath(target).catch(() => {}) }}>{REVEAL_LABEL}</button>
							<button type="button" className="file-btn" title="复制绝对路径"
								onClick={() => copyText(target)}>复制路径</button>
						</>
					) : null}
				</span>
			</header>
			{/* The path line carries the ROOT LABEL when the file is not in the primary root: the tree's
			    position says which tree a file is in, and this line is a path stripped of the tree (two
			    checkouts of one repository are the case it exists for). The absolute path is the tooltip. */}
			<div className="fileview-path" title={target}>
				{selected ? relPath(selected.root, selected.label, selected.path) : ''}
			</div>
			{/* The stale line is an OFFER, not an action: the content changes only when the reader says
			    so (design §8.4). It replaces nothing — it sits above the text, which is still the text
			    they were reading. It is about the FILE, so a diff (a statement about a moment) does not
			    get one. */}
			{mode === 'preview' && (moved || gone) ? (
				<div className="fileview-stale">
					<span>{gone ? '文件已不存在（可能已被移动或删除）' : `文件已更新（${stampTime(current?.mtimeMs || 0)}）`}</span>
					<button type="button" className="fileview-reload" onClick={() => setNonce((n) => n + 1)}>重新读取</button>
				</div>
			) : null}
			<div className="fileview-body" ref={bodyRef}>
				{find.open ? <FindBar find={find} className="is-view" /> : null}
				{!path ? <div className="fileview-empty">在右侧文件树里点一个文件，它就在这里打开</div>
					: mode === 'diff' ? <FileDiffBody sessionId={sessionId} path={path} nonce={nonce} />
						: !meta ? <div className="fileview-empty">读取中…</div>
							: note ? (
								<div className="fileview-empty">
									<div>{note}</div>
									{meta.error ? <div className="fileview-hint">{meta.error}</div> : null}
								</div>
							) : showSource && meta.kind === 'markdown' ? (
								<CodeView text={meta.text || ''} language="markdown" path={path} />
							) : (
								<FileBody meta={meta} path={path} name={selected?.name || ''} variant="view"
									onExpand={() => setZoom(true)} />
							)}
			</div>
			{zoom && path && mode === 'preview' ? <ImageViewer src={toLocalAsset(path, '')} alt={selected?.name || ''} onClose={() => setZoom(false)} /> : null}
			{/* 选中的文字可以复制、也可以就它提问。宿主是正文那一块（不是整个视图）：查找条、
			    头部按钮上的选中都不该弹出这个菜单。来源用绝对路径——它要落在消息里给模型看，
			    而模型去读那个文件时不受谁的工作目录影响；同时它也是关掉这个视图时「哪些待提问
			    跟着走」的依据（见 selask.tsx）。 */}
			<SelectionAsk hostRef={bodyRef} source={path} />
		</section>
	)
}
