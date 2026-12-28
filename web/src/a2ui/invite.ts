// 邀请仅接受 cc-stand 签发的完整链接。凭据只在片段里，加入页也不把它放进查询参数。
export function parseInvite(value: string): URL | undefined {
  const text = value.trim()
  if (!/^https?:\/\/[\w.:[\]-]+\/cc-stand\/a2ui\/#[-\w]{32}$/i.test(text)) return
  try {
    const url = new URL(text)
    if (url.pathname === "/cc-stand/a2ui/") return url
  } catch {
    return
  }
}

// 消息和输入框共用邀请边界，保留邀请前后的说明文字。
export function splitInvites(text: string) {
  return text.split(/(?<![\w/:?&=#.-])(https?:\/\/[\w.:[\]-]+\/cc-stand\/a2ui\/#[-\w]{32})(?=$|[\s，。！？、；：）】》」”’)>])/gi)
}

export function singleInvite(text: string) {
  if (!text.includes("/cc-stand/a2ui/#")) return
  const parts = splitInvites(text)
  if (parts.length === 3) return parseInvite(parts[1])
}
