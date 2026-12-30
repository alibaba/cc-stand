import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "@/api/client"
import { consoleMessageBody, queryKeys, type ConsoleMessageInput } from "@/api/queries"
import type { InboxItem } from "@/types/api"

// 和 Stand 直接对话：你和某个 Stand 之间的私下对话，在它自己的目录和工作指南下进行，不属于任何钉钉对话。
// 一次对话是一个 session；开新对话后 Stand 从干净的上下文开始，它目录里的文件和记忆还在。

export type StandChat = {
  session_id: string
  started_at: string
  /** 这次对话的每一轮，早的在前 */
  items: InboxItem[]
}

// 挂在收件箱的键下面：收件箱的实时刷新会一起刷新它
const chatKey = (standId: string) => [...queryKeys.inbox, "stand-chat", standId] as const
const chatPath = (standId: string) => `/api/stands/${encodeURIComponent(standId)}/chat`

export function useStandChat(standId: string | undefined, enabled = true) {
  return useQuery({
    queryKey: chatKey(standId ?? ""),
    queryFn: () => api.get<StandChat>(chatPath(standId!)),
    enabled: enabled && !!standId,
    refetchInterval: 15_000,
  })
}

export function useSendStandChat(standId: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: string | ConsoleMessageInput) => api.post<InboxItem>(chatPath(standId), consoleMessageBody(input)),
    onSuccess: (item) => {
      // 先把受理结果放进去，不等下一次刷新
      client.setQueryData<StandChat>(chatKey(standId), (chat) => chat && !chat.items.some(({ id }) => id === item.id)
        ? { ...chat, items: [...chat.items, item] } : chat)
      void client.invalidateQueries({ queryKey: chatKey(standId) })
    },
  })
}

/** 和某个 Stand 开一次新对话：之前的内容不再显示，它从干净的上下文开始 */
export function useNewStandChat() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (standId: string) => api.post<Pick<StandChat, "session_id" | "started_at">>(`${chatPath(standId)}/new`),
    onSuccess: (session, standId) => {
      client.setQueryData<StandChat>(chatKey(standId), { ...session, items: [] })
      void client.invalidateQueries({ queryKey: chatKey(standId) })
    },
  })
}
