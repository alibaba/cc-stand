# Missing DingTalk messages

Use the original group message and its activity record to check the connection, the CC rule and the agent’s result.

Open the group, find the latest mention, then select **CC → Activity (动态)**. A missing message points to the connection. A visible message without a processing record calls for a rule check. If a record exists, inspect the result.

## Inspect the running service {#先核对正在运行的服务}

Open **Global settings → Services and connections (全局设置 → 服务与连接)**. Check that Daemon is running and expand **DingTalk DWS (钉钉DWS)** to verify the account and organization. For more detail, keep the console open and run these commands in a separate terminal.

```sh
npx --registry=https://registry.npmjs.org/ cc-stand@4 doctor --json
npx --registry=https://registry.npmjs.org/ cc-stand@4 dws status --json
```

The first checks the service and its dependencies. The second checks DWS as used by the running service. Running `dws auth status` separately may use a different account or data directory. Keep the full output private.

## Follow the message {#按现象定位}

| Symptom | Next step |
| --- | --- |
| `server_ok` is `false` | Compare `server_addr` with the open console. If the service is stopped, follow [Getting started](./getting-started.md). |
| `daemon_running` is `false` | Check new conversation defaults and existing CC rules. Under **Services and connections**, choose **Start (启动)** beside Daemon. |
| `authenticated` is `false` | Choose **Sign in (登录)** beside **DingTalk DWS** and verify the account and organization. If DWS is missing, expand the panel and choose **Install (一键安装)** first. |
| Original message missing | Check the group name, organization and account. Look for organization or cross-organization permission warnings under **DingTalk DWS**. [Add the group](./group-mentions.md#活跃群如何在创建时就限定触发条件) if it is missing. |
| Message visible, no activity | Open **CC** in this group. If paused, choose **Resume (恢复)** when ready. Open the assigned Stand and check **Enabled (启用)** and the [mention rule](./group-mentions.md#群里谁来接什么时候接). |
| **No reply needed (无需回复)** | Processing finished without a draft. Test with a specific question that calls for an answer. |
| Processing failed | Expand **Processing details (处理过程)** in the bubble. Read the error and [check the agent](./troubleshooting.md#agent-不可用). |
| Draft ready, no group reply | **Request approval (请求批准)** holds the draft. Select **No reply needed** to finish testing. **Approve and send (批准发送)** posts to the real group from the signed-in DingTalk account. |

## Check account identity {#仍然没触发时检查本人身份}

Find the group’s organization in `dws.identity_profiles` in the `doctor` output. Sign-in and account identification are separate checks. A mention verified by DWS can still trigger processing when the identity is incomplete.

If the DWS panel shows **Identity incomplete (已登录，身份待补全)**, open **Complete account identity (补全账号身份)**. Verify the organization, enter the **signed-in account’s** `openDingTalkId` and select **Save directly (直接保存)**. Entering the sender’s ID would affect how live messages are classified. Public accounts need no employee number.

Change one setting at a time. Ask another group member to select the signed-in account from the member list and post a fresh question. Typing `@name` can match the text rule without a DingTalk mention. Changing a rule does not replay processed messages.
