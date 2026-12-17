// 知识库里的叫法和时间写法。

/** 文件夹在界面上的叫法：memory 和 Stand 的「记忆」是一回事 */
export function folderLabel(name: string) {
  return name === "memory" ? "记忆" : name === "skills" ? "技能" : name
}

const timeOnly = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit" })
const dateOnly = new Intl.DateTimeFormat("zh-CN", { month: "numeric", day: "numeric" })

/** 今天 15:30 / 昨天 14:20 / 12月12日 10:00 */
export function whenLabel(at: string) {
  const date = new Date(at)
  const start = (time: Date) => new Date(time).setHours(0, 0, 0, 0)
  const days = Math.round((start(new Date()) - start(date)) / 86_400_000)
  const day = days === 0 ? "今天" : days === 1 ? "昨天" : dateOnly.format(date)
  return `${day} ${timeOnly.format(date)}`
}
