import * as React from "react"
import type { MissionOperation } from "@/api/missions"
import { useSubscriptionMessages } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Input, Textarea } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { DEFAULT_REMINDER_DAYS, ledgerText, MISSION_QUIET_DAYS, missionAttention, missionAttentionLabel, missionStatusLabel, waitWho, type MissionAttention } from "@/lib/mission"
import { formatTime } from "@/lib/time"
import { standChatId } from "@/stand/stands"
import type { MissionLedgerEntry, MissionPerson, MissionRecord, MissionWaitWho } from "@/types/api"

// 事项详情里和「跟下去」有关的几块：现在怎样、停住了要本人定什么、长期跟进、在等什么、听谁的、经过。
// 判断都在后端，这里只显示现算出来的样子、把本人的决定交回去。

type StandName = (id?: string) => string
export type MissionAct = (op: MissionOperation, body?: Record<string, unknown>, onSuccess?: () => void) => void

const selectClass = "h-8 min-w-0 rounded-md border border-border bg-surface px-2 text-xs"
const addClass = "text-xs text-primary hover:underline"
const linkClass = "text-text-secondary hover:text-primary hover:underline disabled:pointer-events-none disabled:opacity-50"

export interface MissionPartProps {
  record: MissionRecord
  act: MissionAct
  busy: boolean
}

/** 长期跟进、在等什么、听谁的。事项结束之后这几样都不再起作用 */
export function MissionFollowUp(props: MissionPartProps) {
  if (props.record.archived_at) return null
  return <><Follow {...props} /><Waiting {...props} /><People {...props} /></>
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return <section aria-label={title} className="space-y-2 px-4 pb-6"><h3 className="text-xs font-semibold">{title}</h3>{children}</section>
}

/** 现在怎样，和停住了要本人定的几件事 */
export function MissionStatus({ standName, ...props }: MissionPartProps & { standName: StandName }) {
  const { record } = props
  const marks = [
    missionStatusLabel[record.archived_at ? "ended" : record.work?.status ?? "following"],
    record.follow && "长期跟进",
    record.assignment?.state === "cc_missing" && "没有归属的 CC",
  ].filter(Boolean)
  return (
    <>
      <p aria-label="现在的状态" className="px-4 pb-4 text-xs text-text-secondary">{marks.join(" · ")}</p>
      <Attention {...props} standName={standName} />
    </>
  )
}

/** 停住的原因，每条带上本人能做的几件事 */
function Attention({ record, act, busy, standName }: MissionPartProps & { standName: StandName }) {
  const reasons = missionAttention(record)
  if (!reasons.length) return null
  const end = <Button key="end" size="sm" variant="ghost" disabled={busy} onClick={() => act("archive")}>结束</Button>
  const entry = (reason: MissionAttention) => record.work?.stopped?.find(stop => stop.reason === reason)?.entry
  const last = (reason: MissionAttention) => {
    const at = entry(reason)?.created_at
    return at ? `最后一条记录是 ${formatTime(at)}。` : "开了之后还没有新记录。"
  }
  const view = (reason: MissionAttention): { text: string; actions: React.ReactNode } => {
    switch (reason) {
      case "unconfirmed": {
        const { stand_id: next, confirmed_stand_id: before } = record.assignment ?? {}
        return {
          text: `负责这件事的 CC 从 ${standName(before)} 换给了 ${standName(next)}。你确认之前，它只能看这件事，不能更新、不能结束。`,
          actions: <>{end}<Button size="sm" disabled={busy} onClick={() => act("confirm-stand", { stand_id: next })}>由 {standName(next)} 接着跟</Button></>,
        }
      }
      case "end_proposed": {
        const proposal = entry(reason)
        return {
          text: `${standName(proposal?.stand_id)} ${formatTime(proposal?.created_at)} 认为可以结束${proposal?.reason === "cancelled" ? "：不做了" : ""}。你不处理，它就一直开着。`,
          actions: <><Button size="sm" variant="ghost" disabled={busy} onClick={() => act("decline-end", { seq: proposal?.seq })}>不结束</Button>
            <Button size="sm" variant="secondary" disabled={busy} onClick={() => act("archive", proposal?.reason ? { reason: proposal.reason } : {})}>结束</Button></>,
        }
      }
      case "no_progress":
        return {
          text: `超过 ${record.follow?.reminder_days ?? DEFAULT_REMINDER_DAYS} 天没有新记录。${last(reason)}`,
          actions: <>{end}<Button size="sm" variant="secondary" disabled={busy} onClick={() => act("note")}>知道了</Button></>,
        }
      case "listen_stopped":
        return {
          text: `还在等对方，也没有开长期跟进。${last(reason)}`,
          actions: <>{end}<Button size="sm" variant="ghost" disabled={busy} onClick={() => act("note")}>再等 {MISSION_QUIET_DAYS} 天</Button>
            <Button size="sm" variant="secondary" disabled={busy} onClick={() => act("follow", { on: true })}>开长期跟进</Button></>,
        }
    }
  }
  return (
    <section aria-label="等你定" className="space-y-2 px-4 pb-6">
      {reasons.map(reason => {
        const { text, actions } = view(reason)
        return (
          <div key={reason} className="space-y-2 rounded-md bg-warning-soft px-3 py-2.5 text-xs">
            <p className="font-medium">{missionAttentionLabel[reason]}</p>
            <p className="break-words leading-5 text-text-secondary">{text}</p>
            <div className="flex flex-wrap justify-end gap-1">{actions}</div>
          </div>
        )
      })}
    </section>
  )
}

function Follow({ record, act, busy }: MissionPartProps) {
  const id = React.useId()
  const saved = record.follow?.reminder_days ?? DEFAULT_REMINDER_DAYS
  const [days, setDays] = React.useState(String(saved))
  React.useEffect(() => setDays(String(saved)), [saved])
  const next = Number(days)
  const valid = Number.isInteger(next) && next >= 1 && next <= 365
  // 没有归属的事没有谁能一直跟，后端也会拒绝
  const available = !!record.assignment && record.assignment.state !== "cc_missing"
  const saveDays = () => {
    if (!record.follow || next === saved) return
    if (valid) act("follow", { on: true, reminder_days: next })
    else setDays(String(saved))
  }
  return (
    <Section title="长期跟进">
      <div className="flex items-start gap-3">
        <label htmlFor={id} className="min-w-0 flex-1 text-xs leading-5 text-text-secondary">
          {available || record.follow
            ? "开着时只有你能结束这件事；Stand 觉得可以结束了，会先问你。它不会替你批准回复。"
            : record.assignment ? "建立这件事的 CC 已经删除，开不了长期跟进。" : "这件事没有记下由哪条 CC 建立，开不了长期跟进。"}
        </label>
        <Switch id={id} aria-label="长期跟进" checked={!!record.follow} disabled={busy || !available && !record.follow}
          onCheckedChange={on => act("follow", on ? { on, reminder_days: valid ? next : DEFAULT_REMINDER_DAYS } : { on })} />
      </div>
      {record.follow && (
        <label className="flex items-center gap-2 text-xs text-text-secondary">
          <Input type="number" min={1} max={365} aria-label="提醒天数" value={days} disabled={busy} className="h-7 w-16 px-2 text-xs"
            onChange={event => setDays(event.target.value)} onBlur={saveDays}
            onKeyDown={event => { if (event.key === "Enter") event.currentTarget.blur() }} />
          天没有新记录就提醒我
        </label>
      )}
    </Section>
  )
}

function Waiting({ record, act, busy }: MissionPartProps) {
  const [adding, setAdding] = React.useState(false)
  const [who, setWho] = React.useState("")
  const [text, setText] = React.useState("")
  const waiting = record.work?.waiting ?? []
  const members = record.members ?? []
  const options = [
    ...(record.requester ? [{ value: "requester", label: waitWho("requester", undefined, record.requester) }] : []),
    ...members.map(member => ({ value: `member:${member.user_id}`, label: member.name || "关注成员" })),
    { value: "owner", label: waitWho("owner") },
    { value: "external", label: waitWho("external") },
  ]
  // 选过的人可能刚被移出名单
  const chosen = options.some(option => option.value === who) ? who : options[0].value
  const add = () => {
    const [kind, ...rest] = chosen.split(":")
    const waitFor = { who: kind as MissionWaitWho, ...(kind === "member" ? { user_id: rest.join(":") } : {}) }
    act("expect", { text: text.trim(), wait_for: waitFor }, () => { setText(""); setAdding(false) })
  }
  return (
    <Section title="在等什么">
      {!waiting.length && !adding && <p className="text-xs text-text-muted">没有在等的事</p>}
      <ul className="space-y-1.5">
        {waiting.map(wait => (
          <li key={wait.seq} className="flex items-start gap-2 text-xs">
            <span className="min-w-0 flex-1 break-words leading-5">等 {waitWho(wait.who, wait, record.requester)}：{wait.text}<span className="ml-1 text-[11px] text-text-muted">{formatTime(wait.since)} 起</span></span>
            <button type="button" className={linkClass} disabled={busy} aria-label={`不再等：${wait.text}`} onClick={() => act("drop", { seq: wait.seq })}>不再等</button>
          </li>
        ))}
      </ul>
      {adding ? (
        <form aria-label="记一条在等的事" className="space-y-2" onSubmit={event => { event.preventDefault(); if (text.trim()) add() }}>
          <div className="flex gap-2">
            <select aria-label="等谁" value={chosen} onChange={event => setWho(event.target.value)} className={selectClass}>
              {options.map(option => <option key={option.value} value={option.value}>{option.label}</option>)}
            </select>
            <Input aria-label="等什么" value={text} maxLength={300} placeholder="例如：给出样例数据" className="text-xs" onChange={event => setText(event.target.value)} />
          </div>
          <div className="flex justify-end gap-2">
            <Button size="sm" variant="ghost" onClick={() => setAdding(false)}>取消</Button>
            <Button size="sm" type="submit" disabled={busy || !text.trim()}>记下</Button>
          </div>
        </form>
      ) : <button type="button" className={addClass} onClick={() => setAdding(true)}>记一条</button>}
    </Section>
  )
}

function People({ record, act, busy }: MissionPartProps) {
  const [adding, setAdding] = React.useState(false)
  const members = record.members ?? []
  const conversation = standChatId(record.origin_subscription_id) ? undefined : record.origin_subscription_id
  return (
    <Section title="听谁的">
      <p className="text-[11px] leading-5 text-text-muted">只记下这件事该留意谁的话，不给任何人权限。</p>
      <ul className="space-y-1.5 text-xs">
        <li className="break-words">{record.requester?.name || "还没有指明"}<span className="ml-1.5 text-[11px] text-text-muted">主要合作方</span></li>
        {members.map(member => (
          <li key={member.user_id} className="flex items-center gap-2">
            <span className="min-w-0 flex-1 truncate">{member.name || member.user_id}<span className="ml-1.5 text-[11px] text-text-muted">关注成员</span></span>
            <button type="button" className={linkClass} disabled={busy} aria-label={`移出 ${member.name || member.user_id}`}
              onClick={() => act("members", { change: "remove", user_id: member.user_id })}>移出</button>
          </li>
        ))}
      </ul>
      {conversation && (adding
        ? <PickPerson conversation={conversation} record={record} busy={busy} act={act} onDone={() => setAdding(false)} />
        : <button type="button" className={addClass} onClick={() => setAdding(true)}>从对话里选人</button>)}
    </Section>
  )
}

/** 从这个对话最近说过话的人里选：只有平台给了用户 ID 的才能选，只有显示名的认不准 */
function PickPerson({ conversation, record, busy, act, onDone }: MissionPartProps & { conversation: string; onDone: () => void }) {
  const messages = useSubscriptionMessages(conversation)
  const [picked, setPicked] = React.useState("")
  const people = React.useMemo(() => {
    const found = new Map<string, MissionPerson>()
    for (const message of messages.data?.messages ?? []) {
      if (message.sender_user_id && !message.is_self) found.set(message.sender_user_id, { user_id: message.sender_user_id, name: message.sender })
    }
    return [...found.values()]
  }, [messages.data])
  const person = people.find(item => item.user_id === picked) ?? people[0]
  if (messages.isPending) return <p className="text-xs text-text-muted">加载对话里的人…</p>
  if (messages.error) return <p role="alert" className="text-xs text-destructive">{messages.error.message}</p>
  if (!person) return <p className="text-xs text-text-muted">最近的消息里没有能选的人。</p>
  const isMember = record.members?.some(member => member.user_id === person.user_id)
  const isRequester = record.requester?.user_id === person.user_id
  const body = { user_id: person.user_id, name: person.name }
  return (
    <div className="space-y-2">
      <select aria-label="对话里的人" value={person.user_id} onChange={event => setPicked(event.target.value)} className={`${selectClass} w-full`}>
        {people.map(item => <option key={item.user_id} value={item.user_id}>{item.name || item.user_id}</option>)}
      </select>
      <div className="flex flex-wrap justify-end gap-1">
        <Button size="sm" variant="ghost" onClick={onDone}>取消</Button>
        <Button size="sm" variant="ghost" disabled={busy || isRequester} onClick={() => act("requester", body, onDone)}>设为主要合作方</Button>
        <Button size="sm" variant="secondary" disabled={busy || isMember || isRequester} onClick={() => act("members", { change: "add", ...body }, onDone)}>关注</Button>
      </div>
    </div>
  )
}

const shownEntries = 6

export function MissionHistory({ record, act, busy, ledger, more, standName }: MissionPartProps & { ledger: MissionLedgerEntry[]; more?: boolean; standName: StandName }) {
  const [all, setAll] = React.useState(false)
  const [note, setNote] = React.useState("")
  const latest = [...ledger].reverse()
  const shown = all ? latest : latest.slice(0, shownEntries)
  const by = (entry: MissionLedgerEntry) => entry.by === "owner" ? "你" : entry.by === "stand" ? standName(entry.stand_id) : "系统"
  return (
    <Section title="经过">
      {!record.archived_at && (
        <form aria-label="写一条跟进记录" className="space-y-2" onSubmit={event => { event.preventDefault(); if (note.trim()) act("note", { text: note.trim() }, () => setNote("")) }}>
          <Textarea aria-label="跟进记录" rows={2} value={note} maxLength={4000} placeholder="补一条：查到了什么、和对方说定了什么" className="text-xs" onChange={event => setNote(event.target.value)} />
          {note.trim() && <div className="flex justify-end"><Button size="sm" type="submit" disabled={busy}>记下</Button></div>}
        </form>
      )}
      {!ledger.length && <p className="text-xs text-text-muted">还没有记录</p>}
      <ol className="space-y-3">
        {shown.map(entry => (
          <li key={entry.seq} className="border-l border-border pl-3 text-xs">
            <p className="text-[11px] text-text-muted">{by(entry)} · {formatTime(entry.created_at)}</p>
            <p className="mt-0.5 whitespace-pre-wrap break-words leading-5 text-text-secondary">{ledgerText(entry, record, standName, ledger)}</p>
            {entry.kind === "followup" && entry.message?.text && (
              <blockquote className="mt-1 whitespace-pre-wrap break-words border-l-2 border-border pl-2 leading-5 text-text-muted">
                {entry.message.name || "对方"}{entry.message.agent_sent === "yes" && "（Agent 代发）"}：{entry.message.text}
              </blockquote>
            )}
          </li>
        ))}
      </ol>
      {latest.length > shownEntries && <button type="button" className={`text-xs ${linkClass}`} onClick={() => setAll(!all)}>{all ? "收起" : `展开最近 ${latest.length} 条`}</button>}
      {(all || latest.length <= shownEntries) && more && <p className="text-[11px] text-text-muted">更早的记录还在，这里只列最近的。</p>}
    </Section>
  )
}
