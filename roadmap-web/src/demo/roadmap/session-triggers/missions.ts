import type { MissionLedgerEntry, MissionQuote, MissionRecord, MissionWait } from "@/types/api"
import { DEFAULT_REMINDER_DAYS, MISSION_QUIET_DAYS } from "@/lib/mission"
import { demoAgo, demoNow } from "../../data"
import { getDemoState } from "../../store"
import { currentCcStand } from "./backend"
import { reviewStandId } from "./stands"

// 事项的 mock 后端：归属、长期跟进、等待、结束提议和经过，规则与正式后端 bridge/mission 相同，
// 只留界面要用的部分。状态都从经过现算，不存。

type Result = { status?: number; data: unknown }
const day = 24 * 60 * 60_000

const ledgerOf = (id: string) => getDemoState().missionLedgers[id] ?? []

function openItems(ledger: MissionLedgerEntry[]) {
  let waits: MissionLedgerEntry[] = []
  let proposal: MissionLedgerEntry | undefined
  for (const entry of ledger) {
    if (entry.kind === "question") waits.push(entry)
    else if (entry.kind === "pending") proposal = entry
    else if (entry.kind === "state_changed") proposal = undefined
    else if (entry.kind === "dismissed") {
      waits = waits.filter(({ seq }) => seq !== entry.ref)
      if (proposal?.seq === entry.ref) proposal = undefined
    }
  }
  return { waits, proposal }
}

/** 事项给本人看的样子：记录加上现算的归属和状态 */
export function missionView(record: MissionRecord): MissionRecord {
  const ledger = ledgerOf(record.id)
  const view: MissionRecord = { ...record }
  if (record.origin_cc_id) {
    const stand_id = currentCcStand(record.origin_subscription_id, record.origin_cc_id)
    const confirmed_stand_id = [...ledger].reverse().find(entry => entry.kind === "stand_confirmed")?.stand_id ?? record.origin_stand_id
    view.assignment = { state: !stand_id ? "cc_missing" : stand_id === confirmed_stand_id ? "active" : "unconfirmed", stand_id, confirmed_stand_id }
  }
  const { waits, proposal } = openItems(ledger)
  const last = ledger[ledger.length - 1]
  const quietDays = (Date.now() - Date.parse(last?.created_at ?? record.follow?.since ?? record.created_at)) / day
  const waiting = waits.map((entry): MissionWait => ({ seq: entry.seq, who: entry.wait_for?.who ?? "external", name: entry.wait_for?.name, text: entry.text ?? "", since: entry.created_at, by: entry.by ?? "stand" }))
  view.work = record.archived_at ? { status: "ended" } : {
    status: waiting.length ? "waiting" : "following", waiting,
    stopped: [
      ...(record.follow && quietDays > record.follow.reminder_days ? [{ reason: "no_progress" as const, entry: last }] : []),
      ...(!record.follow && waiting.length && quietDays > MISSION_QUIET_DAYS && view.assignment?.state === "active" ? [{ reason: "listen_stopped" as const, entry: last }] : []),
      ...(proposal ? [{ reason: "end_proposed" as const, entry: proposal }] : []),
    ],
  }
  return view
}

export function missionDetail(record: MissionRecord) {
  return { record: missionView(record), ledger: ledgerOf(record.id), messages: getDemoState().missionHistory[record.id] ?? [] }
}

function append(id: string, entry: Omit<MissionLedgerEntry, "seq" | "created_at">) {
  const ledger = ledgerOf(id)
  const next = { seq: (ledger[ledger.length - 1]?.seq ?? 0) + 1, created_at: demoNow(), ...entry }
  getDemoState().missionLedgers[id] = [...ledger, next]
  return next
}

/** 本人对一件事的操作：POST /api/missions/{id}/{op} */
export function missionAction(record: MissionRecord, op: string, body: Record<string, unknown>): Result {
  const fail = (status: number, error: string) => ({ status, data: { error } })
  const view = missionView(record)
  const by = { by: "owner" as const }
  const person = { user_id: String(body.user_id ?? ""), name: body.name ? String(body.name) : undefined }
  if (record.archived_at && !["update", "archive", "reopen", "confirm-stand"].includes(op)) return fail(409, "mission_archived")
  switch (op) {
    case "update":
      if (typeof body.progress === "string" && body.progress !== record.progress) {
        record.progress = body.progress
        append(record.id, { ...by, kind: "followup", part: "progress", text: body.progress })
      }
      break
    case "archive":
      if (record.archived_at) break
      append(record.id, { ...by, kind: "state_changed", state: "archived", reason: body.reason as string | undefined, ref: openItems(ledgerOf(record.id)).proposal?.seq })
      record.archived_at = demoNow()
      record.follow = undefined
      break
    case "reopen":
      if (!record.archived_at) break
      record.archived_at = undefined
      append(record.id, { ...by, kind: "state_changed", state: "reopened" })
      break
    case "note": append(record.id, { ...by, kind: "followup", text: body.text as string | undefined }); break
    case "expect": {
      const waitFor = body.wait_for as MissionLedgerEntry["wait_for"]
      const member = record.members?.find(({ user_id }) => user_id === waitFor?.user_id)
      append(record.id, { ...by, kind: "question", expects: "condition", text: String(body.text), wait_for: waitFor && { ...waitFor, name: member?.name } })
      break
    }
    case "drop":
      if (!view.work?.waiting?.some(({ seq }) => seq === body.seq)) return fail(404, "condition_not_found")
      append(record.id, { ...by, kind: "dismissed", ref: body.seq as number })
      break
    case "follow": {
      if (body.on && view.assignment?.state !== "active" && view.assignment?.state !== "unconfirmed") return fail(403, "mission_cc_required")
      const reminder_days = Number(body.reminder_days ?? DEFAULT_REMINDER_DAYS)
      record.follow = body.on ? { since: record.follow?.since ?? demoNow(), reminder_days } : undefined
      append(record.id, { ...by, kind: "follow_changed", state: body.on ? "on" : "off", ...(body.on ? { reminder_days } : {}) })
      break
    }
    case "members": {
      const members = record.members ?? []
      if (body.change === "add" && members.length >= 5) return fail(409, "too_many_members")
      const known = members.find(({ user_id }) => user_id === person.user_id)
      record.members = body.change === "add" ? [...members.filter(item => item !== known), person] : members.filter(item => item !== known)
      append(record.id, { ...by, kind: "members_changed", state: body.change === "add" ? "added" : "removed", person: known ?? person })
      break
    }
    case "requester":
      append(record.id, { ...by, kind: "members_changed", state: "requester", person, message: record.requester && { name: record.requester.name, text: record.requester.text } })
      record.requester = person
      break
    case "decline-end":
      if (openItems(ledgerOf(record.id)).proposal?.seq !== body.seq) return fail(409, "proposal_settled")
      append(record.id, { ...by, kind: "dismissed", ref: body.seq as number })
      break
    case "confirm-stand":
      if (!body.stand_id || body.stand_id !== view.assignment?.stand_id) return fail(409, "mission_stand_changed")
      append(record.id, { ...by, kind: "stand_confirmed", stand_id: String(body.stand_id) })
      break
    default: return fail(404, "mission operation not found")
  }
  record.updated_at = demoNow()
  return { data: missionView(record) }
}

// ── 剧本「一件事跟几周」 ────────────────────────────────

export const trackingMissionId = "mission-tracking"

/** 剧本走到某一步时这件事的样子：经过按时间排好，状态由上面的规则现算 */
export function setTrackingMission(origin: { subscriptionId: string; ccId: string }, stage: number) {
  const state = getDemoState()
  const requester = { user_id: "demo-周杨", name: "周杨" }
  const said = (text: string, minutes: number): MissionQuote => ({ ...requester, text, sent_at: demoAgo(minutes) })
  const days = (count: number) => count * 24 * 60
  // 说定了口径之后安静了八天：第 3 步还没到这段安静，第 4 步正好停在它的末尾，再往后已经过去
  const quiet = stage <= 2 ? 0 : 8
  const started = stage <= 1 ? 3 : days(4 + quiet)
  const agreed = days(2 + quiet)
  const stand = { by: "stand" as const, stand_id: reviewStandId }
  const script: (Omit<MissionLedgerEntry, "seq"> & { from: number })[] = [
    { from: 1, kind: "follow_changed", by: "owner", state: "on", reminder_days: 7, created_at: demoAgo(started) },
    { from: 2, kind: "followup", ...stand, text: "和周杨说定：字段名用下划线，先做登录和注册两页。", message: said("字段名用下划线吧，先把登录和注册两页做了。", agreed), created_at: demoAgo(agreed) },
    { from: 2, kind: "question", ...stand, expects: "condition", wait_for: { who: "requester" }, text: "给出注册页的字段表", created_at: demoAgo(agreed - 1) },
    { from: 4, kind: "followup", by: "owner", text: "电话里问过，字段表这周给。", created_at: demoAgo(days(2)) },
    { from: 4, kind: "followup", ...stand, text: "收到注册页的字段表，和登录页对过，没有重名。", message: said("字段表在群文件里了，登录页这部分没问题了。", days(1)), created_at: demoAgo(days(1)) },
    { from: 4, kind: "dismissed", ...stand, ref: 3, created_at: demoAgo(days(1) - 1) },
    { from: 4, kind: "pending", ...stand, purpose: "end", reason: "done", created_at: demoAgo(days(1) - 2) },
    { from: 5, kind: "dismissed", by: "owner", ref: 7, created_at: demoAgo(40) },
    { from: 6, kind: "stand_confirmed", by: "owner", stand_id: "research", created_at: demoAgo(2) },
  ]
  const ledger = script.filter(entry => stage >= entry.from).map(({ from: _from, ...entry }, index) => ({ ...entry, seq: index + 1 }))
  state.missionLedgers[trackingMissionId] = ledger
  const created = demoAgo(started + 5)
  state.missions = [{
    id: trackingMissionId, origin_subscription_id: origin.subscriptionId, origin_cc_id: origin.ccId, origin_stand_id: reviewStandId,
    participants: [origin.subscriptionId], goal: "对齐新版登录、注册页的埋点口径",
    context: "周杨负责数据口径，林岚负责页面。先登录页，再注册页。",
    progress: stage >= 4 ? "登录页口径已定；注册页字段表已收到，待核对。" : stage >= 2 ? "登录页口径已定；等注册页的字段表。" : undefined,
    requester: { ...requester, text: "登录、注册两页的埋点口径我们这几周对一下？", sent_at: created },
    follow: stage >= 1 ? { since: demoAgo(started), reminder_days: 7 } : undefined,
    created_at: created, updated_at: ledger[ledger.length - 1]?.created_at ?? created,
  }, ...state.missions.filter(({ id }) => id !== trackingMissionId)]
}
