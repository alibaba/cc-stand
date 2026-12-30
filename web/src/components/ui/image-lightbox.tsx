import * as React from "react"
import * as ReactDOM from "react-dom"

export function ImageLightbox({ src, alt = "图片", onClose }: { src: string; alt?: string; onClose: () => void }) {
  const [scale, setScale] = React.useState(1)
  const [translate, setTranslate] = React.useState({ x: 0, y: 0 })
  const dragRef = React.useRef<{ startX: number; startY: number; origX: number; origY: number } | null>(null)
  const imgRef = React.useRef<HTMLImageElement>(null)

  const clampScale = (s: number) => Math.min(Math.max(s, 0.5), 5)

  const resetTransform = () => {
    setScale(1)
    setTranslate({ x: 0, y: 0 })
  }

  React.useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault()
        e.stopPropagation()
        e.stopImmediatePropagation()
        onClose()
      }
      if (e.key === "+" || e.key === "=") setScale((s) => clampScale(s * 1.2))
      if (e.key === "-") setScale((s) => clampScale(s / 1.2))
      if (e.key === "0") resetTransform()
    }
    window.addEventListener("keydown", onKey, true)
    return () => window.removeEventListener("keydown", onKey, true)
  }, [onClose])

  const onWheel = (e: React.WheelEvent) => {
    e.stopPropagation()
    const delta = e.deltaY > 0 ? 0.9 : 1.1
    setScale((s) => clampScale(s * delta))
  }

  const onPointerDown = (e: React.PointerEvent) => {
    if (scale === 1) return
    e.stopPropagation()
    ;(e.target as HTMLElement).setPointerCapture(e.pointerId)
    dragRef.current = { startX: e.clientX, startY: e.clientY, origX: translate.x, origY: translate.y }
  }

  const onPointerMove = (e: React.PointerEvent) => {
    if (!dragRef.current) return
    e.stopPropagation()
    setTranslate({
      x: dragRef.current.origX + (e.clientX - dragRef.current.startX),
      y: dragRef.current.origY + (e.clientY - dragRef.current.startY),
    })
  }

  const onPointerUp = () => {
    dragRef.current = null
  }

  const handleBackdropClick = (e: React.MouseEvent) => {
    if (e.target === e.currentTarget) onClose()
  }

  const isTransformed = scale !== 1

  return ReactDOM.createPortal(
    <div
      role="dialog" aria-modal="true" aria-label="图片查看器"
      className="fixed inset-0 z-[100] pointer-events-auto flex items-center justify-center bg-black/70"
      onClick={handleBackdropClick}
    >
      <button type="button" onClick={onClose} aria-label="关闭图片" className="fixed right-4 top-4 rounded-full bg-black/60 px-4 py-2 text-sm text-white">关闭</button>
      <img
        ref={imgRef}
        src={src}
        className="max-h-[90vh] max-w-[90vw] rounded-lg object-contain select-none"
        style={{
          transform: `translate(${translate.x}px, ${translate.y}px) scale(${scale})`,
          cursor: isTransformed ? "grab" : "default",
          transition: dragRef.current ? "none" : "transform 0.15s ease-out",
        }}
        onWheel={onWheel}
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={onPointerUp}
        onDoubleClick={(e) => {
          e.stopPropagation()
          if (isTransformed) resetTransform()
          else setScale(2)
        }}
        onClick={(e) => e.stopPropagation()}
        draggable={false}
        alt={alt}
        referrerPolicy="no-referrer"
      />
      {isTransformed && (
        <button
          type="button"
          onClick={(e) => { e.stopPropagation(); resetTransform() }}
          className="fixed bottom-6 left-1/2 -translate-x-1/2 rounded-full bg-black/60 px-4 py-1.5 text-xs text-white/80 backdrop-blur transition-colors hover:bg-black/80"
        >
          {Math.round(scale * 100)}% · 双击复位
        </button>
      )}
    </div>,
    document.body,
  )
}
