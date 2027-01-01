import type React from "react"

/**
 * isIMEComposing 判断当前 KeyDown 事件是否处于输入法 (IME) 组词阶段。
 *
 * 中文 / 日文 / 韩文用户在组词时按 Enter 意在"确认候选词"，不能被业务当作
 * "提交"。React 的 `nativeEvent.isComposing` 是当代标准信号，但在部分环境下
 * 会漏报：
 *
 * - macOS 系统输入法（拼音 / 五笔 / 注音）在早期 keyEvent 阶段，`isComposing`
 *   可能仍为 `false`，但键盘事件的 `keyCode` 会被上报为 `229`（"processing key"）。
 * - Chromium 在某些 IME 下 compositionstart 之前就已经 dispatch keydown，
 *   同样会出现 `isComposing === false && keyCode === 229` 的窗口。
 *
 * 因此在 onKeyDown 里判断组词态需要两条兜底：`isComposing` 优先，`keyCode 229`
 * 兜底。`KeyboardEvent.keyCode` 是已废弃 API（W3C 已 deprecated），仅在此处
 * 作为 IME 组合输入的 fallback 保留；不要把它扩散到别的用途上。
 *
 * 典型使用：
 *
 *     onKeyDown={(e) => {
 *       if (isIMEComposing(e)) return
 *       if (e.key === "Enter") submit()
 *     }}
 */
export function isIMEComposing(e: React.KeyboardEvent | KeyboardEvent): boolean {
  const native = "nativeEvent" in e ? e.nativeEvent : e
  return native.isComposing || e.keyCode === 229
}
