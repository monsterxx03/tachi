// 选中一段文字之后浮出来的小菜单：复制，或者引用到输入框。
//
// 四个宿主共用它 —— 文件视图（从文件树里打开的文件）、会话里附件卡片展开的预览、会话全文、
// 以及预览浮层（一张图片放大、一份文档全屏、一张表格、一份 diff）—— 因为这几处摊开的都是
// 可以读的文字，而「选中了想引用」跟这段字是从哪儿来的无关。浮层那一个是挂得最晚的：它盖在
// 上面，所以它在时那一段字归它（见「谁管这一段」）。
//
// 点击「引用」之后不弹中间输入条、也不跳回对话或抢焦点：直接在输入框里放入一个缩略引用块，
// 读的人留在当前位置继续读、继续选；切回对话后可以在块之间插话、也可以整块删掉。
//
// 四条规矩住在这里：
//
//   - **谁管这一段，看谁在最里面**：卡片预览住在会话全文里面，两个宿主实例都会看见同一次选中，
//     弹两个菜单正是这里的失败方式。往里看，包着这段文字的最内层那个负责。
//   - 选中的那几行在菜单打开期间是**画**在屏幕上的（CSS Custom Highlight API，与 find.tsx 同一套），
//     点击按钮后才撤掉。
//   - 位置。选区矩形是**视口**坐标，而宿主自己是个滚动容器，所以菜单 portal 到 body 上、用 fixed
//     定位，并在宿主一滚动时就收起来 —— 那一刻这个位置已经指到别处去了。
//   - 把选中的内容交给输入框的是 App 注册的那个槽（`onQuoteSelection`）：这个文件既不认识
//     「当前会话」是谁，也不操作输入框。

import {
	useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore,
	type RefObject,
} from 'react'
import { createPortal } from 'react-dom'
import { copyText } from './lib'

export type QuotePayload = { source: string; text: string }

let quoteHandler: ((q: QuotePayload) => void) | null = null
const handlerListeners = new Set<() => void>()

function subscribeHandler(l: () => void): () => void {
	handlerListeners.add(l)
	return () => { handlerListeners.delete(l) }
}
function hasQuoteHandler(): boolean {
	return quoteHandler !== null
}

// onQuoteSelection 注册处理器，返回注销函数（与 filereveal.ts 同一个形状）。
export function onQuoteSelection(fn: (q: QuotePayload) => void): () => void {
	quoteHandler = fn
	for (const l of handlerListeners) l()
	return () => {
		if (quoteHandler === fn) {
			quoteHandler = null
			for (const l of handlerListeners) l()
		}
	}
}

// ── 高亮：这次选中的是哪几行 ─────────────────────────────────────────────────
const ASK_HIGHLIGHT = 'tachi-ask'

function paintSelection(range: Range | null): void {
	if (typeof CSS === 'undefined' || !CSS.highlights) return
	if (range) CSS.highlights.set(ASK_HIGHLIGHT, new Highlight(range))
	else CSS.highlights.delete(ASK_HIGHLIGHT)
}

// ── 谁管这一段 ───────────────────────────────────────────────────────────────
// askHosts 是当前挂着的所有宿主容器。**谁管这一段，看谁在最里面**：附件卡片展开的预览就住在
// 会话全文里面，所以同一次选中会被两个宿主都看见 —— 弹两个菜单是这里的失败方式。
const askHosts = new Set<HTMLElement>()

function hostFor(target: Node): HTMLElement | null {
	let deepest: HTMLElement | null = null
	for (const el of askHosts) {
		if (!el.contains(target)) continue
		if (!deepest || deepest.contains(el)) deepest = el
	}
	return deepest
}

// Spot 是一次选中：文本，以及它在视口里的落点（末尾那一行的下方）。
type Spot = { text: string; left: number; top: number }

// SelectionAsk 挂在宿主容器上（文件视图的正文、卡片的预览盒、会话全文、预览浮层）。hostRef 指向
// 正文容器：只有落在它里面的选中才算数，而它又是判定「这一段归谁」的那一半（见 hostFor）。
export function SelectionAsk({ hostRef, source }: {
	hostRef: RefObject<HTMLElement | null>
	source: string
}) {
	const canQuote = useSyncExternalStore(subscribeHandler, hasQuoteHandler, hasQuoteHandler)
	const [spot, setSpot] = useState<Spot | null>(null)
	// pos 是量过菜单自身尺寸之后的落点（贴着视口四边收进来），量之前按选区先画一帧。
	const [pos, setPos] = useState<{ left: number; top: number } | null>(null)
	const boxRef = useRef<HTMLDivElement>(null)
	const rangeRef = useRef<Range | null>(null)

	const close = useCallback(() => {
		setSpot(null)
		setPos(null)
	}, [])

	const clearSelection = useCallback(() => {
		rangeRef.current = null
		paintSelection(null)
	}, [])

	const dismiss = useCallback(() => {
		close()
		clearSelection()
	}, [close, clearSelection])

	// 换了一份文件之后，上一次的选中不该还挂在那儿 —— 那几行字属于另一个文件。
	useEffect(() => { dismiss() }, [source, dismiss])

	// 注册自己这一份宿主（卸载时注销）：判定「最内层那个负责」要看得到所有活着的宿主。
	useEffect(() => {
		const el = hostRef.current
		if (!el) return
		askHosts.add(el)
		return () => { askHosts.delete(el) }
	}, [hostRef])

	// 一次选中的结束：拖选和双击都落在 mouseup 上。
	useEffect(() => {
		const host = hostRef.current
		if (!host) return
		const onUp = (e: MouseEvent) => {
			const target = e.target as Node
			if (boxRef.current?.contains(target)) return
			// 这一段落在更内层的宿主里（会话全文里嵌着附件卡预览就是这种情形）：归内层管，
			// 这里什么都不做 —— 连高亮也不碰。
			if (hostFor(target) !== host) return
			const sel = window.getSelection()
			const range = sel && sel.rangeCount > 0 ? sel.getRangeAt(0) : null
			const text = sel?.toString().trim() || ''
			if (!sel || sel.isCollapsed || !range || !text || !host.contains(range.commonAncestorContainer)) {
				dismiss()
				return
			}
			// 多行选区取**最后一行**的盒子：菜单跟着选区的末尾走，跳过换行符占的零宽盒子。
			const rects = Array.from(range.getClientRects()).filter((r) => r.width > 0)
			const rect = rects[rects.length - 1] || range.getBoundingClientRect()
			rangeRef.current = range.cloneRange()
			paintSelection(rangeRef.current)
			setSpot({ text, left: rect.left, top: rect.bottom })
		}
		host.addEventListener('mouseup', onUp)
		return () => host.removeEventListener('mouseup', onUp)
	}, [hostRef, dismiss])

	// 组件走了，高亮也跟着撤 —— 它画在文档上，比这块 React 树活得久。
	useEffect(() => () => clearSelection(), [clearSelection])

	// 宿主一滚动，那个位置就指的是别的地方了。
	useEffect(() => {
		if (!spot) return
		const host = hostRef.current
		const drop = () => dismiss()
		host?.addEventListener('scroll', drop, true)
		window.addEventListener('resize', drop)
		return () => {
			host?.removeEventListener('scroll', drop, true)
			window.removeEventListener('resize', drop)
		}
	}, [spot, hostRef, dismiss])

	// 点到别处就收起来。
	useEffect(() => {
		if (!spot) return
		const onDown = (e: MouseEvent) => {
			const target = e.target as Node
			if (boxRef.current?.contains(target)) return
			window.getSelection()?.removeAllRanges()
			dismiss()
		}
		window.addEventListener('mousedown', onDown, true)
		return () => window.removeEventListener('mousedown', onDown, true)
	}, [spot, dismiss])

	// Esc 认领这枚键：注册在挂载时（早于预览浮层的 Esc），有选中时才吃掉事件。
	const spotRef = useRef<Spot | null>(null)
	spotRef.current = spot
	const dismissRef = useRef(dismiss)
	dismissRef.current = dismiss
	useEffect(() => {
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape' || e.defaultPrevented || !spotRef.current) return
			e.preventDefault()
			e.stopPropagation()
			dismissRef.current()
		}
		window.addEventListener('keydown', onKey, true)
		return () => window.removeEventListener('keydown', onKey, true)
	}, [])

	// 量出来再摆正，贴着视口四边收进来。
	useLayoutEffect(() => {
		const box = boxRef.current
		if (!spot || !box) return
		const { width, height } = box.getBoundingClientRect()
		const gap = 8
		const top = spot.top + gap + height > window.innerHeight - gap
			? Math.max(gap, spot.top - gap - height)
			: spot.top + gap
		const left = Math.min(Math.max(gap, spot.left), Math.max(gap, window.innerWidth - gap - width))
		setPos({ left, top })
	}, [spot])

	if (!spot) return null
	const at = pos || { left: spot.left, top: spot.top + 8 }
	return createPortal(
		<div ref={boxRef} className="sel-ask" style={{ left: at.left, top: at.top }} role="menu"
			// 按住按钮时别让浏览器默认动作抢焦点或把选区抹掉。
			onMouseDown={(e) => e.preventDefault()}>
			<button type="button" className="sel-ask-btn"
				onClick={() => { copyText(spot.text); close() }}>复制</button>
			{canQuote && (
				<button type="button" className="sel-ask-btn is-ask" title="引用到输入框"
					onClick={() => {
						quoteHandler?.({ source, text: spot.text })
						window.getSelection()?.removeAllRanges()
						dismiss()
					}}>引用</button>
			)}
		</div>,
		document.body,
	)
}
