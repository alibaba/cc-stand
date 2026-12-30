# Group mentions

Set a Stand to draft replies only for group mentions, then verify the rule with two messages.

## Choose who handles group mentions {#群里谁来接什么时候接}

In a product support group, Chen Dong mentions Lin Lan to ask for help. Lin Lan’s Stand drafts a reply and waits for approval.

Open the group and select **CC** at the top right. The Stand at the top handles this chat. To assign an existing Stand, select **Bind existing Stand (绑定已有 Stand)** under the unnamed Stand and choose one. Open the assigned Stand and check that **Enabled (启用)** is on.

1. **Trigger (触发器).** Set **Sender (发送人)** to **Others (他人)**. Use only **Rule matching (规则匹配)** and select **When someone mentions me (有人 @ 我时)**. Turn off **Semantic matching (语义匹配)**. Select **No reaction (不贴表情)**.
2. **Instructions (要求).** Enter “Check the status of the affected conversation first. Ask for missing details. Wait for approval before replying.”
3. **Boundaries (边界).** Allow only **Reply (回复)**. Set **Outbound (外发)** to **Request approval (请求批准)** and save.

## Select one group {#把处理范围限定到一个群}

[Connect a personal DingTalk account](./dingtalk-personal-assistant.md#先选一个单聊试用) first. One message can match several CC rules. Turn off **Enabled (启用)** for each overlapping rule in this group and save. **Pause entire conversation (暂停整个对话)** would also stop the support rule.

To limit setup to one group, open **New conversation defaults → New group chats (新对话的默认规则 → 新群聊)**. Turn off **Automatically create conversations (自动建立对话)** and save. Existing groups keep their rules. Open **CC** in any other group that should stop processing messages and select **Pause entire conversation**.

## Set the trigger before adding a busy group {#活跃群如何在创建时就限定触发条件}

All new groups inherit the settings under **New conversation defaults → New group chats**. For manual setup only, configure the defaults before starting the background service to avoid automatically adding other groups during setup.

Turn on automatic creation to reveal the trigger and outbound settings. Apply the settings above and save. To disable automatic creation, reopen **New group chats**, turn off the switch and save again. The saved conditions still apply.

Select **Add conversation → Group (添加对话 → 群)**. Search and check the group name and organization. To skip initializing memory, clear **Read recent messages first (先读一遍最近的消息)**. Select **Add (添加)**, then open **CC** in the group to verify its rule.

## Test two messages {#用两条消息验证}

1. Chen Dong posts “DingTalk is connected, but group messages get no response.” The message may appear in the conversation. It should not trigger this rule.
2. Chen Dong selects Lin Lan from the DingTalk member list and posts “@Lin Lan DingTalk is connected, but group messages get no response. What should I check?” Open **Activity (动态)** for the support group to verify the new entry. The draft should ask Chen Dong to open **CC** in the affected chat and check for **This conversation is paused (这个对话已暂停)**. If paused, select **Resume (恢复)** beside the notice.

The website demo uses sample data. In a real group, select **No reply needed (无需回复)** to end the exercise. **Approve and send (批准发送)** posts to the group from the signed-in DingTalk account.

Plain text containing `@` followed by the account holder’s real name can also match. Other messages may still sync and provide context for later replies. If no activity appears, see [DWS diagnostics](./dws-diagnostics.md).
