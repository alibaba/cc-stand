import { useQuery } from "@tanstack/react-query"
import { api } from "@/api/client"
import type { MissionRecordDetail, MissionRecordPage } from "@/types/api"

export const MISSION_PAGE_SIZE = 20

/** 事项列表查询；路线图的全局动态一次查多个对话时复用同一缓存。 */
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

export function useMissionDetail(id: string | undefined, offset = 0) {
  return useQuery({
    queryKey: ["missions", "detail", id, offset],
    queryFn: () => api.get<MissionRecordDetail>(`/api/missions/${encodeURIComponent(id!)}?offset=${offset}&limit=10`),
    enabled: !!id,
  })
}
