import { useStandLauncherControl } from "@/stand/StandLauncher"
import { assignPhotoRule, duty, guide, photoMessages, photoReply, xiaolan } from "./conceptChat"
import { createRound, demoAgo, demoSelf } from "./data"
import type { DemoScript, DemoState } from "./types"

const principle = "照片每增加一种用途，都先问过我。曾同意展出，不代表同意印刷。"
const today = new Date().toLocaleDateString("sv-SE")
const permissionFile = "摄影展/照片授权.md"
const daily = `小岚/memory/${today}.md`
const overview = "/stands/xiaolan"
const groupRoute = "/subscriptions/sub-photo"
const chatRoute = "/stand-chats/xiaolan"
const memoryRoute = `${overview}/knowledge?file=memory/${today}.md`
const guideRoute = `${overview}/knowledge?file=AGENTS.md`

function preparePhotoGroup(state: DemoState) {
  assignPhotoRule(state)
  photoMessages(state)
}

function askXiaolan(state: DemoState, id: string, question: string, answer: string, minutes: number) {
  const self = state.subscriptions.find(entry => entry.owner_name)!
  const scope = { ...self, id: "standchat_xiaolan", name: "Stand 对话" }
  const turn = createRound(state, scope, id, demoSelf.name, "", minutes)
  const chat = state.standChats.xiaolan ??= { session_id: "photo-uses", started_at: turn.created_at }
  turn.stand_id = xiaolan.id
  turn.cc_id = "cc-chat-xiaolan"
  turn.cc_stacked = true
  turn.chat_session = chat.session_id
  turn.send_policy = "approval"
  turn.messages = []
  turn.triggered_message_ids = []
  turn.instructions = [{ at: turn.created_at, owner_authored: true, content: question }]
  turn.status = "pending_reply"
  turn.reply_draft = answer
  state.inbox.push(turn)
}

export const meetStand: DemoScript = {
  id: "meet-stand",
  name: "Stand",
  subtitle: "和小岚单独聊聊",
  goal: "在摄影群和小岚的独立对话之间切换，分清哪些话发给了群友。",
  trigger: "核对摄影群的照片授权前，先私下商量。",
  outcome: "浮标和完整对话里是同一段问答，群里仍只有原来的两条消息。",
  setup: preparePhotoGroup,
  steps: [
    {
      title: "认识小岚",
      caption: "查看摄影群交来的授权请求。",
      plot: "从摄影群交来的任务是核对照片的使用范围。",
      operation: "打开「Stand → 小岚」，在概览里看「CC 给它的事」。",
      focus: "standAssignment",
      route: overview,
      apply() {},
    },
    {
      title: "先私下问一句",
      caption: "打开浮标，私下商量。",
      plot: "参展和印刷需要分开答复，先问清各自的授权范围。",
      operation: "回到摄影群，在浮标里选小岚。问完后，点右上角的「展开完整对话」。",
      focus: "standLauncher",
      route: groupRoute,
      apply(state) {
        askXiaolan(state, "photo-scope", "展览和画册邀请一起到了，我想分开答，先问清什么？",
          "先确认作品、用途和你同意的范围。", 0.6)
      },
    },
    {
      title: "带上原话再问",
      caption: "展开完整对话，接着聊。",
      plot: "独立对话看不到小满的私信。贴出原话，才能核对已经同意的用途。",
      operation: "在同一段问答下，贴入小满的问题和先前的答复，追问已经答应了哪一项。",
      focus: "standChat",
      route: chatRoute,
      apply(state) {
        askXiaolan(state, "photo-reply",
          `小满说：《雨后码头》能参展吗？我们还想印在画册里。\n我说：${photoReply}\n我已经答应了哪一项？`,
          "你答应了参展。印进画册还在等你确认。", 0.25)
      },
    },
    {
      title: "回到摄影群",
      caption: "回到群聊，私下的问答仍然保密。",
      plot: "摄影群最后一句仍是关于画册的提问。两轮问答都留在独立对话里。",
      operation: "切回摄影群核对最后一条消息。要接着聊，打开「小岚 → 去对话」。",
      focus: "standGroup",
      route: groupRoute,
      apply() {},
    },
  ],
}

export const keepJudgment: DemoScript = {
  id: "keep-judgment",
  name: "外脑",
  subtitle: "查阅知识库，更正记忆，写下原则",
  goal: "对照知识库里的授权原文，更正当天的记忆，再把每次都要遵循的原则写进工作指南。",
  trigger: "小岚把参展和印刷记成了一次授权。",
  outcome: "另开一段对话，换一张照片，仍会先确认新用途。",
  setup(state) {
    preparePhotoGroup(state)
    state.files[permissionFile] = {
      content: `### 《雨后码头》给小满的答复\n\n> ${photoReply}`,
      modified_at: demoAgo(8),
    }
    state.files[daily] = { content: "### 《雨后码头》\n\n展览和画册都已同意。", modified_at: demoAgo(7) }
    askXiaolan(state, "photo-check", "我只答应了参展，画册还要再确认。", "好，画册的授权还没确定。", 5)
  },
  steps: [
    {
      title: "在知识库核对原文",
      caption: "在知识库核对授权原文。",
      plot: "《雨后码头》可以参展，印进画册还要另行确认。",
      operation: "打开「知识库 → 摄影展 → 照片授权.md」，查看给小满的答复。",
      focus: "permissionSource",
      route: `/knowledge?path=${encodeURIComponent(permissionFile)}`,
      apply() {},
    },
    {
      title: "这条记忆写错了",
      caption: "只同意了参展。点「更正内容」。",
      plot: "对照原文，当天的记忆多记了一项画册授权。",
      operation: "打开「小岚 → 知识与技能 → 记忆」里的当天文件，点「更多 → 更正内容」。",
      focus: "correctMemory",
      route: memoryRoute,
      apply() {},
    },
    {
      title: "更正这一次的事实",
      caption: "把这次授权记在当天。",
      plot: "当天的记录只说《雨后码头》同意参展，画册另行确认。",
      operation: "改成「《雨后码头》只同意参展」，点「保存」。",
      focus: "savedMemory",
      route: memoryRoute,
      apply(state) {
        state.files[daily] = { content: "### 摄影展\n\n《雨后码头》只同意参展。", modified_at: demoAgo(4) }
      },
    },
    {
      title: "写下以后的原则",
      caption: "新增用途，先确认再授权。",
      plot: "只更新小岚的工作指南，保留其他 Stand 的原有设置。",
      operation: "在小岚的「工作指南」中点「编辑」，补上这条原则并保存。",
      focus: "standGuide",
      route: guideRoute,
      apply(state) {
        state.files[guide] = { content: `${duty}\n\n### 照片授权\n\n${principle}`, modified_at: demoAgo(3) }
      },
    },
    {
      title: "换一张照片试试",
      caption: "换一段对话，仍按原来的原则确认。",
      plot: "《晚渡》去年展出过，今年要印在海报上，需再次确认。",
      operation: "在「去对话」中点「新对话」，问小岚能否把《晚渡》印上海报。",
      focus: "standChat",
      route: chatRoute,
      apply(state) {
        state.standChats.xiaolan = { session_id: "photo-poster", started_at: demoAgo(2) }
        askXiaolan(state, "photo-poster", "另一张《晚渡》去年展出过，今年能直接印在海报上吗？",
          "海报是新的用途。你愿意授权这次印刷吗？", 1)
      },
    },
    {
      title: "回到这条原则",
      caption: "随时查看和修改这条原则。",
      plot: "工作指南保留了长期原则，《雨后码头》的授权范围仍在当天的记忆里。",
      operation: "重新打开小岚的「工作指南」，再到「记忆」里核对当天的记录。",
      focus: "standGuide",
      route: guideRoute,
      apply() {},
    },
  ],
}

const profile = 'article[aria-label="小岚"]'
export const standTargets: Record<string, string> = {
  standAssignment: `${profile} section[aria-labelledby="stand-following"] a`,
  standLauncher: '[aria-label="展开完整对话"]',
  standChat: 'section[aria-label="与小岚的对话"] [role="log"] article[aria-label="Stand 处理气泡"]',
  standGroup: '[data-message-id="msg-photo-permission"]',
  permissionSource: 'article[aria-labelledby="knowledge-document"] [data-doc-body]',
  correctMemory: `${profile} details button`,
  savedMemory: `${profile} section[aria-label="${today}"] .prose p`,
  standGuide: `${profile} section[aria-label="工作指南"] .prose p:last-child`,
}

// 浮标跨页面保留。按当前镜头开合，回退和跳播也能从同一位置继续。
export function syncStandScene(focus?: string): boolean {
  const launcher = useStandLauncherControl.getState()
  if (focus === "standLauncher") {
    if (!document.querySelector('[aria-label="切换 Stand，当前：小岚"]')) {
      launcher.openForStand(xiaolan.id)
      return false
    }
    return !!document.querySelector('[aria-label="与小岚的对话"][role="log"] article')
  }
  if (launcher.targetStandId === xiaolan.id) {
    document.querySelector<HTMLButtonElement>('button.fixed[aria-haspopup="dialog"][aria-expanded="true"]')?.click()
    useStandLauncherControl.setState({ signal: 0, targetStandId: undefined })
  }
  // StandKnowledge 只在初次挂载时读取 ?file，同一个 Stand 连续切换文件要点目录。
  const memory = focus === "correctMemory" || focus === "savedMemory"
  if (memory || focus === "standGuide") {
    const target = memory ? today : "工作指南"
    const button = Array.from(document.querySelectorAll<HTMLButtonElement>(`${profile} nav[aria-label="Stand 知识目录"] button`))
      .find(node => node.textContent?.startsWith(target))
    if (!button) return false
    if (button.getAttribute("aria-pressed") !== "true") {
      button.click()
      return false
    }
    if (memory) {
      const menu = document.querySelector<HTMLDetailsElement>(`${profile} details`)
      if (!menu) return false
      menu.open = focus === "correctMemory"
    }
  }
  return true
}
