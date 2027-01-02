# Task handoff

Connect a subscription to task-intake so the proxy can submit work and task-intake can report its progress.

## Submit a task {#cc-stand-提交任务}

Install and sign in to task-intake on the proxy host. Configure the source type as `cc-stand` and the tenant as the subscription ID. Select the task handoff preset in the prompt workbench.

The proxy runs `cc-stand handoff-id` with the title and description in its current context. It passes the returned subscription and request IDs to `task-intake work-item admit`. Only the admission response confirms whether task-intake accepted the work.

## Read delivery status {#task-intake-发送状态消息}

The notifier uses `cc-stand subs send` with the target subscription, source `task-intake` and a stable event ID. The subscription must allow proactive delivery. Its [approval policy](./configuration.md#发送策略) still applies.

Check the JSON result. `accepted` records the request, `pending_approval` awaits review and `sent` confirms sending. For `unknown`, check the conversation before retrying. Keep the same event ID and body for retries.
