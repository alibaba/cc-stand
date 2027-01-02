import type { ReactNode } from "react"
import { Button } from "./button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "./dialog"

export function ConfirmAction({ title, description, confirm, pending, onCancel, onConfirm, destructive, children }: {
  title: string
  description: string
  confirm: string
  pending: boolean
  onCancel: () => void
  onConfirm: () => void
  destructive?: boolean
  children?: ReactNode
}) {
  return (
    <Dialog open onOpenChange={open => { if (!open && !pending) onCancel() }}>
      <DialogContent showClose={!pending} className="w-[calc(100%-2rem)] max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription className="pt-1 leading-relaxed text-text-secondary [overflow-wrap:anywhere]">{description}</DialogDescription>
        </DialogHeader>
        {children}
        <div className="flex flex-wrap justify-end gap-2">
          <Button variant="secondary" disabled={pending} onClick={onCancel}>取消</Button>
          <Button variant={destructive ? "destructive" : "default"} loading={pending} onClick={onConfirm}>{confirm}</Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}
