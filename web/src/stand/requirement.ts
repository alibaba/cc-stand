import { useQueryClient } from "@tanstack/react-query"
import { api } from "@/api/client"
import { standKeys, type CCRule } from "@/api/stands"

/** 把一句话追加到这个对话的要求里：要求写在接管 CC 上，在对话的 CC 面板里能看、能改 */
export function useAppendRequirement(subscriptionId: string | undefined) {
  const client = useQueryClient()
  return async (content: string) => {
    if (!subscriptionId) return
    const { cc } = await api.get<{ cc: CCRule[] }>(
      `/api/cc?source_kind=conversation&source_ref=${encodeURIComponent(subscriptionId)}&takeover=true`,
    )
    const rule = cc[0]
    if (!rule) throw new Error("这个对话还没有交给 Stand")
    const prompt = rule.prompt ? rule.prompt.replace(/\n*$/, "\n") + content : content
    await api.put<CCRule>(`/api/cc/${encodeURIComponent(rule.id)}`, { ...rule, prompt })
    await client.invalidateQueries({ queryKey: standKeys.cc })
  }
}
