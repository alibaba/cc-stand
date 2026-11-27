import { toast } from "sonner"
import type { MemoryInitResult } from "@/api/queries"

export function notifyMemoryInitResult(data: MemoryInitResult) {
  if (data.status === "partial") {
    toast.warning(
      `已拉取 ${data.message_count ?? 0} 条消息并落盘，未在预算内完成；保持相同起始时间再次初始化可从断点续拉`,
    )
    return
  }
  toast.success(`已初始化 ${data.message_count ?? 0} 条消息`)
}
