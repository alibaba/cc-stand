# Troubleshooting

Start with the running service, then follow a single incoming message through the subscription, agent and approval steps.

## Check the service {#先运行-doctor}

```sh
cc-stand doctor
cc-stand status
```

Compare the reported server address with the console you opened. If the server is unreachable, check the [launch method](./deployment.md). If only the daemon is stopped, check the subscribed conversations before starting it from the console.

## Check DingTalk sign-in {#dws-未安装或未登录}

Run `cc-stand dws status --json` and check the account and organization used by the server. Your terminal may use a different DWS profile. Install DWS or sign in again from Settings → DWS availability. Keep diagnostic output private.

## The original message is missing or appears twice {#消息未进入或重复}

Check the selected account, group or contact and pause overlapping subscriptions. Check for other instances using the same DingTalk account. Ask a colleague to send a fresh question. If the message appears without an agent response, inspect the sender scope, keywords and any additional matching rules. [Diagnose missing mentions](./dws-diagnostics.md).

## The agent cannot start {#agent-不可用}

Expand the error under the original message. Check the selected agent, executable path, working directory and native login. Test the agent from the account that runs cc-stand. On macOS a LaunchAgent may have a different PATH from your terminal.

## The draft has not been sent {#草稿没有发送}

Check the [delivery policy](./configuration.md#发送策略). With `approval`, a pending draft waits for your decision. If a send failed, compare the action result with the actual conversation before retrying.

## Inspect logs {#日志与脱敏}

Use `cc-stand logs` to inspect recent events. Compare the time of your test with the log entries. Remove message text, account identifiers and credentials before sharing an excerpt.
