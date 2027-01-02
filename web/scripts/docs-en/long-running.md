# Follow something for weeks

Some matters take weeks. You agree on field names with a partner, wait for their samples, and other work fills the gaps. A Stand records such a matter as a **事项** (Matter): who asked, what it’s for, what was agreed and what you’re waiting for. Open **动态** (Activity) beside the conversation and select the matter to read it.

## Three settings that stay separate {#跟多久谁来叫醒发不发得出去}

| You decide | Where | What it does not do |
| --- | --- | --- |
| How long to follow | **长期跟进** (Long-term follow-up) in the matter | Wake the Stand, or change whether replies need your approval |
| What starts a round | The CC’s triggers, a scheduled CC, or a one-time wake-up you ask the Stand to set | Decide when the matter is finished |
| Whether replies go out | **外发** (Outbound) on the CC | Make the Stand process anything extra |

**Long-term follow-up does not make the Stand watch the chat.** A round starts when a message matches a trigger, a scheduled CC is due, a wake-up arrives or you give an instruction. If the other person posts without mentioning you and no trigger matches, the Stand does nothing.

For a matter that runs for weeks, keep **外发** on **请求批准** (Request approval). If the other person may not mention you, also tell the Stand “Check again in two days.” It schedules one wake-up.

## Turn on long-term follow-up {#打开长期跟进}

1. Open **动态** beside the conversation and select the matter.
2. Turn on **长期跟进**. The reminder defaults to 7 days. Choose any number from 1 to 365.

Only you can end the matter from then on. The Stand can propose ending it. If nothing new is recorded for the number of days you set, the matter moves to your attention list in the console. You get no separate notification. It sends no message and does not end by itself.

Neither a Stand nor the global Stand can change this switch. Matters created before the upgrade, or by you from the command line, have no record of a CC that created them, so the switch is unavailable.

## Waiting, people and history {#在等什么听谁的}

**在等什么** (Waiting for) lists who you’re waiting for, what you need and since when. The Stand can keep up to 3 entries. Yours don’t count toward that limit. Entries never expire and never send a reminder to anyone. Select **不再等** (Stop waiting) to clear one.

**听谁的** (Who matters here) names the main contact and up to 5 other people from the conversation. It grants no permissions and doesn’t make their messages start extra rounds.

**经过** (History) only grows. When the goal, background or progress changes, the earlier text stays here.

## When a matter stops {#停住了要你看什么}

Stopped matters appear under **待你处理** (Needs your attention) in the conversation’s activity, and under **需要你处理** on the Activity page, marked **停住了** (Stopped). A matter that waits for you personally shows **等你** (Waiting for you) and isn’t listed right away. Matters created in a private chat with a Stand don’t appear in activity. Ask the Stand in that chat.

| You see | Meaning | What you can do |
| --- | --- | --- |
| **很久没有进展** | Long-term follow-up is on and the reminder period passed with nothing new | **知道了** (Got it) restarts the count, or **结束** (End) |
| **等了 7 天没有新记录** | Still waiting, long-term follow-up is off, and 7 days passed | **再等 7 天** (Wait 7 more days), **开长期跟进** (Turn on follow-up) or **结束** |
| **Stand 提议结束** | The Stand thinks the whole matter is finished | **不结束** (Keep going) or **结束**. Until you choose, work continues |
| **已改派，等你确认** | The CC in charge now belongs to another Stand | **由它接着跟** (Let it continue) or **结束** |

## Hand the CC to another Stand {#换一个-stand-来跟}

Before the switch, cc-stand lists the CC’s open matters. Select the ones the new Stand should continue. Nothing is selected by default, and unselected matters stop after the switch. The new Stand can read a stopped matter but can’t update or end it. Switching back to the Stand you confirmed earlier needs no confirmation.

Check two things left over from before the switch. Drafts started by scope or keyword rules can still be approved. Drafts started by a direct assignment, semantic matching, a wake-up or a scheduled CC can no longer be sent, so ask for a new draft. Scheduled wake-ups are cancelled and need to be set again.

The global Stand can switch the CC for you but can’t confirm for you. If you delete the CC that created a matter, the matter and its history remain, but no Stand can update it. It isn’t listed for your attention. You can end it, or have another CC start a new one.

## End or reopen {#结束和重新打开}

Ending a matter files it away. It doesn’t recall sent messages or stop a round in progress. To find it again, choose **全部事项（含已结束）** (All matters, including ended) at the bottom of the activity list, select **包含已结束** (Include ended), open the matter and choose **重新打开** (Reopen). Long-term follow-up stays off until you turn it on again.

## Commands {#命令}

The Stand records its work with these commands. You don’t normally run them.

```sh
printf '%s' 'Agreed: field names use underscores' | cc-stand mission note <matter-id> --stdin
printf '%s' 'Send a sample' | cc-stand mission expect <matter-id> --who requester --stdin
cc-stand mission expect <matter-id> --drop <number>
cc-stand mission archive <matter-id> --reason done
cc-stand mission show <matter-id>
```
