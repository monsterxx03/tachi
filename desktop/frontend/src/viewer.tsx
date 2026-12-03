// The preview lightbox: one full-viewport surface behind every "show me this
// bigger" — mermaid diagrams in a reply, attachment images, attachment
// documents. A shared shell (dimmed backdrop, a centred stage, a floating
// control pill) and one set of zoom/pan interactions, so all of them behave the
// same way.
//
// It renders through a portal into document.body: inside the transcript some
// ancestor establishes a containing block for `position: fixed` (a transform or
// a filter), which would otherwise pin the overlay to a message box.

import { useCallback, useEffect, useRef, useState, type ComponentPropsWithoutRef, type ReactNode, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { Minus, Plus, X } from 'lucide-react'
import { FindBar, FindButton, useFind } from './find'
import { Icon, ICON_SM, ICON_XS } from './icons'
import { SelectionAsk } from './selask'

// Zoom bounds (0.2x … 6x covers "放大看细节" and "整体扫一眼" without letting the
// content become unusable).
export const VIEWER_MIN_ZOOM = 0.2
export const VIEWER_MAX_ZOOM = 6
export const VIEWER_ZOOM_STEP = 1.25

export function clampZoom(z: number): number {
  return Math.min(VIEWER_MAX_ZOOM, Math.max(VIEWER_MIN_ZOOM, z))
}

// useDragPan turns a scroll container into a grab-and-drag surface. While the
// content is zoomed, dragging is what people reach for (the scrollbar is thin and
// the pointer is already on the content), so panning moves the container's scroll
// offsets under the cursor.
export function useDragPan(ref: RefObject<HTMLElement | null>) {
  const [dragging, setDragging] = useState(false)
  const [pannable, setPannable] = useState(false)
  const origin = useRef({ x: 0, y: 0, left: 0, top: 0 })

  const sync = useCallback(() => {
    const el = ref.current
    if (!el) return
    setPannable(el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1)
  }, [ref])

  const onPointerDown = (e: React.PointerEvent) => {
    const el = ref.current
    if (!el || e.button !== 0) return
    if (el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight) return // nothing to pan
    e.preventDefault()
    origin.current = { x: e.clientX, y: e.clientY, left: el.scrollLeft, top: el.scrollTop }
    setDragging(true)
    el.setPointerCapture(e.pointerId)
  }
  const onPointerMove = (e: React.PointerEvent) => {
    const el = ref.current
    if (!el || !dragging) return
    el.scrollLeft = origin.current.left - (e.clientX - origin.current.x)
    el.scrollTop = origin.current.top - (e.clientY - origin.current.y)
  }
  const end = (e: React.PointerEvent) => {
    const el = ref.current
    if (!el || !dragging) return
    setDragging(false)
    try { el.releasePointerCapture(e.pointerId) } catch { /* already released */ }
  }

  return {
    dragging,
    pannable,
    sync,
    handlers: { onPointerDown, onPointerMove, onPointerUp: end, onPointerCancel: end },
  }
}

// useZoomPan is the zoom half of the lightbox: it scales the stage's single
// scalable child and wires wheel, buttons and drag together.
//
// fit() measures that child at zoom 1 (its own layout size) and scales it DOWN into the space the
// lightbox OFFERS — one implementation for a diagram, a screenshot or any other block that should
// open as large as it fits rather than at an arbitrary 100%. It stops at the content's own size:
// magnifying to fill the window is not fitting (see the cap in fit()).
//
// The offered space is the overlay's padding box, NOT the stage's own: the stage is a flex item
// with `margin: auto`, so it hugs its content instead of filling the window. Measuring it made
// fit() scale everything DOWN, because a content-fitting box is by definition no larger than its
// content and the margin is subtracted from it (measured: a diagram 708px wide in the message
// gave a 336x53 stage inside a 1200x780 lightbox, so fit chose 0.245x — the diagram opened 73px
// wide, smaller than in the message it was clicked from, which is precisely backwards).
export function useZoomPan(stageRef: RefObject<HTMLElement | null>) {
  const [zoom, setZoom] = useState(1)
  const pan = useDragPan(stageRef)

  const fit = useCallback(() => {
    const stage = stageRef.current
    const el = stage?.firstElementChild as HTMLElement | null
    const area = viewerArea(stage)
    if (!stage || !el || !area) return
    setZoom(1)
    // Measure once the browser has applied zoom 1, or the rect is still the
    // zoomed one.
    requestAnimationFrame(() => {
      const r = el.getBoundingClientRect()
      if (!r.width || !r.height || !area.w || !area.h) return
      // The fit only ever SHRINKS. Content that already fits is shown at its own size, and a
      // reader who wants it bigger has the wheel, the + button and a 6x clamp for that — filling
      // the window instead magnified whatever was small by as much as the empty space allowed,
      // so the SAME gesture opened a two-node diagram at 277% (and a smaller one at the 600%
      // clamp) and a wide one at 94%. That is the "sometimes it opens huge" report: nothing the
      // reader did, just a diagram narrower than the window — and for an image it was also blur,
      // since upscaling pixels is not "fitting".
      const room = Math.min(
        (area.w - VIEWER_FIT_MARGIN) / r.width,
        (area.h - VIEWER_FIT_MARGIN) / r.height,
      )
      setZoom(clampZoom(Math.min(1, room)))
    })
  }, [stageRef])

  const zoomBy = useCallback((factor: number) => setZoom((z) => clampZoom(z * factor)), [])
  const reset = useCallback(() => setZoom(1), [])

  // Zooming with ctrl/⌘+wheel only: a plain wheel is how the stage scrolls.
  const onWheel = useCallback((e: React.WheelEvent) => {
    if (!e.ctrlKey && !e.metaKey) return
    e.preventDefault()
    zoomBy(e.deltaY < 0 ? VIEWER_ZOOM_STEP : 1 / VIEWER_ZOOM_STEP)
  }, [zoomBy])

  // Re-check scrollability whenever the zoom changes: the "grab" cursor should
  // only promise something the user can actually do.
  useEffect(() => { pan.sync() }, [zoom, pan])

  return { zoom, pan, fit, zoomBy, reset, onWheel, clamp: clampZoom }
}

// VIEWER_FIT_MARGIN is the breathing room fit() leaves around the content, so a
// diagram fitted to the window is not glued to the backdrop.
const VIEWER_FIT_MARGIN = 40

// viewerArea is the space a viewer actually has: the overlay's padding box (the overlay is the
// stage's parent — see ViewerOverlay), not the stage's content-fitting box. Returns null when
// the stage is detached.
function viewerArea(stage: HTMLElement | null): { w: number; h: number } | null {
  const overlay = stage?.parentElement
  if (!overlay) return null
  const cs = getComputedStyle(overlay)
  const px = (v: string) => parseFloat(v) || 0
  return {
    w: overlay.clientWidth - px(cs.paddingLeft) - px(cs.paddingRight),
    h: overlay.clientHeight - px(cs.paddingTop) - px(cs.paddingBottom),
  }
}

// useViewerZoomKeys binds the lightbox zoom keys: +/−, 0 for 1:1 and 1 to fit.
// Registered in the capture phase and stopped there, so a viewer sitting over the
// composer keeps those keys from reaching the composer. Esc is NOT here: it closes
// from the shell (ViewerOverlay), so every viewer has it whether or not it zooms.
export function useViewerZoomKeys({ fit, reset, zoomBy }: {
  fit: () => void
  reset: () => void
  zoomBy: (factor: number) => void
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === '+' || e.key === '=') { e.preventDefault(); zoomBy(VIEWER_ZOOM_STEP) }
      else if (e.key === '-' || e.key === '_') { e.preventDefault(); zoomBy(1 / VIEWER_ZOOM_STEP) }
      else if (e.key === '0') { e.preventDefault(); reset() }
      else if (e.key === '1') { e.preventDefault(); fit() }
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [fit, reset, zoomBy])
}

// ViewerOverlay is the shell: backdrop, stage, control pill — and the dismissal
// contract every viewer shares: Esc, or a click on empty space.
//
// "Empty space" is judged by the click TARGET, not its position: a click that lands
// on the stage element itself (the dim margin around the content) closes, while one
// that lands on a wrapper inside it (a page, a table, a diagram) is a click on the
// content and must not — those are how a document is read and its text selected. The
// shell also closes on the backdrop outside the stage (the overlay's own padding).
//
// A click only counts when it IS one: dragging to pan a zoomed image ends on the
// stage and would otherwise read as a click on empty space, dismissing the very
// viewer the user was dragging. Any movement with a button held marks the gesture as
// a drag, and the click it produces is ignored.
//
// Esc is handled here rather than per viewer for the same reason: a viewer that
// forgot to bind it would silently keep a modal surface open (which is exactly what
// happened to the document viewers). It runs in the capture phase and stops there,
// so a viewer over the composer cannot have its Esc swallowed by, or leak into, the
// composer's own Esc handling. One case it cannot cover: once focus is inside the
// previewed iframe (HTML, PDF), its keys belong to the iframe's document and never
// reach this handler — the ✕ is always there for that.
//
// Typing is not dismissing: while a field INSIDE the overlay has focus (the diff
// panel's finding notes), Esc first leaves the field and only the next Esc closes.
// Without that, the shell would throw away what was being written. A find bar is the
// exception to the exception: its own Esc closes the BAR, because that is what the key
// means in a find field — see src/find.tsx for how it claims the key before this.
//
// `findable` is the shell's third shared affordance (with the dismissal and the zoom
// keys): the viewer opts in, the shell renders the bar and puts ⌕ in the pill. Opt-in
// because a viewer whose content is not in this document — an image, or a PDF/HTML
// iframe — has nothing to search, and the shell still owns ⌘F there so it cannot fall
// through to a bar behind the backdrop.
export function ViewerOverlay({ label, overlayClass, stageRef, stageClass, stageProps, controls, onClose, findable, selectionSource, children }: {
  label: string
  // A surface that wants the SHELL laid out differently (padding, backdrop) says so — the diff pane
  // takes the whole window, a mermaid diagram keeps the roomy margin around it.
  overlayClass?: string
  stageRef?: RefObject<HTMLDivElement>
  stageClass?: string
  stageProps?: ComponentPropsWithoutRef<'div'>
  controls: ReactNode
  onClose: () => void
  findable?: boolean
  // selectionSource opts this viewer into the select-text menu (复制 / 提问, selask.tsx): the value
  // is the `source` that goes into the message the model reads — an absolute path for a file, and
  // '' for content that has no file of its own.
  //
  // Opt-in, and it is the STAGE that hosts it: the shell's own chrome (the control pill, the find
  // bar) is not text to ask about, and a viewer whose content cannot be selected at all (an image,
  // a PDF/HTML iframe — a different document this one cannot reach into) has nothing to offer.
  selectionSource?: string
  children: ReactNode
}) {
  const dragged = useRef(false)
  const ownStage = useRef<HTMLDivElement>(null)
  const stage = stageRef ?? ownStage
  const find = useFind(findable ? stage : null)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      // Something inside this overlay already used the key — the select-text menu (selask.tsx)
      // claims the first Escape to close itself, and it registers its listener after this one, so
      // on this capture handler the claim arrives as `defaultPrevented`. Without this half, pressing
      // Esc with the 复制/提问 menu open would close the WHOLE overlay and take the menu with it,
      // which is the opposite of what the key means there. (The find bar is the same handshake; it
      // claims ⌘F and its own Esc, see find.tsx.)
      if (e.defaultPrevented) return
      e.preventDefault()
      e.stopPropagation()
      // A field inside the overlay owns the first Esc: blur it and let the next one
      // close. Checked on the focused element rather than on the viewer, so it holds for
      // any field a viewer grows later.
      const el = document.activeElement
      if (el instanceof HTMLElement && (el.tagName === 'TEXTAREA' || el.tagName === 'INPUT' || el.isContentEditable)) {
        el.blur()
        return
      }
      onClose()
    }
    // Window-level (capture) so the gesture is tracked wherever the pointer goes,
    // including outside the stage and inside a pan handler that stops propagation.
    const onPointerDown = () => { dragged.current = false }
    const onPointerMove = (e: PointerEvent) => { if (e.buttons !== 0) dragged.current = true }
    window.addEventListener('keydown', onKey, true)
    window.addEventListener('pointerdown', onPointerDown, true)
    window.addEventListener('pointermove', onPointerMove, true)
    return () => {
      window.removeEventListener('keydown', onKey, true)
      window.removeEventListener('pointerdown', onPointerDown, true)
      window.removeEventListener('pointermove', onPointerMove, true)
    }
  }, [onClose])

  // isBlankClick decides whether a click landed on the overlay's own FRAMING rather than on the
  // document's content. Three surfaces count as framing:
  //   • the overlay itself (the backdrop's padding ring) and the stage (the gutter beside a
  //     centred document) — those two already closed before this existed;
  //   • the document's own paper (`.viewer-doc` / `.viewer-zoom-paper`), which is what a reader
  //     actually clicks when they "click the empty space" of a short file: the paper is shorter
  //     than the stage, so the area below the last paragraph belongs to the paper element itself.
  //
  // A click on a paragraph, a table cell, a code line or a link is NOT blank — it is reading, and
  // starting a selection there must not dismiss anything.
  //
  // Two exclusions, each for its own reason:
  //   • the diff pane (`.viewer-doc.is-diff`) fills the window and is a working surface with its
  //     own file list — one stray click in its empty column should not throw the pane away;
  //   • while a selection exists inside the stage, the click that ends a drag-selection is a
  //     selection, not a dismissal (the select-text menu is opening on that same gesture).
  const isBlankClick = (e: React.MouseEvent): boolean => {
    const el = e.target as HTMLElement
    if (el === e.currentTarget) return true
    const frame = el.closest?.('.viewer-doc, .viewer-zoom-paper')
    if (!frame || !stage.current?.contains(frame)) return false
    if (frame.classList.contains('is-diff')) return false
    // Only the frame element ITSELF is blank; a child of it is content.
    if (el !== frame) return false
    const sel = window.getSelection()
    if (sel && !sel.isCollapsed && sel.toString().trim() !== '') {
      const node = sel.anchorNode
      if (node && stage.current?.contains(node)) return false
    }
    return true
  }

  return createPortal(
    <div className={`viewer-overlay${overlayClass ? ' ' + overlayClass : ''}`} onClick={onClose} role="dialog" aria-modal="true" aria-label={label}>
      <div ref={stage} className={`viewer-stage${stageClass ? ' ' + stageClass : ''}`}
        {...stageProps}
        onClick={(e) => {
          if (dragged.current) { e.stopPropagation(); return }
          if (isBlankClick(e)) { onClose(); return }
          e.stopPropagation()
        }}>
        {children}
        {/* The stage is the host: a selection that lands on the backdrop or on the pill is not a
            paragraph the reader is asking about. Portal'd to body with fixed positioning (see
            .sel-ask), so it floats above this overlay's own z-index rather than inside the stage's
            scroll box. */}
        {selectionSource === undefined ? null : <SelectionAsk hostRef={stage} source={selectionSource} />}
      </div>
      {findable && find.open ? <FindBar find={find} className="is-overlay" /> : null}
      <div className="viewer-controls" onClick={(e) => e.stopPropagation()}>
        {findable ? <><FindButton find={find} /><span className="viewer-sep" /></> : null}
        {controls}
      </div>
    </div>,
    document.body,
  )
}

// ZoomControls is the shared zoom cluster (minus a viewer's own extras): minus,
// the current percentage, plus — then 1:1 and fit.
export function ZoomControls({ zoom, zoomBy, reset, fit }: {
  zoom: number
  zoomBy: (factor: number) => void
  reset: () => void
  fit: () => void
}) {
  return (
    <>
      <button className="viewer-btn" title="缩小（-）" aria-label="缩小" onClick={() => zoomBy(1 / VIEWER_ZOOM_STEP)}>
        <Icon as={Minus} size={ICON_XS} />
      </button>
      <span className="viewer-zoom-label">{Math.round(zoom * 100)}%</span>
      <button className="viewer-btn" title="放大（+）" aria-label="放大" onClick={() => zoomBy(VIEWER_ZOOM_STEP)}>
        <Icon as={Plus} size={ICON_XS} />
      </button>
      <span className="viewer-sep" />
      <button className="viewer-btn" title="实际大小（0）" onClick={reset}>100%</button>
      <button className="viewer-btn" title="适应窗口（1）" onClick={fit}>适应窗口</button>
    </>
  )
}

// CloseButton is the pill's last button in every viewer.
export function CloseButton({ onClose }: { onClose: () => void }) {
  return (
    <button className="viewer-btn" title="关闭（Esc）" aria-label="关闭" onClick={onClose}>
      <Icon as={X} size={ICON_SM} />
    </button>
  )
}

// ImageViewer shows an attachment image full-screen. Same zoom/pan surface as a
// diagram, minus the white panel: a screenshot has its own edges and should not
// get a second frame drawn around it.
export function ImageViewer({ src, alt, onClose }: { src: string; alt: string; onClose: () => void }) {
  const stageRef = useRef<HTMLDivElement>(null)
  const { zoom, pan, fit, zoomBy, reset, onWheel } = useZoomPan(stageRef)
  useViewerZoomKeys({ fit, reset, zoomBy })
  // fit() once the image has a size: on mount it may still be loading, and then
  // the rect it would measure is empty.
  useEffect(() => { fit() }, [fit])

  return (
    <ViewerOverlay label={alt || '图片预览'} stageRef={stageRef} onClose={onClose}
      stageClass={`${pan.dragging ? 'is-dragging' : ''}${pan.pannable ? ' is-pannable' : ''}`.trim()}
      stageProps={{ ...pan.handlers, onWheel }}
      controls={<>
        <ZoomControls zoom={zoom} zoomBy={zoomBy} reset={reset} fit={fit} />
        <CloseButton onClose={onClose} />
      </>}>
      <div className="viewer-zoom" style={{ zoom }}>
        <img className="viewer-image" src={src} alt={alt} draggable={false} onLoad={fit} />
      </div>
    </ViewerOverlay>
  )
}
