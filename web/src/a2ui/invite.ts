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
