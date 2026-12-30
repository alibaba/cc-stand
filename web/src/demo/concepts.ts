import { steerReply, semanticCc } from "./conceptChat"
import { meetStand, keepJudgment } from "./conceptStand"
import { timedBrief, todoEvent } from "./conceptEvents"
import type { DemoScript, DemoScriptStep } from "./types"

interface ConceptScene {
  script: DemoScript
  intro: number
  hint: string
  hintEn: string
  labelEn: string
  subtitleEn: string
  stepsEn: Array<Pick<DemoScriptStep, "title" | "caption" | "plot" | "operation" | "decision">>
}

// 导览复用剧本中的一个真实步骤。选择一幕先停在功能上，播放从操作的第一步开始。
export const concepts: ConceptScene[] = [
  {
    script: steerReply, labelEn: "Third Bubble", intro: 2,
    hint: "草稿仅自己可见，确认后才发送。",
    hintEn: "Private drafts require approval before sending.",
    subtitleEn: "A Stand takes shape in everyday chats",
    stepsEn: [
      {
        title: "Ask Stand for a draft",
        caption: "Give Stand a private instruction in the same chat.",
        plot: "Xiaoman wants to exhibit a photo and print it in the catalog.",
        operation: "Type “Draft a reply for me” and select Hand to Stand.",
      },
      {
        title: "Add a detail mid-draft",
        caption: "Add a follow-up to the same request.",
        plot: "The exhibition can go ahead, but the catalog needs a separate decision.",
        operation: "Type “Only agree to the exhibition, and leave the catalog for me to confirm” and select Hand to Stand again.",
      },
      {
        title: "Review the draft",
        caption: "Both instructions and the draft stay private.",
        plot: "The revised reply addresses the exhibition and the catalog separately.",
        operation: "Read the draft and choose Approve and send or No reply needed.",
      },
      {
        title: "Send the reply",
        caption: "Only the approved reply reaches Xiaoman.",
        plot: "The reply grants permission to exhibit the photo and leaves printing open.",
        operation: "Open the processing history to see both instructions together.",
      },
    ],
  },
  {
    script: semanticCc, labelEn: "CC", intro: 0,
    hint: "按消息含义匹配，只接手照片授权请求。",
    hintEn: "Use semantic matching to pick out photo permission requests.",
    subtitleEn: "Every CC entrusts a task to a Stand",
    stepsEn: [
      {
        title: "Choose Xiaolan",
        caption: "Match only requests to use a photo.",
        plot: "The rule separates permission requests from progress updates.",
        operation: "In CC → + Stand, choose Xiaolan and messages from others, then set Semantic matching to “Requests to use my photos, excluding progress updates.”",
      },
      {
        title: "Set the boundaries",
        caption: "Sending a draft requires approval.",
        plot: "List the proposed uses and ask about any that still need approval.",
        operation: "Under Boundaries, allow only Reply, set Outbound to Request approval, and save.",
      },
      {
        title: "A shipping update",
        caption: "The shipping update triggers no action.",
        plot: "“Last year’s catalog has shipped.”",
        operation: "Notice how the first message mentions the catalog without asking permission.",
      },
      {
        title: "A request to print",
        caption: "Both messages mention the catalog, but only the second matches.",
        plot: "“Can we print Pier After the Rain in this year’s catalog?”",
        operation: "Compare the entries in Activity → Semantic matching, then open the match to see the draft.",
      },
      {
        title: "Skip the reply",
        caption: "The match stays in Activity even if no reply goes out.",
        plot: "There’s time to talk it over privately before replying.",
        operation: "Select No reply needed, then check Activity or disable this rule in the CC list.",
      },
    ],
  },
  {
    script: meetStand, labelEn: "Stand", intro: 0,
    hint: "在这里查看交给小岚的事。",
    hintEn: "See Xiaolan’s CC assignments here.",
    subtitleEn: "A private chat with Xiaolan",
    stepsEn: [
      {
        title: "Meet Xiaolan",
        caption: "Review photo permission requests from the group.",
        plot: "A CC rule assigns the group’s photo permission requests to Xiaolan.",
        operation: "Open Stand → Xiaolan and find CC assignments in the overview.",
      },
      {
        title: "Ask in private",
        caption: "Ask a question in the floating chat.",
        plot: "The exhibition and catalog need separate answers.",
        operation: "Choose Xiaolan in the floating chat, ask what to clarify first, then select Expand full chat at the top right.",
      },
      {
        title: "Share the exact wording",
        caption: "Continue the conversation in the full chat.",
        plot: "Xiaolan can’t see the private chat with Xiaoman until the exchange is pasted here.",
        operation: "Paste the original question and reply, then ask which use was approved.",
      },
      {
        title: "Return to the group",
        caption: "Both exchanges stay private.",
        plot: "The request to print the photo is still the last message in the group.",
        operation: "Check the last group message, then choose Xiaolan → Go to chat to continue in private.",
      },
    ],
  },
  {
    script: keepJudgment, labelEn: "Second Brain", intro: 0,
    hint: "在知识库核对授权原文。",
    hintEn: "Check the original reply in the knowledge base.",
    subtitleEn: "Check the source, correct a memory and set a rule",
    stepsEn: [
      {
        title: "Check the knowledge base",
        caption: "Check the original reply in the knowledge base.",
        plot: "The reply allows Pier After the Rain to be exhibited. Printing it in the catalog still needs approval.",
        operation: "Open 知识库 → 摄影展 → 照片授权.md and read the reply to Xiaoman.",
      },
      {
        title: "Spot a mistake",
        caption: "Select Correct content to fix the scope of permission.",
        plot: "The entry lists both uses as approved, even though the catalog is still undecided.",
        operation: "Under Xiaolan → Knowledge and skills → Memory, open today’s entry and select More → Correct content.",
      },
      {
        title: "Correct the record",
        caption: "Record this permission in today’s entry.",
        plot: "Permission for Pier After the Rain covers the exhibition alone.",
        operation: "Change the entry to “Pier After the Rain is approved for exhibition only” and select Save.",
      },
      {
        title: "Set a rule for future photos",
        caption: "Ask first for each new use.",
        plot: "The rule applies to every photo Xiaolan checks and leaves the shared “About you” section unchanged.",
        operation: "Edit the work guide, add the rule, and save.",
      },
      {
        title: "Try another photo",
        caption: "Even in a new chat, each new use needs approval.",
        plot: "Evening Crossing was on display last year, but printing it on a poster would be a new use.",
        operation: "Choose Go to chat → New chat and ask whether Evening Crossing can go on a poster.",
      },
      {
        title: "Revisit the rule",
        caption: "Edit the rule at any time.",
        plot: "The work guide holds the rule, while today’s memory records the permission for Pier After the Rain.",
        operation: "Reopen the work guide, then check today’s entry in Memory.",
      },
    ],
  },
  {
    script: timedBrief, labelEn: "Proactive & Always-On", intro: 3,
    hint: "即使没有新消息，也会准时汇报。",
    hintEn: "Reports arrive on schedule even without new messages.",
    subtitleEn: "Ready to act even when the chat goes quiet",
    stepsEn: [
      {
        title: "Two notices",
        caption: "The last group message arrived at 16:20.",
        plot: "The second notice moves Friday’s deadline for the exhibition label from noon to 17:00.",
        operation: "Compare the deadlines in the two notices.",
      },
      {
        title: "Schedule a single check",
        caption: "Choose Once and set it for Thursday at 18:00.",
        plot: "A scheduled CC can check the photography group at a specific time.",
        operation: "Under CC → + Stand, choose Xiaolan, set a time trigger, and request a private report only.",
      },
      {
        title: "Check the schedule",
        caption: "Confirm the time and recipient before saving.",
        plot: "The report should stay private.",
        operation: "Check Next run and Instructions, then leave the background service running.",
      },
      {
        title: "18:00 in a quiet chat",
        caption: "The report appears privately in the group chat.",
        plot: "The scheduled CC triggers a report in the original conversation.",
        operation: "Compare the report with the 16:20 update to confirm what’s due and when.",
      },
      {
        title: "Check the activity log",
        caption: "Find the report in Activity.",
        plot: "The report is ready, and the group still sees only the two notices.",
        operation: "Check the report and timestamp, then look for “Ended” to confirm no further runs are scheduled.",
      },
    ],
  },
  {
    script: todoEvent, labelEn: "Plugin Ecosystem", intro: 3,
    hint: "待办临近截止，自动触发提醒。",
    hintEn: "An approaching deadline triggers an automatic reminder.",
    subtitleEn: "A thousand people, a thousand Stands",
    stepsEn: [
      {
        title: "Set a deadline reminder",
        caption: "Open Configure CC triggers and check the 10-minute lead time.",
        plot: "The To-dos plugin is on, and Xiaolan has access.",
        operation: "Check Xiaolan’s access, choose Due soon, set the lead time to 10 minutes, and request a private reminder.",
      },
      {
        title: "Create a personal to-do",
        caption: "Check that Create to-do is the only action before approval.",
        plot: "The request is to add a personal task without replying to the group.",
        operation: "In the message CC rule, allow To-dos under Boundaries, set Outbound to Request approval, then check the assignee and deadline in the plan.",
      },
      {
        title: "Verify the task",
        caption: "Check the task title and Friday 17:00 deadline under Open.",
        plot: "The approved task uses the revised deadline from the last notice.",
        operation: "Find “Submit an 80-character exhibition label” and check the deadline.",
      },
      {
        title: "Ten minutes to go",
        caption: "Check the task and deadline in the plugin event details.",
        plot: "At 16:50 on Friday, the task is still open, triggering a reminder.",
        operation: "Check the title and deadline under Trigger details, separate from DingTalk’s own reminders.",
      },
      {
        title: "Mark it complete",
        caption: "Find the same task under Completed.",
        plot: "Ticking the task updates its status without submitting the label.",
        operation: "Submit the label first, then mark the task complete in To-dos.",
      },
    ],
  },
]

export function sceneCopy(script: DemoScript, en: boolean) {
  const entry = en && concepts.find(item => item.script === script)
  return entry ? { name: entry.labelEn, subtitle: entry.subtitleEn, steps: entry.stepsEn } : script
}
