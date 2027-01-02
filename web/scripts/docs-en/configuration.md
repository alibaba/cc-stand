# Configuration

Choose the agent, conversations and approval policy for each subscription. Generate a YAML file for your installed version with `cc-stand init-config`.

## Correct a memory and edit the work guide {#更正记忆与编辑工作指南}

A group member asks, “I followed the steps. How do I know it’s working again?” If your Stand marked the fix as verified, check the original message before correcting the record.

1. Select the Stand that drafted the reply, here Xiaolan. Open **知识与技能** (Knowledge and skills). Read **长期记忆** (Long-term memory), then find that day’s entry under **记忆** (Memory). If there are no entries, skip to the work guide.
2. **Check the facts.** If the entry is wrong, choose **更多 → 更正内容** (More → Correct content). Change the relevant line to “Restored, verification pending” and click **保存** (Save).
3. **Decide how future replies should work.** Open **工作指南 → 编辑** (Work guide → Edit). Keep existing instructions, add “End each how-to answer with one way to check the result,” and save.
4. Reopen both files to check each change. In the next draft, look for a concrete check, such as asking a group member to @mention you and confirming that the message arrives. Decide whether to send the reply.

These memories and the work guide belong to the selected Stand. All Stands share **关于你** (About you). Keep instructions for Xiaolan in its own guide.

## Find the active configuration {#配置路径}

An explicit `--config` selects the file for the server. Otherwise check `CC_STAND_CONFIG`, then `config.yaml` under `CC_STAND_DATA_DIR`. The usual path is `~/.cc-stand/config.yaml`.

```sh
cc-stand server --config /path/to/config.yaml --data-dir /path/to/data --addr 127.0.0.1:8420
```

Use this example when starting a server. If one is already running, edit the active configuration in the console.

## Set up an agent and a platform {#最小-agent-与平台配置}

Sign in to your agent CLI first. In Global settings → Agent, select the agent for message processing and task execution. The same agent can handle both roles. Check semantic matching separately. In Settings → DWS availability, confirm the account and organization.

### Antigravity {#antigravity}

Run `agy acp --help` to check ACP support. If your CLI only supports `agy -p`, upgrade it first. Run `agy acp --login` to sign in. Choose `antigravity` for the agent role. The first run after migrating from the old adapter starts a new model context and keeps your subscription history and memory.

## Limit a subscription {#订阅配置}

For an existing group subscription, the following fields restrict triggers to messages from others that match a mention. Keep the existing subscription ID, platform and source.

```yaml
trigger_scope: others
trigger_keywords: ["{me}"]
send_policy: approval
```

An empty keyword list accepts any message within scope. Multiple keywords match alternatives. A separate `trigger_match` rule must also pass. The mention token can match plain text containing your real name after an @ sign. [Test the group rules](./group-mentions.md).

## Choose when replies go out {#发送策略}

| Policy | Ordinary reply | Reply marked as a draft |
| --- | --- | --- |
| `approval` | Wait for approval | Wait for approval |
| `auto` | Send immediately | Wait for approval |
| `always` | Send immediately | Send immediately |

Change the policy in the subscription details. Filtering the inbox by policy only changes which items you see.

## DingTalk to-dos {#钉钉待办}

Sign in to DingTalk, enable the To-dos plugin and give Xiaolan access. In the application chat, allow **待办** (To-dos) on the CC rule handling it. Set outbound actions to **请求批准** (Request approval).

1. Type “Add a personal to-do for me to submit the application materials by Friday at 5 PM. Don’t reply to Xiaoman.” Click **交给 Stand** (Hand to Stand).
2. **Review the whole plan.** Check that the only action is **创建待办** (Create to-do), that you’re the assignee and that the title and deadline are correct. To stop without writing anything, choose **整组忽略** (Dismiss all).
3. To create the task, choose **批准并执行** (Approve and run). After it succeeds, find it under **待办 → 待完成** (To-dos → Pending). Checking it off updates your DingTalk list. Look for the same task under **已完成** (Completed).

## Check changes {#修改与校验}

Save through the console or run `cc-stand config` against the active server. After editing YAML, run `cc-stand doctor` and resolve duplicate subscription IDs, invalid sources or unknown policies. See [Troubleshooting](./troubleshooting.md).
