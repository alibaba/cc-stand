import { toast } from "sonner"
import { ApiError } from "@/api/client"
import type { VersionReceipt } from "@/api/stands"
import { errorToast } from "@/lib/error-toast"

// 知识库路径都相对 workspace 根目录，根为 ""。

export const ABOUT_YOU_PATH = "USER.md"

export function isMarkdownPath(path: string): boolean {
  return path.toLowerCase().endsWith(".md")
}

export function joinPath(parent: string, name: string): string {
  return parent ? `${parent}/${name}` : name
}

export function parentPath(path: string): string {
  const index = path.lastIndexOf("/")
  return index < 0 ? "" : path.slice(0, index)
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf("/") + 1)
}

/** 从根到 path 的每一级（不含根）："a/b" → ["a", "a/b"] */
export function ancestorPaths(path: string): string[] {
  if (!path) return []
  const parts = path.split("/")
  return parts.map((_, i) => parts.slice(0, i + 1).join("/"))
}

/** 文件名补上 .md 后缀 */
export function withMarkdownExt(name: string): string {
  return isMarkdownPath(name) ? name : `${name}.md`
}

/** 重命名或移动后，把落在 from 及其下的路径换到 to 下 */
export function rebasePath(path: string, from: string, to: string): string {
  if (path === from) return to
  if (path.startsWith(`${from}/`)) return to + path.slice(from.length)
  return path
}

/** 显示名：根目录的 USER.md 是「关于你」 */
export function entryLabel(path: string, name: string): string {
  return path === ABOUT_YOU_PATH ? "关于你" : name
}

/** 改动已生效的提示；没能记下版本时说明原因 */
export function changedToast(done: string, receipt?: VersionReceipt) {
  if (receipt?.version_recorded === false) errorToast(`${done}，但没有记下版本：${receipt.commit_error}`)
  else toast.success(done)
}

export function treeErrorToast(action: string, err: unknown) {
  const reason =
    err instanceof ApiError
      ? err.status === 400
        ? "名称或路径不合法"
        : err.status === 404
          ? "目标不存在"
          : err.status === 409
            ? "同名的项已存在"
            : err.message
      : err instanceof Error
        ? err.message
        : String(err)
  const detail = err instanceof ApiError && [400, 404, 409].includes(err.status) && !err.message.startsWith("请求失败") ? `（${err.message}）` : ""
  errorToast(`${action}失败：${reason}${detail}`)
}
