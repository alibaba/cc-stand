import * as React from "react"
import type { Config } from "@/types/api"

// 整份配置读写的乐观并发状态：保存最近一次 GET / 成功 PUT 返回的 ETag，
// 以及尚未处理的 409 冲突快照。ETag 是模块级单例，因为整份配置只有一个
// 版本基线；冲突状态必须由用户显式裁决（采用最新 / 保留草稿重存），
// 任何后台刷新都不得自动覆盖本地 dirty draft。

export interface ConfigConflict {
  /** 冲突提示文案（来自服务端错误响应或前端兜底）。 */
  message: string
  /** 409 响应附带的服务端最新配置；可能缺失。 */
  latest: Config | null
  /** 最新配置对应的 ETag，重新保存时使用。 */
  latestEtag: string | null
  /** 冲突时尝试保存的整份配置（本地草稿），供用户选择后重新提交。 */
  pending: Config | null
}

type Listener = () => void

let etag: string | null = null
let conflict: ConfigConflict | null = null
const listeners = new Set<Listener>()

function emit() {
  for (const listener of listeners) listener()
}

export function getConfigEtag(): string | null {
  return etag
}

export function recordConfigRead(_body: Config, responseEtag: string | null) {
  if (responseEtag) etag = responseEtag
}

export function recordConfigSaved(_body: Config, responseEtag: string | null) {
  if (responseEtag) etag = responseEtag
  if (conflict) {
    conflict = null
    emit()
  }
}

export function recordConfigConflict(info: ConfigConflict) {
  if (info.latestEtag) etag = info.latestEtag
  conflict = info
  emit()
}

export function getConfigConflict(): ConfigConflict | null {
  return conflict
}

export function hasConfigConflict(): boolean {
  return conflict !== null
}

export function resolveConfigConflict() {
  if (!conflict) return
  conflict = null
  emit()
}

/** 用户选择采用最新配置：返回最新快照供写回缓存，并清除冲突。 */
export function adoptLatestConfig(): { config: Config; etag: string | null } | null {
  if (!conflict?.latest) return null
  const result = { config: conflict.latest, etag: conflict.latestEtag ?? etag }
  if (result.etag) etag = result.etag
  conflict = null
  emit()
  return result
}

/** 用户选择保留草稿：返回冲突时的草稿与最新 ETag，供重新提交。 */
export function reapplyDraftConfig(): { draft: Config; etag: string | null } | null {
  if (!conflict?.pending) return null
  const result = { draft: conflict.pending, etag: conflict.latestEtag ?? etag }
  etag = result.etag
  conflict = null
  emit()
  return result
}

/** 428（缺少版本）时丢弃本地版本基线，等待重新 GET 获取新 ETag。 */
export function resetConfigVersion() {
  etag = null
  if (conflict) {
    conflict = null
    emit()
  }
}

export function subscribeConfigConflict(listener: Listener): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export function useConfigConflict(): ConfigConflict | null {
  return React.useSyncExternalStore(subscribeConfigConflict, getConfigConflict)
}
