import { ConfirmAction } from "@/components/ui/confirm-action"

const confirmations = {
  executed: ["确认已执行", "请先在消息平台逐项核对。确认后将把结果不明的步骤记为已执行，并继续后续步骤。", "已核对并继续"],
  retryUnknown: ["确认未执行后重试", "只在确认所有结果不明的步骤都没有执行时继续。系统将立即重试，判断有误可能造成重复发送。", "确认未执行并重试"],
  retry: ["重试失败步骤", "将重新尝试失败的步骤，可能直接发出回复或执行其他操作。请先核对上面的行动方案。", "确认重试"],
  reprocess: ["重新处理", "将重新交给 Stand 处理，按对话的发送策略执行。自动发送的对话可能直接回复。", "确认重新处理"],
} as const

export type RecoveryAction = keyof typeof confirmations

/** 重试及核对可能立刻触发外发。动态和会话页使用相同的风险提示。 */
export function RecoveryConfirmation({ action, pending, onConfirm, onCancel }: {
  action: RecoveryAction
  pending: boolean
  onConfirm: () => void
  onCancel: () => void
}) {
  const [title, description, confirm] = confirmations[action]
  return <ConfirmAction title={title} description={description} confirm={confirm}
    pending={pending} onCancel={onCancel} onConfirm={onConfirm} />
}
