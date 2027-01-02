# Start a direct chat

Ask a DingTalk contact a question from a local Codex Desktop task and bring the reply back to the same thread.

## Check the prerequisites {#准备条件}

```sh
cc-stand talk --help
cc-stand daemon status --json
```

Use a running daemon and a signed-in DWS account. Confirm the recipient's OpenID and organization profile. This workflow supports local Codex Desktop threads and DingTalk direct messages.

## Bind the original thread {#绑定发起操作的原聊天}

Use the native Codex thread ID and original working directory. For `cc-stand talk start`, supply the contact with `--to`, the organization with `--profile`, a stable request ID and the message via `--stdin`. The existing subscription's policy applies. New contacts default to approval.

## Check progress {#查看状态}

```sh
cc-stand talk list --json
```

Use `cc-stand talk status '<talk-id>' --json` for details. Check the send and listener states separately. A queued reply is still waiting for the original thread to process it.

## Finish the task {#完成后结束监听}

After processing replies, use `cc-stand talk close --help` to check the required arguments. Close the listener with the original thread identity and the latest observed event ID. Ending a single model turn leaves the listener active.
