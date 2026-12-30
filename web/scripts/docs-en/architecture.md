# Architecture

Follow a DingTalk message from a personal account to a draft in the local workbench.

## What runs where {#产品边界}

DWS signs in to your DingTalk account. The bridge manages message state, subscriptions and delivery. A local agent CLI connects to your chosen model provider. The web console shows the bridge's data and lets you review actions.

## Trace a message {#消息处理链路}

1. A DingTalk event or a scheduled poll prompts the daemon to retrieve messages.
2. A subscription checks the conversation, sender and trigger conditions. Its proxy agent can ignore the message, draft a reply or delegate work.
3. An execution agent returns its result to the proxy. The bridge applies the [subscription's delivery policy](./configuration.md#发送策略) to the reply.

## Server and daemon {#server-与-daemon}

The server hosts the console and API. The daemon processes messages in the background. A reachable console alone does not establish that the daemon is running. Check both with `cc-stand doctor`.
