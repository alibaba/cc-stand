import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "@/api/client"
import { errorToast } from "@/lib/error-toast"
import { missionErrorText } from "@/lib/mission"
import type { MissionRecord, MissionRecordDetail, MissionRecordPage } from "@/types/api"

export const MISSION_PAGE_SIZE = 20

/** 事项列表查询。 */
export function missionRecordsQuery(subscriptionId: string, scope = "", archived = false, offset = 0) {
  const params = new URLSearchParams({
    subscription_id: subscriptionId,
    scope,
    include_archived: String(archived),
    offset: String(offset),
    limit: String(MISSION_PAGE_SIZE),
  })
  return {
    queryKey: ["missions", "list", subscriptionId, scope, archived, offset],
    queryFn: () => api.get<MissionRecordPage>(`/api/missions?${params}`),
    enabled: !!subscriptionId,
  }
}

/** 动态用的：一个对话里没结束的事项。按更新时间倒序，停住的恰恰排在最后，所以取到后端一页的上限。 */
export function openMissionsQuery(subscriptionId: string) {
  return {
    queryKey: ["missions", "open", subscriptionId],
    queryFn: () => api.get<MissionRecordPage>(`/api/missions?${new URLSearchParams({ subscription_id: subscriptionId, limit: "100" })}`),
    enabled: !!subscriptionId,
  }
}

export function useMissionRecords(subscriptionId: string, scope = "", archived = false, offset = 0) {
  return useQuery(missionRecordsQuery(subscriptionId, scope, archived, offset))
}

/** 全局动态直接分页读取所有可见事项，避免为每个订阅单独发一次请求。 */
export async function activityMissions() {
  const records: MissionRecord[] = []
  let offset = 0
  for (;;) {
    const page = await api.get<MissionRecordPage>(`/api/missions?include_archived=false&offset=${offset}&limit=100`)
    records.push(...page.records)
    if (page.next_offset == null || page.next_offset <= offset) return { records }
    offset = page.next_offset
  }
}

export function useMissionDetail(id: string | undefined, offset = 0) {
  return useQuery({
    queryKey: ["missions", "detail", id, offset],
    queryFn: () => api.get<MissionRecordDetail>(`/api/missions/${encodeURIComponent(id!)}?offset=${offset}&limit=10`),
    enabled: !!id,
  })
}

export type MissionOperation = "update" | "archive" | "reopen" | "note" | "expect" | "drop"
  // 只给本人的几种，带 Agent 身份的请求会被拒
  | "confirm-stand" | "follow" | "members" | "requester" | "decline-end"

const missionPath = (id: string, op: MissionOperation) => `/api/missions/${encodeURIComponent(id)}/${op}`

/** 本人对一件事的操作。没做成的也重新读一遍：多半是别处先改了。 */
export function useMissionAction(id: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ op, body = {} }: { op: MissionOperation; body?: Record<string, unknown> }) => api.post(missionPath(id, op), body),
    onSettled: () => client.invalidateQueries({ queryKey: ["missions"] }),
    onError: (error) => errorToast(missionErrorText(error)),
  })
}

/** 这条 CC 换给 standId 之后会停住的事项：没结束，而且本人确认过的不是这个 Stand。换回确认过的那个不用再确认。 */
export async function missionsStoppedBy(subscriptionId: string, ccId: string, standId: string): Promise<MissionRecord[]> {
  const found: MissionRecord[] = []
  for (let offset: number | undefined = 0; offset !== undefined;) {
    const params = new URLSearchParams({ subscription_id: subscriptionId, scope: "originated", offset: String(offset), limit: "100" })
    const page: MissionRecordPage = await api.get<MissionRecordPage>(`/api/missions?${params}`)
    found.push(...page.records.filter(record => record.origin_cc_id === ccId && !record.archived_at
      && record.assignment && record.assignment.confirmed_stand_id !== standId))
    offset = page.next_offset
  }
  return found
}

/** 改派之后逐件确认由新的 Stand 接着跟，返回没确认成的；它们照旧停着，等本人在事项里再定。 */
export async function confirmMissionStand(records: MissionRecord[], standId: string): Promise<MissionRecord[]> {
  const results = await Promise.allSettled(records.map(record => api.post(missionPath(record.id, "confirm-stand"), { stand_id: standId })))
  return records.filter((_, i) => results[i].status === "rejected")
}
