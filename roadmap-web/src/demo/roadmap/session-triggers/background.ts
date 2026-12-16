import { reviewThreadTitle } from "./stands"

// 背景演示数据：评审 Stand 在「产品评审」对话里今天做过的会前准备，以及过去的工作记录。
// 供 Stand 页、日历、知识库、动态显示；会前准备做成剧本时（场景 9）再由剧本驱动。

export const reviewPreparation = {
  title: "会前准备",
  time: "15:30",
  condition: "评审前 30 分钟",
  session: "产品评审",
  result: "确认今天 16:00 评审。设计稿和走查记录已备齐，会议链接还需要本人提前发出。",
}

export const reviewArtifacts = {
  todo: "发送评审会议链接",
  event: { time: "16:00", title: reviewThreadTitle },
  document: { id: "walkthrough", title: "登录页走查记录" },
}

export const reviewWorkHistory: Partial<Record<number, {
  runs: string[]
  outputs?: { title: string; label: string }[]
}>> = {
  [-1]: {
    runs: ["核对走查问题", "整理评审材料", "同步评审安排"],
    outputs: [
      { title: "登录页待确认问题", label: "待办" },
      { title: "会前检查清单", label: "文档" },
    ],
  },
  [-3]: { runs: ["检查交互说明"] },
  [-6]: { runs: ["整理反馈", "核对修改进度"], outputs: [{ title: "评审反馈汇总", label: "文档" }] },
  [-9]: { runs: ["确认参会人", "协调评审时间"], outputs: [{ title: "登录页评审预沟通", label: "日历" }] },
  [-14]: { runs: ["收集登录页问题", "整理关键状态", "核对设计稿", "汇总走查结果"] },
  [-19]: { runs: ["检查已完成事项"] },
  [-23]: { runs: ["准备交互走查", "记录可用性问题"], outputs: [{ title: "交互走查结果", label: "文档" }] },
  [-30]: { runs: ["跟进移动端布局"] },
  [-35]: { runs: ["列出评审议题", "补充评审资料"] },
  [-43]: { runs: ["整理初版设计说明"] },
  [-48]: { runs: ["收集需求", "记录项目约定"] },
  [-63]: { runs: ["核对设计变更", "补充交互问题"] },
  [-75]: { runs: ["走查表单状态"] },
  [-94]: { runs: ["确认评审范围", "准备参会材料"] },
  [-109]: { runs: ["更新验收记录"], outputs: [{ title: "表单验收记录", label: "文档" }] },
  [-123]: { runs: ["复核错误提示", "检查键盘导航", "记录待修问题"] },
  [-145]: { runs: ["整理需求反馈"] },
  [-166]: { runs: ["对齐上线计划", "检查验证结果"] },
  [-188]: { runs: ["收集界面问题", "整理修订项", "跟进修订进度"] },
  [-201]: { runs: ["确认待办状态"] },
  [-228]: { runs: ["汇总评审意见", "补充验收要点"] },
  [-252]: { runs: ["走查移动端流程"] },
  [-274]: { runs: ["复核登录流程", "记录边界情况"] },
  [-292]: { runs: ["同步本周评审进度"] },
  [-309]: { runs: ["整理评审资料", "核对历史决定"] },
  [-331]: { runs: ["准备评审提纲"] },
  [-348]: { runs: ["收集流程问题", "整理初步结论"] },
}
