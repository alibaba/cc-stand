import { useRef } from "react"

type Request = {
  version: number
  operation_id: string
  message: Record<string, unknown>
  data_model?: unknown
}

// 请求中断后，下一次同版、同按钮、同输入的手动重试复用原请求，连时间戳也保持不变。
export function useSurfaceAction(version: number, post: (body: Request) => Promise<unknown>) {
  const retry = useRef<{ input: string; body: Request }>()
  return async (message: Request["message"], data_model?: unknown) => {
    const action = message.action as Record<string, unknown> | undefined
    const input = action && JSON.stringify([version, { ...action, timestamp: undefined }, data_model])
    const body = input && input === retry.current?.input ? retry.current.body : {
      version, message, data_model,
      operation_id: crypto.randomUUID?.() ?? crypto.getRandomValues(new Uint32Array(4)).join("-"),
    }
    if (action) retry.current = undefined
    try {
      await post(body)
    } catch (error) {
      if (error instanceof TypeError) {
        if (input) retry.current = { input, body }
        throw new Error("连接中断，请确认最新状态后重试")
      }
      throw error
    }
  }
}
