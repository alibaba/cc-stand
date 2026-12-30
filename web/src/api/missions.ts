import { useQuery } from "@tanstack/react-query"
import { api } from "@/api/client"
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
