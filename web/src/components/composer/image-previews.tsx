import { useEffect, useState } from "react"
import { X } from "lucide-react"

/** URLs belong to this mounted preview, never to persisted inbox state. */
export function ImagePreviews({ images, onRemove }: { images: File[]; onRemove?: (index: number) => void }) {
  const [urls, setUrls] = useState<string[]>([])
  useEffect(() => {
    const next = images.map((image) => URL.createObjectURL(image))
    setUrls(next)
    return () => { next.forEach((url) => URL.revokeObjectURL(url)) }
  }, [images])
  if (!images.length) return null
  return <ul aria-label="图片附件" className="flex flex-wrap gap-2">
    {images.map((image, index) => <li key={`${image.name}-${index}`} className="relative h-20 w-20 overflow-hidden rounded-lg border border-border bg-background">
      {urls[index] && <img src={urls[index]} alt={image.name || `图片 ${index + 1}`} className="h-full w-full object-contain" />}
      {onRemove && <button type="button" aria-label={`删除图片 ${index + 1}`} onClick={() => onRemove(index)} className="absolute right-0 top-0 flex h-7 w-7 items-center justify-center rounded-bl-lg bg-surface/95 text-text-muted hover:text-destructive">
        <X className="h-4 w-4" aria-hidden />
      </button>}
    </li>)}
  </ul>
}
