import { toast } from "sonner"

export type CopyMethod = "clipboard" | "exec" | "prompt" | "failed"

export interface CopyResult {
  /** 实际生效的复制通道 */
  method: CopyMethod
  /** 复制内容是否已到用户的剪贴板 */
  ok: boolean
}

/**
 * 把文本复制到剪贴板,带三级降级 + toast 反馈。
 *
 * 为什么要 fallback:
 *   navigator.clipboard 只在 HTTPS 或 localhost secure context 下可用;
 *   cc-stand 的 Web 控制台在很多用户环境里通过 http://<内网IP>:8420 访问
 *   (非 localhost),这时 navigator.clipboard 直接是 undefined,原来的
 *   `catch {}` 会静默吞掉,用户点按钮无反应,是本次修复的核心问题。
 *
 * 降级顺序(自上而下):
 *   1. navigator.clipboard.writeText — secure context,现代主流通道
 *   2. document.execCommand('copy') — 通过隐藏 textarea + select,兼容 http
 *   3. window.prompt — 弹窗让用户手动 Ctrl+C(至少能拿到内容)
 *   4. 全部失败(prompt 被浏览器拦截等)→ 错误提示
 *
 * toast 行为:
 *   showToast=true(默认)时,成功一律 toast.success("已复制"),
 *   失败(prompt 都失败)显示错误提示 并附上"请手动选中复制"提示。
 *   showToast=false 供上层想自定义 toast 文案的调用点使用,只拿结果。
 */
export async function copyToClipboard(
  text: string,
  options: { showToast?: boolean; successMessage?: string } = {},
): Promise<CopyResult> {
  const { showToast = true, successMessage = "已复制" } = options

  // 1. secure context - modern browsers
  if (
    typeof navigator !== "undefined" &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === "function"
  ) {
    try {
      await navigator.clipboard.writeText(text)
      if (showToast) toast.success(successMessage)
      return { method: "clipboard", ok: true }
    } catch {
      // fall through to execCommand
    }
  }

  // 2. execCommand fallback - hidden textarea
  if (typeof document !== "undefined") {
    try {
      const ta = document.createElement("textarea")
      ta.value = text
      // 关键:必须放进 DOM 但视觉隐藏,同时 iOS Safari 上 readonly + contentEditable
      // 需要,否则唤起虚拟键盘或选中失败
      ta.setAttribute("readonly", "")
      ta.style.position = "fixed"
      ta.style.top = "0"
      ta.style.left = "0"
      ta.style.width = "1px"
      ta.style.height = "1px"
      ta.style.opacity = "0"
      ta.style.pointerEvents = "none"
      document.body.appendChild(ta)
      try {
        ta.focus()
        ta.select()
        ta.setSelectionRange(0, text.length)
        const ok = document.execCommand("copy")
        if (ok) {
          if (showToast) toast.success(successMessage)
          return { method: "exec", ok: true }
        }
      } finally {
        // 确保 textarea 被清理,即使 execCommand 抛异常
        document.body.removeChild(ta)
      }
    } catch {
      // fall through to prompt
    }
  }

  // 3. last resort: prompt the user to manually copy
  if (typeof window !== "undefined" && typeof window.prompt === "function") {
    try {
      // 直接把内容塞进 prompt,用户 Ctrl+A → Ctrl+C 拿走
      window.prompt("剪贴板不可用,请手动复制以下内容 (Ctrl/⌘+C):", text)
      if (showToast) {
        toast("已弹出复制窗口,请手动选中复制", { duration: 4000 })
      }
      return { method: "prompt", ok: false }
    } catch {
      // fall through to failure toast
    }
  }

  // 4. 彻底失败
  if (showToast) {
    toast("复制失败,请手动选中要复制的内容", { duration: 4000 })
  }
  return { method: "failed", ok: false }
}
