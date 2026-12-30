# Personal DingTalk assistant

Turn two DingTalk notices into one draft, edit the wording and decide whether to send it.

cc-stand connects to a personal account through DWS, DingTalk’s official command-line tool. The website demo uses sample data. In a connected chat, **Hand to Stand (交给 Stand)** gives a private instruction. **Direct send (直发)** sends the exact text in the input box to the other person.

## Reply to two notices in one message {#两条通知一句回复}

Xiaoman forwards two notices about a photo exhibition. The first requests an application form and a description of the work. The second sets a deadline of 5 PM this Friday. Xiaoman asks what to submit and when.

1. In the chat with Xiaoman, enter “Use only these two notices. Summarize the materials and deadline in one sentence.” Select **Hand to Stand (交给 Stand)**.
2. Check the draft against both notices. It might read “Submit the application form and description by 5 PM on Friday.” Xiaoman cannot see the draft.
3. Lin Lan decides to write the description. Click the draft text and add “I’ll write the description.” Select **Save changes (保存修改)** to update the draft.

## Try one conversation {#先选一个单聊试用}

1. Follow [Getting started](./getting-started.md) to launch cc-stand. Open **Global settings → Services and connections (全局设置 → 服务与连接)**. Check that the background service is running, sign in to DingTalk DWS and verify the account and organization. Under **Agent**, check the agent selected for **Message processing (消息处理)**.
2. Open a suitable direct chat. Before creating a new one, check **New conversation defaults → New direct chats (新对话的默认规则 → 新私聊)**. To wait for a manual instruction as in the demo, select **Leave unassigned for now (先不交给 Stand)** while **Automatically create conversations (自动建立对话)** is on and save. This applies to all new direct chats.
3. If the contact is missing, select **Add conversation → Person (添加对话 → 人)**, search and verify the contact. Clear **Read recent messages first (先读一遍最近的消息)** to skip initializing memory from chat history. Select **Add (添加)**.
4. Open **CC** at the top right and select the Stand at the top. Under **Boundaries (边界)**, allow only **Reply (回复)**. Set **Outbound (外发)** to **Request approval (请求批准)** and save. If a draft already exists, review it directly.

## Review without sending {#走完一次审批不必真的发出去}

- **Practice only.** Select **No reply needed (无需回复)** to end the round without sending anything.
- **Send the reply.** Check the recipient and the added commitment. Select **Approve and send (批准发送)** and look for **Sent (已发送)**. Xiaoman receives the final message from Lin Lan’s personal DingTalk account. The instruction and first draft stay private.

## Decide which data to share {#能控制哪些数据交给-ai}

Approval controls when a reply is sent. The agent has already processed the relevant messages to draft it. A cloud model may receive that context. Choose a chat and provider appropriate for the data involved.

[Diagnose missing messages](./dws-diagnostics.md) · [Handle group mentions](./group-mentions.md)
