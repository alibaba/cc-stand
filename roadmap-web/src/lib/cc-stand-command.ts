/** Read one literal invocation for display. Never evaluate shell syntax. */
export function ccStandArguments(command: string): string[] | undefined {
  const words: string[] = []
  let word = ""
  let quote = ""
  let started = false
  for (let i = 0; i < command.length; i++) {
    const char = command[i]
    if (quote) {
      if (char === quote) quote = ""
      else if (char === "\\" && quote === '"' && /[\\"$`]/.test(command[i + 1] || "")) word += command[++i]
      else word += char
    } else if (char === "'" || char === '"') {
      quote = char
      started = true
    } else if (char === "\n" || /[;&|<>`]/.test(char) || (char === "$" && command[i + 1] === "(")) {
      return
    } else if (/\s/.test(char)) {
      if (started) words.push(word)
      word = ""
      started = false
    } else {
      if (char === "\\" && /[\s'"\\]/.test(command[i + 1] || "")) word += command[++i]
      else word += char
      started = true
    }
  }
  if (quote) return
  if (started) words.push(word)
  let index = 0
  if (words[index] === "env") index++
  while (/^[A-Za-z_][A-Za-z0-9_]*=/.test(words[index] || "")) index++
  if (["command", "exec"].includes(words[index])) index++
  const executable = words[index++] || ""
  if (!/(^|[/\\])cc[-_]stand(?:\.exe)?$/.test(executable) && executable !== "$CC_STAND_BIN") return
  const valueFlags = ["--context-file", "--config", "--data-dir", "--addr"]
  while (words[index]?.startsWith("-")) {
    const flag = words[index++]
    if (valueFlags.includes(flag)) {
      if (!words[index] || words[index].startsWith("--")) return
      index++
    } else if (!valueFlags.some((name) => flag.startsWith(`${name}=`))) return
  }
  return words[index] ? words.slice(index) : undefined
}

const actionLabels: Record<string, string> = {
  ignore: "忽略本轮",
  reply: "提交回复",
  execute: "委托执行",
  progress: "更新执行进度",
  act: "提交行动方案",
  history: "查询消息",
  notify: "提交提醒",
}

export function ccStandCommandDisplay(command: string): { label: string; detail: string } | undefined {
  const args = ccStandArguments(command)
  if (!args) return
  return {
    label: Object.hasOwn(actionLabels, args[0]) ? actionLabels[args[0]] : "运行命令",
    detail: args[0] === "ignore" && args.length === 2 && !args[1].startsWith("-")
      ? args[1]
      : `cc-stand ${args.slice(0, ["mission", "subs", "execution"].includes(args[0]) ? 2 : 1).join(" ")}`,
  }
}
