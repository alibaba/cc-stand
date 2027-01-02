import type { MissionLedgerEntry, MissionPerson, MissionRecord, MissionStopReason, MissionWaitWho, MissionWork } from "@/types/api"

// 事项的文案。状态、在等谁、停没停都由后端现算，这里只把它们说成人话。

/** 没开长期跟进的事，这么多天没有新记录就停住；与后端 listenWindow 一致 */
export const MISSION_QUIET_DAYS = 7
export const DEFAULT_REMINDER_DAYS = 7

const missionStatusLabel: Record<MissionWork["status"], string> = {
  following: "Stand 跟进中",
  waiting: "等对方",
  ended: "已结束",
}

/** 现在怎样。有一样在等本人的就说「等你」，不然看着像在等对方 */
export function missionStatus(record: MissionRecord) {
  const status = record.archived_at ? "ended" : record.work?.status ?? "following"
  return status === "waiting" && record.work?.waiting?.some(wait => wait.who === "owner") ? "等你" : missionStatusLabel[status]
}

export type MissionAttention = MissionStopReason | "unconfirmed"

export const missionAttentionLabel: Record<MissionAttention, string> = {
  unconfirmed: "已改派，等你确认",
  end_proposed: "Stand 提议结束",
  no_progress: "很久没有进展",
  listen_stopped: `等了 ${MISSION_QUIET_DAYS} 天没有新记录`,
}

/** 这件事为什么停住了、要本人看一眼；空数组就是照常进行 */
export function missionAttention(record: MissionRecord): MissionAttention[] {
  if (record.archived_at) return []
  return [
    ...(record.assignment?.state === "unconfirmed" ? ["unconfirmed" as const] : []),
    // 后端新加的原因这一版还不认识，不硬凑文案
    ...(record.work?.stopped ?? []).map(stop => stop.reason).filter(reason => reason in missionAttentionLabel),
  ]
}

export function waitWho(who: MissionWaitWho | undefined, person?: MissionPerson, requester?: MissionPerson) {
  switch (who) {
    case "requester": return requester?.name || "主要合作方"
    case "member": return person?.name || "关注成员"
    case "owner": return "你"
    default: return "对话之外的事"
  }
}

const partLabel: Record<string, string> = {
  goal: "目标", context: "背景", progress: "进展", agreed: "最新共识", blocked: "阻塞", next: "下一步",
}

/** 一条经过说的是什么。了结类的记录只带序号，对着同一页里的那条说 */
export function ledgerText(entry: MissionLedgerEntry, record: MissionRecord, standName: (id?: string) => string, entries: MissionLedgerEntry[]): string {
  const person = entry.person?.name || "未具名的人"
  const settled = entry.ref ? entries.find(item => item.seq === entry.ref) : undefined
  switch (entry.kind) {
    case "followup":
      if (entry.part) return `${entry.baseline ? "原来的" : ""}${partLabel[entry.part] ?? entry.part}：${entry.text || "（清空）"}`
      return entry.text || "看过了，从这时重新算"
    case "question":
      return `开始等 ${waitWho(entry.wait_for?.who, entry.wait_for, record.requester)}：${entry.text ?? ""}`
    case "pending":
      return entry.reason === "cancelled" ? "提议结束：不做了" : "提议结束这件事"
    case "dismissed":
      if (settled?.kind === "question") return `不再等：${settled.text ?? ""}`
      if (settled?.kind === "pending") return "没有采纳结束提议"
      return "了结了更早的一条记录"
    case "follow_changed":
      return entry.state === "on" ? `长期跟进：开，${entry.reminder_days ?? DEFAULT_REMINDER_DAYS} 天没有新记录就提醒` : "长期跟进：关"
    case "members_changed":
      return entry.state === "requester" ? `主要合作方改为 ${person}${entry.message?.name ? `，原来是 ${entry.message.name}` : ""}` : entry.state === "removed" ? `不再关注 ${person}` : `关注 ${person}`
    case "state_changed":
      if (entry.state === "reopened") return "重新打开"
      return `${entry.ref ? "采纳提议，" : ""}结束了这件事${entry.reason === "cancelled" ? "：不做了" : ""}`
    case "stand_confirmed":
      return `确认由 ${standName(entry.stand_id)} 接着跟`
    case "cleared":
      return "清理了对话的处理记录，在这之前带正文的经过已删除"
  }
  return entry.text || "其他记录"
}

const errorText: Record<string, string> = {
  mission_stand_changed: "这条 CC 又换了 Stand，请看过现在的再确认",
  mission_cc_required: "建立这件事的 CC 已经不在，开不了长期跟进",
  mission_archived: "这件事已经结束，要改先重新打开",
  proposal_settled: "这条提议已经处理过了",
  too_many_members: "关注成员最多 5 位",
  user_id_required: "平台没有给出这个人的用户 ID，加不了",
  requester_missing: "这件事还没有主要合作方",
  member_not_found: "这个人已经不在关注成员里",
  condition_not_found: "这条等待已经不在了",
  "invalid reminder days": "提醒天数填 1 到 365",
}

export function missionErrorText(error: Error) {
  return errorText[error.message] ?? error.message
}
