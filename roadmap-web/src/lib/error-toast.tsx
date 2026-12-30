import type { ExternalToast } from "sonner"
import { toast } from "sonner"
import { ErrorCopyButton } from "@/components/ui/copyable-error"

export function errorToast(message: string, options?: ExternalToast): string | number {
  return toast.error(message, {
    ...options,
    action: <ErrorCopyButton copyText={message} />,
  })
}
