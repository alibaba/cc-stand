export interface PromptTemplateSource {
  label: string
  instructions: string
}
/**
 * Build the editable Markdown loaded by a role + risk preset.
 * The backend wraps this source with immutable identity, tool, and send-policy
 * modules when compiling the final system prompt.
 */
export function buildPromptProfileSource(
  role: PromptTemplateSource | undefined,
  risk: PromptTemplateSource | undefined,
): string {
  const sections: string[] = []
  if (role) {
    sections.push(`## 工作角色 · ${role.label}\n\n${role.instructions.trim()}`)
  }
  if (risk) {
    sections.push(`## 风险偏好 · ${risk.label}\n\n${risk.instructions.trim()}`)
  }
  return sections.join("\n\n")
}
